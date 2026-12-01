package archive

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

// snow 生成某个时间对应的雪花 ID（低位用 seq 区分）。
func snow(t time.Time, seq uint64) string {
	ms := uint64(t.UnixMilli() - discordEpoch)
	return strconv.FormatUint(ms<<22|seq, 10)
}

// th 造一个普通帖子：id 为序号，最后活动在 ago 之前。
func th(id int, ago time.Duration) Thread {
	return Thread{ID: fmt.Sprintf("%d", 1000+id), Name: fmt.Sprintf("帖%d", id), ParentID: "forum", LastActive: now.Add(-ago)}
}

func ids(list []Planned) []string {
	var out []string
	for _, p := range list {
		out = append(out, p.ID)
	}
	return out
}

func keepIDs(list []Thread) []string {
	var out []string
	for _, t := range list {
		out = append(out, t.ID)
	}
	return out
}

func eq(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s：得到 %v，期望 %v", what, got, want)
	}
}

const day = 24 * time.Hour

func base() Params {
	return Params{Now: now, InactiveAfter: 7 * day, MaxActive: 900, KeepAlive: 48 * time.Hour}
}

func TestSnowflakeTime(t *testing.T) {
	// Discord 文档里的例子：175928847299117063 → 2016-04-30 11:18:25.796 UTC
	got, ok := SnowflakeTime("175928847299117063")
	want := time.Date(2016, 4, 30, 11, 18, 25, 796*int(time.Millisecond), time.UTC)
	if !ok || !got.Equal(want) {
		t.Fatalf("得到 %v，期望 %v", got, want)
	}
	for _, bad := range []string{"", "abc", "0", "-5"} {
		if _, ok := SnowflakeTime(bad); ok {
			t.Fatalf("%q 不应该能解析", bad)
		}
	}
}

func TestLastActivity(t *testing.T) {
	created := now.Add(-30 * day)
	msg := now.Add(-2 * day)
	tid := snow(created, 1)

	if got := LastActivity(tid, snow(msg, 2)); !got.Equal(msg) {
		t.Fatalf("有 last_message_id 时应该用它：%v", got)
	}
	if got := LastActivity(tid, ""); !got.Equal(created) {
		t.Fatalf("没有 last_message_id 时应该用创建时间：%v", got)
	}
	if got := LastActivity(tid, "垃圾"); !got.Equal(created) {
		t.Fatalf("last_message_id 不合法时应该用创建时间：%v", got)
	}
	// 从旧消息开出来的帖子：last_message_id 早于帖子，取帖子创建时间
	if got := LastActivity(tid, snow(created.Add(-time.Hour), 3)); !got.Equal(created) {
		t.Fatalf("last_message_id 早于帖子时应该用创建时间：%v", got)
	}
}

func TestInactiveArchived(t *testing.T) {
	threads := []Thread{
		th(1, 8*day),             // 归档
		th(2, 6*day),             // 不动
		th(3, 30*day),            // 归档
		th(4, 7*day),             // 刚好 7 天，不算超过
		th(5, 7*day+time.Second), // 归档
	}
	p := Compute(threads, base())
	eq(t, "归档", ids(p.Archive), []string{"1003", "1001", "1005"})
	if p.Inactive != 3 || p.OverCap != 0 || p.Total != 5 {
		t.Fatalf("统计不对：%+v", p)
	}
	for _, a := range p.Archive {
		if a.Reason != ReasonInactive {
			t.Fatalf("原因应该是无活动：%+v", a)
		}
	}
}

func TestOverCapOldestFirst(t *testing.T) {
	var threads []Thread
	// 10 个帖子，都在 7 天内，活动时间 1..10 小时前
	for i := 1; i <= 10; i++ {
		threads = append(threads, th(i, time.Duration(i)*time.Hour))
	}
	pr := base()
	pr.MaxActive = 7
	p := Compute(threads, pr)
	// 超 3 个，从最久没动静的开始：10、9、8 小时前
	eq(t, "超上限归档", ids(p.Archive), []string{"1010", "1009", "1008"})
	if p.OverCap != 3 || p.Inactive != 0 {
		t.Fatalf("统计不对：%+v", p)
	}
	if p.Remaining(len(p.Archive)) != 7 {
		t.Fatalf("归档后应该剩 7 个，得到 %d", p.Remaining(len(p.Archive)))
	}
}

func TestInactiveThenOverCap(t *testing.T) {
	threads := []Thread{
		th(1, 10*day), // 无活动
		th(2, 9*day),  // 无活动
		th(3, 5*day),  // 超上限挤掉
		th(4, 4*day),  // 超上限挤掉
		th(5, 3*day),
		th(6, 1*day),
	}
	pr := base()
	pr.MaxActive = 2
	p := Compute(threads, pr)
	eq(t, "归档", ids(p.Archive), []string{"1001", "1002", "1003", "1004"})
	if p.Inactive != 2 || p.OverCap != 2 {
		t.Fatalf("统计不对：%+v", p)
	}
	if p.Archive[2].Reason != ReasonOverCap || p.Archive[0].Reason != ReasonInactive {
		t.Fatalf("原因不对：%+v", p.Archive)
	}
}

func TestInactiveAloneEnoughForCap(t *testing.T) {
	threads := []Thread{th(1, 10*day), th(2, 9*day), th(3, 1*day)}
	pr := base()
	pr.MaxActive = 2
	p := Compute(threads, pr)
	// 归档 2 个无活动后只剩 1 个，不需要再挤
	eq(t, "归档", ids(p.Archive), []string{"1001", "1002"})
	if p.OverCap != 0 {
		t.Fatalf("不应再挤：%+v", p)
	}
}

func TestPinnedLockedExcludedCountButNotArchived(t *testing.T) {
	pinned := th(1, 30*day)
	pinned.Pinned = true
	locked := th(2, 30*day)
	locked.Locked = true
	exForum := th(3, 30*day)
	exForum.ParentID = "exforum"
	exCat := th(4, 30*day)
	exCat.ParentID = "otherforum"
	exCat.CategoryID = "excat"
	normal1 := th(5, 1*time.Hour)
	normal2 := th(6, 2*time.Hour)
	normal3 := th(7, 3*time.Hour)

	pr := base()
	pr.MaxActive = 5
	pr.Exclude = map[string]bool{"exforum": true, "excat": true}
	p := Compute([]Thread{pinned, locked, exForum, exCat, normal1, normal2, normal3}, pr)

	// 总数 7，上限 5：只有 3 个普通帖可挤，挤最老的 2 个；置顶、锁定、排除的都计数但不动
	eq(t, "归档", ids(p.Archive), []string{"1007", "1006"})
	if p.Total != 7 || p.Pinned != 1 || p.Locked != 1 || p.Excluded != 2 {
		t.Fatalf("统计不对：%+v", p)
	}
}

func TestOverCapNotEnoughCandidates(t *testing.T) {
	var threads []Thread
	for i := 1; i <= 5; i++ {
		x := th(i, time.Hour)
		x.Locked = true
		threads = append(threads, x)
	}
	threads = append(threads, th(9, 2*time.Hour))
	pr := base()
	pr.MaxActive = 1
	p := Compute(threads, pr)
	// 需要挤 5 个但只有 1 个候选，挑完为止
	eq(t, "归档", ids(p.Archive), []string{"1009"})
}

func TestExcludedHelper(t *testing.T) {
	x := Thread{ID: "t", ParentID: "p", CategoryID: "c"}
	cases := []struct {
		ex   map[string]bool
		want bool
	}{
		{nil, false},
		{map[string]bool{"z": true}, false},
		{map[string]bool{"t": true}, true},
		{map[string]bool{"p": true}, true},
		{map[string]bool{"c": true}, true},
	}
	for _, c := range cases {
		if got := Excluded(x, c.ex); got != c.want {
			t.Fatalf("Excluded(%v) = %v，期望 %v", c.ex, got, c.want)
		}
	}
	// 没有类别时空字符串不应该命中
	if Excluded(Thread{ID: "t", ParentID: "p"}, map[string]bool{"": true}) {
		t.Fatal("空 ID 不应该命中")
	}
}

func TestKeepAlive(t *testing.T) {
	mk := func(id int, lastActive time.Duration) Thread {
		x := th(id, lastActive)
		x.Pinned = true
		return x
	}
	a := mk(1, 10*day)       // 没有保活记录，最后活动很久以前 → 保活
	b := mk(2, 10*day)       // 1 小时前刚保活过 → 不保活
	c := mk(3, 10*day)       // 49 小时前保活过 → 保活
	d := mk(4, 1*time.Hour)  // 1 小时前有人说话 → 不保活
	e := mk(5, 48*time.Hour) // 刚好 48 小时 → 保活
	f := mk(6, 10*day)       // 锁定的置顶帖也保活
	f.Locked = true
	g := mk(7, 10*day) // 在排除名单里的置顶帖也保活（排除只管不归档）
	g.ParentID = "ex"

	pr := base()
	pr.Exclude = map[string]bool{"ex": true}
	pr.LastBump = map[string]time.Time{
		b.ID: now.Add(-time.Hour),
		c.ID: now.Add(-49 * time.Hour),
	}
	p := Compute([]Thread{a, b, c, d, e, f, g}, pr)
	eq(t, "保活", keepIDs(p.KeepAlive), []string{"1001", "1003", "1005", "1006", "1007"})
	if len(p.Archive) != 0 {
		t.Fatalf("置顶帖不应该归档：%v", ids(p.Archive))
	}
	if p.Pinned != 7 {
		t.Fatalf("置顶数不对：%d", p.Pinned)
	}
}

func TestDefaults(t *testing.T) {
	// 参数全空时用默认值：7 天、900、48 小时
	threads := []Thread{th(1, 8*day), th(2, 6*day)}
	pinned := th(3, 49*time.Hour)
	pinned.Pinned = true
	threads = append(threads, pinned)
	p := Compute(threads, Params{Now: now})
	eq(t, "归档", ids(p.Archive), []string{"1001"})
	eq(t, "保活", keepIDs(p.KeepAlive), []string{"1003"})
}

func TestStableOrderSameTime(t *testing.T) {
	a := Thread{ID: "200", LastActive: now.Add(-10 * day)}
	b := Thread{ID: "1000", LastActive: now.Add(-10 * day)}
	c := Thread{ID: "30", LastActive: now.Add(-10 * day)}
	p := Compute([]Thread{b, a, c}, base())
	// 时间相同按 ID 数值从小到大
	eq(t, "归档", ids(p.Archive), []string{"30", "200", "1000"})
}

func TestEmpty(t *testing.T) {
	p := Compute(nil, base())
	if p.Total != 0 || len(p.Archive) != 0 || len(p.KeepAlive) != 0 {
		t.Fatalf("空列表应该什么都不做：%+v", p)
	}
}

func TestLargeServer(t *testing.T) {
	// 模拟 1000 个活跃帖：100 个超过 7 天，其余 900 个分布在 7 天内；上限 850
	var threads []Thread
	for i := 0; i < 1000; i++ {
		ago := time.Duration(i) * 10 * time.Minute // 0 ~ 约 6.9 天
		if i >= 900 {
			ago = 8*day + time.Duration(i)*time.Minute
		}
		threads = append(threads, th(i, ago))
	}
	pr := base()
	pr.MaxActive = 850
	p := Compute(threads, pr)
	if p.Inactive != 100 || p.OverCap != 50 || len(p.Archive) != 150 {
		t.Fatalf("统计不对：inactive=%d overcap=%d total=%d", p.Inactive, p.OverCap, len(p.Archive))
	}
	if p.Remaining(len(p.Archive)) != 850 {
		t.Fatalf("应该降到 850，得到 %d", p.Remaining(len(p.Archive)))
	}
	// 结果从老到新
	for i := 1; i < len(p.Archive); i++ {
		if p.Archive[i].LastActive.Before(p.Archive[i-1].LastActive) {
			t.Fatalf("归档列表没有从老到新排：第 %d 个", i)
		}
	}
	// 被挤掉的应该是 7 天内最老的 50 个（序号 850~899）
	for _, a := range p.Archive {
		n, _ := strconv.Atoi(a.ID)
		n -= 1000
		if n < 850 {
			t.Fatalf("不该归档较新的帖子 %d", n)
		}
	}
}

// 缓冲：没过触发线不挤；过了一次挤回上限。
func TestTriggerBuffer(t *testing.T) {
	var threads []Thread
	for i := 1; i <= 6; i++ {
		threads = append(threads, th(i, time.Duration(7-i)*time.Hour))
	}
	pr := base()
	pr.MaxActive = 3
	pr.TriggerActive = 6
	if p := Compute(threads, pr); len(p.Archive) != 0 {
		t.Fatalf("6 个没超过触发线 6，不应挤：%v", ids(p.Archive))
	}
	threads = append(threads, th(7, 0))
	p := Compute(threads, pr)
	eq(t, "归档", ids(p.Archive), []string{"1001", "1002", "1003", "1004"})
	if p.OverCap != 4 {
		t.Fatalf("应挤回上限 3：%+v", p)
	}
	// 触发线不大于上限＝没有缓冲
	pr.TriggerActive = 2
	if p := Compute(threads, pr); p.OverCap != 4 {
		t.Fatalf("触发线小于上限时应按上限挤：%+v", p)
	}
}

// 长期无活动的先扣掉再看触发线。
func TestTriggerAfterInactive(t *testing.T) {
	threads := []Thread{th(1, 10*day), th(2, 3*time.Hour), th(3, 2*time.Hour), th(4, time.Hour), th(5, 0)}
	pr := base()
	pr.MaxActive = 2
	pr.TriggerActive = 4
	p := Compute(threads, pr)
	eq(t, "归档", ids(p.Archive), []string{"1001"})
	if p.OverCap != 0 {
		t.Fatalf("扣掉无活动后剩 4 个，没超过触发线：%+v", p)
	}
}
