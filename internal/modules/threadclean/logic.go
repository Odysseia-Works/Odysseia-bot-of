package threadclean

// 纯逻辑：选谁移出、冷却判断、任务状态和面板文字。不碰 Discord，方便单测。

import (
	"fmt"
	"sort"
	"strconv"
	"time"
)

// 时间常量和 Odysseia-Main 的 auto_clear.py 一致。
const (
	checkCooldown     = 300 * time.Second  // 普通检查 / 失败后的冷却
	postClearCooldown = 60 * time.Second   // 清理成功后的冷却
	taskTimeout       = 1800 * time.Second // 自动清理超时
	keepFinished      = 30 * time.Second   // 完成/失败的任务保留多久供面板显示
	staleAfter        = taskTimeout + 120*time.Second
	panelInterval     = 30 * time.Second // 有任务时面板多久刷新一次
	rebuildDefault    = 10000            // 重建默认统计最近多少条
)

// ---- 选谁移出（照 thread_clear.py 的 clear_thread_members） ----

// Stats 是一个子区的发言统计。
type Stats struct {
	Counts     map[string]int   // 用户 → 发言数
	LastActive map[string]int64 // 用户 → 最后发言时间（Unix 毫秒）；旧数据可能没有
}

func newStats() *Stats { return &Stats{Counts: map[string]int{}, LastActive: map[string]int64{}} }

// Removal 是计划移出的一个人。
type Removal struct {
	UserID   string
	Inactive bool // 从没发过言（发言数为 0）
}

// PlanRemovals 算出要移出谁，使成员数降到 threshold 以内。members 按 Discord 返回的顺序。
//
//  1. 先移出从没发言的成员（按成员列表顺序）；
//  2. 还超就按活跃度：没有最后发言时间的（旧数据）按发言数从少到多，排在前面；
//     有时间的按最后发言时间从旧到新。
//
// protected（帖主、bot 自己）不移。返回计划移出的人和移完后的预计人数。
func PlanRemovals(members []string, st *Stats, protected map[string]bool, threshold int) ([]Removal, int) {
	current := len(members)
	if current <= threshold {
		return nil, current
	}
	var out []Removal
	picked := map[string]bool{}
	for _, m := range members {
		if current <= threshold {
			break
		}
		if protected[m] || st.Counts[m] != 0 {
			continue
		}
		out = append(out, Removal{UserID: m, Inactive: true})
		picked[m] = true
		current--
	}
	if current > threshold {
		var noTS, hasTS []string
		for _, m := range members {
			if protected[m] || picked[m] {
				continue
			}
			if _, ok := st.LastActive[m]; ok {
				hasTS = append(hasTS, m)
			} else {
				noTS = append(noTS, m)
			}
		}
		// Python 的 sort 是稳定排序，这里也要稳定
		sort.SliceStable(noTS, func(i, j int) bool { return st.Counts[noTS[i]] < st.Counts[noTS[j]] })
		sort.SliceStable(hasTS, func(i, j int) bool { return st.LastActive[hasTS[i]] < st.LastActive[hasTS[j]] })
		for _, m := range append(noTS, hasTS...) {
			if current <= threshold {
				break
			}
			out = append(out, Removal{UserID: m, Inactive: st.Counts[m] == 0})
			current--
		}
	}
	return out, current
}

// ---- 消息 ID ----

// snowflakeLess 比较两个 Discord ID 的先后（ID 越大越新）。
func snowflakeLess(a, b string) bool {
	x, err1 := strconv.ParseUint(a, 10, 64)
	y, err2 := strconv.ParseUint(b, 10, 64)
	if err1 != nil || err2 != nil {
		if len(a) != len(b) {
			return len(a) < len(b)
		}
		return a < b
	}
	return x < y
}

// ---- 任务状态 ----

// 任务阶段，和 Python 的 task.stage 一样。
const (
	stageInit    = "init"
	stageStat    = "stat"
	stageRebuild = "rebuild"
	stageClear   = "clear"
	stageDone    = "done"
)

// 任务状态文字，和 Python 的 task.status 一样。
const (
	statusPreparing  = "准备中"
	statusRunning    = "正在执行"
	statusStat       = "统计消息"
	statusRebuilding = "重建缓存中"
	statusClearing   = "清理中"
	statusDone       = "完成"
	statusFailed     = "失败"
	statusCancelled  = "已取消"
)

// task 是一个自动清理（或重建清理）任务的状态。字段由 manager 加锁读写。
type task struct {
	threadID   string
	threadName string
	status     string
	stage      string
	start      time.Time
	done       int // 清理进度
	total      int
	messages   int // 已统计的消息数
	removed    int
	errMsg     string
	cancel     func()
}

func newTask(threadID, name string, now time.Time) *task {
	return &task{threadID: threadID, threadName: name, status: statusPreparing, stage: stageInit, start: now}
}

// running 任务是否还在进行（完成、失败、已取消的不算）。
func (t *task) running() bool {
	return t.stage != stageDone && t.status != statusDone && t.status != statusFailed
}

// onProgress 按清理流程的回调更新状态（同 Python 的 progress_callback）。
func (t *task) onProgress(done, total int, stage string) {
	switch stage {
	case "stat_start":
		t.stage, t.status = stageStat, statusStat
	case "stat_progress", "stat_done":
		t.messages = done
	case "start":
		t.stage, t.status = stageClear, statusClearing
		t.done, t.total = 0, total
	case "progress":
		t.done, t.total = done, total
	case "done":
		t.stage, t.status = stageDone, statusDone
	}
}

// onRebuildProgress 重建阶段的回调（同 Python 的 rebuild_progress_cb）。
func (t *task) onRebuildProgress(done int, stage string) {
	switch stage {
	case "stat_start":
		t.stage, t.status = stageRebuild, statusRebuilding
	case "stat_progress", "stat_done":
		t.messages = done
	}
}

// ---- 冷却 ----

type cooldown struct {
	at time.Time
	d  time.Duration
}

// coolingDown 是否还在冷却中。
func coolingDown(c cooldown, ok bool, now time.Time) bool {
	return ok && now.Sub(c.at) < c.d
}

// ---- 状态面板（日志频道里那条「🤖 自动清理任务状态」） ----

const panelTitle = "🤖 自动清理任务状态"

// discord.py 的颜色
const (
	colorBlue   = 0x3498db
	colorGreen  = 0x2ecc71
	colorOrange = 0xe67e22
	colorRed    = 0xe74c3c
	colorGrey   = 0x808080
)

// durationText 「3分20秒」。
func durationText(d time.Duration) string {
	sec := int(d / time.Second)
	if sec < 0 {
		sec = 0
	}
	return fmt.Sprintf("%d分%d秒", sec/60, sec%60)
}

// progressText 面板里一个任务的进度说明。
func progressText(t *task) string {
	var s string
	switch t.stage {
	case stageRebuild:
		s = fmt.Sprintf("🔧 重建缓存: 已统计 %d 条消息", t.messages)
	case stageStat:
		s = fmt.Sprintf("📊 统计阶段: 已处理 %d 条消息", t.messages)
	case stageClear:
		if t.total > 0 {
			s = fmt.Sprintf("🧹 清理阶段: %d/%d (%d%%)", t.done, t.total, t.done*100/t.total)
		} else {
			s = "🧹 清理阶段: 准备中"
		}
	case stageDone:
		s = fmt.Sprintf("✅ 已完成: 移除了 %d 名成员", t.removed)
	default:
		s = "⏳ " + t.status
	}
	if t.errMsg != "" {
		s = "❌ 失败: " + t.errMsg
	}
	return s
}

// panelView 是面板里一个任务的快照。
type panelView struct {
	name     string
	progress string
	elapsed  time.Duration
}

// panelEmbedFor 生成面板 embed。views 为空时是「暂无」。
func panelEmbedFor(views []panelView, now time.Time) (title, desc string, color int, fields [][2]string) {
	if len(views) == 0 {
		return panelTitle, "暂无正在进行的自动清理任务", colorGreen, nil
	}
	for _, v := range views {
		fields = append(fields, [2]string{"📝 " + v.name, fmt.Sprintf("%s\n⏱️ 运行时间: %s", v.progress, durationText(v.elapsed))})
	}
	return panelTitle, fmt.Sprintf("当前有 %d 个自动清理任务", len(views)), colorOrange, fields
}

// ---- 手动清理的进度 embed（同 cog.py 的 progress_hook） ----

type progressField struct{ name, value string }

// manualProgress 记着手动清理进度 embed 的内容。
type manualProgress struct {
	title  string
	color  int
	fields []progressField
}

func newManualProgress() *manualProgress {
	return &manualProgress{title: "准备开始…", color: colorOrange}
}

func (p *manualProgress) setField(i int, name, value string) {
	if len(p.fields) <= i {
		p.fields = append(p.fields, progressField{name, value})
		return
	}
	p.fields[i] = progressField{name, value}
}

func pct(done, total int) int {
	if total == 0 {
		return 0
	}
	return done * 100 / total
}

// apply 按回调更新。返回 true 表示这是阶段变化（要马上刷新，不节流）。
func (p *manualProgress) apply(done, total int, stage string) bool {
	switch stage {
	case "stat_start":
		p.title = "正在统计消息…"
		p.setField(0, "统计", "开始统计…")
		return true
	case "stat_progress":
		p.setField(0, "统计", fmt.Sprintf("已读取 **%d** 条消息…", done))
		return false
	case "stat_done":
		p.setField(0, "统计", fmt.Sprintf("统计完成，共 **%d** 条消息。", done))
		p.fields = append(p.fields, progressField{"清理", "等待开始…"})
		p.title = "正在清理子区…"
		return true
	case "start":
		for len(p.fields) < 2 {
			p.fields = append(p.fields, progressField{"清理", "0/0 (0%)"})
		}
		p.setField(1, "清理", fmt.Sprintf("%d/%d （%d%%）", done, total, pct(done, total)))
		return true
	case "progress":
		p.setField(1, "清理", fmt.Sprintf("%d/%d （%d%%）", done, total, pct(done, total)))
		return done == total
	case "done":
		p.color = colorGreen
		p.title = "清理完成"
		if len(p.fields) >= 2 {
			p.setField(1, "清理", "完成！")
		}
		return true
	}
	return false
}

// ---- 结果文字 ----

// Result 一次清理的结果。
type Result struct {
	RemovedInactive int
	RemovedActive   int
	FinalCount      int
}

const dryRunNote = "\n🧪 试运行：以上是将会移出的人数，没有真的移出任何人"

func resultLines(r Result, bullet, remainLabel string) string {
	return fmt.Sprintf("%s 已移除未发言成员：**%d** 人\n%s 已移除低活跃成员：**%d** 人\n%s **%d** 人",
		bullet, r.RemovedInactive, bullet, r.RemovedActive, remainLabel, r.FinalCount)
}

// autoSummary 自动清理完成后发到子区的说明（同 auto_clear.py）。
func autoSummary(r Result, dryRun bool) string {
	s := resultLines(r, "🔹", "子区当前成员约为")
	if dryRun {
		s += dryRunNote
	}
	return s
}

// rebuildSummary 重建清理完成后发到子区的说明。
func rebuildSummary(r Result, limit int, dryRun bool) string {
	s := fmt.Sprintf("📊 已统计最近 **%d** 条消息\n", limit) + resultLines(r, "🔹", "子区当前成员约为")
	if dryRun {
		s += dryRunNote
	}
	return s
}

// manualSummary 手动清理完成的说明（同 cog.py 的 final_embed）。
func manualSummary(r Result, dryRun bool) string {
	s := resultLines(r, "🔸", "现在子区成员约为")
	if dryRun {
		s += dryRunNote
	}
	return s
}

// confirmDesc 手动清理确认框的说明。
func confirmDesc(name string, count, threshold int) string {
	return fmt.Sprintf("要清理 【%s】 里不活跃的成员吗？\n\n**至少会移出 %d 人**\n先移出从没发言的成员，不够再移出发言最少的\n被移出的成员之后还能重新加入子区",
		name, count-threshold)
}

// autoInfo 自动清理开关里的「达到 N 人时清理约 M 名」。默认 999/950 时是 1000 / 50。
func autoInfo(trigger, target int) (reach, about int) {
	return trigger + 1, trigger + 1 - target
}
