package roles

// 前置组定时补扫（offices.prerequisite_sweep）：
//
// 成员更新、成员加入事件只能抓到「之后」丢了前置组的人；早就「有这个组、没有前置组」的老持有者
// 不会触发事件，所以定时用 REST 把全服成员分页列一遍（每页 1000，按 after 翻页，页间停一下），
// 在内存里用 Orphaned 判断，只看补扫范围里的组。
//
//	dry_run（默认）只统计每个组有多少人要收回，写一条到日志频道，不动任何人；
//	否则逐个收回（动手前实时再查一次，每个之间停 sweepRevokePace），quiet（默认）时不私信、不公示，
//	最后只发一条汇总；每个人的结果都记在数据库日志里（auto_role_revoke / auto_role_revoke_failed，detail.sweep=true）。
//
// 启动后过 sweepFirstDelay 跑第一次，之后每次跑完再等 interval。暂停时跳过（扫到一半暂停就停下）。
// 同一时间只跑一个扫描；ctx 取消（bot 关闭）随时停。
//
// 筛选、计数是纯函数（sweepScope、collectOrphans、sweepTally），方便测试。

import (
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	sweepFirstDelay = 5 * time.Minute
	sweepPageSize   = 1000 // Discord 列成员接口一页最多 1000
	sweepPagePace   = time.Second
	sweepRevokePace = 300 * time.Millisecond
	sweepRetries    = 3 // 列成员某一页失败时最多重试几次
)

// sweepHit 补扫找到的一个要收回的（人, 组）。
type sweepHit struct {
	UserID string
	RoleID string
}

// sweepScope 这个服务器要扫的组：补扫范围里、这个服务器真有的组（别的服务器的组 ID 不会出现在这里）。
func sweepScope(scope, guildRoles []string) []string {
	var out []string
	for _, id := range scope {
		if slices.Contains(guildRoles, id) {
			out = append(out, id)
		}
	}
	return out
}

// collectOrphans 一页成员里，哪些人的哪些组（只看 scope 里的）因为前置组没了要收回。
func collectOrphans(p *policy.Engine, scope []string, members []*discordgo.Member) []sweepHit {
	var out []sweepHit
	for _, m := range members {
		if m == nil || m.User == nil {
			continue
		}
		for _, id := range p.Orphaned(m.Roles) {
			if slices.Contains(scope, id) {
				out = append(out, sweepHit{UserID: m.User.ID, RoleID: id})
			}
		}
	}
	return out
}

// sweepTally 一个服务器一次补扫的统计。
type sweepTally struct {
	Scope    []string
	Scanned  int            // 列出来的成员数
	Found    map[string]int // 组 → 要收回的人数
	Revoked  map[string]int // 组 → 收回成功
	Skipped  map[string]int // 组 → 再查一次发现不用收了
	Failed   map[string]int // 组 → 收回失败
	Partial  string         // 没扫完的原因（列成员失败、暂停、关闭）；空＝扫完了
	DryRun   bool
	Duration time.Duration
}

func newSweepTally(scope []string, dryRun bool) *sweepTally {
	return &sweepTally{Scope: scope, DryRun: dryRun,
		Found: map[string]int{}, Revoked: map[string]int{}, Skipped: map[string]int{}, Failed: map[string]int{}}
}

// add 记下一页的结果。
func (t *sweepTally) add(scanned int, hits []sweepHit) {
	t.Scanned += scanned
	for _, h := range hits {
		t.Found[h.RoleID]++
	}
}

// stop 记下没扫完的原因（可能先列成员失败、收回时又被暂停，两条都留着）。
func (t *sweepTally) stop(why string) {
	if t.Partial != "" {
		t.Partial += "；"
	}
	t.Partial += why
}

func (t *sweepTally) record(roleID string, r revokeResult) {
	switch r {
	case revokeDone:
		t.Revoked[roleID]++
	case revokeSkipped:
		t.Skipped[roleID]++
	default:
		t.Failed[roleID]++
	}
}

// summary 写到日志频道的汇总。
func (t *sweepTally) summary() string {
	var b strings.Builder
	if t.DryRun {
		b.WriteString("🔍 **前置组补扫（演练，未收回任何人）**")
	} else {
		b.WriteString("🔄 **前置组补扫**")
	}
	fmt.Fprintf(&b, " · 扫了 %d 人 · 用时 %s", t.Scanned, t.Duration.Round(time.Second))
	if t.Partial != "" {
		b.WriteString(" · ⚠️ 没扫完：" + t.Partial)
	}
	for _, id := range t.Scope {
		fmt.Fprintf(&b, "\n· <@&%s>：缺前置组 %d 人", id, t.Found[id])
		if !t.DryRun {
			fmt.Fprintf(&b, "，收回 %d，失败 %d", t.Revoked[id], t.Failed[id])
			if n := t.Skipped[id]; n > 0 {
				fmt.Fprintf(&b, "，再查时已不用收 %d", n)
			}
		}
	}
	if t.DryRun {
		b.WriteString("\n确认数字没问题后，把 offices.prerequisite_sweep.dry_run 改成 false 再重启，下次补扫才会真的收回。")
	} else if total(t.Failed) > 0 {
		b.WriteString("\n失败的人记在数据库日志里（事件 auto_role_revoke_failed，sweep=true），下次补扫会再试。")
	}
	return b.String()
}

func total(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// sweepLoop 定时补扫。没开（interval 不写）就直接返回。
func (m *Module) sweepLoop(ctx context.Context, rt *core.Runtime) {
	sw := rt.Cfg.Offices.PrerequisiteSweep
	if !sw.Enabled() || len(rt.Cfg.Offices.Prerequisites) == 0 {
		return
	}
	rt.Log.Info("前置组补扫已开启", "interval", sw.Interval.D(), "dry_run", sw.DryRunOn(), "quiet", sw.QuietOn(), "roles", rt.Cfg.Offices.SweepRoles())
	t := time.NewTimer(sweepFirstDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.runSweep(ctx, rt)
		t.Reset(sw.Interval.D())
	}
}

// runSweep 扫一遍配置里的全部服务器。同一时间只跑一个；暂停时跳过。
func (m *Module) runSweep(ctx context.Context, rt *core.Runtime) {
	if !m.sweeping.CompareAndSwap(false, true) {
		rt.Log.Info("上一次前置组补扫还没跑完，这次跳过")
		return
	}
	defer m.sweeping.Store(false)
	defer func() {
		if r := recover(); r != nil {
			rt.Log.Error("前置组补扫崩溃", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	if rt.Paused(ctx) {
		rt.Log.Info("bot 已暂停，跳过前置组补扫")
		return
	}
	scope := rt.Cfg.Offices.SweepRoles()
	for i := range rt.Cfg.Guilds {
		if ctx.Err() != nil {
			return
		}
		g := &rt.Cfg.Guilds[i]
		if rt.Cfg.Guild(g.ID) == nil {
			continue
		}
		m.sweepGuild(ctx, rt, g.ID, scope)
	}
}

// sweepGuild 扫一个服务器。
func (m *Module) sweepGuild(ctx context.Context, rt *core.Runtime, guildID string, scope []string) {
	roles, err := rt.S.GuildRoles(guildID, discordgo.WithContext(ctx))
	if err != nil {
		rt.Log.Warn("前置组补扫：查服务器身份组失败，跳过这个服务器", "guild", guildID, "err", err)
		return
	}
	var have []string
	for _, r := range roles {
		have = append(have, r.ID)
	}
	scope = sweepScope(scope, have)
	if len(scope) == 0 {
		return // 这个服务器没有要扫的组（比如分服）
	}
	sw := rt.Cfg.Offices.PrerequisiteSweep
	tally := newSweepTally(scope, sw.DryRunOn())
	start := time.Now()
	rt.Log.Info("前置组补扫开始", "guild", guildID, "roles", scope, "dry_run", tally.DryRun)

	hits := m.listOrphans(ctx, rt, guildID, tally)
	// 列成员中途失败也把已经找到的收了（每个都会再查一次）；暂停、关闭就不收了
	if !tally.DryRun && len(hits) > 0 && ctx.Err() == nil && !rt.Paused(ctx) {
		m.sweepRevoke(ctx, rt, guildID, hits, tally, sw.QuietOn())
	}

	tally.Duration = time.Since(start)
	rt.Log.Info("前置组补扫结束", "guild", guildID, "scanned", tally.Scanned, "found", tally.Found,
		"revoked", tally.Revoked, "failed", tally.Failed, "partial", tally.Partial, "took", tally.Duration)
	_ = rt.Store.Log(context.WithoutCancel(ctx), core.NewID(), "", "prerequisite_sweep", map[string]any{
		"guild_id": guildID, "dry_run": tally.DryRun, "scanned": tally.Scanned, "found": tally.Found,
		"revoked": tally.Revoked, "skipped": tally.Skipped, "failed": tally.Failed, "partial": tally.Partial,
		"seconds": int(tally.Duration.Seconds())})
	rt.Audit(guildID, tally.summary())
}

// listOrphans 分页列出全服成员，收集要收回的（人, 组）。中途失败、暂停、关闭时在 tally.Partial 里写原因，
// 返回已经找到的。
func (m *Module) listOrphans(ctx context.Context, rt *core.Runtime, guildID string, tally *sweepTally) []sweepHit {
	var hits []sweepHit
	after := ""
	for {
		if ctx.Err() != nil {
			tally.stop("bot 关闭")
			return hits
		}
		if rt.Paused(ctx) {
			tally.stop("bot 被暂停")
			return hits
		}
		page, err := listPage(ctx, rt, guildID, after)
		if err != nil {
			rt.Log.Warn("前置组补扫：列成员失败", "guild", guildID, "after", after, "err", err)
			tally.stop("列成员失败：" + core.ExplainError(err))
			return hits
		}
		found := collectOrphans(rt.Policy, tally.Scope, page)
		tally.add(len(page), found)
		hits = append(hits, found...)
		if len(page) < sweepPageSize || page[len(page)-1].User == nil {
			return hits
		}
		after = page[len(page)-1].User.ID
		if !sleepCtx(ctx, sweepPagePace) {
			tally.stop("bot 关闭")
			return hits
		}
	}
}

// listPage 列一页成员，失败了退避重试几次（discordgo 自己会等 429）。
func listPage(ctx context.Context, rt *core.Runtime, guildID, after string) ([]*discordgo.Member, error) {
	var err error
	for try := 0; try <= sweepRetries; try++ {
		if try > 0 && !sleepCtx(ctx, time.Duration(try)*5*time.Second) {
			return nil, ctx.Err()
		}
		var page []*discordgo.Member
		page, err = rt.S.GuildMembers(guildID, after, sweepPageSize, discordgo.WithContext(ctx))
		if err == nil {
			return page, nil
		}
	}
	return nil, err
}

// sweepRevoke 逐个收回，每个之间停 sweepRevokePace。和事件触发的收回共用防重复（busy）。
func (m *Module) sweepRevoke(ctx context.Context, rt *core.Runtime, guildID string, hits []sweepHit, tally *sweepTally, quiet bool) {
	for n, h := range hits {
		if ctx.Err() != nil {
			tally.stop(fmt.Sprintf("bot 关闭（收回到第 %d/%d 个）", n, len(hits)))
			return
		}
		if rt.Paused(ctx) {
			tally.stop(fmt.Sprintf("bot 被暂停（收回到第 %d/%d 个）", n, len(hits)))
			return
		}
		if n > 0 && !sleepCtx(ctx, sweepRevokePace) {
			tally.stop(fmt.Sprintf("bot 关闭（收回到第 %d/%d 个）", n, len(hits)))
			return
		}
		key := inflightKey(guildID, h.UserID, h.RoleID)
		if !m.busy.start(key) {
			tally.record(h.RoleID, revokeSkipped) // 事件那边正在收这个
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, time.Minute)
		r := revokeOrphan(rctx, rt, guildID, h.UserID, h.RoleID, true, !quiet)
		cancel()
		m.busy.done(key)
		tally.record(h.RoleID, r)
	}
}

// sleepCtx 等 d，ctx 取消了提前返回 false。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
