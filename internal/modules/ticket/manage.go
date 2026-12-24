package ticket

// 工单频道里的管理面板：召唤身份组、召唤用户、转接类型、关闭频道（关闭见 archive.go）。
// 按钮先按权限矩阵预查一遍（不行就直接说），真正执行走统一流程（rt.Propose：能力表 → 确认卡 → 执行 → 日志）。

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func init() {
	for _, k := range []string{kindPanel, kindConfig, kindSummonRole, kindSummonUser, kindTransfer, kindClose, kindDelete} {
		core.Register(k, handler{})
	}
}

// managePanel 工单里的管理面板（常驻按钮；丢了可以用 /工单 重发管理面板 再发一个）。
func managePanel(en bool) *discordgo.MessageSend {
	return &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{Title: tr(en, "manage.title"), Description: tr(en, "manage.description"), Color: colorInfo}},
		Components: []discordgo.MessageComponent{btnRow(
			discordgo.Button{Label: tr(en, "manage.summon_role"), Style: discordgo.PrimaryButton, CustomID: prefix + "m:role"},
			discordgo.Button{Label: tr(en, "manage.summon_user"), Style: discordgo.PrimaryButton, CustomID: prefix + "m:user"},
			discordgo.Button{Label: tr(en, "manage.transfer"), Style: discordgo.SecondaryButton, CustomID: prefix + "m:xfer"},
			discordgo.Button{Label: tr(en, "manage.close"), Style: discordgo.DangerButton, CustomID: prefix + "m:close"},
		)},
		AllowedMentions: noMentions(),
	}
}

// roleNames 服务器里身份组的名字（取不到就是空表）。
func roleNames(rt *core.Runtime, guildID string) map[string]string {
	out := map[string]string{}
	if g, err := rt.S.State.Guild(guildID); err == nil && g != nil {
		for _, r := range g.Roles {
			out[r.ID] = r.Name
		}
	}
	return out
}

// summonable 能召唤的分组：里面有身份组的。
func summonable(cfg *config.Ticket) []*config.TicketRoleGroup {
	var out []*config.TicketRoleGroup
	for i := range cfg.RoleGroups {
		if len(cfg.RoleGroups[i].RoleIDs) > 0 {
			out = append(out, &cfg.RoleGroups[i])
		}
	}
	return out
}

func summonRoleView(rt *core.Runtime, cfg *config.Ticket, guildID string, en bool, page int) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	items, page, pages := pageOf(summonable(cfg), page)
	nm := roleNames(rt, guildID)
	opts := make([]discordgo.SelectMenuOption, 0, len(items))
	for _, g := range items {
		var rs []string
		for _, r := range g.RoleIDs {
			if n := nm[r]; n != "" {
				rs = append(rs, n)
			} else {
				rs = append(rs, "（未知身份组 "+r+"）")
			}
		}
		opts = append(opts, discordgo.SelectMenuOption{Label: cut(g.LocLabel(en), 100), Value: g.ID, Description: cut(strings.Join(rs, "、"), 100)})
	}
	comps := []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
		CustomID: prefix + "sr:" + strconv.Itoa(page), Placeholder: tr(en, "summon.role_placeholder"), Options: opts}}}}
	return &discordgo.MessageEmbed{Title: tr(en, "summon.role_title"), Description: tr(en, "summon.role_description"), Color: colorInfo},
		append(comps, pager(en, prefix+"srp:", page, pages)...)
}

// transferTargets 能转接到的类型：除了当前这个。
func transferTargets(cfg *config.Ticket, current string) []*config.TicketType {
	var out []*config.TicketType
	for i := range cfg.Types {
		if cfg.Types[i].ID != current {
			out = append(out, &cfg.Types[i])
		}
	}
	return out
}

func transferView(cfg *config.Ticket, t *ticketRow, page int) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	en := t.en()
	items, page, pages := pageOf(transferTargets(cfg, t.TypeID), page)
	opts := make([]discordgo.SelectMenuOption, 0, len(items))
	for _, tp := range items {
		opts = append(opts, discordgo.SelectMenuOption{Label: cut(tp.LocLabel(en), 100), Value: tp.ID,
			Description: cut(tp.LocDescription(en), 100), Emoji: emojiOf(tp.Emoji)})
	}
	comps := []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
		CustomID: prefix + "xf:" + strconv.Itoa(page), Placeholder: tr(en, "transfer.placeholder"), Options: opts}}}}
	return &discordgo.MessageEmbed{Title: tr(en, "transfer.title"), Color: colorWarn,
			Description: tr(en, "transfer.description", "type", typeName(cfg, t.TypeID, en))},
		append(comps, pager(en, prefix+"xfp:", page, pages)...)
}

// precheck 管理面板上的操作先按权限矩阵查一遍：不行就回一句并返回 false。
func (m *Module) precheck(rt *core.Runtime, i *discordgo.InteractionCreate, t *ticketRow, op, kind string) bool {
	en := t.en()
	admin := isAdmin(rt, i.Member)
	can := admin || rt.Policy.Can(core.SubjectOf(i.Member), kind)
	if !can || !opAllowed(op, admin, m.handlerOf(t, i.Member.Roles)) {
		key := "manage.admin_only"
		if op == opSummonUser || op == opTransfer {
			key = "manage.admin_or_handler"
		}
		rt.ReplyEphemeral(i, tr(en, key))
		return false
	}
	return true
}

func (m *Module) onPanelButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, op string) {
	t := m.ticketHere(ctx, rt, i)
	if t == nil {
		return
	}
	cfg, en := m.cfg(), t.en()
	switch op {
	case "role":
		if !m.precheck(rt, i, t, opSummonRole, kindSummonRole) {
			return
		}
		if len(summonable(cfg)) == 0 {
			rt.ReplyEphemeral(i, "工单配置里还没有身份组分组。")
			return
		}
		e, comps := summonRoleView(rt, cfg, i.GuildID, en, 0)
		replyEmbed(rt, i, e, comps)
	case "user":
		if !m.precheck(rt, i, t, opSummonUser, kindSummonUser) {
			return
		}
		one := 1
		replyEmbed(rt, i, &discordgo.MessageEmbed{Title: tr(en, "summon.user_title"), Description: tr(en, "summon.user_description"), Color: colorInfo},
			[]discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
				MenuType: discordgo.UserSelectMenu, CustomID: prefix + "su", Placeholder: tr(en, "summon.user_placeholder"), MinValues: &one, MaxValues: maxSummon}}}})
	case "xfer":
		if !m.precheck(rt, i, t, opTransfer, kindTransfer) {
			return
		}
		if len(transferTargets(cfg, t.TypeID)) == 0 {
			rt.ReplyEphemeral(i, "没有别的类型可以转接。")
			return
		}
		e, comps := transferView(cfg, t, 0)
		replyEmbed(rt, i, e, comps)
	case "close":
		m.startArchiveCard(ctx, rt, i)
	}
}

func (m *Module) onSummonRolePick(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, pageArg string, pick bool) {
	t := m.ticketHere(ctx, rt, i)
	if t == nil || !m.precheck(rt, i, t, opSummonRole, kindSummonRole) {
		return
	}
	if !pick {
		page, _ := strconv.Atoi(pageArg)
		e, comps := summonRoleView(rt, m.cfg(), i.GuildID, t.en(), page)
		updateEmbed(rt, i, e, comps)
		return
	}
	vals := i.MessageComponentData().Values
	if len(vals) == 0 {
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindSummonRole, Extra: map[string]string{"group": vals[0]}})
}

func (m *Module) onSummonUserPick(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	t := m.ticketHere(ctx, rt, i)
	if t == nil || !m.precheck(rt, i, t, opSummonUser, kindSummonUser) {
		return
	}
	ids := i.MessageComponentData().Values
	if len(ids) == 0 || len(ids) > maxSummon {
		rt.ReplyEphemeral(i, fmt.Sprintf("一次最多召唤 %d 人。", maxSummon))
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindSummonUser, Targets: ids})
}

func (m *Module) onTransferPick(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, pageArg string, pick bool) {
	t := m.ticketHere(ctx, rt, i)
	if t == nil || !m.precheck(rt, i, t, opTransfer, kindTransfer) {
		return
	}
	if !pick {
		page, _ := strconv.Atoi(pageArg)
		e, comps := transferView(m.cfg(), t, page)
		updateEmbed(rt, i, e, comps)
		return
	}
	vals := i.MessageComponentData().Values
	if len(vals) == 0 {
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindTransfer, Extra: map[string]string{"type": vals[0]}})
}

var mentionOrID = regexp.MustCompile(`^(?:<@!?(\d{15,22})>|(\d{15,22}))$`)

// parseSummonIDs 「用户 ID 或 @提及，逗号隔开」→ ID（去重）和认不出来的那几段。
func parseSummonIDs(s string) (ids, invalid []string) {
	for _, raw := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '，' || r == ' ' || r == '\n' || r == '、' }) {
		m := mentionOrID.FindStringSubmatch(raw)
		if m == nil {
			invalid = append(invalid, raw)
			continue
		}
		id := m[1] + m[2]
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, invalid
}

// onSummonCommand /工单 召唤：按 ID 或 @ 召唤（只给管理员，和原来一样）。
func (m *Module) onSummonCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, input string) {
	if m.ticketHere(ctx, rt, i) == nil {
		return
	}
	ids, invalid := parseSummonIDs(input)
	switch {
	case len(invalid) > 0:
		rt.ReplyEphemeral(i, "❌ 无法解析："+cut(strings.Join(invalid, "、"), 500)+"。请写用户 ID 或 @提及，多个用逗号隔开。")
	case len(ids) == 0:
		rt.ReplyEphemeral(i, "❌ 没有提供用户标识。")
	case len(ids) > maxSummon:
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 一次最多召唤 %d 人。", maxSummon))
	default:
		rt.Propose(ctx, i, &core.Action{Kind: kindSummonUser, Targets: ids, Extra: map[string]string{"via": "cmd"}})
	}
}

// ---- 动作：权限请求、确认卡说明、执行 ----

type handler struct{}

// opOf 动作对应权限矩阵里的哪种操作。
func opOf(a *core.Action) string {
	switch a.Kind {
	case kindSummonRole:
		return opSummonRole
	case kindSummonUser:
		if a.Extra["via"] == "cmd" {
			return opRepanel // 命令只给管理员
		}
		return opSummonUser
	case kindTransfer:
		return opTransfer
	case kindClose:
		return opClose
	case kindDelete:
		return opDelete
	}
	return opRepanel
}

func (handler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	m := active.Load()
	if m == nil || !m.enabled() {
		return policy.Request{}, errors.New(tr(false, "not_enabled"))
	}
	if err := m.setup(ctx, rt); err != nil {
		return policy.Request{}, err
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%s", core.ExplainError(err))
	}
	req := policy.Request{Channels: chain}
	if a.Kind == kindConfig || (a.Kind == kindPanel && a.Extra["op"] == "entry") {
		return req, nil
	}
	// 下面都是工单频道里的操作：管理员都能做，处理组只能在自己的工单里召唤用户、转接
	t, err := m.st.get(ctx, a.ChannelID)
	if err != nil {
		return req, err
	}
	if t == nil || !t.DeletedAt.IsZero() {
		return req, errors.New(tr(false, "manage.not_ticket"))
	}
	admin := rt.Policy.Can(actor, kindClose)
	if op := opOf(a); !opAllowed(op, admin, m.handlerOf(t, actor.RoleIDs)) {
		if op == opSummonUser || op == opTransfer {
			return req, errors.New(tr(false, "manage.admin_or_handler"))
		}
		return req, errors.New(tr(false, "manage.admin_only"))
	}
	return req, nil
}

func mentionRoles(ids []string) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, "<@&"+id+">")
	}
	return strings.Join(parts, " ")
}

func mentionUsers(ids []string) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, "<@"+id+">")
	}
	return strings.Join(parts, " ")
}

func (handler) Describe(_ *core.Runtime, a *core.Action) []string {
	m := active.Load()
	if m == nil {
		return nil
	}
	cfg := m.cfg()
	ch := "<#" + a.ChannelID + ">"
	switch a.Kind {
	case kindPanel:
		if a.Extra["op"] == "manage" {
			return []string{"在 " + ch + " 重新发一个工单管理面板"}
		}
		lang := "中文"
		if a.Extra["lang"] == "en" {
			lang = "English"
		}
		return []string{"在 " + ch + " 发布工单入口面板", "语言：" + lang}
	case kindConfig:
		return m.describeConfig(a)
	case kindSummonRole:
		g := cfg.Group(a.Extra["group"])
		if g == nil {
			return []string{"召唤身份组：分组已经不存在了"}
		}
		return []string{"把身份组分组「" + g.Label + "」加进 " + ch + "（能查看、发消息，不会 @ 他们）", "身份组：" + mentionRoles(g.RoleIDs)}
	case kindSummonUser:
		return []string{fmt.Sprintf("把 %d 人加进 %s（能查看、发消息，会 @ 他们）", len(a.Targets), ch), "用户：" + mentionUsers(a.Targets)}
	case kindTransfer:
		lines := []string{"把 " + ch + " 转接到：**" + typeName(cfg, a.Extra["type"], false) + "**"}
		if t, _ := m.st.get(context.Background(), a.ChannelID); t != nil {
			lines = append(lines, "现在的类型：**"+typeName(cfg, t.TypeID, false)+"**")
			if old, nw := cfg.Type(t.TypeID), cfg.Type(a.Extra["type"]); nw != nil {
				var oldRoles []string
				if old != nil {
					oldRoles = cfg.RoleIDs(old.TargetRoleGroups)
				}
				newRoles := cfg.RoleIDs(nw.TargetRoleGroups)
				var add, del []string
				for _, r := range newRoles {
					if !slices.Contains(oldRoles, r) {
						add = append(add, r)
					}
				}
				for _, r := range oldRoles {
					if !slices.Contains(newRoles, r) {
						del = append(del, r)
					}
				}
				if len(add) > 0 {
					lines = append(lines, "新增处理组："+mentionRoles(add))
				}
				if len(del) > 0 {
					lines = append(lines, "移除处理组："+mentionRoles(del))
				}
			}
		}
		return append(lines, "确认后会移除旧处理组的权限，把新处理组加进这个频道。")
	case kindClose:
		return []string{"归档 " + ch + "：把全部消息导出成归档文件，发到归档频道"}
	case kindDelete:
		return []string{"删除已经归档的 " + ch}
	}
	return nil
}

func (handler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	m := active.Load()
	if m == nil || !m.enabled() {
		return "", errors.New(tr(false, "not_enabled"))
	}
	if err := m.setup(ctx, rt); err != nil {
		return "", err
	}
	switch a.Kind {
	case kindPanel:
		return m.execPanel(ctx, rt, a)
	case kindConfig:
		return m.execConfig(ctx, rt, a)
	case kindSummonRole:
		return m.execSummonRole(ctx, rt, a)
	case kindSummonUser:
		return m.execSummonUser(ctx, rt, a)
	case kindTransfer:
		return m.execTransfer(ctx, rt, a)
	case kindClose:
		return m.execArchive(ctx, rt, a)
	case kindDelete:
		return m.execDelete(ctx, rt, a)
	}
	return "", errors.New("不认识的工单操作")
}

func (m *Module) execPanel(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if a.Extra["op"] == "manage" {
		t, err := m.liveTicket(ctx, a.ChannelID)
		if err != nil {
			return "", err
		}
		if _, err := rt.S.ChannelMessageSendComplex(a.ChannelID, managePanel(t.en()), discordgo.WithContext(ctx)); err != nil {
			return "", err
		}
		return "管理面板已重新发送。", nil
	}
	if _, err := rt.S.ChannelMessageSendComplex(a.ChannelID, entryPanel(a.Extra["lang"] == "en"), discordgo.WithContext(ctx)); err != nil {
		return "", err
	}
	return "已在 <#" + a.ChannelID + "> 发布工单入口面板。", nil
}

// liveTicket 频道对应的、还没删的工单。
func (m *Module) liveTicket(ctx context.Context, channelID string) (*ticketRow, error) {
	t, err := m.st.get(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if t == nil || !t.DeletedAt.IsZero() {
		return nil, errors.New(tr(false, "manage.not_ticket"))
	}
	return t, nil
}

// grant 在频道上给一个身份组或成员加上工单里的基本权限（已有的覆盖只加不减）。
func grant(ctx context.Context, rt *core.Runtime, ch *discordgo.Channel, id string, typ discordgo.PermissionOverwriteType, extra int64, reason string) error {
	var allow, deny int64
	for _, o := range ch.PermissionOverwrites {
		if o.Type == typ && o.ID == id {
			allow, deny = o.Allow, o.Deny
		}
	}
	add := memberPerms | extra
	return rt.S.ChannelPermissionSet(ch.ID, id, typ, allow|add, deny&^add, discordgo.WithContext(ctx), core.AuditReason(reason))
}

func (m *Module) execSummonRole(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if _, err := m.liveTicket(ctx, a.ChannelID); err != nil {
		return "", err
	}
	g := m.cfg().Group(a.Extra["group"])
	if g == nil {
		return "", errors.New("身份组分组已经不存在了")
	}
	ch, err := rt.S.Channel(a.ChannelID, discordgo.WithContext(ctx))
	if err != nil {
		return "", err
	}
	nm := roleNames(rt, a.GuildID)
	var added, failed []string
	var firstErr error
	for _, r := range g.RoleIDs {
		if r == a.GuildID {
			continue
		}
		if err := grant(ctx, rt, ch, r, discordgo.PermissionOverwriteTypeRole, 0, "工单召唤身份组："+g.Label+"（操作编号 "+a.ID+"）"); err != nil {
			failed = append(failed, "<@&"+r+">")
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if n := nm[r]; n != "" {
			added = append(added, n)
		} else {
			added = append(added, r)
		}
	}
	if len(added) == 0 {
		if firstErr != nil {
			return "", firstErr
		}
		return "", errors.New("这个分组里没有可用的身份组")
	}
	// 不 @：一个身份组可能有很多人
	_, _ = rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{
		Content: cut("📢 **"+g.Label+"** 已获权访问本频道（"+strings.Join(added, "、")+"）", 1900), AllowedMentions: noMentions()}, discordgo.WithContext(ctx))
	res := fmt.Sprintf("已召唤 %d 个身份组。", len(added))
	if len(failed) > 0 {
		res += "以下身份组没加上（" + core.ExplainError(firstErr) + "）：" + strings.Join(failed, " ")
	}
	return res, nil
}

func (m *Module) execSummonUser(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if _, err := m.liveTicket(ctx, a.ChannelID); err != nil {
		return "", err
	}
	if len(a.Targets) == 0 || len(a.Targets) > maxSummon {
		return "", fmt.Errorf("一次最多召唤 %d 人", maxSummon)
	}
	ch, err := rt.S.Channel(a.ChannelID, discordgo.WithContext(ctx))
	if err != nil {
		return "", err
	}
	var added, gone, failed []string
	var firstErr error
	for _, id := range a.Targets {
		mem, err := rt.Member(ctx, a.GuildID, id)
		if err != nil || mem == nil {
			gone = append(gone, id)
			continue
		}
		if err := grant(ctx, rt, ch, id, discordgo.PermissionOverwriteTypeMember, 0, "工单召唤用户（操作编号 "+a.ID+"）"); err != nil {
			failed = append(failed, id)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		added = append(added, id)
	}
	if len(added) > 0 {
		_, _ = rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{Content: "👤 已召唤用户：" + mentionUsers(added),
			AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}, Users: added}}, discordgo.WithContext(ctx))
	}
	var parts []string
	if len(added) > 0 {
		parts = append(parts, fmt.Sprintf("已召唤 %d 位用户。", len(added)))
	}
	if len(failed) > 0 {
		parts = append(parts, "以下用户没加上（"+core.ExplainError(firstErr)+"）："+mentionUsers(failed)+"。")
	}
	if len(gone) > 0 {
		parts = append(parts, "以下用户不在本服务器，没有召唤：`"+strings.Join(gone, "`、`")+"`。")
	}
	if len(added) == 0 {
		return "", errors.New(strings.Join(parts, ""))
	}
	return strings.Join(parts, ""), nil
}

func (m *Module) execTransfer(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	t, err := m.liveTicket(ctx, a.ChannelID)
	if err != nil {
		return "", err
	}
	cfg := m.cfg()
	nw := cfg.Type(a.Extra["type"])
	if nw == nil {
		return "", errors.New("目标类型已经不存在了")
	}
	if nw.ID == t.TypeID {
		return "", errors.New("这个工单已经是这个类型了")
	}
	var oldRoles, oldPin []string
	if old := cfg.Type(t.TypeID); old != nil {
		oldRoles, oldPin = cfg.RoleIDs(old.TargetRoleGroups), cfg.RoleIDs(old.PinRoleGroups)
	}
	botHas, _, err := m.botPermsIn(ctx, rt, a.GuildID, a.ChannelID)
	if err != nil {
		return "", err
	}
	if miss := missingNames(botHas, criticalPerms|discordgo.PermissionManageRoles); len(miss) > 0 {
		return "", fmt.Errorf("bot 在这个频道缺少权限：%s", strings.Join(miss, "、"))
	}
	reason := core.AuditReason("工单转接（操作编号 " + a.ID + "）")
	for _, c := range transferChanges(oldRoles, cfg.RoleIDs(nw.TargetRoleGroups), oldPin, cfg.RoleIDs(nw.PinRoleGroups), botHas) {
		if c.RoleID == a.GuildID {
			continue
		}
		if c.Remove {
			err = rt.S.ChannelPermissionDelete(a.ChannelID, c.RoleID, discordgo.WithContext(ctx), reason)
		} else {
			err = rt.S.ChannelPermissionSet(a.ChannelID, c.RoleID, discordgo.PermissionOverwriteTypeRole, c.Allow, 0, discordgo.WithContext(ctx), reason)
		}
		if err != nil && !core.IsNotFound(err) {
			return "", err
		}
	}
	oldName, oldNameLoc := typeName(cfg, t.TypeID, false), typeName(cfg, t.TypeID, t.en())
	if err := m.st.setType(ctx, a.ChannelID, nw.ID); err != nil {
		return "", err
	}
	t.TypeID = nw.ID
	_, _ = rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{{
		Title: tr(t.en(), "transfer.notice_title"), Color: colorWarn,
		Description: tr(t.en(), "transfer.notice", "user", a.ActorID, "old", oldNameLoc, "new", nw.Name(t.en()))}},
		AllowedMentions: noMentions()}, discordgo.WithContext(ctx))
	// 新类型配了通知频道的，照建单那样通知一次（办公厅不再发）
	m.notifyCreated(ctx, rt, cfg, nw, t, false)
	return "已将工单从 **" + oldName + "** 转接为 **" + nw.Name(false) + "**。", nil
}
