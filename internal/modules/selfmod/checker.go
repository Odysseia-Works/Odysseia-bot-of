package selfmod

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 每 30 秒数一次所有进行中投票的反应（目标消息 + 投票公告，同一人只算一次，不算 bot 和黑名单），
// 到门槛就执行，到时间就结算。执行都走 rt.RunApproved：
// 投票通过就当作批准，再用发起人现在的身份组过一遍能力表（含暂停开关、频道范围、排位）。

func rulesOf(rt *core.Runtime) rules {
	if t := rt.Cfg.SelfMod.Test; t != nil {
		return rules{Test: t.Threshold, Duration: t.VoteDuration.D()}
	}
	return rules{}
}

func (m *Module) checkLoop(ctx context.Context, rt *core.Runtime) {
	t := time.NewTicker(checkInterval)
	defer t.Stop()
	for {
		if !rt.Paused(ctx) {
			m.checkVotes(ctx, rt)
		}
		liftDue(ctx, rt)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// liftDue 到期解禁。解禁是恢复原状，暂停时也照做（和到期摘警告一样）。
func liftDue(ctx context.Context, rt *core.Runtime) {
	now := time.Now()
	list, err := storeOf(rt).dueMutes(ctx, now)
	if err != nil {
		rt.Log.Warn("查到期的搬石公投禁言失败", "err", err)
		return
	}
	for _, mu := range list {
		if err := liftMute(ctx, rt, mu, now); err != nil {
			rt.Log.Warn("搬石公投解禁失败", "vote", mu.VoteID, "err", core.ExplainError(err))
		}
	}
}

func (m *Module) checkVotes(ctx context.Context, rt *core.Runtime) {
	st := storeOf(rt)
	votes, err := st.activeVotes(ctx)
	if err != nil {
		rt.Log.Warn("查进行中的搬石公投失败", "err", err)
		return
	}
	for _, v := range votes {
		if ctx.Err() != nil {
			return
		}
		m.checkOne(ctx, rt, v)
	}
}

// reactors 一条消息上投票表情的反应者（不含 bot）。消息不存在返回 exists=false。
func reactors(ctx context.Context, rt *core.Runtime, channelID, messageID, typ string, into map[string]bool) (exists bool, err error) {
	msg, err := rt.S.ChannelMessage(channelID, messageID, discordgo.WithContext(ctx))
	if err != nil {
		if core.IsNotFound(err) {
			return false, nil
		}
		return true, err
	}
	want := emojisFor(typ)
	for _, r := range msg.Reactions {
		if r.Emoji == nil || r.Emoji.ID != "" || !contains(want, r.Emoji.Name) {
			continue
		}
		after := ""
		for page := 0; page < 50; page++ {
			users, err := rt.S.MessageReactions(channelID, messageID, r.Emoji.Name, 100, "", after, discordgo.WithContext(ctx))
			if err != nil {
				return true, err
			}
			for _, u := range users {
				if !u.Bot {
					into[u.ID] = true
				}
			}
			if len(users) < 100 {
				break
			}
			after = users[len(users)-1].ID
		}
	}
	return true, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// countVotes 去重后的票数（排除黑名单、被投票的本人和没有计票资格的人）。目标消息查不到时只数公告。
func countVotes(ctx context.Context, rt *core.Runtime, v *Vote, now time.Time) (int, bool, error) {
	users := map[string]bool{}
	exists, err := reactors(ctx, rt, v.TargetChannelID, v.TargetMessageID, v.Type, users)
	if err != nil {
		return 0, true, err
	}
	if v.AnnMessageID != "" {
		if _, err := reactors(ctx, rt, v.AnnChannelID, v.AnnMessageID, v.Type, users); err != nil {
			return 0, exists, err
		}
	}
	return filterVoters(ctx, rt, v, users, now), exists, nil
}

// filterVoters 去掉黑名单里的人、被投票的本人，以及没有计票资格（已验证、入服天数）的人，返回票数。
func filterVoters(ctx context.Context, rt *core.Runtime, v *Vote, users map[string]bool, now time.Time) int {
	list, _ := storeOf(rt).blacklist(ctx, v.GuildID)
	for _, e := range list {
		if e.activeAt(now) {
			delete(users, e.UserID)
		}
	}
	return rt.FilterVoters(ctx, v.GuildID, users, v.TargetUserID)
}

func (m *Module) checkOne(ctx context.Context, rt *core.Runtime, v *Vote) {
	st := storeOf(rt)
	r := rulesOf(rt)
	now := time.Now()
	count, exists, err := countVotes(ctx, rt, v, now)
	if err != nil {
		rt.Log.Warn("数搬石公投的票失败，下次再试", "vote", v.ID, "err", core.ExplainError(err))
		return
	}
	changed := count != v.Count
	v.Count, v.TargetExists = count, exists && v.TargetExists
	if changed && v.Type == typeMute {
		m.editAnnouncement(rt, v, nil, r.liveMuteDesc(v, now))
	}
	p := r.decide(v, count, exists, now)
	if p.EarlyDelete {
		out, _ := runDelete(ctx, rt, v, kindMute)
		if out.Deleted || out.Already {
			v.EarlyDeleted, v.MsgDeleted, v.MsgArchived = true, true, out.Archived
			v.TargetExists = false
		}
	}
	switch p.Kind {
	case stepTargetGone:
		v.Status, v.Reason = statusCompleted, "target_message_deleted"
		m.editAnnouncement(rt, v, goneEmbed(v, now), "")
	case stepExecute:
		if v.Type == typeDelete {
			m.execDeleteVote(ctx, rt, v, now)
		} else {
			m.execMuteVote(ctx, rt, v, p, now)
		}
	case stepExpire:
		m.expire(ctx, rt, v, p, now)
	}
	if err := st.saveVote(ctx, v); err != nil {
		rt.Log.Warn("保存搬石公投失败", "vote", v.ID, "err", err)
	}
}

// baseAction 投票通过后要执行的操作：发起人＝投票的发起人，频道＝目标消息所在频道。
func baseAction(v *Vote, kind, op string) *core.Action {
	return &core.Action{
		Kind: kind, GuildID: v.GuildID, ChannelID: v.TargetChannelID, ActorID: v.InitiatorID,
		Targets: []string{v.TargetUserID}, Ref: v.URL(),
		Reason: fmt.Sprintf("搬石公投（%s）通过，%d 票", actionName(v.Type), v.Count),
		Extra:  map[string]string{"op": op, "vote": v.ID, "detail": "投票通过即批准"},
	}
}

// runDelete 删除并归档目标消息。kind 是投票对应的动作（禁言投票里的删消息也按禁言的权限算）。
func runDelete(ctx context.Context, rt *core.Runtime, v *Vote, kind string) (deleteOutcome, string) {
	if !v.TargetExists {
		return deleteOutcome{Tried: true, Already: true}, ""
	}
	a := baseAction(v, kind, opDelete)
	ok, msg := rt.RunApproved(ctx, a, "")
	out := deleteOutcome{Tried: true, Deleted: a.Extra["deleted"] == "1", Already: a.Extra["already"] == "1", Archived: a.Extra["archived"] == "1"}
	if !ok {
		return out, msg
	}
	return out, ""
}

func (m *Module) execDeleteVote(ctx context.Context, rt *core.Runtime, v *Vote, now time.Time) {
	a := baseAction(v, kindDelete, opDelete)
	ok, msg := rt.RunApproved(ctx, a, "")
	switch {
	case ok:
		v.Status, v.Executed = statusCompleted, a.Extra["deleted"] == "1"
		v.MsgDeleted, v.MsgArchived = true, a.Extra["archived"] == "1"
		if a.Extra["already"] == "1" {
			v.Reason = "target_message_already_deleted"
			return
		}
		m.notify(rt, v, deletedEmbed(v, v.MsgArchived, now), false)
	case a.Extra["protected"] == "1":
		v.Status, v.Reason = statusFailed, protectedText
	default:
		v.Status, v.Reason = statusFailed, msg
		m.notify(rt, v, failEmbed(v.Type, msg, now), false)
	}
}

func (m *Module) execMuteVote(ctx context.Context, rt *core.Runtime, v *Vote, p plan, now time.Time) {
	first := v.MutedMinutes == 0
	end := muteEnd(v.Type, v.MuteEndAt, now, p.MuteTotal, p.MuteAdd)
	if !m.applyMute(ctx, rt, v, p.MuteTotal, end, now) {
		return
	}
	status := ""
	if first {
		if v.Type == typeSerious {
			if err := storeOf(rt).addSerious(ctx, v.ID, v.GuildID, v.TargetUserID, now); err != nil {
				rt.Log.Warn("记严肃禁言次数失败", "vote", v.ID, "err", err)
			}
		}
		existed := v.TargetExists
		if !v.MsgDeleted {
			out, errText := runDelete(ctx, rt, v, kindMute)
			v.MsgDeleted = out.Deleted || out.Already
			v.MsgArchived = out.Archived
			if v.MsgDeleted {
				v.TargetExists = false
			}
			status = msgStatusText(existed, out, errText)
		} else {
			status = "✅ 消息已被删除"
		}
	} else {
		status = statusOf(v)
	}
	m.notify(rt, v, mutedEmbed(v, status, now), !first)
}

// applyMute 禁言到 end，记录总时长。失败时把投票标成失败并发通知。
func (m *Module) applyMute(ctx context.Context, rt *core.Runtime, v *Vote, total int, end, now time.Time) bool {
	a := baseAction(v, kindMute, opMute)
	a.Duration = time.Duration(total) * time.Minute
	a.Extra["until"] = strconv.FormatInt(end.Unix(), 10)
	ok, msg := rt.RunApproved(ctx, a, "")
	if !ok {
		v.Status, v.Reason = statusFailed, msg
		m.notify(rt, v, failEmbed(v.Type, msg, now), false)
		return false
	}
	v.Executed = true
	v.MutedMinutes, v.LastTargetTotal, v.MuteEndAt = total, total, end
	if pc := a.Extra["perm_channel"]; pc != "" {
		v.MuteChannelID = pc
	}
	return true
}

func (m *Module) expire(ctx context.Context, rt *core.Runtime, v *Vote, p plan, now time.Time) {
	r := rulesOf(rt)
	th := r.threshold(v, now)
	var del deleteOutcome
	var j *jump
	if v.Type != typeDelete && p.Reached && v.Executed { // 没执行过禁言的不单独删消息
		if p.Jump != nil {
			end := muteEnd(typeSerious, v.MuteEndAt, now, p.Jump.Total, p.Jump.Add)
			if m.applyMute(ctx, rt, v, p.Jump.Total, end, now) {
				j = p.Jump
				v.JumpMultiplier = p.Jump.Multiplier
				m.notify(rt, v, mutedEmbed(v, statusOf(v), now), true)
			}
		}
		if v.MsgDeleted {
			del = deleteOutcome{Tried: true, Already: true}
		} else {
			del, _ = runDelete(ctx, rt, v, kindMute)
			v.MsgDeleted, v.MsgArchived = del.Deleted || del.Already, del.Archived
		}
	}
	if v.Status == statusActive {
		v.Status = statusCompleted
	}
	m.editAnnouncement(rt, v, expiredEmbed(v, th, del, j, now), "")
}

// editAnnouncement 改投票公告：给了 embed 就整张换掉，给了 desc 就只换正文。
func (m *Module) editAnnouncement(rt *core.Runtime, v *Vote, e *discordgo.MessageEmbed, desc string) {
	if v.AnnMessageID == "" {
		return
	}
	if e == nil {
		msg, err := rt.S.ChannelMessage(v.AnnChannelID, v.AnnMessageID)
		if err != nil || len(msg.Embeds) == 0 {
			return
		}
		e = msg.Embeds[0]
		e.Description = desc
	}
	embeds := []*discordgo.MessageEmbed{e}
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: v.AnnChannelID, ID: v.AnnMessageID, Embeds: &embeds,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("改搬石公投公告失败", "vote", v.ID, "err", core.ExplainError(err))
	}
}

// notify 在发起投票的频道发执行通知；update 为真且发过通知时改原来那条（禁言追加时长）。
func (m *Module) notify(rt *core.Runtime, v *Vote, e *discordgo.MessageEmbed, update bool) {
	if update && v.PunishMessageID != "" {
		embeds := []*discordgo.MessageEmbed{e}
		if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: v.ChannelID, ID: v.PunishMessageID, Embeds: &embeds,
			AllowedMentions: &discordgo.MessageAllowedMentions{}}); err == nil {
			return
		}
	}
	msg, err := rt.S.ChannelMessageSendComplex(v.ChannelID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}, AllowedMentions: &discordgo.MessageAllowedMentions{}})
	if err != nil {
		rt.Log.Warn("发搬石公投通知失败", "vote", v.ID, "err", core.ExplainError(err))
		return
	}
	if v.Type != typeDelete {
		v.PunishMessageID = msg.ID
	}
}
