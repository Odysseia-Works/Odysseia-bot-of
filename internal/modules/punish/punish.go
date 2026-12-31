// Package punish 是处罚：禁言、解除禁言、警告、封禁、解封、踢出、撤销、查记录、申请封禁。
//
// 每条处罚都会：写进处罚记录 → 发到公示频道 → 私信本人 → 按配置同步到其他服务器。
package punish

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

// 禁言的两个上限：处罚时长最长 365 天（记录里存完整到期时间）；Discord 单次超时最长 28 天，
// 更长的禁言先超时到 28 天，到期前由 renew.go 自动续，直到处罚结束。
const (
	maxMute        = config.MaxMute
	discordTimeout = config.DiscordTimeoutMax
)

// dcTimeoutUntil Discord 上这次超时设到什么时候：min(处罚到期, now+28 天)。
func dcTimeoutUntil(end, now time.Time) time.Time {
	if c := now.Add(discordTimeout); end.After(c) {
		return c
	}
	return end
}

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
	// 这些没有留档卡片，成功时的文字记录留在处罚留痕区（其余日志都去日志频道）
	for _, k := range []string{KindBanBatch, KindAffBackfill, fourword.KindRestore} {
		core.PunishTextKinds[k] = true
	}
}

// ---- 命令定义 ----
//
// /处罚 不带子命令，直接打开处罚面板（见 panel.go）。原来的子命令都在面板里：
// 禁言、解除禁言、警告、封禁、申请封禁、解封、踢出在「种类」下拉里；记录是「种类」里的「查记录」，
// 撤销在查记录列出的每条记录后面（以及面板底部的「按编号撤销」）。

// /处罚 已并进 /管理 处罚，这里只剩右键菜单、/查记录、/解封。
func (m *Module) Commands() []*discordgo.ApplicationCommand {
	return append(panelCommands(), recordsCommand(), unbanCommand())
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
	switch data.Name {
	case cmdRecords:
		handleRecordsCommand(ctx, rt, i)
		return true
	case cmdUnban:
		handleUnbanCommand(ctx, rt, i)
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
		// 只在另一个服务器的人，按他在那边的身份组比职务高低
		m, err := memberInScope(ctx, rt, a, t)
		if err != nil {
			return req, err
		}
		s := policy.Subject{UserID: t}
		if m != nil {
			s = core.SubjectOf(m)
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
	if p := a.Extra[extraPreset]; p != "" {
		lines = append(lines, "违规类型："+p)
	}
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
	case "kick":
		lines = append(lines, "处罚：踢出（不封禁，对方可以重新加入）")
		if d := a.Extra["delete_days"]; d != "" && d != "0" {
			lines = append(lines, "同时删除最近 "+d+" 天的消息（先封禁再马上解封，不留封禁）")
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
	if (a.Kind == "timeout" || a.Kind == "warn") && rt.S != nil {
		// 确认卡上就提醒对方已在处罚中（Describe 没有 ctx，单独限时查）
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, t := range a.Targets {
			if note := priorNote(lookupPrior(ctx, rt, a.GuildID, t, time.Now()), a.Kind, attachedWarn(a) > 0); note != "" {
				if len(a.Targets) > 1 {
					note = "<@" + t + "> " + note
				}
				lines = append(lines, note)
			}
		}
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
	case "kick":
		return rt.Cfg.Sync.Kick
	}
	return false
}

// memberInScope 在执行范围里（发起的服务器优先，再看要同步的）找这个人，都不在返回 nil。
func memberInScope(ctx context.Context, rt *core.Runtime, a *core.Action, uid string) (*discordgo.Member, error) {
	for _, gid := range guildsFor(rt, a) {
		if m, err := rt.Member(ctx, gid, uid); err != nil || m != nil {
			return m, err
		}
	}
	return nil, nil
}

// notThere 对方不在这个服务器里，或者在这个服务器里没被封。
// 不用 core.IsNotFound：身份组被删了也是 404，那种要照常报错。
func notThere(err error) bool {
	var re *discordgo.RESTError
	if !errors.As(err, &re) || re.Message == nil {
		return false
	}
	switch re.Message.Code {
	case discordgo.ErrCodeUnknownMember, discordgo.ErrCodeUnknownUser, discordgo.ErrCodeUnknownBan:
		return true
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
// 对方只在其中一个服务器里（解封时：只在其中一个被封）不算失败，一个都不在才算。返回成功的服务器和失败说明。
func applyAll(ctx context.Context, rt *core.Runtime, a *core.Action, uid string) (okGuilds, failed []string, err error) {
	opt := auditReason(a)
	var absent error // 对方不在发起的服务器里
	for idx, gid := range guildsFor(rt, a) {
		primary := idx == 0
		if err := applyOne(ctx, rt, a, gid, uid, opt); err != nil {
			if primary && notThere(err) {
				absent = err
				continue
			}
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
	if absent != nil && len(okGuilds) == 0 {
		if len(failed) > 0 {
			return nil, nil, errors.New(strings.Join(failed, "；"))
		}
		return nil, nil, absent
	}
	return okGuilds, failed, nil
}

// record 写一条处罚记录，失败只记日志。
func record(ctx context.Context, rt *core.Runtime, a *core.Action, uid, kind string, d time.Duration) int64 {
	p := store.Punishment{ActionID: a.ID, GuildID: a.GuildID, UserID: uid, Kind: kind, Reason: a.Reason, Ref: a.Ref, ActorID: a.ActorID}
	switch {
	case byMid(a):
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
	// 执行前先看对方是不是已经在禁言/警告中，回执里写明这次不叠加
	prior := priorNote(lookupPrior(ctx, rt, a.GuildID, uid, time.Now()), a.Kind, attachedWarn(a) > 0)
	okGuilds, failed, err := applyAll(ctx, rt, a, uid)
	if err != nil {
		return "", err
	}

	n := Announcement{Kind: a.Kind, UserID: uid, ActorID: a.ActorID, ApproverID: a.Extra["approver"],
		Reason: a.Reason, Ref: a.Ref, Duration: a.Duration, Scope: guildNames(rt, okGuilds), ByMid: byMid(a), Quiet: quietOf(a)}
	// 「踢出并删消息」的解封没成功：处罚照常留痕，记录、留痕卡、回执、日志频道都写明对方还封着
	stillBanned := a.Kind == "kick" && a.Extra[extraUnbanFailed] != ""
	switch a.Kind {
	case "timeout", "warn", "ban", "ban_request", "kick":
		kind := a.Kind
		if kind == "ban_request" {
			kind = "ban"
		}
		ra := a
		if stillBanned {
			cp := *a
			cp.Reason = strings.TrimSpace(a.Reason + " " + stillBannedRecordNote)
			ra = &cp
			n.Detail = stillBannedNote
		}
		n.PunishmentID = record(ctx, rt, ra, uid, kind, a.Duration)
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
	if !n.Quiet && a.Extra[core.ExtraNoNotice] == "" {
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
	if t, _ := strconv.ParseInt(a.Extra[extraKeptUntil], 10, 64); a.Kind == "timeout" && t > 0 {
		res += fmt.Sprintf("（对方原来的禁言更长，保留到 <t:%d:f>，没有缩短）", t)
	}
	if a.Extra[extraRebanned] != "" {
		res += "（对方原本已封禁，Discord 对已封禁的人不会删消息，所以先解封再带删消息重封了一次）"
	}
	res += warnNote
	if prior != "" {
		res += "\n" + prior
	}
	if len(failed) > 0 {
		res += "；同步失败：" + strings.Join(failed, "；")
	}
	if stillBanned {
		res += "；" + stillBannedNote
		// 留痕卡不进 日志频道，这里单独发一行，和原来执行失败时的提示一样看得到
		rt.AuditResult(a, a.Extra["approver"], stillBannedNote+"\nDiscord 返回："+a.Extra[extraUnbanFailed])
	}
	return res, nil
}

func applyOne(ctx context.Context, rt *core.Runtime, a *core.Action, gid, uid string, opt discordgo.RequestOption) error {
	c := discordgo.WithContext(ctx)
	switch a.Kind {
	case "timeout":
		now := time.Now()
		end := now.Add(a.Duration)
		// 对方已经有更长的禁言时不覆盖：DC 的禁言只有一个结束时间，直接设会把长的顶成短的。
		if m, err := rt.Member(ctx, gid, uid); err == nil && m != nil && m.CommunicationDisabledUntil != nil && m.CommunicationDisabledUntil.After(end) {
			if a.Extra == nil {
				a.Extra = map[string]string{}
			}
			a.Extra[extraKeptUntil] = strconv.FormatInt(m.CommunicationDisabledUntil.Unix(), 10)
			return nil
		}
		// 超过 28 天的只超时到 now+28 天，处罚记录存完整到期时间，到期前由 renew.go 续
		until := dcTimeoutUntil(end, now)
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
		if days > 0 {
			return banDeletingMessages(ctx, rt, a, gid, uid, days, opt)
		}
		return banCreate(rt, gid, uid, days, c, opt)
	case "unban":
		return rt.S.GuildBanDelete(gid, uid, c, opt)
	case "kick":
		days, _ := strconv.Atoi(a.Extra["delete_days"])
		// 要同步的服务器只踢、不走「封禁删消息再解封」：封禁、解封有联动，两边同时做会互相重复
		if days <= 0 || gid != a.GuildID {
			return rt.S.GuildMemberDeleteWithReason(gid, uid, a.Reason, c, opt)
		}
		// Discord 的踢出不能删消息：封禁（带删消息）后马上解封，效果是移出服务器并清掉最近的消息。
		delete(a.Extra, extraUnbanFailed)
		if err := banCreate(rt, gid, uid, days, c, opt); err != nil {
			return err
		}
		err := rt.S.GuildBanDelete(gid, uid, c, opt)
		if err != nil {
			// 解封没成功先等一下再试一次（多半是 Discord 一时出错）
			select {
			case <-ctx.Done():
			case <-time.After(unbanRetryWait):
				err = rt.S.GuildBanDelete(gid, uid, c, opt)
			}
		}
		if err != nil {
			// 还是不行：人已经移出、消息已经删了，这次处罚算做了，不能当成整体失败（否则没有记录、没有留痕卡）。
			// 记下来，由 Execute 照常写记录、发留痕卡，并在记录、卡片、回执、日志频道里写明对方还封着。
			if a.Extra == nil {
				a.Extra = map[string]string{}
			}
			a.Extra[extraUnbanFailed] = core.ExplainError(err)
		}
		return nil
	}
	return fmt.Errorf("不认识的处罚 %s", a.Kind)
}

// banCreate 封禁，days>0 时顺便删最近 days 天的消息。
// 不用 discordgo 的 GuildBanCreateWithReason：它把天数放在已废弃的查询参数 delete_message_days 里，
// 这里按现行接口放进请求体 delete_message_seconds（和批量封禁一样）。理由走 opt 里的审计日志头。
func banCreate(rt *core.Runtime, gid, uid string, days int, opts ...discordgo.RequestOption) error {
	var body any
	if days > 0 {
		if days > 7 {
			days = 7
		}
		body = map[string]any{"delete_message_seconds": days * 86400}
	}
	_, err := rt.S.RequestWithBucketID("PUT", discordgo.EndpointGuildBan(gid, uid), body, discordgo.EndpointGuildBan(gid, ""), opts...)
	return err
}

// banDeletingMessages 封禁并删最近 days 天的消息。
// 对方已被封禁时，Discord 再封一次什么都不做，也不会删消息，所以先解封、再带删消息重封。
// 重封失败会再试，最后还不行就不带删消息封回去，保证人不会因此被放出来。
func banDeletingMessages(ctx context.Context, rt *core.Runtime, a *core.Action, gid, uid string, days int, opt discordgo.RequestOption) error {
	c := discordgo.WithContext(ctx)
	if _, err := rt.S.GuildBan(gid, uid, c); err != nil {
		// 查不到封禁（10026 Unknown Ban）是平常情况；别的错误也照常封，最多就是旧问题
		return banCreate(rt, gid, uid, days, c, opt)
	}
	if err := rt.S.GuildBanDelete(gid, uid, c, opt); err != nil {
		return fmt.Errorf("对方已经封着，要先解封才能删消息，但解封没成功：%w", err)
	}
	err := banCreate(rt, gid, uid, days, c, opt)
	if err != nil {
		select {
		case <-ctx.Done():
		case <-time.After(unbanRetryWait):
		}
		err = banCreate(rt, gid, uid, days, discordgo.WithContext(context.WithoutCancel(ctx)), opt)
	}
	if err != nil {
		// 删消息的封禁一直不成：至少不带删消息封回去（不跟 ctx，免得超时把人放走）
		if err2 := banCreate(rt, gid, uid, 0, discordgo.WithContext(context.WithoutCancel(ctx)), opt); err2 != nil {
			return fmt.Errorf("先解封再重封时重封失败，对方现在没被封，请马上手动封禁：%w", err2)
		}
		return fmt.Errorf("对方原本已封禁；带删消息重封失败，已按原样封回，消息没删：%w", err)
	}
	if a.Extra == nil {
		a.Extra = map[string]string{}
	}
	a.Extra[extraRebanned] = "1"
	return nil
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

// 一起撤销：同一次处罚写下的禁言和附加警告一次撤掉，只发一次公示。
// 发起时 Extra[extraTogether]="1"；Request 时查出另一条，编号写进 Extra[extraAlso]（逗号分隔），执行时照这个撤。
const (
	extraTogether = "together"
	extraAlso     = "also"
)

// revokePair 和 p 同一次处罚写下的、还没撤销的另一半：禁言配附加警告、警告配禁言（同一个操作编号、同一个人）。
// aff 处罚本来就整组一起撤（affGroup），导入的历史记录不处理，这两种返回 nil。
func revokePair(ctx context.Context, rt *core.Runtime, p *store.Punishment) []*store.Punishment {
	if p == nil || p.ActionID == "" || store.IsHistorySource(p.Source) || !p.RevokedAt.IsZero() || (p.Kind != "timeout" && p.Kind != "warn") {
		return nil
	}
	list, err := rt.Store.PunishmentsByAction(ctx, p.ActionID)
	if err != nil {
		rt.Log.Warn("查同一操作的处罚记录失败", "err", err)
		return nil
	}
	var out []*store.Punishment
	for _, q := range list {
		if q.Kind == kindAffMark {
			return nil
		}
		if q.ID != p.ID && q.UserID == p.UserID && q.RevokedAt.IsZero() && !store.IsHistorySource(q.Source) &&
			(q.Kind == "timeout" || q.Kind == "warn") && q.Kind != p.Kind {
			out = append(out, q)
		}
	}
	return out
}

// alsoIDs 读出 Extra[extraAlso] 里一起撤的编号。
func alsoIDs(a *core.Action) []int64 {
	var out []int64
	for _, f := range strings.Split(a.Extra[extraAlso], ",") {
		if n, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

// loadAlso 读出一起撤的那几条，只认和主记录同一次处罚、同一个人、还没撤销的。
func loadAlso(ctx context.Context, rt *core.Runtime, a *core.Action, p *store.Punishment) []*store.Punishment {
	var out []*store.Punishment
	for _, id := range alsoIDs(a) {
		q, err := rt.Store.GetPunishment(ctx, id)
		if err != nil || q == nil || q.ID == p.ID || q.ActionID != p.ActionID || q.UserID != p.UserID || !q.RevokedAt.IsZero() {
			continue
		}
		out = append(out, q)
	}
	return out
}

func (r revokeAction) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	p, err := r.load(ctx, rt, a)
	if err != nil {
		return policy.Request{}, err
	}
	if !p.RevokedAt.IsZero() {
		return policy.Request{}, fmt.Errorf("这条处罚已经撤销过了")
	}
	records := []*store.Punishment{p}
	if a.Extra[extraTogether] == "1" {
		pair := revokePair(ctx, rt, p)
		if len(pair) == 0 {
			return policy.Request{}, fmt.Errorf("处罚 %d 没有还没撤销的同一次禁言或警告，请用「撤销」单独撤这一条", p.ID)
		}
		ids := make([]string, len(pair))
		for i, q := range pair {
			ids[i] = strconv.FormatInt(q.ID, 10)
		}
		a.Extra[extraAlso] = strings.Join(ids, ",")
		records = append(records, pair...)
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
	// 一起撤销时每一条都这样查，两条都有权限撤才能一起撤。
	seen := map[string]bool{}
	for _, q := range records {
		if q.ActorID == actor.UserID || seen[q.ActorID] {
			continue
		}
		seen[q.ActorID] = true
		orig, err := rt.Subject(ctx, a.GuildID, q.ActorID)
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
		for _, q := range loadAlso(context.Background(), rt, a, p) {
			lines = append(lines, fmt.Sprintf("一起撤销：处罚编号 %d（同一次处罚的%s，执行人 <@%s>）", q.ID, verb(q.Kind), q.ActorID))
		}
	}
	lines = append(lines, "撤销理由："+a.Reason)
	return lines
}

func (r revokeAction) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	p, err := r.load(ctx, rt, a)
	if err != nil {
		return "", err
	}
	// 一起撤销的另一半（同一次处罚的禁言 / 附加警告），先读出来，主记录撤了也还认
	together := loadAlso(ctx, rt, a, p)
	if err := rt.Store.RevokePunishment(ctx, p.ID, a.ActorID, a.Reason); err != nil {
		return "", fmt.Errorf("这条处罚已经撤销过了")
	}
	scope, notes := undoPunishment(ctx, rt, a, p)
	revoked := []*store.Punishment{p}
	// 一起撤销的那几条：照单独撤销一样解除效果，公示合成一条
	for _, q := range together {
		if err := rt.Store.RevokePunishment(ctx, q.ID, a.ActorID, a.Reason); err != nil {
			notes = append(notes, fmt.Sprintf("处罚 %d 已经撤销过了", q.ID))
			continue
		}
		s, n := undoPunishment(ctx, rt, a, q)
		scope = mergeScope(scope, s)
		notes = append(notes, n...)
		revoked = append(revoked, q)
	}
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
	n := Announcement{Kind: "revoke", UserID: p.UserID, ActorID: a.ActorID, ApproverID: a.Extra["approver"],
		Reason: a.Reason, Scope: guildNames(rt, scope), OrigKind: p.Kind, OrigID: p.ID, AvatarURL: avatarURL(rt, p.UserID)}
	quiet := p.Quiet
	for _, q := range revoked[1:] {
		n.Also = append(n.Also, OrigRef{Kind: q.Kind, ID: q.ID})
		quiet = quiet && q.Quiet
	}
	if !quiet { // 不公示的处罚，撤销也不公开发
		announceEach(rt, p, "announce", PublicEmbed(n))
	}
	ln := n
	ln.ChannelID, ln.ActionID, ln.Quiet, ln.Detail = a.ChannelID, a.ID, quiet, a.Extra["detail"]
	announceEach(rt, p, "log", LogEmbed(ln))
	rt.DM(p.UserID, revokeDM(guildDisplayName(rt, p.GuildID), revoked))
	res := "已撤销处罚 " + revokedList(revoked)
	if len(also) > 0 {
		res += "（同一次 aff 处罚的 " + strings.Join(also, "、") + " 一起撤销了）"
	}
	if len(notes) > 0 {
		res += "；部分服务器没撤成功：" + strings.Join(notes, "；")
	}
	return res, nil
}

// announceEach 撤销的公示、留痕发到当初发处罚公示的每个服务器（卡区发起的处罚也公示在主服）。没配频道的服务器跳过。
func announceEach(rt *core.Runtime, p *store.Punishment, key string, e *discordgo.MessageEmbed) {
	for _, gid := range guildsFor(rt, &core.Action{Kind: p.Kind, GuildID: p.GuildID}) {
		rt.Announce(gid, key, e)
	}
}

// revokedList 「12（禁言）和 13（警告）」，只有一条时就是「12」。
func revokedList(list []*store.Punishment) string {
	if len(list) == 1 {
		return strconv.FormatInt(list[0].ID, 10)
	}
	parts := make([]string, len(list))
	for i, q := range list {
		parts[i] = fmt.Sprintf("%d（%s）", q.ID, verb(q.Kind))
	}
	return strings.Join(parts, "和")
}

// revokeDM 撤销后私信对象的话，一起撤销的写在一条里。
func revokeDM(guild string, list []*store.Punishment) string {
	if len(list) == 1 {
		p := list[0]
		return fmt.Sprintf("**🔓 撤销处罚**\n您在 **%s** 的处罚（编号 %d，%s）已撤销。", guild, p.ID, verb(p.Kind))
	}
	return fmt.Sprintf("**🔓 撤销处罚**\n您在 **%s** 的处罚（编号 %s）已一起撤销。", guild, revokedList(list))
}

// mergeScope 合并两条处罚的撤销范围（去重，保持先后）。
func mergeScope(a, b []string) []string {
	for _, g := range b {
		if !slices.Contains(a, g) {
			a = append(a, g)
		}
	}
	return a
}

// undoPunishment 在各服务器上解除一条处罚的效果（禁言解除、封禁解封、警告摘身份组；aff 记次没有效果要解除）。
// 返回解除成功的服务器和失败说明。
func undoPunishment(ctx context.Context, rt *core.Runtime, a *core.Action, p *store.Punishment) (scope, notes []string) {
	// 早就到期、解除了的禁言和警告：只作废记录。对方现在身上的是别的处罚，不能一起解掉。
	if over(p, time.Now()) {
		return guildsFor(rt, &core.Action{Kind: p.Kind, GuildID: p.GuildID}), nil
	}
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
	// 撤销一条禁言时，这个人还有别的没结束的禁言（比如超过 28 天、要续超时的长禁言）：DC 超时改成按那条，不整个取消，
	// 不然 DC 上的超时没了，续期也不会再续（续期不跟「被取消的超时」抢）。
	var keepUntil time.Time
	if p.Kind == "timeout" {
		now := time.Now()
		if end := otherTimeoutEnd(ctx, rt, p, now); !end.IsZero() {
			keepUntil = dcTimeoutUntil(end, now)
		}
	}
	for _, gid := range guildsFor(rt, undo) {
		var err error
		switch {
		case p.Kind == "warn":
			err = removeWarnRole(ctx, rt, gid, p)
		case !keepUntil.IsZero():
			err = rt.S.GuildMemberTimeout(gid, p.UserID, &keepUntil, discordgo.WithContext(ctx), auditReason(undo))
		default:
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

// over 这条禁言或警告是不是已经结束了（到期，或提前解除过）。
// 警告只看解除过没有：刚到期、身份组还没摘的，撤销时照样要去摘（removeWarnRole 会看还有没有别的有效警告）。
func over(p *store.Punishment, now time.Time) bool {
	if !p.LiftedAt.IsZero() {
		return p.Kind == "timeout" || p.Kind == "warn"
	}
	return p.Kind == "timeout" && !p.ExpiresAt.IsZero() && !p.ExpiresAt.After(now)
}

// otherTimeoutEnd 这个人除 p 以外还没结束的禁言记录里最晚的到期时间（没有返回零值），不算导入的历史记录。
func otherTimeoutEnd(ctx context.Context, rt *core.Runtime, p *store.Punishment, now time.Time) time.Time {
	var end time.Time
	list, err := rt.Store.ListPunishments(ctx, p.UserID, 50)
	if err != nil {
		return end
	}
	for _, q := range list {
		if q.ID != p.ID && q.Kind == "timeout" && q.RevokedAt.IsZero() && q.LiftedAt.IsZero() &&
			!store.IsHistorySource(q.Source) && q.ExpiresAt.After(end) && q.ExpiresAt.After(now) {
			end = q.ExpiresAt
		}
	}
	return end
}

func removeWarnRole(ctx context.Context, rt *core.Runtime, gid string, p *store.Punishment) error {
	g := rt.Cfg.Guild(gid)
	if g == nil || g.Roles["warned"] == "" {
		return nil
	}
	// 还有别的有效警告就不摘。警告两边同步，另一个服务器发的也算
	for _, from := range warnGuilds(rt, gid) {
		if other, err := rt.Store.ActiveWarning(ctx, from, p.UserID, p.ID, time.Now()); err != nil || other {
			return err
		}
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

// ProxyHistory 给别的模块用的查记录，和 /查记录 列的一样，权限由调用方先查。
// quiet 为 false 时去掉不公示的，hidden 是去掉了几条。
func ProxyHistory(ctx context.Context, rt *core.Runtime, uid string, quiet bool) (text string, hidden int, err error) {
	list, err := rt.Store.ListPunishments(ctx, uid, 20)
	if err != nil {
		return "", 0, err
	}
	if !quiet {
		n := len(list)
		list = slices.DeleteFunc(list, func(p *store.Punishment) bool { return p.Quiet })
		hidden = n - len(list)
	}
	return FormatHistory(uid, list, time.Now()), hidden, nil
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

// ---- 警告到期自动摘身份组、长禁言续超时 ----

// Start 每 5 分钟摘到期警告的身份组；每小时续一次超过 28 天的长禁言（renew.go）；成员重新加入时补上没到期的警告身份组和长禁言的超时；
// 手动、别的 bot 做的禁言在各服务器间互通（mirror.go）。
func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	removeAdd := core.On(rt, "punish:成员加入", func(_ *discordgo.Session, ev *discordgo.GuildMemberAdd) {
		rt.Go("punish:成员加入", func() { onRejoin(ctx, rt, ev) })
	})
	defer removeAdd()
	rt.Go("punish:禁言互通", func() { mirrorTimeouts(ctx, rt) }) // 手动、别的 bot 做的禁言（mirror.go）
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	r := time.NewTicker(renewEvery)
	defer r.Stop()
	expireWarnings(ctx, rt)
	renewTimeouts(ctx, rt)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			expireWarnings(ctx, rt)
		case <-r.C:
			renewTimeouts(ctx, rt)
		}
	}
}

// warnLiftRetry 警告到期后摘身份组失败，最多重试多久。
const warnLiftRetry = 24 * time.Hour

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
		var failed error
		for _, gid := range gids {
			if err := removeWarnRole(ctx, rt, gid, p); err != nil && !core.IsNotFound(err) {
				rt.Log.Warn("摘警告身份组失败", "punishment", p.ID, "guild", gid, "err", err)
				failed = err
			}
		}
		if failed != nil {
			// 不标记已解除，下一轮（5 分钟后）再试；否则另一边的警告组会一直留着
			if time.Since(p.ExpiresAt) < warnLiftRetry {
				continue
			}
			rt.Audit(p.GuildID, fmt.Sprintf("⚠️ 警告 %d 到期后一直摘不掉 <@%s> 的警告身份组，不再重试，请手动摘。错误：%s", p.ID, p.UserID, core.ExplainError(failed)))
		}
		_ = rt.Store.MarkLifted(ctx, p.ID)
		_ = rt.Store.Log(ctx, p.ActionID, "", "warn_expired", map[string]any{"punishment": p.ID, "user": p.UserID})
	}
}

// extraKeptUntil 禁言时对方已有更长的 DC 禁言，记下保留的结束时间（Unix 秒），只用于回执。
const extraKeptUntil = "kept_until"

// extraUnbanFailed 「踢出并删消息」封禁后解封没成功（重试过一次）：记下 Discord 返回的错误。
// 有它说明人已移出、消息已删，但对方还在封禁列表里。
const extraUnbanFailed = "unban_failed"

// extraRebanned 「封禁+删消息」时对方原本已封禁，先解封再带删消息重封过（为了让 Discord 真的删消息）。
const extraRebanned = "rebanned"

// unbanRetryWait 「踢出并删消息」解封没成功时，等多久再试一次。
var unbanRetryWait = 2 * time.Second

const (
	// stillBannedNote 写在回执、留痕卡（额外说明）、日志频道里。
	stillBannedNote = "⚠️ 人已移出、消息已删，但解封没成功：对方现在仍是封禁状态，需要用 /解封（或 /查记录 的「按 ID 解封」）放开"
	// stillBannedRecordNote 接在处罚记录的理由后面，查记录时看得到。
	stillBannedRecordNote = "〔踢出并删消息时解封没成功，对方仍是封禁状态，要用 /解封 放开〕"
)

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
