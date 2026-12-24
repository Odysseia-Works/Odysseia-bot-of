package roles

// 申请面板：管理员用 /领取面板 发布 在频道里发一条面板，成员点「申请身份组」在只有自己看得到的下拉里选组
// （见 apply.go），点「查看我的活跃度」看自己在各活跃度频道的数字。
//
// 不选身份组就是统一面板：列出全部有领取规则的组（按分类），面板上显示各组现任 / 上限 /
// 待审核 / 申请方式 / 条件摘要，每 10 分钟和有人申请、发放、卸任后自动刷新。选了身份组（最多 5 个）就只列这几个
// （旧用法）。
//
// 发面板要能力表里的 role_panel（rule.roles 限定能发哪些组）。面板上有哪些组记在数据库里，
// 按钮的 custom_id 固定是 rp:a / rp:act，靠消息 ID 找回，重启也照样能用。
// 旧面板（一个组一个按钮，custom_id 是 rp:t:<身份组ID>）仍然能用，点了等于在下拉里选了那个组。

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	kindPanel     = "role_panel"
	panelPrefix   = "rp:t:"
	togglePrefix  = "rp:tg:" // 开关型面板的按钮：rp:tg:<身份组ID>
	maxPanelRoles = 5

	subPublish  = "发布"
	subSettings = "设置"

	statusTitle  = "【岗位状态】"
	panelRefresh = 10 * time.Minute
)

func init() { core.Register(kindPanel, panelHandler{}) }

func panelCommand() *discordgo.ApplicationCommand {
	var opts []*discordgo.ApplicationCommandOption
	for n := 1; n <= maxPanelRoles; n++ {
		opts = append(opts, &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole,
			Name: fmt.Sprintf("身份组%d", n), Description: "只放这几个组（可选，可配合「类型」）"})
	}
	opts = append([]*discordgo.ApplicationCommandOption{{Type: discordgo.ApplicationCommandOptionString, Name: "类型",
		Description: "按类型发面板：荣誉 / 事务 / 分区；可再选「身份组1~5」只放这几个组",
		Choices:     []*discordgo.ApplicationCommandOptionChoice{{Name: "荣誉身份组", Value: kindHonorType}, {Name: "事务身份组", Value: kindDutyType}, {Name: "分区通行", Value: kindZoneType}}}}, opts...)
	opts = append(opts,
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "标题", Description: "面板标题，默认「身份组申请」", MaxLength: 100},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "说明", Description: "面板上的说明文字，用 \\n 换行", MaxLength: 2000},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "按钮文字", Description: "按钮上显示的文字，默认「申请身份组」", MaxLength: 80},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: optActivityBtn, Description: "带上「查看我的活跃度」按钮（默认不带）"},
	)
	return &discordgo.ApplicationCommand{
		Name:                     cmdPanel,
		Description:              "身份组领取：发布申请面板，或管理各组的领取条件",
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageRoles),
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subPublish, Description: "在这个频道发一个身份组申请面板", Options: opts},
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subSettings, Description: "打开领取规则管理（新增、修改、停用可领取的身份组）"},
		},
	}
}

// panelHandler 只用来让 /领取面板 发布 走能力表检查（发面板本身不改任何人的身份组）。
type panelHandler struct{}

func (panelHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{RoleID: a.RoleID, Channels: chain}, nil
}
func (panelHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	if a.RoleID == "" {
		return []string{"发布统一领取面板"}
	}
	return []string{fmt.Sprintf("发布领取面板：<@&%s>", a.RoleID)}
}
func (panelHandler) Execute(context.Context, *core.Runtime, *core.Action) (string, error) {
	return "", nil
}

func handlePanelCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	sub, o := core.Options(i)
	switch sub {
	case subSettings:
		openEditor(ctx, rt, i)
	default:
		publishPanel(ctx, rt, i, o)
	}
}

func panelButtons(label string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: truncate(label, 80), Style: discordgo.PrimaryButton, CustomID: applyOpen},
	}}}
}

// optActivityBtn 发布面板时选「是」才带「查看我的活跃度」按钮（所有类型的面板都能带，发布时设置，默认不带）。
const optActivityBtn = "活跃度按钮"

// withActivity 在按钮最后一行补上「查看我的活跃度」；那一行满了（5 个）就另起一行，行数到上限（5 行）就不加。
func withActivity(comps []discordgo.MessageComponent) []discordgo.MessageComponent {
	btn := discordgo.Button{Label: "查看我的活跃度", Style: discordgo.SecondaryButton, CustomID: applyActivity}
	if n := len(comps); n > 0 {
		if last, ok := comps[n-1].(discordgo.ActionsRow); ok && len(last.Components) < 5 {
			last.Components = append(append([]discordgo.MessageComponent{}, last.Components...), btn)
			out := append([]discordgo.MessageComponent{}, comps[:n-1]...)
			return append(out, last)
		}
	}
	if len(comps) >= 5 {
		return comps
	}
	return append(append([]discordgo.MessageComponent{}, comps...), discordgo.ActionsRow{Components: []discordgo.MessageComponent{btn}})
}

// allToggle 选的组全是开关型（toggle）时，面板只发说明和领取/退出按钮。统一面板（没选组）不算。
func allToggle(rt *core.Runtime, roleIDs []string) bool {
	if len(roleIDs) == 0 {
		return false
	}
	for _, id := range roleIDs {
		if r := ruleOf(rt, id); r == nil || !r.Toggle {
			return false
		}
	}
	return true
}

// toggleButtons 开关型面板的按钮：一个组一个。只有一个组时按钮文字用「按钮文字」，否则用组名。
func toggleButtons(roleIDs []string, label string, name func(string) string) []discordgo.MessageComponent {
	var btns []discordgo.MessageComponent
	for _, id := range roleIDs {
		text := name(id)
		if len(roleIDs) == 1 && label != "" {
			text = label
		}
		btns = append(btns, discordgo.Button{Label: truncate(text, 80), Style: discordgo.PrimaryButton, CustomID: togglePrefix + id})
	}
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: btns}}
}

func publishPanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	if k := o.String("类型"); k != "" {
		publishKindPanel(ctx, rt, i, o, k)
		return
	}
	var roleIDs []string
	for n := 1; n <= maxPanelRoles; n++ {
		if id := o.ID(fmt.Sprintf("身份组%d", n)); id != "" && !slices.Contains(roleIDs, id) {
			roleIDs = append(roleIDs, id)
		}
	}
	// 每个组都要过一遍能力表（CheckOnly 会先回「处理中」）；统一面板过一遍不带组的
	if len(roleIDs) == 0 {
		if !rt.CheckOnly(ctx, i, &core.Action{Kind: kindPanel}) {
			return
		}
	}
	for _, id := range roleIDs {
		if !rt.CheckOnly(ctx, i, &core.Action{Kind: kindPanel, RoleID: id}) {
			return
		}
	}
	title := strings.TrimSpace(o.String("标题"))
	if title == "" {
		title = "身份组申请"
	}
	toggle := allToggle(rt, roleIDs)
	desc := strings.ReplaceAll(strings.TrimSpace(o.String("说明")), `\n`, "\n")
	if desc == "" {
		desc = "点击下方的「申请身份组」，选一个身份组就能看到它的申请条件和你现在是否满足。\n已经有的组，在菜单里再选它可以退出。"
		if toggle {
			desc = "点下面的按钮领取身份组，已经有了再点一次就是退出。"
		}
	}
	label := strings.TrimSpace(o.String("按钮文字"))
	if label == "" && !toggle {
		label = "申请身份组"
	}
	stored := roleIDs
	shown := roleIDs
	if len(roleIDs) == 0 {
		stored = []string{allRolesMark}
		shown = allApplyRoles(rt, i.GuildID)
	}
	head := &discordgo.MessageEmbed{Title: title, Description: desc, Color: 0x5865F2}
	send := &discordgo.MessageSend{
		Embeds:          []*discordgo.MessageEmbed{head, statusEmbed(ctx, rt, i.GuildID, shown, time.Now())},
		Components:      panelButtons(label),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
	if toggle { // 开关型：没有岗位状态，也不用定时刷新
		send.Embeds = []*discordgo.MessageEmbed{head}
		send.Components = toggleButtons(roleIDs, label, func(id string) string { return roleName(rt, i.GuildID, id) })
	}
	if o.Bool(optActivityBtn) {
		send.Components = withActivity(send.Components)
	}
	onePanel(send)
	msg, err := rt.S.ChannelMessageSendComplex(i.ChannelID, send)
	if err != nil {
		rt.ReplyEphemeral(i, "发面板失败："+core.ExplainError(err))
		return
	}
	if err := rt.Store.SaveRolePanel(ctx, msg.ID, i.GuildID, i.ChannelID, i.Member.User.ID, stored); err != nil {
		_ = rt.S.ChannelMessageDelete(i.ChannelID, msg.ID)
		rt.ReplyEphemeral(i, "保存面板失败："+err.Error())
		return
	}
	what := "全部可领取的身份组"
	if len(roleIDs) > 0 {
		what = mentionAll(roleIDs)
	}
	rt.Audit(i.GuildID, fmt.Sprintf("**发布申请面板** · 发起 <@%s> · %s · <#%s> · https://discord.com/channels/%s/%s/%s",
		i.Member.User.ID, what, i.ChannelID, i.GuildID, i.ChannelID, msg.ID))
	if toggle {
		rt.ReplyEphemeral(i, "✅ 领取面板已发布。要撤掉的话直接删掉那条消息就行。")
		return
	}
	rt.ReplyEphemeral(i, "✅ 申请面板已成功创建！面板上的名额每 10 分钟自动刷新。要撤掉的话直接删掉那条消息就行。")
}

// roleStatus 面板上一个组的一行数据。
type roleStatus struct {
	RoleID, Label, Category string
	Rule                    *config.RoleApply
	Holders, Pending        int
}

// statusLines 面板上的「岗位状态」：按分类，每组一段：现任 / 上限 / 空缺 / 待审核，申请方式和条件摘要。
func statusLines(list []roleStatus, name func(string) string) string {
	var b strings.Builder
	cat := ""
	for _, s := range list {
		if s.Category != cat {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			cat = s.Category
			b.WriteString("**【" + cat + "】**\n")
		}
		maxText, vacText := "∞", "∞"
		if s.Rule != nil && s.Rule.MaxMembers > 0 {
			maxText = fmt.Sprint(s.Rule.MaxMembers)
			vacText = fmt.Sprint(vacancy(s.Rule.MaxMembers, s.Holders, s.Pending))
		}
		line := fmt.Sprintf("• <@&%s>：现任 **%d** / 上限 **%s**，空缺 **%s**，待审核 **%d**", s.RoleID, s.Holders, maxText, vacText, s.Pending)
		if s.Rule != nil && s.Rule.Toggle { // 不是岗位，名额数字没意义
			line = fmt.Sprintf("• <@&%s>：直接领取，可随时退出", s.RoleID)
		}
		if s.Rule != nil && s.Rule.Paused {
			line = fmt.Sprintf("• <@&%s>：⏸️ **暂停招募**（现任 **%d**）", s.RoleID, s.Holders)
			if s.Rule.Toggle {
				line = fmt.Sprintf("• <@&%s>：⏸️ **暂停领取**", s.RoleID)
			}
		}
		b.WriteString(line + "\n")
		b.WriteString("  - " + ruleSummary(s.Rule, name) + "\n")
	}
	if b.Len() == 0 {
		return "（当前暂无可申请身份组配置）"
	}
	out := b.String()
	if len([]rune(out)) > 4000 {
		out = truncate(out, 3950) + "\n…（其余身份组省略，请拆分面板）"
	}
	return strings.TrimRight(out, "\n")
}

// statusEmbed 面板的第二个 embed。
func statusEmbed(ctx context.Context, rt *core.Runtime, guildID string, roleIDs []string, now time.Time) *discordgo.MessageEmbed {
	var list []roleStatus
	for _, id := range roleIDs {
		rule := ruleOf(rt, id)
		s := roleStatus{RoleID: id, Label: applyLabel(rt, guildID, id, rule), Category: rule.CategoryOf(), Rule: rule}
		s.Holders, s.Pending = capacity(ctx, rt, guildID, id)
		list = append(list, s)
	}
	return &discordgo.MessageEmbed{
		Title:       statusTitle,
		Description: statusLines(list, func(id string) string { return roleName(rt, guildID, id) }),
		Color:       0x5865F2,
		Footer:      &discordgo.MessageEmbedFooter{Text: "最后刷新：" + now.In(beijing).Format("2006-01-02 15:04")},
	}
}

// ---- 一体面板（标题说明、岗位状态、按钮合成一个框） ----

const (
	statusHead   = "### " + statusTitle
	maxPanelText = 4000 // Components V2 一条消息所有文字加起来的上限
)

// onePanel 把「标题说明 embed + 岗位状态 embed + 按钮」改成一个 Components V2 容器：颜色沿用标题 embed。
func onePanel(send *discordgo.MessageSend) {
	if len(send.Embeds) == 0 {
		return
	}
	head := send.Embeds[0]
	headText := truncate("## "+head.Title+"\n"+head.Description, 2000)
	items := []discordgo.MessageComponent{discordgo.TextDisplay{Content: headText}}
	if len(send.Embeds) > 1 {
		items = append(items, separator(), discordgo.TextDisplay{Content: statusText(send.Embeds[1], maxPanelText-len([]rune(headText)))})
	}
	if len(send.Components) > 0 {
		items = append(items, separator())
		items = append(items, send.Components...)
	}
	color := head.Color
	send.Embeds = nil
	send.Components = []discordgo.MessageComponent{discordgo.Container{AccentColor: &color, Components: items}}
	send.Flags |= discordgo.MessageFlagsIsComponentsV2
}

func separator() discordgo.MessageComponent {
	yes := true
	return discordgo.Separator{Divider: &yes}
}

// statusText 岗位状态那段文字：标题、各组、最后刷新；总长不超过 budget。
func statusText(e *discordgo.MessageEmbed, budget int) string {
	foot := ""
	if e.Footer != nil && e.Footer.Text != "" {
		foot = "\n\n-# " + e.Footer.Text
	}
	room := budget - len([]rune(statusHead)) - len([]rune(foot)) - 1
	desc := e.Description
	if room < 1 {
		room = 1
	}
	if len([]rune(desc)) > room {
		desc = truncate(desc, room)
	}
	return statusHead + "\n" + desc + foot
}

// panelContainer 一体面板的容器。
func panelContainer(comps []discordgo.MessageComponent) *discordgo.Container {
	for _, c := range comps {
		switch v := c.(type) {
		case *discordgo.Container:
			return v
		case discordgo.Container:
			return &v
		}
	}
	return nil
}

func textOf(c discordgo.MessageComponent) (string, bool) {
	switch v := c.(type) {
	case *discordgo.TextDisplay:
		return v.Content, true
	case discordgo.TextDisplay:
		return v.Content, true
	}
	return "", false
}

// hasStatusText 一体面板里有没有岗位状态那段（分区、开关型面板没有）。
func hasStatusText(comps []discordgo.MessageComponent) bool {
	c := panelContainer(comps)
	if c == nil {
		return false
	}
	for _, x := range c.Components {
		if t, ok := textOf(x); ok && strings.HasPrefix(t, statusHead) {
			return true
		}
	}
	return false
}

// replaceStatusText 换掉一体面板里的岗位状态那段，别的（标题说明、按钮）原样保留。
func replaceStatusText(comps []discordgo.MessageComponent, status *discordgo.MessageEmbed) []discordgo.MessageComponent {
	c := panelContainer(comps)
	if c == nil {
		return comps
	}
	other := 0
	for _, x := range c.Components {
		if t, ok := textOf(x); ok && !strings.HasPrefix(t, statusHead) {
			other += len([]rune(t))
		}
	}
	items := make([]discordgo.MessageComponent, 0, len(c.Components))
	for _, x := range c.Components {
		if t, ok := textOf(x); ok && strings.HasPrefix(t, statusHead) {
			x = discordgo.TextDisplay{Content: statusText(status, maxPanelText-other)}
		}
		items = append(items, x)
	}
	out := *c
	out.Components = items
	return []discordgo.MessageComponent{out}
}

var beijing = time.FixedZone("UTC+8", 8*3600)

// ---- 定时刷新 ----

var panelPoke = make(chan struct{}, 1)

// pokePanels 有人申请、发放、卸任以后叫一声，面板几秒后刷新（多次叫只刷一次）。
func pokePanels() {
	select {
	case panelPoke <- struct{}{}:
	default:
	}
}

func panelLoop(ctx context.Context, rt *core.Runtime) {
	t := time.NewTicker(panelRefresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-panelPoke:
			select { // 攒几秒，免得连续改消息
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
		refreshPanels(ctx, rt)
	}
}

// refreshPanels 重画所有带「岗位状态」的面板。消息没了就去掉登记。暂停时不改。
func refreshPanels(ctx context.Context, rt *core.Runtime) {
	if rt.Paused(ctx) {
		return
	}
	panels, err := rt.Store.RolePanels(ctx)
	if err != nil {
		rt.Log.Warn("查申请面板失败", "err", err)
		return
	}
	for _, p := range panels {
		if ctx.Err() != nil || rt.Cfg.Guild(p.GuildID) == nil || p.MessageID == "" {
			continue
		}
		msg, err := rt.S.ChannelMessage(p.ChannelID, p.MessageID, discordgo.WithContext(ctx))
		if err != nil {
			if core.IsNotFound(err) {
				_ = rt.Store.DeleteRolePanel(ctx, p.MessageID)
			}
			continue
		}
		v2 := msg.Flags&discordgo.MessageFlagsIsComponentsV2 != 0
		if v2 && !hasStatusText(msg.Components) || !v2 && (len(msg.Embeds) < 2 || msg.Embeds[1].Title != statusTitle) {
			continue // 旧样式、分区和开关型面板不动
		}
		roleIDs := expandPanelRoles(rt, p.GuildID, p.RoleIDs)
		second := statusEmbed(ctx, rt, p.GuildID, roleIDs, time.Now())
		if k := panelKind(p.RoleIDs); k != "" {
			second = kindStatusEmbed(ctx, rt, p.GuildID, k, roleIDs, time.Now())
		}
		edit := &discordgo.MessageEdit{Channel: p.ChannelID, ID: p.MessageID, AllowedMentions: &discordgo.MessageAllowedMentions{}}
		if v2 {
			comps := replaceStatusText(msg.Components, second)
			edit.Components = &comps
			edit.Flags = discordgo.MessageFlagsIsComponentsV2
		} else {
			embeds := []*discordgo.MessageEmbed{msg.Embeds[0], second}
			edit.Embeds = &embeds
		}
		if _, err := rt.S.ChannelMessageEditComplex(edit, discordgo.WithContext(ctx)); err != nil {
			if !strings.Contains(err.Error(), "50083") { // 面板在已归档的帖子里：改不了，也不用每次都报
				rt.Log.Warn("刷新申请面板失败", "message", p.MessageID, "err", err)
			}
		}
		time.Sleep(time.Second)
	}
}

// ---- 查看我的活跃度（代替 TPB 的 /自助身份组申请-查询我的活跃度） ----

// activityLine 一个组的活跃度要求和本人现在的数字。
func activityLine(label string, a *config.ApplyActivity, got store.Activity, activeDays int) string {
	var parts []string
	if a.Messages > 0 {
		parts = append(parts, fmt.Sprintf("发言 %d/%d", got.Messages, a.Messages))
	}
	if a.Mentioned > 0 {
		parts = append(parts, fmt.Sprintf("被提及 %d/%d", got.Mentioned, a.Mentioned))
	}
	if a.Mentioning > 0 {
		parts = append(parts, fmt.Sprintf("主动提及 %d/%d", got.Mentioning, a.Mentioning))
	}
	if a.ActiveDays > 0 {
		parts = append(parts, fmt.Sprintf("日发言≥%d 的天数 %d/%d", a.DailyMessages, activeDays, a.ActiveDays))
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("发言 %d，被提及 %d，主动提及 %d", got.Messages, got.Mentioned, got.Mentioning))
	}
	return fmt.Sprintf("**%s**（%s）\n> %s", label, channelList(a.Channels), strings.Join(parts, " · "))
}

// activityChannelBlock 一个频道的活跃度：累计、今天（UTC 日）、活跃天数。
// dayLines 是这个频道上各身份组「每日发言≥X 需 N 天」的进度，没有就不显示活跃天数这段。
func activityChannelBlock(channelID string, total, today store.Activity, date, first, last string, dayLines []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**<#%s>**\n总发言数：%d\n总被提及数：%d\n总主动提及数：%d\n", channelID, total.Messages, total.Mentioned, total.Mentioning)
	if today == (store.Activity{}) {
		fmt.Fprintf(&b, "今日（UTC 日 %s）：暂无数据", date)
	} else {
		fmt.Fprintf(&b, "今日已发送（UTC 日 %s）：发言 %d | 被提及 %d | 主动提及 %d", date, today.Messages, today.Mentioned, today.Mentioning)
	}
	if len(dayLines) > 0 {
		b.WriteString("\n活跃天数（按 UTC 日切分，当天发言≥阈值计 1 天）：")
		if first != "" {
			fmt.Fprintf(&b, "\n日表覆盖范围：%s 至 %s", first, last)
		}
		for _, l := range dayLines {
			b.WriteString("\n· " + l)
		}
	}
	return b.String()
}

// activityChannelOption 指令里选的「频道」（频道 ID，也接受 <#ID>）；按钮进来的、没选的返回空。
func activityChannelOption(i *discordgo.InteractionCreate) string {
	if i.Type != discordgo.InteractionApplicationCommand {
		return ""
	}
	for _, o := range i.ApplicationCommandData().Options {
		if o.Name == optActivityChannel {
			if v, ok := o.Value.(string); ok {
				return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(v), "<#"), ">")
			}
		}
	}
	return ""
}

// activityRule 一个要统计活跃度的组。
type activityRule struct {
	label string
	a     *config.ApplyActivity
}

// trackedChannels 本服务器统计活跃度的频道（按规则顺序去重）和每个频道上的组；别的服务器的频道不算。
func trackedChannels(rt *core.Runtime, guildID string) (rules []activityRule, channels []string, byChannel map[string][]activityRule) {
	byChannel = map[string][]activityRule{}
	for _, id := range allApplyRoles(rt, guildID) {
		rule := ruleOf(rt, id)
		if rule == nil || rule.Activity == nil {
			continue
		}
		r := activityRule{applyLabel(rt, guildID, id, rule), rule.Activity}
		rules = append(rules, r)
		for _, ch := range rule.Activity.Channels {
			if c, err := rt.S.State.Channel(ch); err != nil || c == nil || c.GuildID != guildID {
				continue // 只列本服务器的频道（开发服测试频道之类不出现）
			}
			if _, ok := byChannel[ch]; !ok {
				channels = append(channels, ch)
			}
			byChannel[ch] = append(byChannel[ch], r)
		}
	}
	return
}

// activityChoices 自动补全的选项：只有统计的频道，按输入的字过滤（频道名或 ID）。
func activityChoices(channels []string, name func(string) string, typed string) []*discordgo.ApplicationCommandOptionChoice {
	typed = strings.ToLower(strings.TrimSpace(typed))
	var out []*discordgo.ApplicationCommandOptionChoice
	for _, ch := range channels {
		n := name(ch)
		if typed != "" && !strings.Contains(strings.ToLower(n), typed) && !strings.Contains(ch, typed) {
			continue
		}
		label := "#" + n
		if r := []rune(label); len(r) > 100 {
			label = string(r[:100])
		}
		out = append(out, &discordgo.ApplicationCommandOptionChoice{Name: label, Value: ch})
		if len(out) == 25 {
			break
		}
	}
	return out
}

func activityAutocomplete(rt *core.Runtime, i *discordgo.InteractionCreate) {
	typed := ""
	for _, o := range i.ApplicationCommandData().Options {
		if o.Name == optActivityChannel && o.Focused {
			typed, _ = o.Value.(string)
		}
	}
	_, channels, _ := trackedChannels(rt, i.GuildID)
	name := func(id string) string {
		if c, err := rt.S.State.Channel(id); err == nil && c != nil {
			return c.Name
		}
		return id
	}
	choices := activityChoices(channels, name, typed)
	if choices == nil {
		choices = []*discordgo.ApplicationCommandOptionChoice{}
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices}}); err != nil {
		rt.Log.Warn("回应活跃度频道补全失败", "err", core.ExplainError(err))
	}
}

func showActivity(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	ack(rt, i)
	activity.flush(ctx, rt) // 先把内存里的增量落库，查到的是实时数字
	uid := i.Member.User.ID
	chosen := activityChannelOption(i)

	rules, channels, byChannel := trackedChannels(rt, i.GuildID)
	if len(rules) == 0 {
		show(rt, i, "❌ 本服务器尚未配置任何需要统计活跃度的身份组。", nil, nil)
		return
	}
	if chosen != "" {
		if _, ok := byChannel[chosen]; !ok { // 没从列表里选、直接打了频道名
			for _, ch := range channels {
				if c, err := rt.S.State.Channel(ch); err == nil && c != nil && strings.EqualFold(strings.TrimPrefix(chosen, "#"), c.Name) {
					chosen = ch
					break
				}
			}
		}
		if _, ok := byChannel[chosen]; !ok {
			show(rt, i, fmt.Sprintf("❌ 这个频道不统计活跃度，请从列表里选。现在统计的频道：%s", channelList(channels)), nil, nil)
			return
		}
		channels = []string{chosen}
	}

	date := time.Now().UTC().Format("2006-01-02")
	var blocks []string
	for _, ch := range channels {
		k := store.ActivityKey{GuildID: i.GuildID, ChannelID: ch, UserID: uid}
		total, err := rt.Store.ActivityOf(ctx, k)
		if err != nil {
			show(rt, i, "❌ 查活跃度失败，请稍后再试。", nil, nil)
			return
		}
		today, _ := rt.Store.ActivityOn(ctx, k, date)
		var dayLines []string
		for _, r := range byChannel[ch] {
			if r.a.ActiveDays <= 0 || len(dayLines) >= 12 {
				continue
			}
			n, _ := rt.Store.ActiveDays(ctx, k, r.a.DailyMessages)
			dayLines = append(dayLines, fmt.Sprintf("%s：每日发言≥%d，需 %d 天；当前 %d 天", r.label, r.a.DailyMessages, r.a.ActiveDays, n))
		}
		var first, last string
		if len(dayLines) > 0 {
			first, last, _ = rt.Store.DailyRange(ctx, k)
		}
		blocks = append(blocks, activityChannelBlock(ch, total, today, date, first, last, dayLines))
	}

	// 没选频道时，再列各身份组的申请进度（一个组可能要几个频道加起来算）
	if chosen == "" {
		var lines []string
		for _, r := range rules {
			got, err := rt.Store.ActivitySum(ctx, i.GuildID, uid, r.a.Channels)
			if err != nil {
				show(rt, i, "❌ 查活跃度失败，请稍后再试。", nil, nil)
				return
			}
			n := 0
			if r.a.ActiveDays > 0 {
				n, _ = rt.Store.ActiveDaysSum(ctx, i.GuildID, uid, r.a.Channels, r.a.DailyMessages)
			}
			lines = append(lines, activityLine(r.label, r.a, got, n))
		}
		blocks = append(blocks, "__各身份组申请进度__\n"+strings.Join(lines, "\n\n"))
	}

	e := &discordgo.MessageEmbed{
		Title:       "📈 您的活跃度统计",
		Description: truncate(strings.Join(blocks, "\n\n")+"\n\n每日统计按 UTC 日（北京时间早 8 点换日）。只统计频道本身，下面的帖子不算。数字是实时的。", 4000),
		Color:       0x5865F2,
		Timestamp:   time.Now().Format(time.RFC3339),
	}
	show(rt, i, "", []*discordgo.MessageEmbed{e}, nil)
}
