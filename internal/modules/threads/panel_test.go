package threads

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func TestSmID(t *testing.T) {
	id := smID("mute", "123", "456")
	if id != "sm:mute:123:456" || len(id) > 100 {
		t.Fatalf("custom_id 不对：%s", id)
	}
	op, th, rest, ok := parseSmID(id)
	if !ok || op != "mute" || th != "123" || len(rest) != 1 || rest[0] != "456" {
		t.Fatalf("解析不对：%s %s %v %v", op, th, rest, ok)
	}
	if _, _, _, ok := parseSmID("sm:sel"); ok {
		t.Fatal("缺帖子 ID 应该失败")
	}
	if _, _, _, ok := parseSmID("pn:k:1"); ok {
		t.Fatal("别的前缀应该失败")
	}
	// 最长的情况也不能超过 Discord 的 100 字符
	long := smID("mute", strings.Repeat("9", 20), strings.Repeat("9", 20))
	if len(long) > 100 {
		t.Fatalf("太长：%d", len(long))
	}
}

func TestPfID(t *testing.T) {
	op, id, ok := parsePfID(pfID("go", "abc123"))
	if !ok || op != "go" || id != "abc123" {
		t.Fatalf("%s %s %v", op, id, ok)
	}
	for _, bad := range []string{"pf:", "pf:go", "pf::x", "sm:go:x"} {
		if _, _, ok := parsePfID(bad); ok {
			t.Errorf("%q 应该解析失败", bad)
		}
	}
}

func TestParseBeijingTime(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		in   string
		want time.Time
	}{
		{"2026-11-20", time.Date(2026, 11, 19, 16, 0, 0, 0, time.UTC)},
		{"2026-11-20 18:30", time.Date(2026, 11, 20, 10, 30, 0, 0, time.UTC)},
		{"2026-11-20T08:05", time.Date(2026, 11, 20, 0, 5, 0, 0, time.UTC)},
		{" 2026-1-2 ", time.Date(2026, 1, 1, 16, 0, 0, 0, time.UTC)},
		{"1763600000", time.Unix(1763600000, 0)},
		{"1763600000123", time.UnixMilli(1763600000123)},
	}
	for _, c := range cases {
		got, err := parseBeijingTime(c.in, now)
		if err != nil || !got.Equal(c.want) {
			t.Errorf("%q → %v %v，应为 %v", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"", "昨天", "2026-02-30", "2026-11-20 25:00", "2026-12-25", "123", "2010-01-01"} {
		if _, err := parseBeijingTime(bad, now); err == nil {
			t.Errorf("%q 应该报错", bad)
		}
	}
	if formatBeijing(time.Date(2026, 11, 20, 10, 30, 0, 0, time.UTC)) != "2026-11-20 18:30" {
		t.Error("formatBeijing 不对")
	}
}

func TestPurgeWindow(t *testing.T) {
	now := time.Now()
	custom := now.Add(-48 * time.Hour)
	if a, b := purgeWindow("1h", custom, now); !a.Equal(now.Add(-time.Hour)) || !b.IsZero() {
		t.Error("1h 不对")
	}
	if a, b := purgeWindow("all", custom, now); !a.IsZero() || !b.IsZero() {
		t.Error("all 不对")
	}
	if a, b := purgeWindow("after", custom, now); !a.Equal(custom) || !b.IsZero() {
		t.Error("after 不对")
	}
	if a, b := purgeWindow("before", custom, now); !a.IsZero() || !b.Equal(custom) {
		t.Error("before 不对")
	}
	if a, _ := purgeWindow("乱写", custom, now); !a.Equal(now.Add(-24 * time.Hour)) {
		t.Error("不认识的范围应按 24 小时")
	}
	if !rangeNeedsTime("after") || !rangeNeedsTime("before") || rangeNeedsTime("7d") {
		t.Error("rangeNeedsTime 不对")
	}
}

func TestPurgeParamsRoundTrip(t *testing.T) {
	p := purgeParams{Channels: []string{"1", "2"}, Users: []string{"7", "8"}, Threads: true,
		After: time.Unix(1700000000, 0)}
	a := &core.Action{Extra: map[string]string{}}
	p.toExtra(a.Extra)
	if !isPanelPurge(a) {
		t.Fatal("应该是面板冲水")
	}
	got, err := paramsFromAction(a)
	if err != nil || !slices.Equal(got.Channels, p.Channels) || !slices.Equal(got.Users, p.Users) ||
		!got.Threads || !got.After.Equal(p.After) || !got.Before.IsZero() {
		t.Fatalf("来回不一致：%+v %v", got, err)
	}
	a.Extra["users"] = ""
	if _, err := paramsFromAction(a); err == nil {
		t.Fatal("没选成员应该报错")
	}
	a.Extra["users"], a.Extra["after"] = "7", "x"
	if _, err := paramsFromAction(a); err == nil {
		t.Fatal("时间坏了应该报错")
	}
}

func TestBuildPanelAction(t *testing.T) {
	now := time.Now()
	d := purgeDraft{ID: "d", ActorID: "me", Origin: "900", Users: []string{"me", "x", "y"}, Range: "7d", NoThreads: true}
	a := buildPanelAction(d, "刷屏", time.Time{}, now)
	if a.Kind != "purge" || a.ID == "" || a.ChannelID != "900" || a.Reason != "刷屏" {
		t.Fatalf("操作不对：%+v", a)
	}
	// 自己的消息也删，但不算对象（不比排位、不占 max_targets）
	if !slices.Equal(a.Targets, []string{"x", "y"}) {
		t.Fatalf("对象不对：%v", a.Targets)
	}
	p, err := paramsFromAction(a)
	if err != nil || p.Threads || !slices.Equal(p.Users, d.Users) || !p.After.Equal(now.Add(-7*24*time.Hour).Truncate(time.Second)) {
		t.Fatalf("参数不对：%+v %v", p, err)
	}
	d.Channels = []string{"1", "2"}
	if a := buildPanelAction(d, "", time.Time{}, now); a.ChannelID != "1" {
		t.Fatal("选了频道就用第一个当主频道")
	}
	lines := strings.Join(describePanelPurge(a), "\n")
	for _, want := range []string{"范围：<#900>（不含聊天频道的子区", "只删：<@me> <@x> <@y>", "理由：刷屏", "之后"} {
		if !strings.Contains(lines, want) {
			t.Errorf("确认卡缺少 %q：\n%s", want, lines)
		}
	}
}

func TestSnowflakeBefore(t *testing.T) {
	at := time.UnixMilli(1700000000000)
	id := snowflakeBefore(at)
	got, err := discordgo.SnowflakeTimestamp(id)
	if err != nil || !got.Equal(at) {
		t.Fatalf("%s → %v %v", id, got, err)
	}
	// 同一毫秒发的消息 ID 都不小于它
	if snowflakeAt(at, 5) <= id && len(snowflakeAt(at, 5)) == len(id) {
		t.Fatal("同一毫秒的消息 ID 应该更大")
	}
	if snowflakeBefore(time.Unix(0, 0)) != "0" {
		t.Fatal("早于起点应该是 0")
	}
}

func TestPickTargets(t *testing.T) {
	now := time.Now()
	after := now.Add(-2 * time.Hour)
	pinned := func(m *discordgo.Message) { m.Pinned = true }
	starter := snowflakeAt(now.Add(-time.Hour), 9)
	msgs := []*discordgo.Message{
		msg(snowflakeAt(now.Add(-time.Minute), 1), "a"),
		msg(snowflakeAt(now.Add(-2*time.Minute), 2), "b"),
		msg(snowflakeAt(now.Add(-3*time.Minute), 3), "a", pinned),
		{ID: snowflakeAt(now.Add(-4*time.Minute), 4)}, // 没有作者
		msg(starter, "a"),
		msg(snowflakeAt(now.Add(-3*time.Hour), 5), "a"), // 早于起点：停
		msg(snowflakeAt(now.Add(-4*time.Hour), 6), "a"),
	}
	users := map[string]bool{"a": true}
	del, scanned, matched, skipped, stop := pickTargets(msgs, starter, users, after)
	if len(del) != 1 || del[0] != msgs[0].ID || scanned != 5 || matched != 3 || skipped != 2 || !stop {
		t.Fatalf("del=%v scanned=%d matched=%d skipped=%d stop=%v", del, scanned, matched, skipped, stop)
	}
	// 不限起点：读完整页、不停
	del, scanned, _, _, stop = pickTargets(msgs, starter, users, time.Time{})
	if len(del) != 3 || scanned != 7 || stop {
		t.Fatalf("不限起点：del=%v scanned=%d stop=%v", del, scanned, stop)
	}
}

func newTestJob() *purgeJob {
	_, cancel := context.WithCancel(context.Background())
	return &purgeJob{a: &core.Action{ID: "j1", ActorID: "me"}, state: jobRunning, cancel: cancel, started: time.Now()}
}

func TestJobControl(t *testing.T) {
	j := newTestJob()
	if msg := j.control("r"); msg == "" {
		t.Fatal("没暂停时继续应该提示")
	}
	if msg := j.control("p"); msg != "" || j.state != jobPaused {
		t.Fatalf("暂停失败：%q %s", msg, j.state)
	}
	// 暂停时 waitRunning 要等，继续后放行
	ctx := context.Background()
	done := make(chan bool)
	go func() { done <- j.waitRunning(ctx) }()
	select {
	case <-done:
		t.Fatal("暂停时不该放行")
	case <-time.After(30 * time.Millisecond):
	}
	if msg := j.control("r"); msg != "" {
		t.Fatal(msg)
	}
	if !<-done {
		t.Fatal("继续后应该放行")
	}
	// 暂停中取消：等待的人要被放走并得到 false
	j.control("p")
	go func() { done <- j.waitRunning(ctx) }()
	time.Sleep(10 * time.Millisecond)
	if msg := j.control("c"); msg != "" || j.state != jobCanceled {
		t.Fatalf("取消失败：%q %s", msg, j.state)
	}
	if <-done {
		t.Fatal("取消后应该返回 false")
	}
	if msg := j.control("c"); msg == "" {
		t.Fatal("已结束的任务再取消应该提示")
	}
	if j.active() {
		t.Fatal("取消后不该算进行中")
	}
}

func TestJobView(t *testing.T) {
	s := jobSnapshot{ID: "j1", State: jobRunning, Current: "55", Users: []string{"a"}, Channels: []string{"1"},
		Stats:   purgeStats{Total: 3, Finished: 1, Scanned: 250, Matched: 12, Deleted: 10, Skipped: 1, Failed: 1},
		Started: time.Now(), Warnings: []string{"w1", "w2", "w3", "w4", "w5", "w6"}}
	embeds, comps := jobView(s)
	desc := embeds[0].Description
	for _, want := range []string{"🔄 正在清理", "频道/子区 1/3", "当前：** <#55>", "已删除 10 条", "（前面还有 1 条）", "· w6"} {
		if !strings.Contains(desc, want) {
			t.Errorf("进度缺少 %q：\n%s", want, desc)
		}
	}
	btnIDs := func(comps []discordgo.MessageComponent) []string {
		var out []string
		for _, r := range comps {
			for _, c := range r.(discordgo.ActionsRow).Components {
				out = append(out, c.(discordgo.Button).CustomID)
			}
		}
		return out
	}
	if got := btnIDs(comps); !slices.Equal(got, []string{"pg:p:j1", "pg:c:j1", "pg:f:j1"}) {
		t.Fatalf("运行中按钮不对：%v", got)
	}
	s.State = jobPaused
	if _, comps = jobView(s); btnIDs(comps)[0] != "pg:r:j1" {
		t.Fatal("暂停时第一个按钮应该是继续")
	}
	s.State, s.Finished = jobDone, time.Now()
	embeds, comps = jobView(s)
	if len(comps) != 0 || strings.Contains(embeds[0].Description, "当前：") {
		t.Fatal("结束后不该有按钮和当前频道")
	}
}

func TestOwnThreadOnly(t *testing.T) {
	cfg := &config.Config{Grants: []config.Grant{
		{Name: "管理", Roles: []string{"admin"}, Actions: map[string]config.Rule{"delete_message": {}}},
		{Name: "帖主", Roles: []string{"member"}, Actions: map[string]config.Rule{"delete_message": {OwnThread: true}, "thread_mute": {OwnThread: true}}},
	}}
	owner := policy.Subject{UserID: "u", RoleIDs: []string{"member"}}
	admin := policy.Subject{UserID: "v", RoleIDs: []string{"member", "admin"}}
	nobody := policy.Subject{UserID: "w"}
	if !ownThreadOnly(cfg, owner, "delete_message") || ownThreadOnly(cfg, admin, "delete_message") || ownThreadOnly(cfg, nobody, "delete_message") {
		t.Fatal("ownThreadOnly 不对")
	}
	if !ownThreadOnly(cfg, admin, "thread_mute") {
		t.Fatal("管理在 thread_mute 上也只有帖主条目")
	}
	thread := &discordgo.Channel{ID: "t", Type: discordgo.ChannelTypeGuildPublicThread, OwnerID: "u"}
	text := &discordgo.Channel{ID: "c", Type: discordgo.ChannelTypeGuildText}
	if ownThreadHint(text, "u") != msgOnlyThread || ownThreadHint(thread, "x") != msgNotOwnCmd || ownThreadHint(thread, "u") != "" {
		t.Fatal("ownThreadHint 不对")
	}
}

func TestMenuOptions(t *testing.T) {
	if len(menuOptions(func(string) bool { return false })) != 0 {
		t.Fatal("什么都不能做时不该有菜单")
	}
	opts := menuOptions(func(k string) bool { return k == "slowmode" || k == "thread_delete" })
	var vals []string
	for _, o := range opts {
		vals = append(vals, o.Value)
	}
	if !slices.Equal(vals, []string{"slowmode", "delete", "more"}) {
		t.Fatalf("菜单不对：%v", vals)
	}
	for _, it := range selfMenuItems {
		if _, ok := core.HandlerFor(it.Kind); !ok {
			t.Errorf("菜单项 %s 的动作 %s 没注册", it.Value, it.Kind)
		}
	}
	if slowmodeLabel(300) != "5分钟" || slowmodeLabel(7) != "7 秒" {
		t.Fatal("slowmodeLabel 不对")
	}
	for _, o := range slowmodeOptions {
		if o.Sec < 0 || o.Sec > maxSlowmode {
			t.Errorf("慢速选项超范围：%v", o)
		}
	}
}

func TestParseMuteDuration(t *testing.T) {
	if d, why := parseMuteDuration("2h"); why != "" || d != 2*time.Hour {
		t.Fatal(d, why)
	}
	for _, bad := range []string{"", "abc", "30s"} {
		if _, why := parseMuteDuration(bad); why == "" {
			t.Errorf("%q 应该报错", bad)
		}
	}
}

func TestDescribeSelfManage(t *testing.T) {
	a := &core.Action{Kind: "thread_lock", ChannelID: "5", Extra: map[string]string{"archive": "1", "selfmanage": "1"}}
	if l := strings.Join(describeThreadOp(a), "\n"); !strings.Contains(l, "锁定并归档") {
		t.Fatal(l)
	}
	a = &core.Action{Kind: "thread_delete", ChannelID: "5", Extra: map[string]string{"step": "2/2"}}
	if l := strings.Join(describeThreadOp(a), "\n"); !strings.Contains(l, "第 2/2 次确认") {
		t.Fatal(l)
	}
	if !isSelf(&core.Action{Extra: map[string]string{"selfmanage": "1"}}) || isSelf(&core.Action{Extra: map[string]string{"self": "1"}}) {
		t.Fatal("isSelf 不对")
	}
}

func TestPanelComponentsLimits(t *testing.T) {
	d := purgeDraft{ID: core.NewID(), Origin: "1", Range: defaultRange}
	comps := panelComponents(d, false)
	if len(comps) > 5 {
		t.Fatalf("一条消息最多 5 行：%d", len(comps))
	}
	// 没选人时「立即开始」不能点
	last := comps[len(comps)-1].(discordgo.ActionsRow)
	if len(last.Components) > 5 {
		t.Fatalf("一行最多 5 个按钮：%d", len(last.Components))
	}
	if b := last.Components[3].(discordgo.Button); b.Label != "立即开始" || !b.Disabled {
		t.Fatal("没选人时不能开始")
	}
	d.Users = []string{"a"}
	last = panelComponents(d, false)[4].(discordgo.ActionsRow)
	if last.Components[3].(discordgo.Button).Disabled {
		t.Fatal("选了人应该能开始")
	}
	// 已经有任务在跑：换成「任务」
	if b := panelComponents(d, true)[4].(discordgo.ActionsRow).Components[3].(discordgo.Button); b.Label != "任务" || b.CustomID != pfID("job", d.ID) {
		t.Fatalf("有任务时应该显示「任务」：%+v", b)
	}
	// 全服务器：频道下拉、子区开关不能点
	d.AllGuild = true
	comps = panelComponents(d, false)
	if !comps[1].(discordgo.ActionsRow).Components[0].(discordgo.SelectMenu).Disabled {
		t.Fatal("全服务器时频道下拉应该禁用")
	}
	if !comps[4].(discordgo.ActionsRow).Components[0].(discordgo.Button).Disabled {
		t.Fatal("全服务器时子区开关应该禁用")
	}
	if c := panelContent(d, ""); !strings.Contains(c, "全服务器") || !strings.Contains(c, "固定包含") {
		t.Fatal(c)
	}
	d.AllGuild = false
	if len(purgeRanges) > 25 {
		t.Fatal("下拉选项最多 25 个")
	}
	if c := panelContent(d, ""); !strings.Contains(c, "默认当前频道") || !strings.Contains(c, "最近 24 小时") {
		t.Fatal(c)
	}
	if got := uniq([]string{"a", "a", "", "b", "c"}, 2); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatal(got)
	}
}

func TestDraftStore(t *testing.T) {
	s := &draftStore{m: map[string]*purgeDraft{}}
	now := time.Now()
	s.put(&purgeDraft{ID: "a", Users: []string{"1"}}, now)
	d, ok := s.get("a", now.Add(time.Minute))
	if !ok {
		t.Fatal("应该拿得到")
	}
	d.Users[0] = "改了"
	if d2, _ := s.get("a", now.Add(time.Minute)); d2.Users[0] != "1" {
		t.Fatal("get 应该返回副本")
	}
	if _, ok := s.get("a", now.Add(time.Minute+draftTTL+time.Second)); ok {
		t.Fatal("过期了不该拿到")
	}
}

func TestWindowText(t *testing.T) {
	at := time.Date(2026, 11, 20, 10, 30, 0, 0, time.UTC)
	if !strings.Contains(windowText(at, time.Time{}), "18:30）之后") || !strings.Contains(windowText(time.Time{}, at), "早于") ||
		!strings.Contains(windowText(time.Time{}, time.Time{}), "全部历史") {
		t.Fatal("windowText 不对")
	}
}

func TestDeleteKind(t *testing.T) {
	if deleteKind("100", "100") != kindDeleteFirstPost || deleteKind("100", "101") != "delete_message" {
		t.Fatal("首楼判断不对")
	}
	l := strings.Join(describeDeleteMessage(&core.Action{Kind: kindDeleteFirstPost, ChannelID: "100", Messages: []string{"100"}}), "\n")
	if !strings.Contains(l, "首楼") {
		t.Fatal(l)
	}
}
