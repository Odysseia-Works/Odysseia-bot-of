package roles

// 发出去以后的时间限制（都按发放记录 role_grants 算，记录在 SQLite 里，重启不丢）：
//
//	expire_after  发放后到期自动摘组，私信本人、记日志。
//	term          任期轮换：每 ask_every 私信本人「留任 / 卸任」按钮，点卸任立即摘组并公示，不回复照旧留任；
//	              到 max 自动卸任、公示、私信说明可以重新申请。
//
// 起点：本 bot 发的用发放时间；从 TPB 导入、切换当天补登记的现任从导入那一刻（切换那天）算。
// bot 暂停时不处理，恢复后按时间补做（到点的事件不会丢：每次都按「现在」和起点重新算）。
// 同一组人很多时分批做：每轮最多 lifecycleBatch 件、每件之间停 lifecyclePace，免得撞 Discord 限速。
//
// 下一步该做什么（nextLifeStep）是纯函数，时钟由调用方传进来，方便测试。

import (
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

type lifeStep int

const (
	stepNone    lifeStep = iota
	stepAsk              // 私信问留任
	stepExpire           // 有效期到了，收回
	stepTermEnd          // 任期满了，卸任
)

func (s lifeStep) String() string {
	return [...]string{"none", "ask", "expire", "term_end"}[s]
}

// nextLifeStep 一条发放记录现在该做什么。start 是任期起点，lastAsk 是上一次问留任的时间（没问过是零值）。
//
// 问留任的时间点是 start + k*ask_every（k=1,2,…），不含到 max 那一刻（那时直接卸任）。
// 暂停期间错过的几次只补问一次：lastAsk 落在第 k 个时间点之后，就算第 k 次已经问过了。
func nextLifeStep(rule *config.RoleApply, start, lastAsk, now time.Time) lifeStep {
	if rule == nil || start.IsZero() {
		return stepNone
	}
	age := now.Sub(start)
	if rule.ExpireAfter > 0 && age >= rule.ExpireAfter.D() {
		return stepExpire
	}
	t := rule.Term
	if t == nil {
		return stepNone
	}
	if t.Max > 0 && age >= t.Max.D() {
		return stepTermEnd
	}
	if t.AskEvery <= 0 || age < t.AskEvery.D() {
		return stepNone
	}
	k := int64(age / t.AskEvery.D()) // 现在该问到第几次
	asked := int64(0)
	if !lastAsk.IsZero() && !lastAsk.Before(start) {
		asked = int64(lastAsk.Sub(start) / t.AskEvery.D())
	}
	if k > asked {
		return stepAsk
	}
	return stepNone
}

// lifeTask 是这一轮要做的一件事。
type lifeTask struct {
	Grant store.RoleGrant
	Step  lifeStep
}

// planLifecycle 按规则和发放记录排出这一轮要做的事：先收回（到期、任期满），再问留任；最多 limit 件。
func planLifecycle(rules map[string]config.RoleApply, grants []store.RoleGrant, now time.Time, limit int) []lifeTask {
	var ends, asks []lifeTask
	for _, g := range grants {
		r, ok := rules[g.RoleID]
		if !ok {
			continue
		}
		switch st := nextLifeStep(&r, g.GrantedAt, g.LastAskAt, now); st {
		case stepExpire, stepTermEnd:
			ends = append(ends, lifeTask{g, st})
		case stepAsk:
			asks = append(asks, lifeTask{g, st})
		}
	}
	out := append(ends, asks...)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// timedRoles 有到期或任期的组。
func timedRoles(rules map[string]config.RoleApply) []string {
	var out []string
	for id, r := range rules {
		if r.ExpireAfter > 0 || r.Term != nil {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

const (
	lifecycleEvery = time.Minute
	lifecycleBatch = 20
	lifecyclePace  = 1500 * time.Millisecond

	termKeep = "rt:k:" // 私信里的「留任」：rt:k:<发放记录编号>
	termQuit = "rt:q:" // 私信里的「卸任」：rt:q:<发放记录编号>
)

func lifecycleLoop(ctx context.Context, rt *core.Runtime) {
	t := time.NewTicker(lifecycleEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			runLifecycle(ctx, rt, time.Now())
		}
	}
}

// runLifecycle 跑一轮。暂停时什么都不做。
func runLifecycle(ctx context.Context, rt *core.Runtime, now time.Time) {
	defer func() {
		if r := recover(); r != nil {
			rt.Log.Error("到期 / 任期处理崩溃", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	g := rt.Cfg.PrimaryGuild()
	if g == nil || rt.Paused(ctx) {
		return
	}
	rules := rulesOf(rt)
	ids := slices.DeleteFunc(timedRoles(rules), func(id string) bool { return rt.IsHonor(ctx, id) }) // 荣誉组没有到期、任期
	if len(ids) == 0 {
		return
	}
	grants, err := rt.Store.GrantsOfRoles(ctx, g.ID, ids)
	if err != nil {
		rt.Log.Warn("查发放记录失败", "err", err)
		return
	}
	for n, task := range planLifecycle(rules, grants, now, lifecycleBatch) {
		if ctx.Err() != nil || rt.Paused(ctx) {
			return
		}
		if n > 0 {
			time.Sleep(lifecyclePace)
		}
		r := rules[task.Grant.RoleID]
		switch task.Step {
		case stepAsk:
			askTerm(ctx, rt, task.Grant, &r, now)
		case stepExpire:
			endGrant(ctx, rt, task.Grant, &r, noticeExpire, "expired", "")
		case stepTermEnd:
			endGrant(ctx, rt, task.Grant, &r, noticeTermEnd, "term_max", "任期满 "+config.HumanDuration(r.Term.Max.D()))
		}
	}
}

// askTerm 私信问留任。先记下「问过了」再发，私信发不出去也不会每分钟重问。
func askTerm(ctx context.Context, rt *core.Runtime, g store.RoleGrant, rule *config.RoleApply, now time.Time) {
	if ok, err := rt.Store.MarkAsked(ctx, g.ID, now); err != nil || !ok {
		return
	}
	label := applyLabel(rt, g.GuildID, g.RoleID, rule)
	text := fmt.Sprintf("你好！你在「%s」担任 **%s** 已经 %s 了。\n请问是否继续留任？点「留任」或「卸任」（不回复视为留任）。",
		guildName(rt, g.GuildID), label, config.HumanDuration(now.Sub(g.GrantedAt).Truncate(time.Hour)))
	if t := rule.Term; t != nil && t.Max > 0 {
		text += fmt.Sprintf("\n任期满 %s（<t:%d:f>）会自动卸任，之后可以重新申请。", config.HumanDuration(t.Max.D()), g.GrantedAt.Add(t.Max.D()).Unix())
	}
	id := strconv.FormatInt(g.ID, 10)
	ch, err := rt.S.UserChannelCreate(g.UserID)
	if err == nil {
		_, err = rt.S.ChannelMessageSendComplex(ch.ID, &discordgo.MessageSend{Content: text, Components: []discordgo.MessageComponent{
			discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.Button{Label: "留任", Style: discordgo.SuccessButton, CustomID: termKeep + id},
				discordgo.Button{Label: "卸任", Style: discordgo.DangerButton, CustomID: termQuit + id},
			}},
		}})
	}
	_ = rt.Store.Log(ctx, "", "", "term_ask", map[string]any{"grant": g.ID, "user_id": g.UserID, "role_id": g.RoleID, "dm_error": errText(err)})
	note := ""
	if err != nil {
		note = "（私信发不出去：" + core.ExplainError(err) + "，照旧留任）"
	}
	rt.Audit(g.GuildID, fmt.Sprintf("🗓️ **任期问询** · <@%s> · <@&%s> · 发放于 <t:%d:D>%s", g.UserID, g.RoleID, g.GrantedAt.Unix(), note))
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// endGrant 收回一个组（到期、任期满、本人卸任）。先摘组再结束记录：摘组失败（不是「人不在了」）
// 就留着记录，下一轮再试。配套身份组只摘「不再由别的现任记录带着」的。
// 返回给人看的结果。
func endGrant(ctx context.Context, rt *core.Runtime, g store.RoleGrant, rule *config.RoleApply, kind noticeKind, reason, note string) string {
	id := core.NewID()
	mem, err := rt.Member(ctx, g.GuildID, g.UserID)
	if err != nil {
		rt.Log.Warn("到期 / 任期：查成员失败，下一轮再试", "user", g.UserID, "err", err)
		return "查成员失败，稍后再试"
	}
	what := map[noticeKind]string{noticeExpire: "到期收回", noticeTermEnd: "任期满自动卸任", noticeResign: "本人卸任"}[kind]
	opt := discordgo.WithAuditLogReason(auditReason(id, "系统自动", what))
	var removed []string
	if mem != nil && slices.Contains(mem.Roles, g.RoleID) {
		if err := rt.S.GuildMemberRoleRemove(g.GuildID, g.UserID, g.RoleID, discordgo.WithContext(ctx), opt); err != nil && !core.IsNotFound(err) {
			rt.Log.Warn("到期 / 任期：摘身份组失败，下一轮再试", "user", g.UserID, "role", g.RoleID, "err", err)
			rt.Audit(g.GuildID, fmt.Sprintf("⚠️ **%s失败** · <@%s> · <@&%s> · %s · 下一轮再试", what, g.UserID, g.RoleID, core.ExplainError(err)))
			return "摘身份组失败：" + core.ExplainError(err)
		}
		removed = append(removed, g.RoleID)
	}
	ok, err := rt.Store.EndGrantByID(ctx, g.ID, reason, time.Now())
	if err != nil || !ok {
		return "这条记录已经处理过了"
	}
	if mem != nil {
		others, _ := rt.Store.UserGrants(ctx, g.GuildID, g.UserID)
		for _, b := range bundleToRemove(g, others, mem.Roles) {
			if err := rt.S.GuildMemberRoleRemove(g.GuildID, g.UserID, b, discordgo.WithContext(ctx), opt); err != nil {
				rt.Log.Warn("摘配套身份组失败", "user", g.UserID, "role", b, "err", err)
				continue
			}
			removed = append(removed, b)
		}
	}
	_ = rt.Store.Log(ctx, id, "", "role_"+reason, map[string]any{"grant": g.ID, "user_id": g.UserID, "role_id": g.RoleID, "removed": removed})
	n := notice{Kind: kind, UserID: g.UserID, RoleID: g.RoleID, ActionID: id, Reason: note,
		RoleName: applyLabel(rt, g.GuildID, g.RoleID, rule), GuildName: guildName(rt, g.GuildID)}
	line := fmt.Sprintf("🔄 **%s** · <@%s> · <@&%s> · 发放于 <t:%d:D>", what, g.UserID, g.RoleID, g.GrantedAt.Unix())
	if len(removed) > 1 {
		line += " · 一并摘掉配套 " + mentionAll(removed[1:])
	}
	if mem == nil {
		line += " · 本人已不在服务器"
	}
	rt.Audit(g.GuildID, line+" · 编号 `"+id+"`")
	announceNotice(rt, g.GuildID, n)
	if mem != nil {
		rt.DM(g.UserID, n.dm())
	}
	pokePanels()
	return "已卸任 <@&" + g.RoleID + ">"
}

// bundleToRemove 收回一条发放记录时，哪些配套身份组也要摘：这条记录带的、本人现在有的、
// 而且不是别的现任记录的主身份组或配套组（比如秘书组同时是几个中层组的配套）。
func bundleToRemove(g store.RoleGrant, others []store.RoleGrant, has []string) []string {
	var out []string
	for _, b := range g.Bundle {
		if b == g.RoleID || !slices.Contains(has, b) || slices.Contains(out, b) {
			continue
		}
		kept := false
		for _, o := range others {
			if o.ID != g.ID && (o.RoleID == b || slices.Contains(o.Bundle, b)) {
				kept = true
				break
			}
		}
		if !kept {
			out = append(out, b)
		}
	}
	return out
}

// onTermButton 私信里点了「留任」或「卸任」。
func onTermButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	keep := strings.HasPrefix(id, termKeep)
	gid, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimPrefix(id, termKeep), termQuit), 10, 64)
	user := i.User
	if i.Member != nil && i.Member.User != nil {
		user = i.Member.User
	}
	if err != nil || user == nil {
		respond(rt, i, "❌ 无法解析这个按钮。", nil)
		return
	}
	g, active, err := rt.Store.GetGrant(ctx, gid)
	if err != nil || g.UserID != user.ID {
		respond(rt, i, "❌ 找不到你的这条任职记录。", nil)
		return
	}
	done := func(text string) {
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Content: text, Components: []discordgo.MessageComponent{}},
		})
	}
	if !active {
		done("这个任期已经结束了，不用再选。")
		return
	}
	if keep {
		_ = rt.Store.Log(ctx, "", user.ID, "term_keep", map[string]any{"grant": g.ID, "role_id": g.RoleID})
		rt.Audit(g.GuildID, fmt.Sprintf("🗓️ **确认留任** · <@%s> · <@&%s>", g.UserID, g.RoleID))
		done("✅ 已确认留任，感谢！")
		return
	}
	if rt.Paused(ctx) {
		respond(rt, i, "❌ bot 已被暂停，现在不能卸任，请稍后再点一次。", nil)
		return
	}
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
	rule := ruleOf(rt, g.RoleID)
	if rule == nil {
		rule = &config.RoleApply{}
	}
	msg := endGrant(ctx, rt, g, rule, noticeResign, "resigned", "本人在任期问询里选择卸任")
	text := "✅ " + msg + "。"
	if !strings.HasPrefix(msg, "已卸任") {
		text = "❌ " + msg
	}
	empty := []discordgo.MessageComponent{}
	if strings.HasPrefix(text, "✅") {
		_, _ = rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Components: &empty})
	} else {
		_, _ = rt.S.FollowupMessageCreate(i.Interaction, false, &discordgo.WebhookParams{Content: text})
	}
}
