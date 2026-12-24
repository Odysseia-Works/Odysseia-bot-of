// Package midtier 是中层处罚的两条指令：
//
//	/中层      中层（风纪委员、反商业化委员会等）用的处罚面板（和右键「处罚」是同一个面板，在 punish 包里），
//	           以及风纪委员的锁帖、解锁（原 /管理 锁帖、解锁，代码在 threads 包 modlock.go）。
//	/中层配置  管理组用：查看、修改哪些身份组算中层可用、禁言上限、警告上限。
//
// 设置存在数据库里（store/midtier.go），配置文件的 mid_tier 只是第一次启动时写进去的初始值；
// TPB 的设置用 odysseia-bot -import-tpb-punish 导入。
//
// 能力表和数据库的分工：能力表里的 mid_timeout / mid_warn / mid_untimeout 是「上限」——决定谁看得到 /中层、
// 确认方式（禁言、警告要另一位管理批准）、排位；数据库里的可用名单是「开关」——身份组必须同时在名单里才能用。
// /中层配置 加进名单的组如果能力表里没有中层动作，对比卡上会提示「暂时用不了」。
//
// /中层配置 的改动先显示改前 → 改后的对比卡（rt.Propose，动作 mid_config），确认（主服配置是另一位管理批准）后生效，
// 日志频道留一条。安全：@everyone、bot 自带的组、带管理类权限的组（管理员、管理服务器、管理身份组、封禁、踢出、
// 管理频道）、能力表里的管理类组（有 mid_config 或 ban）、职务排位不比操作者低的组，都不能加进名单。
package midtier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/punish"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/threads"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	CmdMid       = "中层"
	CmdMidConfig = "中层配置"
	KindConfig   = "mid_config"

	mcPrefix  = "mc:"
	mcRoles   = mcPrefix + "roles" // 可用身份组选择器
	mcLimits  = mcPrefix + "lim"   // 「修改上限」按钮
	mcLimForm = mcPrefix + "limm"  // 上限表单
	mcClose   = mcPrefix + "x"

	fTimeout = "max_timeout"
	fWarn    = "max_warn"
)

type Module struct{ core.Base }

func New() *Module             { return &Module{} }
func (m *Module) Name() string { return "midtier" }

func init() { core.Register(KindConfig, configAction{}) }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	one := 1
	minID := 1.0
	str := func(name, desc string, required bool, maxLen int) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: name, Description: desc,
			Required: required, MaxLength: maxLen}
	}
	reason := str("原因", "锁帖原因，1～300 字", true, threads.ModLockReasonMax)
	reason.MinLength = &one
	return []*discordgo.ApplicationCommand{
		{
			Name:        CmdMid,
			Description: "中层指令",
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type: discordgo.ApplicationCommandOptionSubCommand, Name: "处罚",
					Description: "处罚面板：禁言、警告期（违规类型可选）",
					Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionUser, Name: "用户", Description: "可选：预先选好处罚对象"},
					},
				},
				{
					Type: discordgo.ApplicationCommandOptionSubCommand, Name: "改理由",
					Description: "改自己发的处罚的理由（公示里换成新理由）",
					Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionInteger, Name: "编号", Description: "处罚编号（公示和查记录里有）", Required: true, MinValue: &minID},
					},
				},
				{
					Type: discordgo.ApplicationCommandOptionSubCommand, Name: "改时长",
					Description: "改自己发的禁言、警告的时长（填错时间时用）",
					Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionInteger, Name: "编号", Description: "处罚编号（公示和查记录里有）", Required: true, MinValue: &minID},
					},
				},
				// 锁帖、解锁（原 /管理 锁帖、解锁，风纪委员用）：能不能用看能力表的 thread_lock / thread_unlock 和频道范围。
				{
					Type: discordgo.ApplicationCommandOptionSubCommand, Name: "锁帖", Description: "公示原因并锁定、归档帖子（风纪委员：聊天论坛）",
					Options: []*discordgo.ApplicationCommandOption{str("帖子id", "论坛帖子或文字频道子区的 ID", true, 0), reason},
				},
				{
					Type: discordgo.ApplicationCommandOptionSubCommand, Name: "解锁", Description: "解锁已锁定的帖子并公示",
					Options: []*discordgo.ApplicationCommandOption{str("帖子id", "论坛帖子或文字频道子区的 ID", true, 0)},
				},
			},
		},
		{Name: CmdMidConfig, Description: "配置中层指令（可用身份组与时长上限）"},
	}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	data := i.ApplicationCommandData()
	if data.CommandType != discordgo.ChatApplicationCommand {
		return false
	}
	switch data.Name {
	case CmdMid:
		name, o := core.Options(i)
		switch name {
		case "锁帖":
			threads.ProposeModLock(ctx, rt, i, o.String("帖子id"), o.String("原因"), false)
		case "解锁":
			threads.ProposeModLock(ctx, rt, i, o.String("帖子id"), "", true)
		case "改理由":
			punish.OpenReasonEdit(ctx, rt, i, o.Int("编号"))
		case "改时长":
			punish.OpenDurationEdit(ctx, rt, i, o.Int("编号"))
		default: // 处罚
			punish.OpenMidPanel(ctx, rt, i, punish.OptionUser(i, o.ID("用户")))
		}
		return true
	case CmdMidConfig:
		openConfig(ctx, rt, i)
		return true
	}
	return false
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if punish.HandleMidComponent(ctx, rt, i) {
		return true
	}
	return handleConfig(ctx, rt, i)
}

// Start 第一次启动时把配置文件的初始值写进数据库（已经有的不动）。
func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	seed := punish.MidFromConfig(rt.Cfg)
	for _, g := range rt.Cfg.Guilds {
		wrote, err := rt.Store.InitMidTier(ctx, g.ID, seed)
		if err != nil {
			rt.Log.Warn("写中层配置初始值失败", "guild", g.ID, "err", err)
		} else if wrote {
			rt.Log.Info("中层配置：数据库里还没有，写入配置文件的初始值", "guild", g.ID)
			continue
		}
		cur, err := rt.Store.MidTier(ctx, g.ID)
		if err != nil || cur == nil {
			continue
		}
		if merged, added := mergeSeedRoles(*cur, seed); len(added) > 0 {
			if err := rt.Store.SaveMidTier(ctx, g.ID, merged); err != nil {
				rt.Log.Warn("补中层可用身份组失败", "guild", g.ID, "err", err)
			} else {
				rt.Log.Info("中层配置：补进配置文件新加的中层可用身份组", "guild", g.ID, "roles", added)
			}
		}
	}
}

// mergeSeedRoles 数据库里的中层设置还是配置文件写进去的（没在 /中层配置 改过、也不是 TPB 导入的），
// 就把配置文件 mid_tier.allowed_roles 里新加的组补进去（只加不删，上限不动）。返回补后的设置和补了哪些。
// 改过的不动：那以 Discord 里的设置为准，要加就在那个服务器用 /中层配置 加。
func mergeSeedRoles(cur, seed store.MidTier) (store.MidTier, []string) {
	if cur.Source != store.MidTierFromConfig {
		return cur, nil
	}
	var added []string
	for _, id := range seed.AllowedRoles {
		if !slices.Contains(cur.AllowedRoles, id) && !slices.Contains(added, id) {
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return cur, nil
	}
	out := cur
	out.AllowedRoles = append(slices.Clone(cur.AllowedRoles), added...)
	if len(out.AllowedRoles) > 25 { // /中层配置 的选择器最多 25 个
		return cur, nil
	}
	return out, added
}

// ---- /中层配置 面板 ----

func canConfig(rt *core.Runtime, actor policy.Subject) bool {
	return rt.Policy.Can(actor, KindConfig) || rt.Cfg.IsSuper(actor.UserID)
}

func openConfig(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	if !canConfig(rt, core.SubjectOf(i.Member)) {
		rt.ReplyEphemeral(i, "❌ 你没有权限使用此命令")
		return
	}
	rt.Defer(i)
	_ = rt.Store.Log(ctx, core.NewID(), i.Member.User.ID, "query", map[string]any{"kind": KindConfig, "guild": i.GuildID})
	embeds, comps := configView(rt, punish.MidSettings(ctx, rt, i.GuildID))
	empty := ""
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &empty, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("发中层配置面板失败", "err", err)
	}
}

func rolesText(rt *core.Runtime, ids []string) string {
	if len(ids) == 0 {
		return "（没有）"
	}
	var lines []string
	for _, id := range ids {
		l := fmt.Sprintf("• <@&%s>（`%s`）", id, id)
		if !rt.Cfg.MidPunishRole(id) {
			l += " ⚠️ 能力表里没有中层动作，暂时用不了"
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

func sourceText(m store.MidTier) string {
	s := map[string]string{store.MidTierFromConfig: "配置文件的初始值", store.MidTierFromTPB: "从 TPB 导入", store.MidTierEdited: "管理在 /管理 中层配置 改过"}[m.Source]
	if s == "" {
		s = "未知"
	}
	if m.UpdatedBy != "" {
		s += fmt.Sprintf("（<@%s>，<t:%d:f>）", m.UpdatedBy, m.UpdatedAt)
	}
	return s
}

func configView(rt *core.Runtime, m store.MidTier) ([]*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	e := &discordgo.MessageEmbed{
		Title: "中层配置",
		Description: "能用 /中层 的身份组和中层禁言、警告的时长上限。\n" +
			"改可用身份组：在下面的选择器里勾选（选好后会显示改前 → 改后，确认后才生效）；改上限：点「修改上限」。\n" +
			"名单里的组还要在能力表（配置文件 grants）里有中层动作才真的能用。",
		Color: 0x5865F2,
		Fields: []*discordgo.MessageEmbedField{
			{Name: "中层可用身份组", Value: truncate(rolesText(rt, m.AllowedRoles), 1000)},
			{Name: "禁言上限", Value: config.HumanDuration(m.MaxTimeout()), Inline: true},
			{Name: "警告上限", Value: config.HumanDuration(m.MaxWarn()), Inline: true},
			{Name: "来源", Value: sourceText(m), Inline: false},
		},
	}
	zero := 0
	sel := discordgo.SelectMenu{MenuType: discordgo.RoleSelectMenu, CustomID: mcRoles, Placeholder: "选择中层可用身份组（可多选，全部取消＝没有中层）",
		MinValues: &zero, MaxValues: 25}
	for _, id := range m.AllowedRoles {
		sel.DefaultValues = append(sel.DefaultValues, discordgo.SelectMenuDefaultValue{ID: id, Type: discordgo.SelectMenuDefaultValueRole})
	}
	comps := []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{sel}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "修改上限", Style: discordgo.PrimaryButton, CustomID: mcLimits},
			discordgo.Button{Label: "关闭", Style: discordgo.SecondaryButton, CustomID: mcClose},
		}},
	}
	return []*discordgo.MessageEmbed{e}, comps
}

// compactDuration 表单里预填的时长，如 28d、12h、90m。
func compactDuration(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}

func handleConfig(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	var id string
	switch i.Type {
	case discordgo.InteractionMessageComponent:
		id = i.MessageComponentData().CustomID
	case discordgo.InteractionModalSubmit:
		id = i.ModalSubmitData().CustomID
	default:
		return false
	}
	if !strings.HasPrefix(id, mcPrefix) {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return true
	}
	if !canConfig(rt, core.SubjectOf(i.Member)) {
		rt.ReplyEphemeral(i, "❌ 你没有权限使用此命令")
		return true
	}
	before := punish.MidSettings(ctx, rt, i.GuildID)
	switch id {
	case mcRoles:
		after := before
		after.AllowedRoles = normalizeRoles(i.MessageComponentData().Values)
		propose(ctx, rt, i, before, after)
	case mcLimits:
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseModal,
			Data: &discordgo.InteractionResponseData{CustomID: mcLimForm, Title: "修改中层时长上限", Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{CustomID: fTimeout, Label: "禁言上限（最长 365 天）",
					Style: discordgo.TextInputShort, Required: true, MaxLength: 20, Value: compactDuration(before.MaxTimeout()), Placeholder: "如 2h、3d、28d、90d"}}},
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{CustomID: fWarn, Label: "警告上限",
					Style: discordgo.TextInputShort, Required: true, MaxLength: 20, Value: compactDuration(before.MaxWarn()), Placeholder: "如 7d、60d"}}},
			}},
		})
	case mcLimForm:
		f := map[string]string{}
		for _, row := range i.ModalSubmitData().Components {
			if r, ok := row.(*discordgo.ActionsRow); ok {
				for _, c := range r.Components {
					if ti, ok := c.(*discordgo.TextInput); ok {
						f[ti.CustomID] = strings.TrimSpace(ti.Value)
					}
				}
			}
		}
		after, err := withLimits(before, f[fTimeout], f[fWarn])
		if err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return true
		}
		propose(ctx, rt, i, before, after)
	case mcClose:
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Content: "已关闭。", Embeds: []*discordgo.MessageEmbed{}, Components: []discordgo.MessageComponent{}},
		})
	default:
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新打开。")
	}
	return true
}

// withLimits 按表单改上限。
func withLimits(m store.MidTier, timeout, warn string) (store.MidTier, error) {
	t, err := config.ParseDuration(timeout)
	if err != nil {
		return m, fmt.Errorf("禁言上限的格式不对，可以写成 `2h`（2 小时）、`3d`（3 天）这样")
	}
	w, err := config.ParseDuration(warn)
	if err != nil {
		return m, fmt.Errorf("警告上限的格式不对，可以写成 `7d`（7 天）、`12h`（12 小时）这样")
	}
	if why := config.MidLimitProblem(t, w); why != "" {
		return m, errors.New(why)
	}
	m.MaxTimeoutS, m.MaxWarnS = int64(t/time.Second), int64(w/time.Second)
	return m, nil
}

func normalizeRoles(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}

// diff 改前 → 改后。没变返回空。
func diff(before, after store.MidTier) []string {
	var out []string
	b, a := normalizeRoles(before.AllowedRoles), normalizeRoles(after.AllowedRoles)
	if !slices.Equal(b, a) {
		var add, del []string
		for _, id := range a {
			if !slices.Contains(b, id) {
				add = append(add, "<@&"+id+">")
			}
		}
		for _, id := range b {
			if !slices.Contains(a, id) {
				del = append(del, "<@&"+id+">")
			}
		}
		l := "可用身份组：" + mentionRoles(b) + " → " + mentionRoles(a)
		if len(add) > 0 {
			l += "（加 " + strings.Join(add, "、") + "）"
		}
		if len(del) > 0 {
			l += "（去掉 " + strings.Join(del, "、") + "）"
		}
		out = append(out, l)
	}
	if before.MaxTimeoutS != after.MaxTimeoutS {
		out = append(out, "禁言上限："+config.HumanDuration(before.MaxTimeout())+" → "+config.HumanDuration(after.MaxTimeout()))
	}
	if before.MaxWarnS != after.MaxWarnS {
		out = append(out, "警告上限："+config.HumanDuration(before.MaxWarn())+" → "+config.HumanDuration(after.MaxWarn()))
	}
	return out
}

func mentionRoles(ids []string) string {
	if len(ids) == 0 {
		return "（没有）"
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "<@&" + id + ">"
	}
	return strings.Join(out, "、")
}

// propose 改动走统一流程：确认卡上是改前 → 改后。
func propose(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, before, after store.MidTier) {
	d := diff(before, after)
	if len(d) == 0 {
		rt.ReplyEphemeral(i, "ℹ️ 和现在的配置一样，没有要改的。")
		return
	}
	a := &core.Action{Kind: KindConfig, Extra: map[string]string{
		"before": store.EncodeMidTier(before),
		"after":  store.EncodeMidTier(after),
		"diff":   strings.Join(d, "\n"),
		"detail": truncate(strings.Join(d, "；"), 900),
	}}
	rt.Propose(ctx, i, a)
}

// ---- mid_config 动作 ----

type configAction struct{}

func decodePair(a *core.Action) (before, after store.MidTier, err error) {
	b, err1 := store.DecodeMidTier(a.Extra["before"])
	af, err2 := store.DecodeMidTier(a.Extra["after"])
	if err1 != nil || err2 != nil || b == nil || af == nil {
		return before, after, errors.New("读不出要改的配置")
	}
	return *b, *af, nil
}

// roleInfo 一个身份组在 Discord 上的情况。
type roleInfo struct {
	Exists  bool
	Managed bool
	Perms   int64
}

// dangerousPerms 带这些权限的组不能当中层可用组。
const dangerousPerms = discordgo.PermissionAdministrator | discordgo.PermissionManageGuild | discordgo.PermissionManageRoles |
	discordgo.PermissionBanMembers | discordgo.PermissionKickMembers | discordgo.PermissionManageChannels

// roleProblems 新加进名单的组能不能加。adminRole 是能力表里的管理类组；rankOK 是操作者职务比这个组高（或这个组不是职务组）。
func roleProblems(guildID string, added []string, info func(string) roleInfo, adminRole, rankOK func(string) bool) []string {
	var out []string
	for _, id := range added {
		ri := info(id)
		switch {
		case id == guildID:
			out = append(out, "不能把 @everyone 设成中层可用组")
		case !ri.Exists:
			out = append(out, fmt.Sprintf("<@&%s> 在服务器里找不到", id))
		case ri.Managed:
			out = append(out, fmt.Sprintf("<@&%s> 是 bot 或集成自带的身份组", id))
		case ri.Perms&dangerousPerms != 0:
			out = append(out, fmt.Sprintf("<@&%s> 带管理类权限（管理员、管理服务器、管理身份组、封禁、踢出、管理频道），不能设成中层可用组", id))
		case adminRole(id):
			out = append(out, fmt.Sprintf("<@&%s> 是管理组（能力表里有 mid_config 或 ban），不能设成中层可用组", id))
		case !rankOK(id):
			out = append(out, fmt.Sprintf("<@&%s> 的职务不比你低，你不能把它设成中层可用组", id))
		}
	}
	return out
}

func (configAction) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	req := policy.Request{Channels: chain}
	before, after, err := decodePair(a)
	if err != nil {
		return req, err
	}
	cur := punish.MidSettings(ctx, rt, a.GuildID)
	if !slices.Equal(normalizeRoles(cur.AllowedRoles), normalizeRoles(before.AllowedRoles)) || cur.MaxTimeoutS != before.MaxTimeoutS || cur.MaxWarnS != before.MaxWarnS {
		return req, errors.New("中层配置在你提交之后被别人改过了，请重新打开 /管理 中层配置")
	}
	if why := config.MidLimitProblem(after.MaxTimeout(), after.MaxWarn()); why != "" {
		return req, errors.New(why)
	}
	if len(after.AllowedRoles) > 25 {
		return req, errors.New("中层可用身份组最多 25 个")
	}
	var added []string
	for _, id := range after.AllowedRoles {
		if !slices.Contains(before.AllowedRoles, id) {
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return req, nil
	}
	roles, err := rt.S.GuildRoles(a.GuildID, discordgo.WithContext(ctx))
	if err != nil {
		return req, fmt.Errorf("查服务器身份组失败：%w", err)
	}
	byID := map[string]*discordgo.Role{}
	for _, r := range roles {
		byID[r.ID] = r
	}
	info := func(id string) roleInfo {
		r, ok := byID[id]
		if !ok {
			return roleInfo{}
		}
		return roleInfo{Exists: true, Managed: r.Managed, Perms: r.Permissions}
	}
	super := rt.Cfg.IsSuper(actor.UserID)
	actorRank := rt.Policy.Rank(actor)
	rankOK := func(id string) bool {
		rr := rt.Policy.RoleRank(id)
		return super || rr < 0 || (actorRank >= 0 && actorRank < rr)
	}
	if probs := roleProblems(a.GuildID, added, info, rt.Cfg.AdminGrantRole, rankOK); len(probs) > 0 {
		return req, errors.New(strings.Join(probs, "；"))
	}
	return req, nil
}

func (configAction) Describe(rt *core.Runtime, a *core.Action) []string {
	lines := []string{"修改中层配置（改前 → 改后）："}
	for _, l := range strings.Split(a.Extra["diff"], "\n") {
		lines = append(lines, "• "+l)
	}
	if _, after, err := decodePair(a); err == nil {
		for _, id := range after.AllowedRoles {
			if !rt.Cfg.MidPunishRole(id) {
				lines = append(lines, fmt.Sprintf("⚠️ <@&%s> 在能力表里没有中层动作（mid_timeout 等），加进名单后暂时用不了、也看不到 /中层，要改配置文件", id))
			}
		}
	}
	return []string{truncate(strings.Join(lines, "\n"), 3500)}
}

func (configAction) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	_, after, err := decodePair(a)
	if err != nil {
		return "", err
	}
	after.AllowedRoles = normalizeRoles(after.AllowedRoles)
	after.Source, after.UpdatedBy, after.UpdatedAt = store.MidTierEdited, a.ActorID, time.Now().Unix()
	if err := rt.Store.SaveMidTier(ctx, a.GuildID, after); err != nil {
		return "", err
	}
	b, _ := json.Marshal(after)
	_ = rt.Store.Log(ctx, a.ID, a.ActorID, "mid_config_saved", string(b))
	return "已更新中层配置，马上生效：" + strings.ReplaceAll(a.Extra["diff"], "\n", "；"), nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
