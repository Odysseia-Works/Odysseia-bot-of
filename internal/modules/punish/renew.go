package punish

// 长禁言自动续超时：处罚禁言最长 365 天，Discord 单次超时最长 28 天。
//
//   - 执行禁言、改时长时，DC 超时只设到 min(处罚到期, now+28 天)，处罚记录里存完整的到期时间。
//   - renewTimeouts（Start 里每小时一次）：找还有效（没撤销、没提前解除、没到期）、时长超过 28 天的禁言记录，
//     在处罚的执行范围（发起的服务器，禁言同步时加上其他服务器，和撤销、改时长一样）逐个看 DC 上的超时：
//     还在超时、剩不到 1 天（或已经自然到期）的，再超时到 min(处罚到期, now+28 天)。同一个人有好几条时按最晚到期的续。
//   - DC 上的超时被取消了（communication_disabled_until 是空的：有人在 DC 上手动取消、联动 bot 按平台解除）不续，
//     不跟别人抢；要提前放人请用 bot 的「提前解除」或「撤销」（记录标成已解除 / 已撤销，之后不再续）。
//     自然到期的 Discord 会留着过去的时间，所以 bot 停机超过 1 天、超时断了的，恢复后照样续上。
//   - 成员重新加入时（onRejoin）：Discord 本来就会保留离开前的超时，但人离开期间超时到期了的话，
//     长禁言会在这里按记录重新超时（28 天以内的禁言 Discord 自己留着超时，不用管，和以前一样）。
//   - 续期不发公示、不发留痕卡片、不私信，只在数据库操作日志记一笔 timeout_renewed。
//     审核日志理由写「续期：处罚编号 N」，联动 bot（Odysseia）同步到平台时能认出来。
//   - 失败（不在服务器、权限不够等）：不在服务器的直接跳过，其他错误记日志，同一条同一个服务器 6 小时内只记一次，下一轮再试。

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	// renewBefore DC 超时剩不到这么久就续。
	renewBefore = 24 * time.Hour
	// renewEvery 续期检查的间隔（剩 1 天才续，每小时看一次足够）。
	renewEvery = time.Hour
	// renewLogQuiet 同一条记录在同一个服务器续期失败，多久内只记一次日志。
	renewLogQuiet = 6 * time.Hour
)

// rejoinWarnRetry 补警告身份组失败后隔多久再试。
var rejoinWarnRetry = 5 * time.Second

// RenewTag 续期时审核日志理由的开头（联动侧靠它认出是续期，不是新的禁言）。
const RenewTag = "续期：处罚编号 "

// renewReason 续期的审核日志理由。
func renewReason(pid int64, end time.Time, rejoin bool) string {
	s := fmt.Sprintf("%s%d（处罚到 %s，Discord 单次超时最长 28 天，bot 自动续）", RenewTag, pid, end.In(jst).Format("2006-01-02 15:04"))
	if rejoin {
		s += "；重新加入服务器"
	}
	return s
}

// renewTarget 一个人在一个服务器上该续到的处罚：同一个人取最晚到期的那条。
type renewTarget struct {
	UserID, GuildID string
	PunishmentID    int64
	End             time.Time
}

// renewPlan 由还有效的长禁言记录算出每个（人、服务器）按哪条续。guilds 给出一条记录的执行范围。
// 结果按记录顺序排，同一个（人、服务器）只出现一次。
func renewPlan(list []*store.Punishment, guilds func(gid string) []string) []renewTarget {
	idx := map[string]int{}
	var out []renewTarget
	for _, p := range list {
		for _, gid := range guilds(p.GuildID) {
			key := p.UserID + ":" + gid
			if i, ok := idx[key]; ok {
				if p.ExpiresAt.After(out[i].End) {
					out[i].PunishmentID, out[i].End = p.ID, p.ExpiresAt
				}
				continue
			}
			idx[key] = len(out)
			out = append(out, renewTarget{UserID: p.UserID, GuildID: gid, PunishmentID: p.ID, End: p.ExpiresAt})
		}
	}
	return out
}

// renewUntil DC 上的超时要不要续，要续返回新的结束时间。end 是处罚到期时间，current 是 DC 上现在的超时结束时间。
// current 为 nil（DC 上的超时被取消了）时：平时不续（不跟手动取消、联动解除抢）；成员刚重新加入（rejoin）时照样续。
func renewUntil(end time.Time, current *time.Time, now time.Time, rejoin bool) (time.Time, bool) {
	if !end.After(now) {
		return time.Time{}, false
	}
	if current == nil && !rejoin {
		return time.Time{}, false
	}
	if current != nil && !current.Before(now.Add(renewBefore)) {
		return time.Time{}, false // 还剩 1 天以上，下次再看
	}
	until := dcTimeoutUntil(end, now)
	if current != nil && !until.After(current.Add(time.Minute)) {
		return time.Time{}, false // 已经超时到处罚结束了
	}
	return until, true
}

// renewStillActive 续之前再读一次记录：期间可能被撤销、提前解除、改了时长。返回现在的到期时间。
func renewStillActive(ctx context.Context, rt *core.Runtime, pid int64, now time.Time) (time.Time, bool) {
	p, err := rt.Store.GetPunishment(ctx, pid)
	if err != nil || p == nil || p.Kind != "timeout" || !p.RevokedAt.IsZero() || !p.LiftedAt.IsZero() || !p.ExpiresAt.After(now) {
		return time.Time{}, false
	}
	return p.ExpiresAt, true
}

// timeoutGuilds 禁言的执行范围：发起的服务器，禁言同步时加上其他服务器（和撤销、改时长一样）。
func timeoutGuilds(rt *core.Runtime, gid string) []string {
	return guildsFor(rt, &core.Action{Kind: "timeout", GuildID: gid})
}

var (
	renewLogMu sync.Mutex
	renewLogAt = map[string]time.Time{}
)

// renewWarn 续期失败记日志，同一条记录同一个服务器 renewLogQuiet 内只记一次，不刷屏。
func renewWarn(rt *core.Runtime, t renewTarget, err error) {
	key := strconv.FormatInt(t.PunishmentID, 10) + ":" + t.GuildID
	now := time.Now()
	renewLogMu.Lock()
	last, seen := renewLogAt[key]
	skip := seen && now.Sub(last) < renewLogQuiet
	if !skip {
		renewLogAt[key] = now
	}
	for k, at := range renewLogAt { // 清掉过期的，map 不会一直长
		if now.Sub(at) >= renewLogQuiet {
			delete(renewLogAt, k)
		}
	}
	renewLogMu.Unlock()
	if skip {
		return
	}
	rt.Log.Warn("长禁言续超时失败，下一轮再试", "punishment", t.PunishmentID, "guild", t.GuildID, "user", t.UserID, "err", err)
}

// renewOne 在一个服务器上看要不要续、要续就续。m 为 nil 时现查成员。返回是否续了。
func renewOne(ctx context.Context, rt *core.Runtime, t renewTarget, m *discordgo.Member, now time.Time, rejoin bool) bool {
	if m == nil {
		var err error
		m, err = rt.Member(ctx, t.GuildID, t.UserID)
		if err != nil {
			renewWarn(rt, t, err)
			return false
		}
		if m == nil {
			return false // 不在这个服务器里：跳过，重新加入时由 onRejoin 补上
		}
	}
	until, ok := renewUntil(t.End, m.CommunicationDisabledUntil, now, rejoin)
	if !ok {
		return false
	}
	end, ok := renewStillActive(ctx, rt, t.PunishmentID, now)
	if !ok {
		return false
	}
	if !end.Equal(t.End) { // 刚改过时长：按新的到期时间重算
		if until, ok = renewUntil(end, m.CommunicationDisabledUntil, now, rejoin); !ok {
			return false
		}
		t.End = end
	}
	err := rt.S.GuildMemberTimeout(t.GuildID, t.UserID, &until, discordgo.WithContext(ctx), core.AuditReason(renewReason(t.PunishmentID, t.End, rejoin)))
	if err != nil {
		if !core.IsNotFound(err) {
			renewWarn(rt, t, err)
		}
		return false
	}
	rt.Log.Info("长禁言已续超时", "punishment", t.PunishmentID, "guild", t.GuildID, "user", t.UserID, "until", until, "end", t.End, "rejoin", rejoin)
	_ = rt.Store.Log(ctx, "", "", "timeout_renewed", map[string]any{"punishment": t.PunishmentID, "guild": t.GuildID,
		"user": t.UserID, "until": until.Unix(), "end": t.End.Unix(), "rejoin": rejoin})
	return true
}

// renewTimeouts 续所有该续的长禁言。
func renewTimeouts(ctx context.Context, rt *core.Runtime) {
	now := time.Now()
	list, err := rt.Store.LongTimeouts(ctx, now, discordTimeout)
	if err != nil {
		rt.Log.Warn("查长禁言失败", "err", err)
		return
	}
	n := 0
	for _, t := range renewPlan(list, func(gid string) []string { return timeoutGuilds(rt, gid) }) {
		if ctx.Err() != nil {
			return
		}
		if renewOne(ctx, rt, t, nil, now, false) {
			n++
		}
	}
	if n > 0 {
		rt.Log.Info("长禁言续超时完成", "renewed", n)
	}
}

// rejoinWarn 成员加入：警告还没到期的，补回这个服务器的被警告者身份组（退服时 Discord 会清掉身份组）。
func rejoinWarn(ctx context.Context, rt *core.Runtime, ev *discordgo.GuildMemberAdd) {
	g := rt.Cfg.Guild(ev.GuildID)
	role := g.Roles["warned"]
	if role == "" || slices.Contains(ev.Roles, role) || rt.Paused(ctx) {
		return
	}
	active := false
	for _, from := range warnGuilds(rt, ev.GuildID) {
		on, err := rt.Store.ActiveWarning(ctx, from, ev.User.ID, 0, time.Now())
		if err != nil {
			rt.Log.Warn("成员加入时查警告记录失败", "user", ev.User.ID, "err", err)
			return
		}
		active = active || on
	}
	if !active {
		return
	}
	var err error
	for n := 0; n < 3; n++ { // 只有这一次机会，失败多试两次
		if n > 0 && !core.Sleep(ctx, rejoinWarnRetry) {
			return
		}
		if err = rt.S.GuildMemberRoleAdd(ev.GuildID, ev.User.ID, role, discordgo.WithContext(ctx),
			core.AuditReason("警告没到期，重新加入时补回被警告者身份组")); err == nil {
			_ = rt.Store.Log(ctx, "", "", "warn_role_restored", map[string]any{"guild": ev.GuildID, "user": ev.User.ID})
			return
		}
		if core.IsNotFound(err) {
			return // 又走了
		}
	}
	rt.Audit(ev.GuildID, fmt.Sprintf("⚠️ <@%s> 重新加入时警告还没到期，但被警告者身份组没补上，请手动加。错误：%s", ev.User.ID, core.ExplainError(err)))
}

// onRejoin 成员加入：先补警告身份组（rejoinWarn）；这个人还有没结束的长禁言（执行范围包括这个服务器），离开期间超时到期了的，按记录重新超时。
func onRejoin(ctx context.Context, rt *core.Runtime, ev *discordgo.GuildMemberAdd) {
	if ev == nil || ev.Member == nil || ev.User == nil || rt.Cfg.Guild(ev.GuildID) == nil {
		return
	}
	rejoinWarn(ctx, rt, ev)
	now := time.Now()
	list, err := rt.Store.ListPunishments(ctx, ev.User.ID, 50)
	if err != nil {
		rt.Log.Warn("成员加入时查禁言记录失败", "user", ev.User.ID, "err", err)
		return
	}
	var long []*store.Punishment
	for _, p := range list {
		if p.Kind == "timeout" && p.RevokedAt.IsZero() && p.LiftedAt.IsZero() && !store.IsHistorySource(p.Source) &&
			p.ExpiresAt.After(now) && p.ExpiresAt.Sub(p.CreatedAt) > discordTimeout {
			long = append(long, p)
		}
	}
	for _, t := range renewPlan(long, func(gid string) []string { return timeoutGuilds(rt, gid) }) {
		if t.GuildID == ev.GuildID {
			renewOne(ctx, rt, t, ev.Member, now, true)
		}
	}
}
