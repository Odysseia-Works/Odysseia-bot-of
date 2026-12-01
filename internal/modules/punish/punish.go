// Package punish 是处罚：禁言、解除禁言、警告、封禁、解封、踢出、撤销、查记录、申请封禁。
//
// 每条处罚都会：写进处罚记录 → 发到公示频道 → 私信本人 → 按配置同步到其他服务器。
package punish

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// Discord 超时禁言最长 28 天。
const maxTimeout = 28 * 24 * time.Hour

type Module struct{ core.Base }

func New() *Module             { return &Module{} }
func (m *Module) Name() string { return "punish" }

func init() {
	core.Register("timeout", memberAction{})
	core.Register("untimeout", memberAction{})
	core.Register("warn", memberAction{})
	core.Register("ban", memberAction{})
	core.Register("ban_request", memberAction{})
	core.Register("unban", memberAction{})
	core.Register("kick", memberAction{})
	core.Register("revoke", revokeAction{})
	core.Register("history", historyAction{})
	// 这些执行成功后都会往处罚留痕区发留档卡片（announce、撤销），日志频道不再另发一行文字
	for _, k := range []string{"timeout", "untimeout", "warn", "ban", "ban_request", "unban", "kick", "revoke",
		KindMidTimeout, KindMidWarn, KindMidUntimeout, KindAffPunish, "fourword_punish"} {
		core.CardKinds[k] = true
	}
	// 这些没有留档卡片，成功时的文字记录留在处罚留痕区（其余日志都去 BOT监控室）
	for _, k := range []string{KindBanBatch, KindAffBackfill, fourword.KindRestore} {
		core.PunishTextKinds[k] = true
	}
}

// ---- 命令定义 ----
//
// /处罚 不带子命令，直接打开处罚面板（见 panel.go）。原来的子命令都在面板里：
// 禁言、解除禁言、警告、封禁、申请封禁、解封、踢出在「种类」下拉里；记录是「种类」里的「查记录」，
// 撤销在查记录列出的每条记录后面（以及面板底部的「按编号撤销」）。

// /处罚 已并进 /管理 处罚，这里只剩右键菜单。
func (m *Module) Commands() []*discordgo.ApplicationCommand {
	return append(panelCommands(), recordsCommand())
}

// OpenPunishPanel 打开处罚面板（/管理 处罚 用）。target 可空。
func OpenPunishPanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, target *discordgo.User) {
	openPanel(ctx, rt, i, target, "")
}

// OptionUser 从斜杠命令选项里取「用户」（带 Resolved 里的资料）。
func OptionUser(i *discordgo.InteractionCreate, uid string) *discordgo.User {
	if uid == "" {
		return nil
	}
	data := i.ApplicationCommandData()
	if data.Resolved != nil && data.Resolved.Users[uid] != nil {
		return data.Resolved.Users[uid]
	}
	return &discordgo.User{ID: uid}
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	return handleRecordsComponent(ctx, rt, i) || handleBatchComponent(ctx, rt, i) || handlePanelComponent(ctx, rt, i)
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	data := i.ApplicationCommandData()
	if data.CommandType != discordgo.ChatApplicationCommand {
		return handlePanelCommand(ctx, rt, i)
	}
	if data.Name == cmdRecords {
		handleRecordsCommand(ctx, rt, i)
		return true
	}
	return false
}

// ---- 对人的处罚 ----

type memberAction struct{}

func (memberAction) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, err
	}
	req := policy.Request{Channels: chain, Duration: a.Duration, Reason: a.Reason, Ref: a.Ref}
	for _, t := range a.Targets {
		s, err := rt.Subject(ctx, a.GuildID, t)
		if err != nil {
			return req, err
		}
		req.Targets = append(req.Targets, s)
	}
	if err := checkAttachedWarn(ctx, rt, a, actor, req); err != nil {
		return req, err
	}
	return req, nil
}

func (memberAction) Describe(rt *core.Runtime, a *core.Action) []string {
	lines := []string{fmt.Sprintf("对象：%s", mentions(a.Targets))}
	switch a.Kind {
	case "timeout":
		l := "处罚：禁言 " + config.HumanDuration(a.Duration)
		if w := attachedWarn(a); w > 0 {
			l += "，同时警告 " + config.HumanDuration(w)
		}
		lines = append(lines, l)
	case "warn":
		lines = append(lines, "处罚：警告，有效期 "+config.HumanDuration(a.Duration))
	case "ban", "ban_request":
		lines = append(lines, "处罚：封禁")
		if d := a.Extra["delete_days"]; d != "" && d != "0" {
			lines = append(lines, "同时删除最近 "+d+" 天的消息")
		}
		if quietOf(a) {
			lines = append(lines, "公示：不公示（公示区和频道里都不发，只进处罚留痕区和记录）")
		}
	default:
		lines = append(lines, "操作："+config.ActionLabel(a.Kind))
	}
	if a.Reason != "" {
		lines = append(lines, "理由："+a.Reason)
	}
	if a.Ref != "" {
		lines = append(lines, "依据："+a.Ref)
	}
	if d := a.Extra["detail"]; d != "" {
		lines = append(lines, "额外说明："+d)
	}
	if syncs(rt, a.Kind) && len(rt.OtherGuilds(a.GuildID)) > 0 {
		lines = append(lines, "会同步到其他服务器")
	}
	return lines
}

func syncs(rt *core.Runtime, kind string) bool {
	switch kind {
	case "ban", "ban_request", "unban":
		return rt.Cfg.Sync.Ban
	case "timeout", "untimeout":
		return rt.Cfg.Sync.Timeout
	case "warn":
		return rt.Cfg.Sync.Warn
	}
	return false
}

func auditReason(a *core.Action) discordgo.RequestOption { return core.ActionAuditReason(a) }

// guildsFor 返回要执行的服务器：发起的服务器在前，需要同步时加上其他服务器。
func guildsFor(rt *core.Runtime, a *core.Action) []string {
	out := []string{a.GuildID}
	if syncs(rt, a.Kind) {
		for _, g := range rt.OtherGuilds(a.GuildID) {
			out = append(out, g.ID)
		}
	}
	return out
}

// applyAll 在发起的服务器和要同步的服务器上执行。发起的服务器失败就整体失败；
// 对方不在其他服务器里不算失败。返回成功的服务器和失败说明。
func applyAll(ctx context.Context, rt *core.Runtime, a *core.Action, uid string) (okGuilds, failed []string, err error) {
	opt := auditReason(a)
	for idx, gid := range guildsFor(rt, a) {
		primary := idx == 0
		if err := applyOne(ctx, rt, a, gid, uid, opt); err != nil {
			if primary {
				return nil, nil, err
			}
			if core.IsNotFound(err) {
				continue
			}
			failed = append(failed, guildName(rt, gid)+"："+err.Error())
			continue
		}
		okGuilds = append(okGuilds, gid)
	}
	return okGuilds, failed, nil
}

// record 写一条处罚记录，失败只记日志。
func record(ctx context.Context, rt *core.Runtime, a *core.Action, uid, kind string, d time.Duration) int64 {
	p := store.Punishment{ActionID: a.ID, GuildID: a.GuildID, UserID: uid, Kind: kind, Reason: a.Reason, Ref: a.Ref, ActorID: a.ActorID}
	if byMid(a) {
		p.Source = midSource // 查记录时显示〔中层〕
	}
	p.Quiet = quietOf(a)
	if d > 0 {
		p.ExpiresAt = time.Now().Add(d)
	}
	pid, err := rt.Store.InsertPunishment(ctx, p)
	if err != nil {
		rt.Log.Error("写处罚记录失败", "err", err)
	}
	return pid
}

func (memberAction) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	uid := a.Targets[0]
	okGuilds, failed, err := applyAll(ctx, rt, a, uid)
	if err != nil {
		return "", err
	}

	n := Announcement{Kind: a.Kind, UserID: uid, ActorID: a.ActorID, ApproverID: a.Extra["approver"],
		Reason: a.Reason, Ref: a.Ref, Duration: a.Duration, Scope: guildNames(rt, okGuilds), ByMid: byMid(a), Quiet: quietOf(a)}
	switch a.Kind {
	case "timeout", "warn", "ban", "ban_request", "kick":
		kind := a.Kind
		if kind == "ban_request" {
			kind = "ban"
		}
		n.PunishmentID = record(ctx, rt, a, uid, kind, a.Duration)
	case "untimeout":
		n.OrigKind, n.OrigID = "timeout", liftLatest(ctx, rt, uid, "timeout")
	case "unban":
		n.OrigKind, n.OrigID = "ban", liftLatest(ctx, rt, uid, "ban")
		n.Quiet = n.Quiet || quietPunishment(ctx, rt, n.OrigID) // 解封不公示的封禁，也不公开发
	}

	// 禁言时附加的警告：和单独的警告一样加身份组、写记录，到期由 expireWarnings 摘掉。
	var warnNote string
	if w := attachedWarn(a); a.Kind == "timeout" && w > 0 {
		wa := warnActionOf(a, w)
		wok, wfail, werr := applyAll(ctx, rt, wa, uid)
		if werr != nil {
			warnNote = "；附加警告没加上：" + core.ExplainError(werr)
		} else {
			n.WarnDuration = w
			n.WarnID = record(ctx, rt, wa, uid, "warn", w)
			warnNote = "，同时警告 " + config.HumanDuration(w)
			if n.WarnID > 0 {
				warnNote += fmt.Sprintf("（处罚编号 %d）", n.WarnID)
			}
			if len(wok) > 1 {
				warnNote += fmt.Sprintf("，警告已同步到 %d 个服务器", len(wok))
			}
			for _, f := range wfail {
				failed = append(failed, "附加警告 "+f)
			}
		}
	}

	announce(rt, a, n)
	if !n.Quiet {
		postChannelNotice(rt, a, uid, n.WarnDuration)
	}
	notifyTarget(rt, a, uid, n.WarnDuration, n.PunishmentID, n.WarnID)

	res := fmt.Sprintf("已%s <@%s>", verb(a.Kind), uid)
	if n.PunishmentID > 0 {
		res += fmt.Sprintf("（处罚编号 %d）", n.PunishmentID)
	}
	if len(okGuilds) > 1 {
		res += fmt.Sprintf("，已同步到 %d 个服务器", len(okGuilds))
	}
	res += warnNote
	if len(failed) > 0 {
		res += "；同步失败：" + strings.Join(failed, "；")
	}
	return res, nil
}

func applyOne(ctx context.Context, rt *core.Runtime, a *core.Action, gid, uid string, opt discordgo.RequestOption) error {
	c := discordgo.WithContext(ctx)
	switch a.Kind {
	case "timeout":
		until := time.Now().Add(a.Duration)
		return rt.S.GuildMemberTimeout(gid, uid, &until, c, opt)
	case "untimeout":
		return rt.S.GuildMemberTimeout(gid, uid, nil, c, opt)
	case "warn":
		g := rt.Cfg.Guild(gid)
		if g == nil || g.Roles["warned"] == "" {
			return nil
		}
		return rt.S.GuildMemberRoleAdd(gid, uid, g.Roles["warned"], c, opt)
	case "ban", "ban_request":
		days, _ := strconv.Atoi(a.Extra["delete_days"])
		return rt.S.GuildBanCreateWithReason(gid, uid, a.Reason, days, c, opt)
	case "unban":
		return rt.S.GuildBanDelete(gid, uid, c, opt)
	case "kick":
		return rt.S.GuildMemberDeleteWithReason(gid, uid, a.Reason, c, opt)
	}
	return fmt.Errorf("不认识的处罚 %s", a.Kind)
}

// liftLatest 把这个人还有效的某种处罚都标成已解除，返回最近那条的编号（没有返回 0）。
func liftLatest(ctx context.Context, rt *core.Runtime, uid, kind string) int64 {
	list, err := rt.Store.ListPunishments(ctx, uid, 20)
	if err != nil {
		return 0
	}
	var latest int64
	for _, p := range list {
		if p.Kind == kind && p.RevokedAt.IsZero() && p.LiftedAt.IsZero() {
			if latest == 0 {
				latest = p.ID
			}
			_ = rt.Store.MarkLifted(ctx, p.ID)
		}
	}
	return latest
}

func verb(kind string) string {
	switch kind {
	case "timeout":
		return "禁言"
	case "untimeout":
		return "解除禁言"
	case "warn":
		return "警告"
	case "ban", "ban_request":
		return "封禁"
	case "unban":
		return "解封"
	case "kick":
		return "踢出"
	case kindAffMark:
		return "aff 记次"
	}
	return config.ActionLabel(kind)
}

func guildName(rt *core.Runtime, gid string) string {
	if g := rt.Cfg.Guild(gid); g != nil {
		return g.Key
	}
	return gid
}

func mentions(ids []string) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf("<@%s>（%s）", id, id)
	}
	return strings.Join(parts, "、")
}

// ---- 撤销 ----

type revokeAction struct{}

func (revokeAction) load(ctx context.Context, rt *core.Runtime, a *core.Action) (*store.Punishment, error) {
	id, err := strconv.ParseInt(a.Extra["punishment"], 10, 64)
	if err != nil || id <= 0 {
		return nil, fmt.Errorf("处罚编号不对")
	}
	p, err := rt.Store.GetPunishment(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("找不到处罚编号 %d", id)
	}
	return p, nil
}

func (r revokeAction) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	p, err := r.load(ctx, rt, a)
	if err != nil {
		return policy.Request{}, err
	}
	if !p.RevokedAt.IsZero() {
		return policy.Request{}, fmt.Errorf("这条处罚已经撤销过了")
	}
	a.Targets = []string{p.UserID}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, err
	}
	req := policy.Request{Channels: chain, Reason: a.Reason}
	t, err := rt.Subject(ctx, a.GuildID, p.UserID)
	if err != nil {
		return req, err
	}
	req.Targets = []policy.Subject{t}
	// 不是原处罚人本人时，必须比原处罚人职务高：把原处罚人也当成对象做排位检查。
	if p.ActorID != actor.UserID {
		orig, err := rt.Subject(ctx, a.GuildID, p.ActorID)
		if err != nil {
			return req, err
		}
		req.Targets = append(req.Targets, orig)
	}
	return req, nil
}

func (r revokeAction) Describe(rt *core.Runtime, a *core.Action) []string {
	lines := []string{"撤销处罚编号：" + a.Extra["punishment"]}
	if p, err := r.load(context.Background(), rt, a); err == nil {
		lines = append(lines,
			fmt.Sprintf("原处罚：%s <@%s>，执行人 <@%s>，%s", verb(p.Kind), p.UserID, p.ActorID, p.CreatedAt.In(jst).Format("2006-01-02 15:04")),
			"原理由："+p.Reason)
	}
	lines = append(lines, "撤销理由："+a.Reason)
	return lines
}

func (r revokeAction) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	p, err := r.load(ctx, rt, a)
	if err != nil {
		return "", err
	}
	if err := rt.Store.RevokePunishment(ctx, p.ID, a.ActorID, a.Reason); err != nil {
		return "", fmt.Errorf("这条处罚已经撤销过了")
	}
	scope, notes := undoPunishment(ctx, rt, a, p)
	// aff 处罚：禁言、附加警告、记次是同一次处罚，撤其中一条就一起撤（次数减一）
	var also []string
	for _, q := range affGroup(ctx, rt, p) {
		if err := rt.Store.RevokePunishment(ctx, q.ID, a.ActorID, a.Reason); err != nil {
			continue
		}
		_, n := undoPunishment(ctx, rt, a, q)
		notes = append(notes, n...)
		also = append(also, strconv.FormatInt(q.ID, 10))
	}
	e := PublicEmbed(Announcement{Kind: "revoke", UserID: p.UserID, ActorID: a.ActorID, ApproverID: a.Extra["approver"],
		Reason: a.Reason, Scope: guildNames(rt, scope), OrigKind: p.Kind, OrigID: p.ID, AvatarURL: avatarURL(rt, p.UserID)})
	if !p.Quiet { // 不公示的处罚，撤销也不公开发
		rt.Announce(p.GuildID, "announce", e)
	}
	rt.Announce(p.GuildID, "log", LogEmbed(Announcement{Kind: "revoke", UserID: p.UserID, ActorID: a.ActorID, ApproverID: a.Extra["approver"],
		Reason: a.Reason, Scope: guildNames(rt, scope), OrigKind: p.Kind, OrigID: p.ID, AvatarURL: avatarURL(rt, p.UserID),
		ChannelID: a.ChannelID, ActionID: a.ID, Quiet: p.Quiet}))
	rt.DM(p.UserID, fmt.Sprintf("**🔓 撤销处罚**\n您在 **%s** 的处罚（编号 %d，%s）已撤销。", guildDisplayName(rt, p.GuildID), p.ID, verb(p.Kind)))
	res := fmt.Sprintf("已撤销处罚 %d", p.ID)
	if len(also) > 0 {
		res += "（同一次 aff 处罚的 " + strings.Join(also, "、") + " 一起撤销了）"
	}
	if len(notes) > 0 {
		res += "；部分服务器没撤成功：" + strings.Join(notes, "；")
	}
	return res, nil
}

// undoPunishment 在各服务器上解除一条处罚的效果（禁言解除、封禁解封、警告摘身份组；aff 记次没有效果要解除）。
// 返回解除成功的服务器和失败说明。
func undoPunishment(ctx context.Context, rt *core.Runtime, a *core.Action, p *store.Punishment) (scope, notes []string) {
	undo := &core.Action{ID: a.ID, GuildID: p.GuildID, ActorID: a.ActorID, Reason: "撤销处罚 " + strconv.FormatInt(p.ID, 10) + "：" + a.Reason, Extra: map[string]string{}}
	switch p.Kind {
	case "timeout":
		undo.Kind = "untimeout"
	case "ban":
		undo.Kind = "unban"
	case "warn":
		undo.Kind = "warn"
	default:
		return []string{p.GuildID}, nil
	}
	undo.Targets = []string{p.UserID}
	for _, gid := range guildsFor(rt, undo) {
		var err error
		if p.Kind == "warn" {
			err = removeWarnRole(ctx, rt, gid, p)
		} else {
			err = applyOne(ctx, rt, undo, gid, p.UserID, auditReason(undo))
		}
		switch {
		case err == nil:
			scope = append(scope, gid)
		case !core.IsNotFound(err):
			notes = append(notes, guildName(rt, gid)+"："+err.Error())
		}
	}
	return scope, notes
}

func removeWarnRole(ctx context.Context, rt *core.Runtime, gid string, p *store.Punishment) error {
	g := rt.Cfg.Guild(gid)
	if g == nil || g.Roles["warned"] == "" {
		return nil
	}
	// 还有别的有效警告就不摘
	if other, err := rt.Store.ActiveWarning(ctx, p.GuildID, p.UserID, p.ID, time.Now()); err != nil || other {
		return err
	}
	return rt.S.GuildMemberRoleRemove(gid, p.UserID, g.Roles["warned"], discordgo.WithContext(ctx),
		core.AuditReason(fmt.Sprintf("警告 %d 到期或撤销", p.ID)))
}

// ---- 查记录 ----

type historyAction struct{}

func (historyAction) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	return policy.Request{Channels: chain}, err
}
func (historyAction) Describe(rt *core.Runtime, a *core.Action) []string {
	return []string{"查处罚记录：" + mentions(a.Targets)}
}
func (historyAction) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	return historyText(ctx, rt, a.Targets[0]), nil
}

var jst = time.FixedZone("JST", 9*3600)

func historyText(ctx context.Context, rt *core.Runtime, uid string) string {
	list, err := rt.Store.ListPunishments(ctx, uid, 20)
	if err != nil {
		return "查询出错：" + err.Error()
	}
	return FormatHistory(uid, list, time.Now())
}

// FormatHistory 把处罚记录写成一段文字。
func FormatHistory(uid string, list []*store.Punishment, now time.Time) string {
	if len(list) == 0 {
		return fmt.Sprintf("<@%s> 没有处罚记录。", uid)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<@%s> 最近的处罚记录（最多 20 条）：\n", uid)
	for _, p := range list {
		b.WriteString(recordLine(p, now, false))
		b.WriteString("\n")
		if b.Len() > 1800 {
			b.WriteString("……")
			break
		}
	}
	return b.String()
}

// recordLine 一条处罚记录写成一行（不带换行）。withTarget 时写上被处罚的人。
func recordLine(p *store.Punishment, now time.Time, withTarget bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "`%d` %s %s", p.ID, p.CreatedAt.In(jst).Format("2006-01-02"), verb(p.Kind))
	if withTarget {
		fmt.Fprintf(&b, " <@%s>", p.UserID)
	}
	if !p.ExpiresAt.IsZero() {
		fmt.Fprintf(&b, " %s", config.HumanDuration(p.ExpiresAt.Sub(p.CreatedAt).Round(time.Minute)))
	}
	if p.ActorID != "" {
		fmt.Fprintf(&b, "，执行人 <@%s>", p.ActorID)
	} else {
		b.WriteString("，执行人不明") // 导入的历史记录可能没有执行人，看后面的〔来源〕
	}
	if p.Reason != "" {
		fmt.Fprintf(&b, "，理由：%s", truncate(p.Reason, 200))
	}
	switch {
	case !p.RevokedAt.IsZero():
		fmt.Fprintf(&b, "（已撤销，<@%s>）", p.RevokedBy)
	case !p.LiftedAt.IsZero():
		b.WriteString("（已解除）")
	case !p.ExpiresAt.IsZero() && p.ExpiresAt.Before(now):
		b.WriteString("（已到期）")
	}
	switch {
	case store.IsHistorySource(p.Source):
		fmt.Fprintf(&b, "〔%s〕", strings.TrimPrefix(p.Source, store.HistorySourcePrefix)) // 如〔Odysseia-Main〕
	case p.Source != "" && p.Source != "bot":
		fmt.Fprintf(&b, "〔%s〕", p.Source)
	}
	if p.Quiet {
		b.WriteString("〔不公示〕")
	}
	return b.String()
}

// ---- 警告到期自动摘身份组 ----

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		expireWarnings(ctx, rt)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func expireWarnings(ctx context.Context, rt *core.Runtime) {
	list, err := rt.Store.DueWarnings(ctx, time.Now())
	if err != nil {
		rt.Log.Warn("查到期警告失败", "err", err)
		return
	}
	for _, p := range list {
		gids := []string{p.GuildID}
		if rt.Cfg.Sync.Warn {
			for _, g := range rt.OtherGuilds(p.GuildID) {
				gids = append(gids, g.ID)
			}
		}
		for _, gid := range gids {
			if err := removeWarnRole(ctx, rt, gid, p); err != nil && !core.IsNotFound(err) {
				rt.Log.Warn("摘警告身份组失败", "punishment", p.ID, "guild", gid, "err", err)
			}
		}
		_ = rt.Store.MarkLifted(ctx, p.ID)
		_ = rt.Store.Log(ctx, p.ActionID, "", "warn_expired", map[string]any{"punishment": p.ID, "user": p.UserID})
	}
}

// ExtraQuiet 在 Action.Extra 里标「不公示」（目前只有封禁用）。
const ExtraQuiet = "quiet"

func quietOf(a *core.Action) bool { return a.Extra[ExtraQuiet] == "1" }

// quietPunishment 这条处罚是不是不公示的。
func quietPunishment(ctx context.Context, rt *core.Runtime, id int64) bool {
	if id <= 0 {
		return false
	}
	p, err := rt.Store.GetPunishment(ctx, id)
	return err == nil && p != nil && p.Quiet
}
