package threadclean

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const thread = "500000000000000001"

// fakeAPI 模拟一个子区：消息按 ID 递增，成员按加入顺序。
type fakeAPI struct {
	msgs     []*discordgo.Message // 从旧到新
	members  []string
	removed  []string
	failFor  map[string]bool
	calls    int // ChannelMessages 调用次数
	maxPages int // >0 时第几次调用之后报错
}

var base = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func (f *fakeAPI) add(user string, bot bool) {
	id := strconv.Itoa(1000 + len(f.msgs))
	f.msgs = append(f.msgs, &discordgo.Message{ID: id, Author: &discordgo.User{ID: user, Bot: bot},
		Timestamp: base.Add(time.Duration(len(f.msgs)) * time.Minute)})
}

func (f *fakeAPI) ChannelMessages(_ string, limit int, before, after, _ string, _ ...discordgo.RequestOption) ([]*discordgo.Message, error) {
	f.calls++
	if f.maxPages > 0 && f.calls > f.maxPages {
		return nil, errors.New("boom")
	}
	var out []*discordgo.Message
	switch {
	case after != "":
		for _, m := range f.msgs {
			if snowflakeLess(after, m.ID) && len(out) < limit {
				out = append(out, m)
			}
		}
	default:
		for i := len(f.msgs) - 1; i >= 0; i-- {
			m := f.msgs[i]
			if (before == "" || snowflakeLess(m.ID, before)) && len(out) < limit {
				out = append(out, m)
			}
		}
	}
	// Discord 总是从新到旧返回
	sort.Slice(out, func(i, j int) bool { return snowflakeLess(out[j].ID, out[i].ID) })
	return out, nil
}

func (f *fakeAPI) ThreadMembers(string, int, bool, string, ...discordgo.RequestOption) ([]*discordgo.ThreadMember, error) {
	var out []*discordgo.ThreadMember
	for _, m := range f.members {
		if !slices.Contains(f.removed, m) {
			out = append(out, &discordgo.ThreadMember{UserID: m})
		}
	}
	return out, nil
}

func (f *fakeAPI) ThreadMemberRemove(_, id string, _ ...discordgo.RequestOption) error {
	if f.failFor[id] {
		return errors.New("forbidden")
	}
	f.removed = append(f.removed, id)
	return nil
}

func newTestCleaner(t *testing.T, f *fakeAPI) *cleaner {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &cleaner{api: f, store: newCacheStore(st.DB()), log: slog.New(slog.NewTextHandler(io.Discard, nil)), botID: "bot"}
}

func TestIncrementalCache(t *testing.T) {
	f := &fakeAPI{}
	for i := 0; i < 250; i++ {
		f.add(fmt.Sprint("u", i%3), false)
	}
	f.add("otherbot", true)
	c := newTestCleaner(t, f)
	var stages []string
	st, err := c.updateCache(context.Background(), thread, func(_, _ int, s string) {
		if len(stages) == 0 || stages[len(stages)-1] != s {
			stages = append(stages, s)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.Counts["u0"] != 84 || st.Counts["u1"] != 83 || st.Counts["u2"] != 83 || st.Counts["otherbot"] != 0 {
		t.Fatalf("统计不对：%v", st.Counts)
	}
	if !slices.Equal(stages, []string{"stat_start", "stat_progress", "stat_done"}) {
		t.Fatal(stages)
	}
	// u0 最后一条是第 249 条
	if st.LastActive["u0"] != base.Add(249*time.Minute).UnixMilli() {
		t.Fatal("最后发言时间不对")
	}
	// 再来两条：只拉新消息
	f.add("u9", false)
	f.add("u0", false)
	f.calls = 0
	st, err = c.updateCache(context.Background(), thread, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.Counts["u0"] != 85 || st.Counts["u9"] != 1 || st.Counts["u1"] != 83 {
		t.Fatalf("增量统计不对：%v", st.Counts)
	}
	if f.calls != 2 { // 一页新消息 + 一次空页
		t.Fatalf("应只拉新消息，调用了 %d 次", f.calls)
	}
	last, _, _ := c.store.load(context.Background(), thread)
	if last != f.msgs[len(f.msgs)-1].ID {
		t.Fatalf("最后消息 ID %s", last)
	}
}

func TestCacheFetchErrorKeepsProgress(t *testing.T) {
	f := &fakeAPI{maxPages: 1}
	for i := 0; i < 150; i++ {
		f.add("u1", false)
	}
	c := newTestCleaner(t, f)
	st, err := c.updateCache(context.Background(), thread, nil)
	if err != nil || st.Counts["u1"] != 100 {
		t.Fatalf("拉取失败时（同 Main）停下、用已统计的：%v %v", st, err)
	}
	f.maxPages = 0
	st, _ = c.updateCache(context.Background(), thread, nil)
	if st.Counts["u1"] != 150 {
		t.Fatalf("下次从断点继续：%v", st.Counts)
	}
}

func TestRebuildCache(t *testing.T) {
	f := &fakeAPI{}
	for i := 0; i < 300; i++ {
		f.add(fmt.Sprint("u", i%2), false)
	}
	f.add("old", false) // 不影响：它是最新的
	c := newTestCleaner(t, f)
	// 先有一份旧缓存：ghost 在窗口外
	ghost := newStats()
	ghost.Counts["ghost"] = 7
	if err := c.store.save(context.Background(), thread, "1", ghost, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.rebuildCache(context.Background(), thread, 150, nil); err != nil {
		t.Fatal(err)
	}
	last, st, _ := c.store.load(context.Background(), thread)
	if last != f.msgs[len(f.msgs)-1].ID {
		t.Fatalf("锚点应为最新消息，得到 %s", last)
	}
	if st.Counts["old"] != 1 || st.Counts["u0"]+st.Counts["u1"] != 149 {
		t.Fatalf("只统计最近 150 条：%v", st.Counts)
	}
	if st.Counts["ghost"] != 7 {
		t.Fatal("和 Main 一样，窗口外的旧统计保留")
	}
	// 最后发言时间取窗口内最新的一条
	if st.LastActive["u1"] != f.msgs[299].Timestamp.UnixMilli() {
		t.Fatalf("u1 最后发言时间不对")
	}
	// 之后的增量从锚点往后
	f.add("u5", false)
	st2, _ := c.updateCache(context.Background(), thread, nil)
	if st2.Counts["u5"] != 1 || st2.Counts["u0"] != st.Counts["u0"] {
		t.Fatal("重建后增量不对")
	}
}

func TestRebuildEmptyThread(t *testing.T) {
	c := newTestCleaner(t, &fakeAPI{})
	if err := c.rebuildCache(context.Background(), thread, 1000, nil); err != nil {
		t.Fatal(err)
	}
}

// thread1000 1000 人的子区：前 100 人发过言，其余没发言；owner 和 bot 都没发言。
func thread1000() *fakeAPI {
	f := &fakeAPI{members: []string{"owner", "bot"}}
	for i := 0; i < 998; i++ {
		f.members = append(f.members, fmt.Sprint("m", i))
	}
	for i := 0; i < 100; i++ {
		f.add(fmt.Sprint("m", i), false)
	}
	return f
}

func TestClearMembers(t *testing.T) {
	f := thread1000()
	f.failFor = map[string]bool{"m100": true}
	c := newTestCleaner(t, f)
	var last [3]any
	res, err := c.clearMembers(context.Background(), thread, "owner", 950, "测试", func(d, tot int, s string) { last = [3]any{d, tot, s} })
	if err != nil {
		t.Fatal(err)
	}
	if len(f.removed) != 49 || slices.Contains(f.removed, "owner") || slices.Contains(f.removed, "bot") {
		t.Fatalf("移出 %d 人：%v", len(f.removed), f.removed[:3])
	}
	if f.removed[0] != "m101" {
		t.Fatalf("从第一个没发言的开始：%s", f.removed[0])
	}
	if res.RemovedInactive != 49 || res.RemovedActive != 0 || res.FinalCount != 951 {
		t.Fatalf("结果 %+v（失败的不算）", res)
	}
	if last != [3]any{50, 50, "done"} {
		t.Fatal(last)
	}
}

func TestClearMembersActive(t *testing.T) {
	f := thread1000()
	c := newTestCleaner(t, f)
	res, err := c.clearMembers(context.Background(), thread, "owner", 50, "测试", nil)
	if err != nil {
		t.Fatal(err)
	}
	// 898 个没发言的全移，再按最后发言时间移 52 个最早发言的
	if res.RemovedInactive != 898 || res.RemovedActive != 52 || res.FinalCount != 50 {
		t.Fatalf("%+v", res)
	}
	if f.removed[898] != "m0" || f.removed[949] != "m51" {
		t.Fatal("活跃成员按最后发言时间从旧到新")
	}
}

func TestClearDryRunAndPaused(t *testing.T) {
	f := thread1000()
	c := newTestCleaner(t, f)
	c.dryRun = true
	res, err := c.clearMembers(context.Background(), thread, "owner", 950, "测试", nil)
	if err != nil || len(f.removed) != 0 || res.RemovedInactive != 50 || res.FinalCount != 950 {
		t.Fatalf("试运行不移人但报告人数：%+v %v %d", res, err, len(f.removed))
	}
	c.dryRun = false
	c.paused = func(context.Context) bool { return true }
	if _, err := c.clearMembers(context.Background(), thread, "owner", 950, "测试", nil); !errors.Is(err, errPaused) || len(f.removed) != 0 {
		t.Fatalf("暂停时不移人：%v", err)
	}
}

func TestClearUnderThreshold(t *testing.T) {
	f := &fakeAPI{members: []string{"a", "b"}}
	c := newTestCleaner(t, f)
	var stages []string
	res, err := c.clearMembers(context.Background(), thread, "a", 900, "测试", func(_, _ int, s string) { stages = append(stages, s) })
	if err != nil || res != (Result{FinalCount: 2}) || stages[len(stages)-1] != "done" || slices.Contains(stages, "start") {
		t.Fatal(res, err, stages)
	}
}

func TestClearCancelled(t *testing.T) {
	f := thread1000()
	c := newTestCleaner(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.clearMembers(ctx, thread, "owner", 950, "测试", nil); !errors.Is(err, context.Canceled) || len(f.removed) != 0 {
		t.Fatalf("取消后不该移人：%v", err)
	}
}

func TestDisabledStore(t *testing.T) {
	c := newTestCleaner(t, &fakeAPI{})
	ctx := context.Background()
	_ = c.store.setDisabled(ctx, "t1", true)
	_ = c.store.setDisabled(ctx, "t1", true)
	_ = c.store.setDisabled(ctx, "t2", true)
	_ = c.store.setDisabled(ctx, "t2", false)
	got, err := c.store.loadDisabled(ctx)
	if err != nil || len(got) != 1 || !got["t1"] {
		t.Fatal(got, err)
	}
}
