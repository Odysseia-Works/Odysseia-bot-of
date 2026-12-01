package rotation

// 后台调度：每 role_rotation.tick（默认 30 秒）一轮，
// 先结算已到期的问询，再发起到点的月度问询，最后每 5 分钟补发缺的招募面板（实时人数满了自动关闭）。
// 下次执行时间存在数据库里（UTC 时间戳，按配置的 IANA 时区算），离线错过了恢复后补做。
// 失败的任务 5 分钟后再试。bot 暂停时什么都不做（恢复后补做），和 roles 的到期、任期处理一样。

import (
	"context"
	"runtime/debug"
	"strconv"
	"sync"
	"time"
)

const (
	retryEvery      = 5 * time.Minute
	recruitRefresh  = 5 * time.Minute
	firstResync     = time.Minute
	scheduledResync = time.Hour // 定时问询前，名单超过这么久没核对就先核对一遍
	backgroundLimit = 30 * time.Minute
)

type scheduler struct {
	mu        sync.Mutex
	retry     map[string]time.Time
	refreshAt map[int64]time.Time
}

func newScheduler() *scheduler {
	return &scheduler{retry: map[string]time.Time{}, refreshAt: map[int64]time.Time{}}
}

func (sc *scheduler) due(key string, now time.Time) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return !sc.retry[key].After(now)
}

func (sc *scheduler) fail(key string, now time.Time) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.retry[key] = now.Add(retryEvery)
}

func (sc *scheduler) ok(key string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	delete(sc.retry, key)
}

func (s *service) loop(ctx context.Context) {
	sc := newScheduler()
	tick := s.rt.Cfg.RoleRotation.TickOrDefault()
	resyncEvery := s.rt.Cfg.RoleRotation.ResyncOrDefault()
	t := time.NewTicker(tick)
	defer t.Stop()
	resync := time.NewTimer(firstResync)
	defer resync.Stop()
	s.rt.Log.Info("分管轮替：调度器已启动", "tick", tick)
	for {
		select {
		case <-ctx.Done():
			return
		case <-resync.C:
			s.resyncAll(ctx, resyncEvery)
			resync.Reset(time.Hour) // 每小时看一眼，超过 resync_every 没核对的服务器才真的核对
		case <-t.C:
			s.tick(ctx, sc, s.now())
		}
	}
}

// resyncAll 有配置、名单超过 every 没核对的服务器核对一遍。
func (s *service) resyncAll(ctx context.Context, every time.Duration) {
	defer s.recover("核对现任名单")
	if s.rt.Paused(ctx) {
		return
	}
	cfgs, err := s.st.listConfigs(ctx, "", false)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, c := range cfgs {
		if seen[c.GuildID] {
			continue
		}
		seen[c.GuildID] = true
		if time.Since(s.lastSync(ctx, c.GuildID)) >= every {
			s.resync(ctx, c.GuildID)
		}
	}
}

func (s *service) recover(what string) {
	if r := recover(); r != nil {
		s.rt.Log.Error("分管轮替："+what+"时崩溃", "panic", r, "stack", string(debug.Stack()))
	}
}

func (s *service) tick(ctx context.Context, sc *scheduler, now time.Time) {
	defer s.recover("调度")
	if s.rt.Paused(ctx) {
		return
	}
	// 先结算已到期的问询，再考虑开启新的月度场次
	if rounds, err := s.st.roundsByStatus(ctx, statusInquiry); err == nil {
		for _, r := range rounds {
			if r.InquiryDeadline.After(now) {
				continue
			}
			key := "settle:" + itoa(r.ID)
			if !sc.due(key, now) {
				continue
			}
			bctx, cancel := context.WithTimeout(ctx, backgroundLimit)
			msg, err := s.settle(bctx, r.ID)
			cancel()
			if err != nil {
				sc.fail(key, now)
				s.rt.Log.Warn("分管轮替：到期结算失败", "round", r.ID, "err", err)
				continue
			}
			sc.ok(key)
			s.rt.Log.Info("分管轮替：到期结算", "round", r.ID, "result", msg)
		}
	}

	if cfgs, err := s.st.listConfigs(ctx, "", true); err == nil {
		for _, c := range cfgs {
			if c.NextRunAt.After(now) {
				continue
			}
			key := "start:" + itoa(c.ID)
			if !sc.due(key, now) {
				continue
			}
			if time.Since(s.lastSync(ctx, c.GuildID)) > scheduledResync {
				s.resync(ctx, c.GuildID) // 固化成员快照前先核对一遍现任名单
			}
			cycle := cycleKey(c.NextRunAt, c.Timezone)
			bctx, cancel := context.WithTimeout(ctx, backgroundLimit)
			msg, r, err := s.startInquiry(bctx, c.ID, "", cycle)
			cancel()
			if err == nil || (r != nil && r.CycleKey == cycle && r.Status != statusFailed) {
				if next, err := nextMonthlyRun(c.ScheduleDay, c.ScheduleTime, c.Timezone, now.Add(time.Second)); err == nil {
					if fresh, err := s.st.configByID(ctx, c.ID); err == nil {
						fresh.NextRunAt = next
						_ = s.st.saveConfig(ctx, fresh)
					}
				}
				sc.ok(key)
			} else {
				sc.fail(key, now)
				s.rt.Audit(c.GuildID, "⚠️ **分管轮替月度问询没有发起** · <@&"+c.RoleID+"> · "+err.Error()+" · 5 分钟后再试")
			}
			s.rt.Log.Info("分管轮替：月度问询", "config", c.ID, "result", msg, "err", err)
		}
	}

	// 补发缺失的招募频道消息，实时人数已满时自动关停
	if rounds, err := s.st.roundsByStatus(ctx, statusRecruiting); err == nil {
		for _, r := range rounds {
			sc.mu.Lock()
			skip := sc.refreshAt[r.ID].After(now)
			if !skip {
				sc.refreshAt[r.ID] = now.Add(recruitRefresh)
			}
			sc.mu.Unlock()
			if skip {
				continue
			}
			bctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			s.ensureRecruit(bctx, r.ID)
			cancel()
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
