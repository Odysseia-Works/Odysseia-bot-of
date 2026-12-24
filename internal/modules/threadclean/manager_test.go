package threadclean

import (
	"testing"
	"time"
)

// testManager 时间可以拨、延时任务手动执行的 manager。
type testManager struct {
	*manager
	clock   time.Time
	delayed []func()
	delays  []time.Duration
}

func newTestManager() *testManager {
	tm := &testManager{manager: newManager(), clock: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	tm.now = func() time.Time { return tm.clock }
	tm.after = func(d time.Duration, f func()) { tm.delays = append(tm.delays, d); tm.delayed = append(tm.delayed, f) }
	return tm
}

func (tm *testManager) advance(d time.Duration) { tm.clock = tm.clock.Add(d) }

func (tm *testManager) runDelayed() {
	fs := tm.delayed
	tm.delayed, tm.delays = nil, nil
	for _, f := range fs {
		f()
	}
}

func TestCanTriggerCooldown(t *testing.T) {
	m := newTestManager()
	if !m.canTrigger("t") {
		t.Fatal("新子区应该可以触发")
	}
	tk, ok := m.begin("t", "帖", true)
	if !ok || m.canTrigger("t") {
		t.Fatal("正在清理时不能触发")
	}
	// 成员不够，撤销任务：5 分钟检查冷却还在
	m.drop(tk)
	m.advance(299 * time.Second)
	if m.canTrigger("t") {
		t.Fatal("5 分钟内不能再检查")
	}
	m.advance(2 * time.Second)
	if !m.canTrigger("t") {
		t.Fatal("过了 5 分钟应该可以检查")
	}
}

func TestDisabled(t *testing.T) {
	m := newTestManager()
	m.setDisabled("t", true)
	if m.canTrigger("t") {
		t.Fatal("关闭了自动清理不能触发")
	}
	if _, ok := m.begin("t", "帖", true); ok {
		t.Fatal("自动清理不该在关闭的子区开始")
	}
	if _, ok := m.begin("t", "帖", false); !ok {
		t.Fatal("重建清理不看开关")
	}
	m.setDisabled("u", true)
	m.setDisabled("u", false)
	if m.isDisabled("u") {
		t.Fatal("重新开启失败")
	}
}

func TestFinishCooldownAndKeep(t *testing.T) {
	for _, c := range []struct {
		status string
		cd     time.Duration
	}{{statusDone, postClearCooldown}, {statusFailed, checkCooldown}, {statusCancelled, checkCooldown}} {
		m := newTestManager()
		tk, _ := m.begin("t", "帖", true)
		tk.status, tk.stage = c.status, stageDone
		m.finish(tk)
		if m.isActive("t") {
			t.Fatalf("%s：结束的任务不算正在清理", c.status)
		}
		if len(m.snapshot()) != 1 {
			t.Fatalf("%s：结束后要保留 30 秒给面板显示", c.status)
		}
		if len(m.delays) != 1 || m.delays[0] != keepFinished {
			t.Fatalf("%s：保留时间 %v", c.status, m.delays)
		}
		m.runDelayed()
		if len(m.snapshot()) != 0 {
			t.Fatalf("%s：保留期后要移除", c.status)
		}
		m.advance(c.cd - time.Second)
		if m.canTrigger("t") {
			t.Fatalf("%s：冷却应为 %v", c.status, c.cd)
		}
		m.advance(2 * time.Second)
		if !m.canTrigger("t") {
			t.Fatalf("%s：冷却应为 %v", c.status, c.cd)
		}
	}
}

func TestDropKeepsNewerTask(t *testing.T) {
	m := newTestManager()
	old, _ := m.begin("t", "帖", true)
	old.status, old.stage = statusDone, stageDone
	m.finish(old)
	// 保留期内又开始了新任务（比如重建清理）
	nw, ok := m.begin("t", "帖", false)
	if !ok {
		t.Fatal("结束的任务不该挡住新任务")
	}
	m.runDelayed() // 旧任务的保留期到了
	if !m.isActive("t") || m.tasks["t"] != nw {
		t.Fatal("不能误删新任务")
	}
}

func TestManualAndCancel(t *testing.T) {
	m := newTestManager()
	if !m.beginManual("t") || m.beginManual("t") {
		t.Fatal("手动清理不能重复开始")
	}
	if _, ok := m.begin("t", "帖", false); ok {
		t.Fatal("手动清理中不能开始自动任务")
	}
	if m.cancel("t") {
		t.Fatal("手动清理不能被中断（同 Main）")
	}
	m.endManual("t")
	tk, _ := m.begin("t", "帖", false)
	stopped := false
	tk.cancel = func() { stopped = true }
	if !m.cancel("t") || !stopped {
		t.Fatal("中断失败")
	}
	if tk.status != statusCancelled || tk.stage != stageDone || tk.errMsg != "被手动中断" || m.isActive("t") {
		t.Fatalf("中断后状态 %+v", tk)
	}
	// 中断后进度回调不再改状态
	m.progress(tk, false)(1, 2, "progress")
	if tk.status != statusCancelled {
		t.Fatal("中断后被回调改了状态")
	}
	if m.cancel("none") {
		t.Fatal("没有任务时应返回 false")
	}
}

func TestCleanupStale(t *testing.T) {
	m := newTestManager()
	tk, _ := m.begin("t", "帖", false)
	stopped := false
	tk.cancel = func() { stopped = true }
	m.advance(staleAfter - time.Second)
	if len(m.cleanupStale()) != 0 {
		t.Fatal("还没过期")
	}
	m.advance(2 * time.Second)
	if got := m.cleanupStale(); len(got) != 1 || !stopped || len(m.tasks) != 0 {
		t.Fatal("过期任务要被中断并移除")
	}
	if _, ok := m.cooldowns["t"]; ok {
		t.Fatal("过期冷却（超过两倍冷却时间）要清掉")
	}
}
