package punish

// 手动、别的 bot 做的禁言在各服务器间互通（sync.timeout 打开时）。
//
// 本 bot 自己的禁言在执行时就同步了（guildsFor），这里只管别人做的：在 Discord 上手动超时、别的 bot 超时、改时长、解除。
//
//   - 来源是审核日志：网关的「新增审核日志」事件（要「查看审核日志」权限）写明了谁、对谁、改前改后的到期时间，
//     不用自己记每个人的状态。断线、重启漏掉的，启动时和每 10 分钟翻一次审核日志补上（最多往回 24 小时）。
//   - 防回环：同步到另一边的操作人是本 bot 自己，本 bot 的条目一律跳过；平台联动 bot 的（理由以「[平台任务 」开头）
//     它自己两边都执行，也跳过。
//   - 幂等：动手前先看发起那边现在还是不是这条日志写的状态，不是就说明又有人改过，留给后面那条日志；
//     再看另一边，已经一样的不动。所以同一条处理几次、补读旧日志都不会出错。
//   - 新禁言、延长：另一边没禁言或者更短的，改成一样的结束时间；更长的保留（禁言不叠加，和 bot 自己禁言一样）。
//   - 改短、解除：另一边的结束时间和这边改之前一样（同一次禁言）才跟着改；不一样的是另一次处罚，不动，解除时在监控频道提醒。
//   - 对方不在另一边：跳过。
//   - 不写处罚记录、不公示、不私信，只在操作日志记一笔 timeout_mirrored；另一边的审核日志写明原来是谁在哪个服务器做的。
//   - Discord 自带的 AutoMod 超时是另一种审核日志，不同步。

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	mirrorKey      = "timeout_mirror:" // 每个服务器补读到审核日志的哪一条
	mirrorEvery    = 10 * time.Minute
	mirrorLookback = 24 * time.Hour // 补读最多往回多久，更早的不管
	mirrorPages    = 20             // 一次补读最多翻多少页（每页 100 条）
	// mirrorSame 两边的结束时间差这么多以内，算同一次禁言（两边先后执行、各自续期会差一点）。
	mirrorSame = 10 * time.Minute
	// mirrorEqual 差这么多以内就算已经一样，不用再改。
	mirrorEqual = 2 * time.Second
	// platformTaskPrefix 平台联动 bot 执行平台处罚时审核日志理由的开头。
	platformTaskPrefix = "[平台任务 "
)

// timeoutChange 审核日志里一次超时的变化。Old、New 是改前改后的到期时间，零值＝没有超时。
type timeoutChange struct {
	EntryID, GuildID, UserID, ActorID, Reason string
	Old, New                                  time.Time
	// Before 前面有没同步出去的改动时，那次改动之前的到期时间：另一边可能还停在那时候。
	Before time.Time
}

// timeoutChangeOf 从一条审核日志里取出超时的变化，不是超时的返回 false。
func timeoutChangeOf(gid string, e *discordgo.AuditLogEntry) (timeoutChange, bool) {
	if e == nil || e.ActionType == nil || *e.ActionType != discordgo.AuditLogActionMemberUpdate {
		return timeoutChange{}, false
	}
	for _, c := range e.Changes {
		if c == nil || c.Key == nil || *c.Key != discordgo.AuditLogChangeKeyCommunicationDisabledUntil {
			continue
		}
		return timeoutChange{EntryID: e.ID, GuildID: gid, UserID: e.TargetID, ActorID: e.UserID, Reason: e.Reason,
			Old: auditTime(c.OldValue), New: auditTime(c.NewValue)}, true
	}
	return timeoutChange{}, false
}

func auditTime(v any) time.Time {
	s, _ := v.(string)
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// within 两个时间相差不超过 d（零值和谁都不算接近）。
func within(a, b time.Time, d time.Duration) bool {
	return !a.IsZero() && !b.IsZero() && a.Sub(b).Abs() <= d
}

// activeEnd 成员现在的超时结束时间，没有或已经过了返回零值。
func activeEnd(m *discordgo.Member, now time.Time) time.Time {
	if m == nil || m.CommunicationDisabledUntil == nil || !m.CommunicationDisabledUntil.After(now) {
		return time.Time{}
	}
	return *m.CommunicationDisabledUntil
}

type mirrorDo int

const (
	mirrorNothing mirrorDo = iota // 已经一样，或者没什么可做的
	mirrorSet                     // 改成 New
	mirrorLift                    // 解除
	mirrorKeep                    // 另一边是别的处罚，保留
)

// mirrorPlan 另一边现在的结束时间是 cur（零值＝没禁言）时该怎么做。
func mirrorPlan(c timeoutChange, cur, now time.Time) mirrorDo {
	sameAsOld := within(cur, c.Old, mirrorSame) || within(cur, c.Before, mirrorSame)
	if !c.New.After(now) { // 解除，或者这会儿已经到期了
		switch {
		case !c.New.IsZero() || cur.IsZero():
			return mirrorNothing
		case sameAsOld:
			return mirrorLift
		}
		return mirrorKeep
	}
	switch {
	case within(cur, c.New, mirrorEqual):
		return mirrorNothing
	case cur.Before(c.New) || sameAsOld:
		return mirrorSet
	}
	return mirrorKeep
}

// mirrorer 逐条处理，只在一个 goroutine 里用，同一个人连着几次操作不会颠倒。
type mirrorer struct {
	rt   *core.Runtime
	self string
	done map[string]time.Time // 处理完的审核日志条目，补读时不再重复
	told map[string]bool      // 没有权限的提醒，每个服务器只发一次
	// skipped 「服务器:用户」→ 没同步出去的那次改动之前的到期时间（连着改几次时只同步最后一次，要靠它认出另一边是同一次禁言）
	skipped map[string]time.Time
}

// skip 记下这条没同步出去。已经记着更早的就不覆盖。
func (r *mirrorer) skip(c timeoutChange) {
	k := c.GuildID + ":" + c.UserID
	if _, ok := r.skipped[k]; !ok && !c.Old.IsZero() {
		r.skipped[k] = c.Old
	}
}

// handle 处理一条变化。返回 false 表示遇到临时错误，要留给下一轮补读再试。
func (r *mirrorer) handle(ctx context.Context, c timeoutChange) bool {
	rt := r.rt
	if _, ok := r.done[c.EntryID]; ok || c.UserID == "" || c.ActorID == r.self || strings.HasPrefix(c.Reason, platformTaskPrefix) {
		return true
	}
	if rt.Paused(ctx) {
		return false
	}
	src, err := rt.Member(ctx, c.GuildID, c.UserID)
	if err != nil {
		rt.Log.Warn("禁言互通：查成员失败，稍后再试", "guild", c.GuildID, "user", c.UserID, "err", err)
		return false
	}
	now := time.Now()
	want := c.New
	if !want.After(now) {
		want = time.Time{}
	}
	// 人已经退服的查不到现状，按日志来
	if have := activeEnd(src, now); src != nil && !(have.IsZero() && want.IsZero()) && !within(have, want, mirrorEqual) {
		r.skip(c)
		r.done[c.EntryID] = now // 之后又改过，由后面那条日志处理
		return true
	}
	c.Before = r.skipped[c.GuildID+":"+c.UserID]
	ok := true
	for _, g := range rt.OtherGuilds(c.GuildID) {
		if err := r.apply(ctx, c, g.ID); err != nil {
			rt.Log.Warn("禁言互通失败", "entry", c.EntryID, "from", c.GuildID, "guild", g.ID, "user", c.UserID, "err", err)
			if !isPermanent(err) {
				ok = false
				continue
			}
			rt.Audit(g.ID, fmt.Sprintf("⚠️ <@%s> 在%s的禁言改动没能同步到%s，请手动处理。错误：%s",
				c.UserID, guildDisplayName(rt, c.GuildID), guildDisplayName(rt, g.ID), core.ExplainError(err)))
		}
	}
	if !ok {
		r.skip(c)
		return false
	}
	delete(r.skipped, c.GuildID+":"+c.UserID)
	r.done[c.EntryID] = now
	return true
}

// apply 把一条变化同步到服务器 gid。
func (r *mirrorer) apply(ctx context.Context, c timeoutChange, gid string) error {
	rt := r.rt
	m, err := rt.Member(ctx, gid, c.UserID)
	if err != nil || m == nil {
		return err // 不在这个服务器里就跳过
	}
	now := time.Now()
	cur := activeEnd(m, now)
	var until *time.Time
	switch mirrorPlan(c, cur, now) {
	case mirrorNothing:
		return nil
	case mirrorKeep:
		if c.New.IsZero() {
			rt.Audit(gid, fmt.Sprintf("ℹ️ <@%s> 在%s的禁言被 <@%s> 解除了；%s的禁言是另一次处罚（到 <t:%d:f>），没有一起解除",
				c.UserID, guildDisplayName(rt, c.GuildID), c.ActorID, guildDisplayName(rt, gid), cur.Unix()))
		}
		return nil
	case mirrorSet:
		until = &c.New
	}
	err = rt.S.GuildMemberTimeout(gid, c.UserID, until, discordgo.WithContext(ctx), core.AuditReason(mirrorReason(rt, c)))
	if err != nil {
		if core.IsNotFound(err) {
			return nil // 刚退服
		}
		return err
	}
	detail := map[string]any{"entry": c.EntryID, "from": c.GuildID, "guild": gid, "user": c.UserID, "until": int64(0)}
	if until != nil {
		detail["until"] = until.Unix()
	}
	rt.Log.Info("禁言已同步到另一个服务器", "entry", c.EntryID, "from", c.GuildID, "guild", gid, "user", c.UserID, "until", c.New)
	_ = rt.Store.Log(ctx, "", c.ActorID, "timeout_mirrored", detail)
	return nil
}

func mirrorReason(rt *core.Runtime, c timeoutChange) string {
	what := "禁言"
	if c.New.IsZero() {
		what = "解除禁言"
	}
	s := fmt.Sprintf("同步%s的%s，操作人 %s", guildDisplayName(rt, c.GuildID), what, c.ActorID)
	if c.Reason != "" {
		s += " 理由：" + c.Reason
	}
	return s
}

// catchUp 补读一个服务器的审核日志，从旧到新处理。第一次读只记下读到哪，以前的不动。
func (r *mirrorer) catchUp(ctx context.Context, gid string) error {
	rt := r.rt
	last, err := rt.Store.Get(ctx, mirrorKey+gid)
	if err != nil {
		return err
	}
	oldest := time.Now().Add(-mirrorLookback)
	var list []*discordgo.AuditLogEntry
	before := ""
pages:
	for n := 0; n < mirrorPages; n++ {
		if n > 0 && !core.Sleep(ctx, time.Second) {
			return ctx.Err()
		}
		page, err := rt.S.GuildAuditLog(gid, "", before, int(discordgo.AuditLogActionMemberUpdate), 100, discordgo.WithContext(ctx))
		if err != nil {
			return err
		}
		for _, e := range page.AuditLogEntries {
			if at, err := discordgo.SnowflakeTimestamp(e.ID); err != nil || at.Before(oldest) || (last != "" && !laterID(e.ID, last)) {
				break pages
			}
			before = e.ID
			list = append(list, e)
		}
		if last == "" || len(page.AuditLogEntries) < 100 {
			break
		}
		if n == mirrorPages-1 {
			rt.Log.Warn("禁言互通：审核日志太多，更早的没补读", "guild", gid, "pages", mirrorPages)
		}
	}
	first := last == ""
	slices.Reverse(list)
	for _, e := range list {
		if c, ok := timeoutChangeOf(gid, e); ok && !first && !r.handle(ctx, c) {
			break // 临时错误：进度停在这条前面，下一轮从它接着来
		}
		last = e.ID
	}
	if first && last == "" {
		last = "0" // 最近一天一条都没有：下一轮起正常处理
	}
	return rt.Store.Set(ctx, mirrorKey+gid, last)
}

// laterID 比较两个 Discord ID 的先后（位数多的大，位数一样按字面比）。
func laterID(a, b string) bool {
	if len(a) != len(b) {
		return len(a) > len(b)
	}
	return a > b
}

// isPermanent 再试也没用的错误（没权限、对方职务比 bot 高等）。
func isPermanent(err error) bool {
	re, ok := err.(*discordgo.RESTError)
	return ok && re.Response != nil && re.Response.StatusCode >= 400 && re.Response.StatusCode < 500 && re.Response.StatusCode != 429
}

func (r *mirrorer) catchUpAll(ctx context.Context) {
	for id, at := range r.done { // 补读只往回 24 小时，更早的不用记
		if time.Since(at) > mirrorLookback+time.Hour {
			delete(r.done, id)
		}
	}
	for _, g := range r.rt.Cfg.Guilds {
		if ctx.Err() != nil {
			return
		}
		err := r.catchUp(ctx, g.ID)
		if err == nil {
			continue
		}
		r.rt.Log.Warn("禁言互通：读审核日志失败", "guild", g.ID, "err", err)
		if isPermanent(err) && !r.told[g.ID] {
			r.told[g.ID] = true
			r.rt.Audit(g.ID, "⚠️ bot 读不了审核日志，手动或别的 bot 做的禁言不会在服务器之间同步。请给 bot 的身份组开「查看审核日志」权限。")
		}
	}
}

// mirrorTimeouts 一直跑到 ctx 结束。没开禁言同步、只有一个服务器时直接返回。
func mirrorTimeouts(ctx context.Context, rt *core.Runtime) {
	if !rt.Cfg.Sync.Timeout || len(rt.Cfg.Guilds) < 2 || rt.S.State == nil || rt.S.State.User == nil {
		return
	}
	r := &mirrorer{rt: rt, self: rt.S.State.User.ID, done: map[string]time.Time{}, told: map[string]bool{}, skipped: map[string]time.Time{}}
	queue := make(chan timeoutChange, 1000)
	remove := core.On(rt, "punish:审核日志", func(_ *discordgo.Session, ev *discordgo.GuildAuditLogEntryCreate) {
		if ev == nil || rt.Cfg.Guild(ev.GuildID) == nil {
			return
		}
		if c, ok := timeoutChangeOf(ev.GuildID, ev.AuditLogEntry); ok {
			select {
			case queue <- c:
			default: // 排满了：补读会接上
				rt.Log.Warn("禁言互通：排队满了，等补读", "entry", c.EntryID)
			}
		}
	})
	defer remove()
	step := func(fn func()) { // 一条出错不影响后面的
		defer rt.Recover("punish:禁言互通")
		fn()
	}
	step(func() { r.catchUpAll(ctx) })
	t := time.NewTicker(mirrorEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-queue:
			step(func() { r.handle(ctx, c) })
		case <-t.C:
			step(func() { r.catchUpAll(ctx) })
		}
	}
}
