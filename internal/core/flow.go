package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// 按钮 custom_id 前缀
const (
	btnConfirm = "op:ok:"
	btnCancel  = "op:no:"
	btnApprove = "op:ap:"
	btnReject  = "op:rj:"
)

// evaluate 用发起人现在的身份组重新判断一次。
func (rt *Runtime) evaluate(ctx context.Context, h Handler, a *Action, actor policy.Subject) (policy.Decision, error) {
	req, err := h.Request(ctx, rt, a, actor)
	if err != nil {
		return policy.Decision{}, err
	}
	req.Action = a.Kind
	req.Actor = actor
	n, err := rt.Store.CountRecent(ctx, actor.UserID, a.Kind, time.Now().Add(-time.Hour))
	if err != nil {
		return policy.Decision{}, err
	}
	req.RecentCount = n
	if rt.Cfg.Approval.DailyTargets[a.Kind] > 0 {
		req.BatchSize = len(a.Targets)
		if rt.Cfg.IsSuper(actor.UserID) {
			req.NoDailyCap = true
		} else if req.RecentTargets, err = rt.Store.SumTargetsRecent(ctx, actor.UserID, a.Kind, time.Now().Add(-24*time.Hour), a.ID); err != nil {
			return policy.Decision{}, err
		}
	}
	if rt.Paused(ctx) && !rt.Cfg.IsSuper(actor.UserID) && a.Kind != "history" {
		return policy.Decision{Reason: "bot 已被暂停，现在不能做写操作"}, nil
	}
	d := rt.Policy.Check(req)
	if d.Allowed {
		escalate(rt.Cfg, a, &d)
	}
	if d.Allowed {
		if why := rt.botHierarchyProblem(a.GuildID, a.Kind, req); why != "" {
			return policy.Decision{Reason: why}, nil
		}
	}
	return d, nil
}

// ExtraWidePurge 冲水操作 Extra 里的键：会删到一个月以前的消息，要不要别的管理同意看 approval.escalate 的 purge_all_guild。
const ExtraWidePurge = "wide"

// escalateKey 这个操作是不是删了恢复不了的特殊情形（见 config.Approval.Escalate）。
// 哪个动作对哪种情形看 config.EscalateActions（启动时提醒漏写也用同一张表），这里只判断这一次算不算。
func escalateKey(a *Action) string {
	key := config.EscalateActions[a.Kind]
	switch key {
	case "ban_delete_messages", "ban_batch_delete_messages", "kick_delete_messages":
		if d := a.Extra["delete_days"]; d != "" && d != "0" {
			return key
		}
	case "purge_all_guild":
		if a.Extra[ExtraWidePurge] == "1" {
			return key
		}
	}
	return ""
}

// escalate 特殊情形改成要 n 位别的管理同意（能力表要的人数更多就照能力表）。
// 发起、确认、最后一票时都会重新算，所以三处结果一致。
func escalate(cfg *config.Config, a *Action, d *policy.Decision) {
	n, _ := cfg.Approval.EscalateNeed(escalateKey(a))
	if n <= 0 {
		return
	}
	if d.Approval == policy.Second && d.Rule.Approvals >= n {
		return
	}
	d.Approval = policy.Second
	d.Rule.Approvals = n
	if len(d.Approvers) == 0 {
		d.Approvers = cfg.Approval.Approvers
	}
}

// Propose 是所有斜杠命令、右键菜单的入口：查权限，然后直接执行或弹确认卡。
// i 必须是还没回应过的交互。Propose 会先回应「处理中」，之后都改这条回复。
func (rt *Runtime) Propose(ctx context.Context, i *discordgo.InteractionCreate, a *Action) {
	h, ok := HandlerFor(a.Kind)
	if !ok {
		rt.ReplyEphemeral(i, "这个功能还没做好。")
		return
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	// 先回应「处理中」，避免查权限（要实时查很多人）超过 Discord 的 3 秒时限。
	rt.Defer(i)
	say := func(text string) { rt.editReply(i.Interaction, text, nil, nil) }
	if a.ID == "" {
		a.ID = NewID()
	}
	a.ActorID = i.Member.User.ID
	a.GuildID = i.GuildID
	if a.ChannelID == "" {
		a.ChannelID = i.ChannelID
	}
	actor := SubjectOf(i.Member)

	d, err := rt.evaluate(ctx, h, a, actor)
	if err != nil {
		rt.Log.Error("权限检查出错", "kind", a.Kind, "err", err)
		say("出错了：" + err.Error())
		return
	}
	if !d.Allowed {
		_ = rt.Store.Log(ctx, a.ID, a.ActorID, "denied", map[string]any{"action": a, "reason": d.Reason})
		rt.AuditDenied(a, d.Reason)
		say("❌ " + d.Reason)
		return
	}
	a.Approval, a.Approvers = d.Approval, d.Approvers
	if d.Approval == policy.Second {
		a.Need = max(1, d.Rule.Approvals)
	}

	if d.Approval == policy.Direct {
		if err := rt.saveAction(ctx, a, store.StatusRunning, time.Time{}); err != nil {
			rt.editReply(i.Interaction, "出错了："+err.Error(), nil, nil)
			return
		}
		msg := rt.run(ctx, h, a, "")
		rt.editReply(i.Interaction, msg, nil, nil)
		return
	}

	exp := time.Now().Add(rt.Cfg.Approval.ConfirmTTL.D())
	if err := rt.saveAction(ctx, a, store.StatusPending, exp); err != nil {
		say("出错了：" + err.Error())
		return
	}
	_ = rt.Store.Log(ctx, a.ID, a.ActorID, "proposed", a)
	title := "请确认：" + config.ActionLabel(a.Kind)
	note := fmt.Sprintf("%s 内有效。", config.HumanDuration(rt.Cfg.Approval.ConfirmTTL.D()))
	if d.Approval == policy.Second {
		if a.Need > 1 {
			note += fmt.Sprintf("确认后还要 %d 位管理批准才会执行。", a.Need)
		} else {
			note += "确认后还要另一位管理批准才会执行。"
		}
	}
	embeds := []*discordgo.MessageEmbed{rt.card(title, h.Describe(rt, a), note, a, 0xF0A020)}
	bs := []discordgo.Button{{Label: "确认", Style: discordgo.DangerButton, CustomID: btnConfirm + a.ID}}
	if p := a.Extra[ExtraEditPrefix]; p != "" {
		// 面板发起的处罚：确认卡上带「改」，带着原内容重新弹表单（模块按 p+a.ID 处理）
		bs = append(bs, discordgo.Button{Label: "改", Style: discordgo.PrimaryButton, CustomID: p + a.ID})
	}
	bs = append(bs, discordgo.Button{Label: "取消", Style: discordgo.SecondaryButton, CustomID: btnCancel + a.ID})
	comps := buttons(bs...)
	empty := ""
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &empty, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("发确认卡失败", "err", err)
	}
}

// ExtraEditPrefix 写在 Action.Extra 里：确认卡上加一个「改」按钮，custom_id 是这个前缀加操作编号。
const ExtraEditPrefix = "edit_prefix"

// PendingAction 读一个还在等发起人确认的操作（「改」按钮用）。不是这个人的、已经处理过或过期的返回错误。
func (rt *Runtime) PendingAction(ctx context.Context, id, actorID string) (*Action, error) {
	a, row, err := rt.loadAction(ctx, id)
	if err != nil {
		return nil, errors.New("找不到这个操作")
	}
	if a.ActorID != actorID {
		return nil, errors.New("这张卡不是你的")
	}
	if row.Status != store.StatusPending || time.Now().After(row.ExpiresAt) {
		return nil, errors.New("这张卡已经失效了，请重新发起")
	}
	return a, nil
}

// CancelPending 把一个等确认的操作标成取消（改了内容重新提交时，旧的作废）。
func (rt *Runtime) CancelPending(ctx context.Context, id, why string) {
	if err := rt.Store.Transition(ctx, id, store.StatusPending, store.StatusCanceled, "", why, time.Time{}); err == nil {
		_ = rt.Store.Log(ctx, id, "", "canceled", why)
	}
}

func (rt *Runtime) saveAction(ctx context.Context, a *Action, status string, exp time.Time) error {
	payload, _ := json.Marshal(a)
	return rt.Store.InsertAction(ctx, store.ActionRow{
		ID: a.ID, GuildID: a.GuildID, ChannelID: a.ChannelID, ActorID: a.ActorID, Kind: a.Kind,
		Payload: payload, Status: status, ExpiresAt: exp,
	})
}

func (rt *Runtime) loadAction(ctx context.Context, id string) (*Action, *store.ActionRow, error) {
	row, err := rt.Store.GetAction(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	var a Action
	if err := json.Unmarshal(row.Payload, &a); err != nil {
		return nil, nil, err
	}
	return &a, row, nil
}

// HandleComponent 处理确认、取消、批准、驳回按钮。返回 false 表示不是这里的按钮。
func (rt *Runtime) HandleComponent(ctx context.Context, i *discordgo.InteractionCreate) bool {
	id := i.MessageComponentData().CustomID
	switch {
	case strings.HasPrefix(id, btnConfirm):
		rt.onConfirm(ctx, i, strings.TrimPrefix(id, btnConfirm))
	case strings.HasPrefix(id, btnCancel):
		rt.onCancel(ctx, i, strings.TrimPrefix(id, btnCancel))
	case strings.HasPrefix(id, btnApprove):
		rt.onApprove(ctx, i, strings.TrimPrefix(id, btnApprove), true)
	case strings.HasPrefix(id, btnReject):
		rt.onApprove(ctx, i, strings.TrimPrefix(id, btnReject), false)
	default:
		return false
	}
	return true
}

func clicker(i *discordgo.InteractionCreate) *discordgo.Member {
	if i.Member != nil && i.Member.User != nil {
		return i.Member
	}
	return nil
}

func (rt *Runtime) onCancel(ctx context.Context, i *discordgo.InteractionCreate, id string) {
	a, row, err := rt.loadAction(ctx, id)
	m := clicker(i)
	if err != nil || m == nil || m.User.ID != a.ActorID {
		rt.ReplyEphemeral(i, "这张卡不是你的。")
		return
	}
	if err := rt.Store.Transition(ctx, id, row.Status, store.StatusCanceled, "", "发起人取消", time.Time{}); err != nil {
		rt.updateMessage(i, "这个操作已经处理过了。", nil)
		return
	}
	_ = rt.Store.Log(ctx, id, a.ActorID, "canceled", nil)
	rt.updateMessage(i, "已取消。", nil)
}

func (rt *Runtime) onConfirm(ctx context.Context, i *discordgo.InteractionCreate, id string) {
	a, row, err := rt.loadAction(ctx, id)
	m := clicker(i)
	if err != nil || m == nil {
		rt.ReplyEphemeral(i, "找不到这个操作。")
		return
	}
	// 只有发起人本人能点确认
	if m.User.ID != a.ActorID {
		rt.ReplyEphemeral(i, "只有发起人本人能确认。")
		return
	}
	if row.Status != store.StatusPending || time.Now().After(row.ExpiresAt) {
		rt.updateMessage(i, "这张卡已经失效了，请重新发起。", nil)
		return
	}
	// 后面要实时查人，先回应，避免超过 3 秒
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
	h, _ := HandlerFor(a.Kind)
	// 用点按钮这一刻的身份组再查一次权限
	d, err := rt.evaluate(ctx, h, a, SubjectOf(m))
	if err != nil || !d.Allowed {
		reason := "出错了"
		if err != nil {
			reason += "：" + err.Error()
		} else {
			reason = d.Reason
		}
		_ = rt.Store.Transition(ctx, id, store.StatusPending, store.StatusCanceled, "", "确认时权限不足："+reason, time.Time{})
		_ = rt.Store.Log(ctx, id, a.ActorID, "denied_on_confirm", reason)
		rt.replaceReply(i, "❌ "+reason)
		return
	}

	if d.Approval == policy.Second {
		a.Approvers = d.Approvers
		exp := time.Now().Add(rt.Cfg.Approval.ApproveTTL.D())
		if err := rt.Store.Transition(ctx, id, store.StatusPending, store.StatusApproval, "", "", exp); err != nil {
			rt.replaceReply(i, "这个操作已经处理过了。")
			return
		}
		_ = rt.Store.Log(ctx, id, a.ActorID, "confirmed_wait_approval", nil)
		if err := rt.postApprovalCard(a, h); err != nil {
			// 卡没发出去就没人能批：作废并说清楚，不能还回「已提交」
			rt.Log.Error("发待批准卡失败", "action", id, "err", err)
			why := "待批准卡发不出去：" + ExplainError(err)
			_ = rt.Store.Transition(ctx, id, store.StatusApproval, store.StatusFailed, "", why, time.Time{})
			_ = rt.Store.Log(ctx, id, a.ActorID, "failed", why)
			rt.AuditResult(a, "", "❌ "+why)
			rt.replaceReply(i, "❌ 没有提交，"+why+"。请稍后重新发起，还是不行请联系超管。")
			return
		}
		who := "另一位管理"
		if a.Need > 1 {
			who = fmt.Sprintf("%d 位管理", a.Need)
		}
		rt.replaceReply(i, fmt.Sprintf("已提交，等%s批准（%s 内有效）。", who, config.HumanDuration(rt.Cfg.Approval.ApproveTTL.D())))
		return
	}

	if err := rt.Store.Transition(ctx, id, store.StatusPending, store.StatusRunning, "", "", time.Time{}); err != nil {
		rt.replaceReply(i, "这个操作已经处理过了。")
		return
	}
	msg := rt.run(ctx, h, a, "")
	empty := []discordgo.MessageComponent{}
	rt.editReply(i.Interaction, msg, &empty, &[]*discordgo.MessageEmbed{})
}

func (rt *Runtime) postApprovalCard(a *Action, h Handler) error {
	ch := rt.approvalChannel(a.GuildID)
	if ch == "" {
		return errors.New("没有配置审批频道（channels.approval）")
	}
	_, err := rt.S.ChannelMessageSendComplex(ch, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{rt.approvalCard(a, h, nil)},
		Components: buttons(
			discordgo.Button{Label: "批准", Style: discordgo.DangerButton, CustomID: btnApprove + a.ID},
			discordgo.Button{Label: "驳回", Style: discordgo.SecondaryButton, CustomID: btnReject + a.ID},
		),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	return err
}

// approvalChannel 待批准卡发到哪：发起的服务器自己的审批频道，没配就用主服的（卡区没有单独的审批频道）。
func (rt *Runtime) approvalChannel(guildID string) string {
	if ch := rt.ApprovalChannel(guildID); ch != "" {
		return ch
	}
	if g := rt.Cfg.PrimaryGuild(); g != nil {
		return rt.ApprovalChannel(g.ID)
	}
	return ""
}

// ApprovalChannel 这个服务器自己的审批频道：运行时换过就用换过的，否则用配置里的；没配返回空。
func (rt *Runtime) ApprovalChannel(guildID string) string {
	g := rt.Cfg.Guild(guildID)
	if g == nil || g.Channels["approval"] == "" {
		return ""
	}
	if ch, ok := rt.approvalMoved.Load(g.ID); ok {
		return ch.(string)
	}
	return g.Channels["approval"]
}

// MoveApproval 不改配置，运行时把审批频道换到另一个频道。已经发出去的卡留在原处，照样能点。
func (rt *Runtime) MoveApproval(guildID, channelID string) {
	rt.approvalMoved.Store(guildID, channelID)
}

// approvalCard 待批准卡。got 是目前已批准的人。
func (rt *Runtime) approvalCard(a *Action, h Handler, got []string) *discordgo.MessageEmbed {
	lines := append([]string{fmt.Sprintf("发起人：<@%s>", a.ActorID)}, h.Describe(rt, a)...)
	if g := rt.Cfg.Guild(a.GuildID); g != nil && !g.Primary {
		lines = append(lines, "服务器："+rt.Cfg.Name(g.ID)) // 分服的操作也发到主服审批频道，写明在哪执行
	}
	need := max(1, a.Need)
	note := "发起人自己不能批准。"
	if need > 1 {
		note = fmt.Sprintf("要 %d 位不同的管理批准才会执行，任何一位驳回就取消。发起人自己不能批准。", need)
		progress := fmt.Sprintf("已批准 %d/%d", len(got), need)
		if len(got) > 0 {
			progress += "：" + mentionUsers(got)
		}
		lines = append(lines, progress)
	}
	return rt.card("待批准："+config.ActionLabel(a.Kind), lines, note, a, 0xE04040)
}

func mentionUsers(ids []string) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "<@" + id + ">"
	}
	return strings.Join(out, " ")
}

func (rt *Runtime) onApprove(ctx context.Context, i *discordgo.InteractionCreate, id string, ok bool) {
	a, row, err := rt.loadAction(ctx, id)
	m := clicker(i)
	if err != nil || m == nil {
		rt.ReplyEphemeral(i, "找不到这个操作。")
		return
	}
	if row.Status != store.StatusApproval || time.Now().After(row.ExpiresAt) {
		rt.updateMessage(i, "这个操作已经处理过或已过期。", nil)
		return
	}
	h, _ := HandlerFor(a.Kind)
	// 批准人：用点按钮这一刻的身份组判断能不能批
	pre := policy.Decision{Approvers: a.Approvers}
	if why := rt.Policy.CanApprove(SubjectOf(m), a.ActorID, pre); why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return
	}
	// 后面要实时查人，先回应，避免超过 3 秒
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
	if !ok {
		if err := rt.Store.Transition(ctx, id, store.StatusApproval, store.StatusRejected, m.User.ID, "驳回", time.Time{}); err != nil {
			rt.followup(i, "这个操作已经处理过了。")
			return
		}
		_ = rt.Store.Log(ctx, id, m.User.ID, "rejected", nil)
		rt.finishApprovalCardEdit(i, a, h, fmt.Sprintf("❎ 已被 <@%s> 驳回。", m.User.ID))
		rt.DM(a.ActorID, fmt.Sprintf("你发起的「%s」被驳回了。操作编号 %s。", config.ActionLabel(a.Kind), a.ID))
		return
	}
	// 多人批准：先记下这一票，人数不够就只更新卡片
	approvers := []string{m.User.ID}
	if need := max(1, a.Need); need > 1 {
		got, err := rt.Store.AddApproval(ctx, id, m.User.ID)
		if errors.Is(err, store.ErrAlreadyApproved) {
			// 票数够了、但上次最后一步没走完（比如查人时 Discord 出错）：再点一次接着执行
			got, err = rt.Store.Approvals(ctx, id)
			if err == nil && len(got) < need {
				rt.followup(i, "你已经批准过了，等其他管理。")
				return
			}
		}
		if err != nil {
			rt.followup(i, "记录批准失败："+err.Error())
			return
		}
		_ = rt.Store.Log(ctx, id, m.User.ID, "approve_vote", map[string]any{"count": len(got), "need": need})
		if len(got) < need {
			embeds := []*discordgo.MessageEmbed{rt.approvalCard(a, h, got)}
			_, _ = rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Embeds: &embeds})
			rt.followup(i, fmt.Sprintf("已记下你的批准（%d/%d）。", len(got), need))
			return
		}
		approvers = got
		// 执行前重查前面每一位批准人：可能已经卸任。没资格的那一票作废，人数不够就继续等。
		var stale []string
		for _, u := range got {
			if u == m.User.ID {
				continue // 点按钮的人上面刚查过
			}
			// 查点按钮所在的服务器：批准人是在那里点的，分服发起的操作不能拿分服的身份组去判断
			s, err := rt.Subject(ctx, i.GuildID, u)
			if err != nil {
				rt.followup(i, "查批准人失败，请稍后再点："+ExplainError(err))
				return
			}
			if rt.Policy.CanApprove(s, a.ActorID, pre) != "" {
				stale = append(stale, u)
			}
		}
		if len(stale) > 0 {
			for _, u := range stale {
				if err := rt.Store.RemoveApproval(ctx, id, u); err != nil {
					rt.followup(i, "作废失效的批准失败："+err.Error())
					return
				}
			}
			_ = rt.Store.Log(ctx, id, m.User.ID, "approve_stale", stale)
			left, _ := rt.Store.Approvals(ctx, id)
			embeds := []*discordgo.MessageEmbed{rt.approvalCard(a, h, left)}
			_, _ = rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Embeds: &embeds})
			rt.followup(i, fmt.Sprintf("%s 现在已没有批准权限，他们的批准作废。已记下你的批准（%d/%d），等其他管理。", mentionUsers(stale), len(left), need))
			return
		}
	}
	// 发起人现在是否还有权限（可能已经卸任）
	actor, err := rt.Subject(ctx, a.GuildID, a.ActorID)
	if err != nil {
		rt.followup(i, "查发起人失败，请稍后再点一次「批准」："+ExplainError(err))
		return
	}
	d, err := rt.evaluate(ctx, h, a, actor)
	if err != nil {
		// 多半是 Discord 临时出错：不作废，已有的批准都留着
		rt.followup(i, "执行前检查没通过，操作还留着，可以稍后再点一次「批准」："+ExplainError(err))
		return
	}
	if !d.Allowed {
		reason := "发起人现在已没有这个权限"
		if d.Reason != "" {
			reason = d.Reason
		}
		_ = rt.Store.Transition(ctx, id, store.StatusApproval, store.StatusCanceled, m.User.ID, reason, time.Time{})
		rt.finishApprovalCardEdit(i, a, h, "❌ 不能执行："+reason)
		rt.DM(a.ActorID, fmt.Sprintf("你发起的「%s」批准时没能执行，已取消：%s。操作编号 %s。", config.ActionLabel(a.Kind), reason, a.ID))
		return
	}
	if err := rt.Store.Transition(ctx, id, store.StatusApproval, store.StatusRunning, m.User.ID, "", time.Time{}); err != nil {
		rt.followup(i, "这个操作已经处理过了。")
		return
	}
	_ = rt.Store.Log(ctx, id, m.User.ID, "approved", approvers)
	if a.Extra == nil {
		a.Extra = map[string]string{}
	}
	a.Extra["approver"] = m.User.ID
	if len(approvers) > 1 {
		a.Extra["approvers"] = strings.Join(approvers, ",")
	}
	msg := rt.run(ctx, h, a, m.User.ID)
	lines := append([]string{fmt.Sprintf("发起人：<@%s>", a.ActorID)}, h.Describe(rt, a)...)
	lines = append(lines, "批准人："+mentionUsers(approvers), msg)
	empty := []discordgo.MessageComponent{}
	_, _ = rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
		Embeds:     &[]*discordgo.MessageEmbed{rt.card("已批准："+config.ActionLabel(a.Kind), lines, "", a, 0x40A040)},
		Components: &empty,
	})
	rt.DM(a.ActorID, fmt.Sprintf("你发起的「%s」已由 %s 批准。%s", config.ActionLabel(a.Kind), mentionUsers(approvers), msg))
}

// run 执行并记录。状态必须已经是 running。
func (rt *Runtime) run(ctx context.Context, h Handler, a *Action, approver string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	res, err := h.Execute(ctx, rt, a)
	if err != nil {
		err = errors.New(ExplainError(err))
		_ = rt.Store.Transition(context.Background(), a.ID, store.StatusRunning, store.StatusFailed, approver, err.Error(), time.Time{})
		_ = rt.Store.Log(context.Background(), a.ID, a.ActorID, "failed", err.Error())
		rt.AuditResult(a, approver, "❌ 执行失败："+err.Error())
		return "❌ 执行失败：" + err.Error()
	}
	_ = rt.Store.Transition(context.Background(), a.ID, store.StatusRunning, store.StatusDone, approver, res, time.Time{})
	_ = rt.Store.Log(context.Background(), a.ID, a.ActorID, "done", map[string]any{"action": a, "result": res, "approver": approver})
	if !CardKinds[a.Kind] {
		rt.AuditResult(a, approver, "✅ "+res)
	}
	return "✅ " + res
}

// ---- 小工具 ----

func buttons(bs ...discordgo.Button) []discordgo.MessageComponent {
	row := discordgo.ActionsRow{}
	for _, b := range bs {
		row.Components = append(row.Components, b)
	}
	return []discordgo.MessageComponent{row}
}

func (rt *Runtime) card(title string, lines []string, note string, a *Action, color int) *discordgo.MessageEmbed {
	desc := strings.Join(lines, "\n")
	if note != "" {
		desc += "\n\n" + note
	}
	return &discordgo.MessageEmbed{
		Title:       title,
		Description: desc,
		Color:       color,
		Footer:      &discordgo.MessageEmbedFooter{Text: "操作编号 " + a.ID},
	}
}

// Defer 先给斜杠命令回一个只有发起人看得到的「处理中」，之后用 ReplyEphemeral 或
// Propose 接着改这条。要在任何查 Discord 的操作之前调用：交互只给 3 秒回应时间，
// 超时后令牌作废（Discord 报 10015 Unknown Webhook）。重复调用没有副作用。
func (rt *Runtime) Defer(i *discordgo.InteractionCreate) {
	if _, done := rt.deferred.LoadOrStore(i.ID, time.Now()); done {
		return
	}
	resp := &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral},
	}
	if i.Type == discordgo.InteractionModalSubmit && i.Message != nil {
		// 从面板上弹出的表单：之后直接改那张面板（面板原地变成确认卡）
		resp = &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate}
	}
	if err := rt.S.InteractionRespond(i.Interaction, resp); err != nil {
		rt.Log.Warn("回应「处理中」失败", "err", err)
	}
	// 交互令牌 15 分钟后作废，记录留着也没用
	time.AfterFunc(20*time.Minute, func() { rt.deferred.Delete(i.ID) })
}

// DeferEphemeral 和 Defer 一样，但一定另回一条只有自己看得到的「处理中」。
// 用于从公开消息（比如处罚留痕区记录上的按钮）弹出的表单：Defer 会把那条公开消息原地改掉。
func (rt *Runtime) DeferEphemeral(i *discordgo.InteractionCreate) {
	if _, done := rt.deferred.LoadOrStore(i.ID, time.Now()); done {
		return
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral},
	}); err != nil {
		rt.Log.Warn("回应「处理中」失败", "err", err)
	}
	time.AfterFunc(20*time.Minute, func() { rt.deferred.Delete(i.ID) })
}

func (rt *Runtime) ReplyEphemeral(i *discordgo.InteractionCreate, text string) {
	if _, ok := rt.deferred.Load(i.ID); ok {
		rt.editReply(i.Interaction, text, nil, nil)
		return
	}
	err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Content: text, Flags: discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{}},
	})
	if err != nil {
		// 已经回应过了就用补充消息
		_, _ = rt.S.FollowupMessageCreate(i.Interaction, false, &discordgo.WebhookParams{Content: text, Flags: discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{}})
	}
}

func (rt *Runtime) updateMessage(i *discordgo.InteractionCreate, text string, comps []discordgo.MessageComponent) {
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: text, Components: comps, Embeds: []*discordgo.MessageEmbed{}},
	})
}

func (rt *Runtime) editReply(in *discordgo.Interaction, text string, comps *[]discordgo.MessageComponent, embeds *[]*discordgo.MessageEmbed) {
	_, _ = rt.S.InteractionResponseEdit(in, &discordgo.WebhookEdit{Content: &text, Components: comps, Embeds: embeds,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
}

// ExpireLoop 定时把过期的卡标成过期。
func (rt *Runtime) ExpireLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			list, err := rt.Store.ExpireStale(ctx, time.Now())
			if err != nil {
				rt.Log.Warn("清理过期操作失败", "err", err)
			}
			for _, a := range list {
				_ = rt.Store.Log(ctx, a.ID, a.ActorID, "expired", nil)
				if a.Status == store.StatusApproval { // 只等本人确认的卡（10 分钟）过期不用提醒
					rt.DM(a.ActorID, fmt.Sprintf("你发起的「%s」在 %s 内没凑够批准，已过期，没有执行。还需要的话请重新发起。操作编号 %s。",
						config.ActionLabel(a.Kind), config.HumanDuration(rt.Cfg.Approval.ApproveTTL.D()), a.ID))
				}
			}
		}
	}
}

// CheckOnly 只查权限不执行，用于只读操作（比如查记录）。不允许时会直接回复发起人并返回 false。
func (rt *Runtime) CheckOnly(ctx context.Context, i *discordgo.InteractionCreate, a *Action) bool {
	h, ok := HandlerFor(a.Kind)
	if !ok || i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "这个功能还没做好。")
		return false
	}
	a.ActorID, a.GuildID = i.Member.User.ID, i.GuildID
	if a.ChannelID == "" {
		a.ChannelID = i.ChannelID
	}
	rt.Defer(i) // evaluate 要实时查成员，可能超过 3 秒
	d, err := rt.evaluate(ctx, h, a, SubjectOf(i.Member))
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return false
	}
	if !d.Allowed {
		rt.ReplyEphemeral(i, "❌ "+d.Reason)
		return false
	}
	_ = rt.Store.Log(ctx, a.ID, a.ActorID, "query", a)
	return true
}

// replaceReply 在已经 DeferredMessageUpdate 之后，把卡片换成一段文字。
func (rt *Runtime) replaceReply(i *discordgo.InteractionCreate, text string) {
	empty := []discordgo.MessageComponent{}
	rt.editReply(i.Interaction, text, &empty, &[]*discordgo.MessageEmbed{})
}

// followup 在已经回应过之后，单独给点按钮的人发一条只有他看得到的消息。
func (rt *Runtime) followup(i *discordgo.InteractionCreate, text string) {
	_, _ = rt.S.FollowupMessageCreate(i.Interaction, false, &discordgo.WebhookParams{Content: text, Flags: discordgo.MessageFlagsEphemeral,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
}

// ExtraNoNotice 写在 Action.Extra 里：处罚成功后不在发起频道发那句公开提示（公示区、留痕区照常）。
const ExtraNoNotice = "no_notice"

// CheckAction 用 a.ActorID 现在的身份组走一遍能力表，只查不做、不留日志。
// 返回的 Approval、Rule.Approvals 是照能力表和特殊情形算出来还要几位别的管理同意，由调用方自己拦。
func (rt *Runtime) CheckAction(ctx context.Context, a *Action) (policy.Decision, error) {
	h, ok := HandlerFor(a.Kind)
	if !ok {
		return policy.Decision{Reason: "这个功能还没做好"}, nil
	}
	actor, err := rt.Subject(ctx, a.GuildID, a.ActorID)
	if err != nil {
		return policy.Decision{}, err
	}
	return rt.evaluate(ctx, h, a, actor)
}

// RunApproved 执行一个已经在别处通过审核的操作（比如身份组申请投票够票），没有交互可回应。
// 用发起人（a.ActorID）现在的身份组再走一遍能力表（含暂停开关、任职规则、bot 身份组高度），
// 通过就记录并执行，不通过返回原因。审核本身代替确认卡，所以不看能力表里的 approval 级别。
// approver 是做出最终决定的人，写进记录和日志。返回是否执行成功和给人看的结果。
func (rt *Runtime) RunApproved(ctx context.Context, a *Action, approver string) (bool, string) {
	h, ok := HandlerFor(a.Kind)
	if !ok {
		return false, "这个功能还没做好"
	}
	if a.ID == "" {
		a.ID = NewID()
	}
	actor, err := rt.Subject(ctx, a.GuildID, a.ActorID)
	if err != nil {
		return false, "查成员失败：" + ExplainError(err)
	}
	d, err := rt.evaluate(ctx, h, a, actor)
	if err != nil {
		return false, err.Error()
	}
	if !d.Allowed {
		_ = rt.Store.Log(ctx, a.ID, a.ActorID, "denied", map[string]any{"action": a, "reason": d.Reason})
		rt.AuditDenied(a, d.Reason)
		return false, d.Reason
	}
	a.Approval = d.Approval
	if err := rt.saveAction(ctx, a, store.StatusRunning, time.Time{}); err != nil {
		return false, err.Error()
	}
	msg := rt.run(ctx, h, a, approver)
	ok = strings.HasPrefix(msg, "✅")
	msg = strings.TrimPrefix(strings.TrimPrefix(msg, "✅ "), "❌ ")
	return ok, msg
}

func (rt *Runtime) finishApprovalCardEdit(i *discordgo.InteractionCreate, a *Action, h Handler, result string) {
	lines := append([]string{fmt.Sprintf("发起人：<@%s>", a.ActorID)}, h.Describe(rt, a)...)
	lines = append(lines, result)
	empty := []discordgo.MessageComponent{}
	_, _ = rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
		Embeds:     &[]*discordgo.MessageEmbed{rt.card(config.ActionLabel(a.Kind), lines, "", a, 0x808080)},
		Components: &empty,
	})
}
