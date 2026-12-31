package invite

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func init() {
	core.Register(kindRequest, requestHandler{})
	core.Register(kindView, viewHandler{})
	core.Register(kindToggle, toggleHandler{})
	core.Register(kindEntry, entryHandler{})
	core.Register(kindRevoke, revokeHandler{})
	core.Register(kindBlacklist, blacklistHandler{})
}

// ---- 只读：我的状态、查看配置、活跃邀请码、黑名单列表 ----

func showStatus(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ci *config.ControlledInvite, subID string) {
	s := storeOf(rt)
	uid := i.Member.User.ID
	now := time.Now()
	var lines []string
	black, err := s.blacklistOf(ctx, ci.MainGuild, uid)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 执行出错: "+err.Error())
		return
	}
	if len(black) > 0 {
		lines = append(lines, "🚫 **黑名单状态**: 已被拉黑")
		for _, e := range black {
			lines = append(lines, "  - "+scopeText(e.SubGuild)+reasonSuffix(e.Reason, ": "))
		}
	} else {
		lines = append(lines, "✅ **黑名单状态**: 正常")
	}
	active, err := s.activeByOwnerAll(ctx, ci.MainGuild, uid)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 执行出错: "+err.Error())
		return
	}
	for _, sub := range targetSubs(ci, subID) {
		lines = append(lines, "\n**📌 分服: "+guildName(rt, sub.Guild)+"**")
		if next, _ := s.cooldown(ctx, ci.MainGuild, sub.Guild, uid); next.After(now) {
			lines = append(lines, "  ⏳ 冷却中，可用时间: "+ts(next))
		} else {
			lines = append(lines, "  ✅ 无冷却")
		}
		n := 0
		for _, r := range active {
			if r.SubGuild == sub.Guild {
				n++
				lines = append(lines, fmt.Sprintf("  🔗 邀请码: `%s` | 过期: %s", r.Code, ts(r.ExpiresAt)))
			}
		}
		if n == 0 {
			lines = append(lines, "  📭 无活跃邀请码")
		}
	}
	editEmbeds(rt, i, []*discordgo.MessageEmbed{{Title: "📊 我的受控邀请状态", Description: truncate(strings.Join(lines, "\n"), 4000),
		Color: colorBlue, Timestamp: nowTS()}})
}

func scopeText(sub string) string {
	if sub == "" {
		return "全局"
	}
	return "分服 `" + sub + "`"
}

func reasonSuffix(reason, sep string) string {
	if reason == "" {
		return ""
	}
	return sep + reason
}

func onOff(on bool) string {
	if on {
		return "✅ 已启用"
	}
	return "❌ 已禁用"
}

func showConfig(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ci *config.ControlledInvite, subID string) {
	var embeds []*discordgo.MessageEmbed
	for _, sub := range targetSubs(ci, subID) {
		name := guildName(rt, sub.Guild)
		on := !isOff(ctx, rt, sub.Guild)
		color := colorGreen
		if !on {
			color = colorRed
		}
		logCh := "未设置"
		if sub.LogChannel != "" {
			logCh = "<#" + sub.LogChannel + ">"
		}
		embeds = append(embeds, &discordgo.MessageEmbed{
			Title: "📋 受控邀请配置 - " + name, Color: color, Timestamp: nowTS(),
			Fields: []*discordgo.MessageEmbedField{
				{Name: "主服务器", Value: "`" + ci.MainGuild + "`", Inline: true},
				{Name: "分服务器", Value: name + "\n`" + sub.Guild + "`", Inline: true},
				{Name: "状态", Value: onOff(on), Inline: true},
				{Name: "邀请码频道", Value: "`" + sub.InviteChannel + "`", Inline: true},
				{Name: "日志频道", Value: logCh, Inline: true},
				{Name: "邀请有效时长", Value: config.HumanDuration(sub.InviteMaxAge.D()), Inline: true},
				{Name: "冷却时间", Value: config.HumanDuration(sub.Cooldown.D()), Inline: true},
				{Name: "陌生人封禁", Value: yesNo(sub.BanUnknown()), Inline: true},
				{Name: "误用拉黑码主", Value: yesNo(sub.BlacklistOnMisuse()), Inline: true},
			},
		})
	}
	roles := eligibleRoles(rt.Cfg)
	roleStr := "（未设置）"
	if len(roles) > 0 {
		ms := make([]string, len(roles))
		for k, r := range roles {
			ms[k] = "<@&" + r + ">"
		}
		roleStr = strings.Join(ms, ", ")
	}
	entry := "还没有发过（/管理 受控邀请 创建入口）"
	if ch, msg := entryLocation(ctx, rt); msg != "" {
		entry = fmt.Sprintf("https://discord.com/channels/%s/%s/%s", ci.MainGuild, ch, msg)
	}
	embeds = append(embeds, &discordgo.MessageEmbed{Title: "🔑 资格身份组（主服通用）", Color: colorBlue,
		Description: roleStr + "\n\n入口消息：" + entry + "\n\n> 以上设置写在配置文件的 controlled_invite 里，资格身份组是能力表里有 invite_request 的身份组；开关用 `/管理 受控邀请 开关`。"})
	if len(embeds) > 10 {
		embeds = embeds[len(embeds)-10:]
	}
	editEmbeds(rt, i, embeds)
}

func showActive(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ci *config.ControlledInvite, subID string) {
	var all []*request
	for _, sub := range targetSubs(ci, subID) {
		list, err := storeOf(rt).activeForSub(ctx, sub.Guild)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ 执行出错: "+err.Error())
			return
		}
		all = append(all, list...)
	}
	if len(all) == 0 {
		rt.ReplyEphemeral(i, "当前没有活跃的邀请码")
		return
	}
	lines := make([]string, 0, len(all))
	for _, r := range all {
		emoji := "🟢"
		if r.Status != stActive {
			emoji = "🟡"
		}
		lines = append(lines, fmt.Sprintf("%s <@%s> | `%s` | 过期: %s | 状态: %s", emoji, r.Owner, r.Code, ts(r.ExpiresAt), r.Status))
	}
	editEmbeds(rt, i, []*discordgo.MessageEmbed{{Title: fmt.Sprintf("📋 活跃邀请码（共 %d 个）", len(all)),
		Description: joinLimited(lines, 4000), Color: colorBlue, Timestamp: nowTS()}})
}

func showBlacklist(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ci *config.ControlledInvite, subID string) {
	list, err := storeOf(rt).blacklistList(ctx, ci.MainGuild, subID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 执行出错: "+err.Error())
		return
	}
	if len(list) == 0 {
		rt.ReplyEphemeral(i, "黑名单为空")
		return
	}
	lines := make([]string, 0, len(list))
	for _, e := range list {
		lines = append(lines, fmt.Sprintf("• <@%s> [%s] %s%s", e.UserID, scopeText(e.SubGuild), byText(e.CreatedBy), reasonSuffix(e.Reason, " | ")))
	}
	editEmbeds(rt, i, []*discordgo.MessageEmbed{{Title: fmt.Sprintf("🚫 黑名单（共 %d 人）", len(list)),
		Description: joinLimited(lines, 4000), Color: colorRed, Timestamp: nowTS()}})
}

func byText(by string) string {
	switch by {
	case createdBySystem:
		return "🤖 系统"
	case "admin", "":
		return "👤 管理员"
	default:
		return "👤 <@" + by + ">"
	}
}

// joinLimited 拼行，超过 limit 字就截断并注明还有几条没显示。
func joinLimited(lines []string, limit int) string {
	var b strings.Builder
	for k, l := range lines {
		if len([]rune(b.String()))+len([]rune(l))+30 > limit {
			fmt.Fprintf(&b, "\n…… 还有 %d 条没显示", len(lines)-k)
			break
		}
		if k > 0 {
			b.WriteString("\n")
		}
		b.WriteString(l)
	}
	return b.String()
}

// ---- 开关 ----

// toggleTargets 要改的分服：指定了就是它，否则是状态和目标不一样的全部分服。
func toggleTargets(ci *config.ControlledInvite, subID string, on bool, isOffFn func(string) bool) (changed []string, total int) {
	for _, s := range targetSubs(ci, subID) {
		total++
		if isOffFn(s.Guild) == on { // 现在关着要开，或开着要关
			changed = append(changed, s.Guild)
		}
	}
	return changed, total
}

func proposeToggle(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ci *config.ControlledInvite, on bool, subID string) {
	changed, _ := toggleTargets(ci, subID, on, func(g string) bool { return isOff(ctx, rt, g) })
	word := map[bool]string{true: "开启", false: "关闭"}[on]
	if len(changed) == 0 {
		if subID != "" {
			rt.ReplyEphemeral(i, fmt.Sprintf("ℹ️ 分服 `%s` 的受控邀请已经%s了", subID, word))
		} else {
			rt.ReplyEphemeral(i, fmt.Sprintf("ℹ️ 所有分服的受控邀请已经%s了", word))
		}
		return
	}
	op := "off"
	if on {
		op = "on"
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindToggle, Extra: map[string]string{"op": op, "sub": subID}})
}

type toggleHandler struct{}

func (toggleHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return channelRequest(ctx, rt, a.ChannelID)
}

func (toggleHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	what := "所有分服"
	if s := a.Extra["sub"]; s != "" {
		what = "分服 `" + s + "`"
	}
	if a.Extra["op"] == "on" {
		return []string{"🟢 开启受控邀请：" + what, "Bot 将恢复监控入服事件和邀请码申请"}
	}
	return []string{"🔴 关闭受控邀请：" + what, "Bot 将停止监控入服事件和邀请码申请（陌生人进分服不再踢、封），配置数据保留"}
}

func (toggleHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	ci := settings(rt)
	if ci == nil {
		return "", errors.New("没有配置分服受控邀请")
	}
	on := a.Extra["op"] == "on"
	subID := a.Extra["sub"]
	changed, total := toggleTargets(ci, subID, on, func(g string) bool { return isOff(ctx, rt, g) })
	for _, g := range changed {
		if err := setOff(ctx, rt, g, !on); err != nil {
			return "", err
		}
	}
	note := ""
	if err := refreshEntry(ctx, rt, ci); err != nil && !errors.Is(err, errNoEntry) {
		note = "\n（入口消息没刷新成功：" + core.ExplainError(err) + "）"
	}
	var lines []string
	if subID != "" {
		title := map[bool]string{true: "🟢 受控邀请已开启", false: "🔴 受控邀请已关闭"}[on]
		lines = append(lines, title, fmt.Sprintf("**分服**: %s (`%s`)", guildName(rt, subID), subID))
	} else {
		title := map[bool]string{true: "🟢 受控邀请已全部开启", false: "🔴 受控邀请已全部关闭"}[on]
		lines = append(lines, title, fmt.Sprintf("**影响分服数**: %d / %d", len(changed), total))
	}
	if on {
		lines = append(lines, "✅ Bot 将恢复监控入服事件和邀请码申请")
	} else {
		lines = append(lines, "⏸️ Bot 将停止监控入服事件和邀请码申请\n> 配置数据已保留，重新开启后立即恢复")
	}
	return strings.Join(lines, "\n") + note, nil
}

// ---- 入口消息 ----

var errNoEntry = errors.New("还没有发过入口消息，请先用 /管理 受控邀请 创建入口")

// entrySubs 入口上要列的分服（开着的）。
func entrySubs(ctx context.Context, rt *core.Runtime, ci *config.ControlledInvite) []entrySub {
	var out []entrySub
	for _, s := range ci.Subs {
		if isOff(ctx, rt, s.Guild) {
			continue
		}
		out = append(out, entrySub{GuildID: s.Guild, Name: guildName(rt, s.Guild), MaxAge: s.InviteMaxAge.D()})
	}
	return out
}

// refreshEntry 按现在的设置重画入口消息。
func refreshEntry(ctx context.Context, rt *core.Runtime, ci *config.ControlledInvite) error {
	ch, msg := entryLocation(ctx, rt)
	if msg == "" {
		return errNoEntry
	}
	embeds, comps := entryMessage(entrySubs(ctx, rt, ci))
	empty := ""
	_, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{ID: msg, Channel: ch, Content: &empty, Embeds: &embeds, Components: &comps},
		discordgo.WithContext(ctx))
	return err
}

type entryHandler struct{}

func (entryHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	if settings(rt) == nil {
		return policy.Request{}, errors.New("没有配置分服受控邀请")
	}
	if a.Extra["op"] == "create" {
		if a.Extra["channel"] == "" {
			return policy.Request{}, errors.New("要选一个频道")
		}
		return channelRequest(ctx, rt, a.Extra["channel"])
	}
	return channelRequest(ctx, rt, a.ChannelID)
}

func (entryHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	if a.Extra["op"] == "create" {
		return []string{"在 <#" + a.Extra["channel"] + "> 发送分服受控邀请入口消息"}
	}
	return []string{"刷新分服受控邀请入口消息"}
}

func (entryHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	ci := settings(rt)
	if ci == nil {
		return "", errors.New("没有配置分服受控邀请")
	}
	if a.Extra["op"] != "create" {
		if err := refreshEntry(ctx, rt, ci); err != nil {
			return "", err
		}
		return "已刷新入口消息", nil
	}
	ch := a.Extra["channel"]
	embeds, comps := entryMessage(entrySubs(ctx, rt, ci))
	m, err := rt.S.ChannelMessageSendComplex(ch, &discordgo.MessageSend{Embeds: embeds, Components: comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}, discordgo.WithContext(ctx))
	if err != nil {
		return "", err
	}
	if err := rt.Store.Set(ctx, entryKey, ch+"/"+m.ID); err != nil {
		return "", err
	}
	return "已在 <#" + ch + "> 发送入口消息", nil
}

// ---- 撤销邀请码 ----

func proposeRevoke(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ci *config.ControlledInvite, uid, subID string) {
	list, err := storeOf(rt).activeByOwnerAll(ctx, ci.MainGuild, uid)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 执行出错: "+err.Error())
		return
	}
	n := 0
	for _, r := range list {
		if subID == "" || r.SubGuild == subID {
			n++
		}
	}
	if n == 0 {
		rt.ReplyEphemeral(i, fmt.Sprintf("ℹ️ <@%s> 没有活跃的邀请码", uid))
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindRevoke, Targets: []string{uid}, Extra: map[string]string{"sub": subID}})
}

type revokeHandler struct{}

func (revokeHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return targetRequest(ctx, rt, a)
}

func (revokeHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	return []string{fmt.Sprintf("撤销 <@%s> 的有效邀请码（%s）", firstTarget(a), subScope(a.Extra["sub"], "所有分服"))}
}

func (revokeHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	ci := settings(rt)
	if ci == nil {
		return "", errors.New("没有配置分服受控邀请")
	}
	uid := firstTarget(a)
	list, err := storeOf(rt).revokeActive(ctx, ci.MainGuild, a.Extra["sub"], uid)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return fmt.Sprintf("<@%s> 没有活跃的邀请码", uid), nil
	}
	// TPB 只改记录；这里顺手把 Discord 上的邀请码也删掉，免得还能用（用了也会被踢出）。
	for _, r := range list {
		if _, err := rt.S.InviteDelete(r.Code, discordgo.WithContext(ctx), core.ActionAuditReason(a)); err != nil && !core.IsNotFound(err) {
			rt.Log.Warn("删除被撤销的邀请码失败", "code", r.Code, "err", err)
		}
	}
	return fmt.Sprintf("已撤销 <@%s> 的 %d 个活跃邀请码", uid, len(list)), nil
}

// ---- 黑名单 ----

func proposeUnblacklist(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ci *config.ControlledInvite, uid, subID string) {
	list, err := storeOf(rt).blacklistOf(ctx, ci.MainGuild, uid)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 执行出错: "+err.Error())
		return
	}
	found := false
	for _, e := range list {
		if subID == "" || e.SubGuild == subID {
			found = true
		}
	}
	if !found {
		rt.ReplyEphemeral(i, fmt.Sprintf("ℹ️ <@%s> 不在黑名单中", uid))
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindBlacklist, Targets: []string{uid}, Extra: map[string]string{"op": "remove", "sub": subID}})
}

type blacklistHandler struct{}

func (blacklistHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return targetRequest(ctx, rt, a)
}

func (blacklistHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	uid := firstTarget(a)
	if a.Extra["op"] == "remove" {
		return []string{fmt.Sprintf("把 <@%s> 移出受控邀请黑名单（%s）", uid, subScope(a.Extra["sub"], "全部条目"))}
	}
	lines := []string{fmt.Sprintf("把 <@%s> 加入受控邀请黑名单（%s），之后不能再申请邀请码", uid, subScope(a.Extra["sub"], "全局"))}
	if a.Reason != "" {
		lines = append(lines, "原因："+a.Reason)
	}
	return lines
}

func (blacklistHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	ci := settings(rt)
	if ci == nil {
		return "", errors.New("没有配置分服受控邀请")
	}
	uid, sub := firstTarget(a), a.Extra["sub"]
	s := storeOf(rt)
	if a.Extra["op"] == "remove" {
		n, err := s.removeBlacklist(ctx, ci.MainGuild, uid, sub)
		if err != nil {
			return "", err
		}
		if n == 0 {
			return fmt.Sprintf("<@%s> 不在黑名单中", uid), nil
		}
		return fmt.Sprintf("已将 <@%s> 从黑名单移除", uid), nil
	}
	if err := s.addBlacklist(ctx, ci.MainGuild, uid, sub, a.Reason, 0, a.ActorID, time.Now()); err != nil {
		return "", err
	}
	scope := "（全局）"
	if sub != "" {
		scope = "（分服 `" + sub + "`）"
	}
	return fmt.Sprintf("已将 <@%s> 加入黑名单%s", uid, scope), nil
}

// ---- 只读和申请的能力表检查 ----

type viewHandler struct{}

func (viewHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return channelRequest(ctx, rt, a.ChannelID)
}
func (viewHandler) Describe(*core.Runtime, *core.Action) []string {
	return []string{"查看受控邀请配置和记录"}
}
func (viewHandler) Execute(context.Context, *core.Runtime, *core.Action) (string, error) {
	return "", nil
}

// requestHandler 只用来让入口按钮走能力表检查（资格、暂停开关），真正建邀请码在 handleRequest 里。
type requestHandler struct{}

func (requestHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return channelRequest(ctx, rt, a.ChannelID)
}
func (requestHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	return []string{"申请分服 `" + a.Extra["sub"] + "` 的一次性邀请码"}
}
func (requestHandler) Execute(context.Context, *core.Runtime, *core.Action) (string, error) {
	return "", errors.New("邀请码只能从入口按钮申请")
}

func channelRequest(ctx context.Context, rt *core.Runtime, channelID string) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, channelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain}, nil
}

// targetRequest 撤销、拉黑：对象按主服里现在的身份组比排位（不在主服就只有 ID）。
func targetRequest(ctx context.Context, rt *core.Runtime, a *core.Action) (policy.Request, error) {
	ci := settings(rt)
	if ci == nil {
		return policy.Request{}, errors.New("没有配置分服受控邀请")
	}
	if len(a.Targets) != 1 || a.Targets[0] == "" {
		return policy.Request{}, errors.New("要选一个用户")
	}
	req, err := channelRequest(ctx, rt, a.ChannelID)
	if err != nil {
		return req, err
	}
	t, err := rt.Subject(ctx, ci.MainGuild, a.Targets[0])
	if err != nil {
		return req, fmt.Errorf("查成员失败：%w", err)
	}
	req.Targets = []policy.Subject{t}
	return req, nil
}

func firstTarget(a *core.Action) string {
	if len(a.Targets) == 0 {
		return ""
	}
	return a.Targets[0]
}

func subScope(sub, all string) string {
	if sub == "" {
		return all
	}
	return "分服 `" + sub + "`"
}
