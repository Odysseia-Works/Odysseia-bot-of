package threadclean

// 任务管理，对应 Odysseia-Main 的 auto_clear.py（AutoClearManager）：
// 正在清理的子区、手动清理标记、关闭了自动清理的子区、检查冷却。
// 这里只管状态，不碰 Discord，方便单测。

import (
	"sync"
	"time"
)

type manager struct {
	mu        sync.Mutex
	tasks     map[string]*task // 自动清理和重建清理的任务（含刚结束、保留 30 秒的）
	manual    map[string]bool  // 正在手动清理的子区
	disabled  map[string]bool  // 帖主关闭了自动清理的子区
	cooldowns map[string]cooldown
	now       func() time.Time
	after     func(d time.Duration, f func()) // 延时执行（单测里换掉）
	kick      chan struct{}                   // 有新任务时叫面板马上刷新
}

func newManager() *manager {
	return &manager{
		tasks:     map[string]*task{},
		manual:    map[string]bool{},
		disabled:  map[string]bool{},
		cooldowns: map[string]cooldown{},
		now:       time.Now,
		after:     func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		kick:      make(chan struct{}, 1),
	}
}

func (m *manager) wake() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// ---- 禁用列表 ----

func (m *manager) setDisabledAll(set map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.disabled = set
}

func (m *manager) isDisabled(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.disabled[id]
}

func (m *manager) setDisabled(id string, v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v {
		m.disabled[id] = true
	} else {
		delete(m.disabled, id)
	}
}

// ---- 状态查询 ----

func (m *manager) activeLocked(id string) bool {
	if m.manual[id] {
		return true
	}
	t, ok := m.tasks[id]
	return ok && t.running()
}

// isActive 子区有没有正在进行的清理（自动或手动）。已完成或失败、还在保留期的不算。
func (m *manager) isActive(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeLocked(id)
}

// beginManual 标记手动清理开始。已经在清理就返回 false。
func (m *manager) beginManual(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeLocked(id) {
		return false
	}
	m.manual[id] = true
	return true
}

func (m *manager) endManual(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.manual, id)
}

// canTrigger 同步快速检查，决定值不值得拉一次成员列表（不调任何接口，可以每条消息都查）：
// 没被关闭、没在清理、过了冷却。
func (m *manager) canTrigger(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.disabled[id] || m.activeLocked(id) {
		return false
	}
	c, ok := m.cooldowns[id]
	return !coolingDown(c, ok, m.now())
}

// ---- 任务生命周期 ----

// begin 登记一个新任务（并设 5 分钟检查冷却）。checkDisabled 为 true 时，关闭了自动清理的子区不登记。
// 检查和登记在同一把锁里，不会有两个任务同时开始。
func (m *manager) begin(id, name string, checkDisabled bool) (*task, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if checkDisabled && m.disabled[id] {
		return nil, false
	}
	if m.activeLocked(id) {
		return nil, false
	}
	now := m.now()
	t := newTask(id, name, now)
	m.tasks[id] = t
	m.cooldowns[id] = cooldown{at: now, d: checkCooldown}
	return t, true
}

// drop 立刻移除任务记录（只移除还是这个任务的记录，不误删后来的新任务）。
func (m *manager) drop(t *task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tasks[t.threadID] == t {
		delete(m.tasks, t.threadID)
	}
}

// setCooldown 设检查冷却。
func (m *manager) setCooldown(id string, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cooldowns[id] = cooldown{at: m.now(), d: d}
}

// finish 任务结束：成功冷却 60 秒，其他 300 秒；记录保留 30 秒供面板显示。
func (m *manager) finish(t *task) {
	m.mu.Lock()
	d := checkCooldown
	if t.status == statusDone {
		d = postClearCooldown
	}
	m.cooldowns[t.threadID] = cooldown{at: m.now(), d: d}
	m.mu.Unlock()
	m.after(keepFinished, func() { m.drop(t) })
}

// update 加锁改任务状态。
func (m *manager) update(f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
}

// progress 给清理流程用的回调：被中断后的回调不再改状态。
func (m *manager) progress(t *task, rebuild bool) progressFunc {
	return func(done, total int, stage string) {
		m.update(func() {
			if t.status == statusCancelled {
				return
			}
			if rebuild {
				t.onRebuildProgress(done, stage)
			} else {
				t.onProgress(done, total, stage)
			}
		})
	}
}

// cancel 中断子区的清理任务。有任务记录就返回 true（同 Main：刚结束、还在保留期的也算）。
func (m *manager) cancel(id string) bool {
	m.mu.Lock()
	t, ok := m.tasks[id]
	if !ok {
		m.mu.Unlock()
		return false
	}
	t.status, t.stage, t.errMsg = statusCancelled, stageDone, "被手动中断"
	stop := t.cancel
	m.mu.Unlock()
	if stop != nil {
		stop()
	}
	return true
}

// cleanupStale 清掉超时太久的任务记录（并中断它）和过期的冷却。
func (m *manager) cleanupStale() []*task {
	m.mu.Lock()
	now := m.now()
	var stale []*task
	for id, t := range m.tasks {
		if now.Sub(t.start) > staleAfter {
			stale = append(stale, t)
			delete(m.tasks, id)
		}
	}
	for id, c := range m.cooldowns {
		if now.Sub(c.at) > 2*c.d {
			delete(m.cooldowns, id)
		}
	}
	m.mu.Unlock()
	for _, t := range stale {
		if t.cancel != nil {
			t.cancel()
		}
	}
	return stale
}

// snapshot 面板用的任务快照（按开始时间排序，面板顺序稳定）。
func (m *manager) snapshot() []panelView {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	list := make([]*task, 0, len(m.tasks))
	for _, t := range m.tasks {
		list = append(list, t)
	}
	sortTasks(list)
	out := make([]panelView, 0, len(list))
	for _, t := range list {
		out = append(out, panelView{name: t.threadName, progress: progressText(t), elapsed: now.Sub(t.start)})
	}
	return out
}

func sortTasks(list []*task) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j].start.Before(list[j-1].start); j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
}
