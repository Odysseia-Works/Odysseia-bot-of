package threadclean

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func ids(rs []Removal) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.UserID
	}
	return out
}

func TestPlanUnderThreshold(t *testing.T) {
	rs, n := PlanRemovals([]string{"a", "b"}, newStats(), nil, 2)
	if len(rs) != 0 || n != 2 {
		t.Fatalf("没超阈值不该移人：%v %d", rs, n)
	}
}

func TestPlanInactiveFirstInMemberOrder(t *testing.T) {
	st := newStats()
	st.Counts["a"] = 5
	st.LastActive["a"] = 100
	// x、y、z 没发言；只需移出 2 人，按成员列表顺序取前两个
	rs, n := PlanRemovals([]string{"x", "a", "y", "z"}, st, nil, 2)
	if got := ids(rs); !slices.Equal(got, []string{"x", "y"}) || n != 2 {
		t.Fatalf("得到 %v %d", got, n)
	}
	for _, r := range rs {
		if !r.Inactive {
			t.Fatal("未发言的要标成 Inactive")
		}
	}
}

func TestPlanActiveOrdering(t *testing.T) {
	st := newStats()
	// 旧数据（没有时间戳）：按发言数从少到多，排在有时间戳的前面
	st.Counts["old3"] = 3
	st.Counts["old1"] = 1
	st.Counts["old1b"] = 1
	// 有时间戳：按最后发言时间从旧到新，和发言数无关
	st.Counts["new"] = 1
	st.LastActive["new"] = 300
	st.Counts["mid"] = 100
	st.LastActive["mid"] = 200
	st.Counts["oldest"] = 999
	st.LastActive["oldest"] = 100
	members := []string{"owner", "bot", "silent", "new", "old3", "mid", "old1", "oldest", "old1b"}
	protected := map[string]bool{"owner": true, "bot": true}
	rs, n := PlanRemovals(members, st, protected, 1)
	want := []string{"silent", "old1", "old1b", "old3", "oldest", "mid", "new"}
	if got := ids(rs); !slices.Equal(got, want) {
		t.Fatalf("顺序不对：得到 %v，应为 %v", got, want)
	}
	// 保护的人不移，所以降不到 1
	if n != 2 {
		t.Fatalf("预计剩 %d", n)
	}
	if !rs[0].Inactive || rs[1].Inactive {
		t.Fatal("Inactive 标记不对")
	}
}

func TestPlanStopsAtThreshold(t *testing.T) {
	st := newStats()
	members := []string{}
	for i := 0; i < 1000; i++ {
		u := fmt.Sprint("u", i)
		members = append(members, u)
		if i%2 == 0 {
			st.Counts[u] = 1
			st.LastActive[u] = int64(i)
		}
	}
	rs, n := PlanRemovals(members, st, map[string]bool{"u1": true}, 950)
	if len(rs) != 50 || n != 950 {
		t.Fatalf("应移 50 人到 950，得到 %d / %d", len(rs), n)
	}
	if rs[0].UserID != "u3" { // u1 受保护
		t.Fatalf("第一个应是 u3，得到 %s", rs[0].UserID)
	}
	// 全部未发言的都移了也不够时，才动发言的
	rs, _ = PlanRemovals(members, st, nil, 400)
	if len(rs) != 600 || rs[500].UserID != "u0" || rs[501].UserID != "u2" {
		t.Fatalf("得到 %d 人，第 501 个 %s", len(rs), rs[500].UserID)
	}
}

func TestSnowflakeLess(t *testing.T) {
	if !snowflakeLess("999", "1000") || snowflakeLess("1000", "999") || !snowflakeLess("1300000000000000001", "1300000000000000002") {
		t.Fatal("ID 比较不对")
	}
}

func TestProgressText(t *testing.T) {
	tk := newTask("1", "帖", time.Now())
	if got := progressText(tk); got != "⏳ 准备中" {
		t.Fatal(got)
	}
	tk.onProgress(0, 0, "stat_start")
	tk.onProgress(250, 0, "stat_progress")
	if got := progressText(tk); got != "📊 统计阶段: 已处理 250 条消息" {
		t.Fatal(got)
	}
	tk.onProgress(0, 50, "start")
	if got := progressText(tk); got != "🧹 清理阶段: 0/50 (0%)" {
		t.Fatal(got)
	}
	tk.onProgress(25, 50, "progress")
	if got := progressText(tk); got != "🧹 清理阶段: 25/50 (50%)" {
		t.Fatal(got)
	}
	tk.onProgress(50, 50, "done")
	tk.removed = 48
	if got := progressText(tk); got != "✅ 已完成: 移除了 48 名成员" || tk.status != statusDone || tk.running() {
		t.Fatal(got)
	}
	tk.errMsg = "被手动中断"
	if got := progressText(tk); got != "❌ 失败: 被手动中断" {
		t.Fatal(got)
	}
	tk2 := newTask("2", "帖", time.Now())
	tk2.stage = stageClear
	if got := progressText(tk2); got != "🧹 清理阶段: 准备中" {
		t.Fatal(got)
	}
	tk2.onRebuildProgress(0, "stat_start")
	tk2.onRebuildProgress(300, "stat_progress")
	if got := progressText(tk2); got != "🔧 重建缓存: 已统计 300 条消息" || tk2.status != statusRebuilding {
		t.Fatal(got)
	}
}

func TestPanelEmbed(t *testing.T) {
	title, desc, color, fields := panelEmbedFor(nil, time.Now())
	if title != "🤖 自动清理任务状态" || desc != "暂无正在进行的自动清理任务" || color != colorGreen || fields != nil {
		t.Fatal("空面板不对")
	}
	_, desc, color, fields = panelEmbedFor([]panelView{{name: "某帖", progress: "🧹 清理阶段: 准备中", elapsed: 125 * time.Second}}, time.Now())
	if desc != "当前有 1 个自动清理任务" || color != colorOrange || fields[0][0] != "📝 某帖" ||
		fields[0][1] != "🧹 清理阶段: 准备中\n⏱️ 运行时间: 2分5秒" {
		t.Fatalf("%s %v", desc, fields)
	}
}

func TestManualProgress(t *testing.T) {
	p := newManualProgress()
	if p.title != "准备开始…" {
		t.Fatal(p.title)
	}
	p.apply(0, 0, "stat_start")
	p.apply(100, 0, "stat_progress")
	if p.fields[0].value != "已读取 **100** 条消息…" {
		t.Fatal(p.fields)
	}
	p.apply(120, 0, "stat_done")
	if p.title != "正在清理子区…" || len(p.fields) != 2 || p.fields[1].value != "等待开始…" || p.fields[0].value != "统计完成，共 **120** 条消息。" {
		t.Fatal(p.fields)
	}
	p.apply(0, 4, "start")
	if p.fields[1].value != "0/4 （0%）" {
		t.Fatal(p.fields[1])
	}
	if p.apply(1, 4, "progress") {
		t.Fatal("中间进度不该强制刷新")
	}
	if p.fields[1].value != "1/4 （25%）" {
		t.Fatal(p.fields[1])
	}
	p.apply(4, 4, "done")
	if p.title != "清理完成" || p.color != colorGreen || p.fields[1].value != "完成！" {
		t.Fatal(p)
	}
	// 统计完就发现不用清理：直接 done，没有清理字段
	q := newManualProgress()
	q.apply(0, 0, "done")
	if q.title != "清理完成" || len(q.fields) != 0 {
		t.Fatal(q)
	}
}

func TestTexts(t *testing.T) {
	r := Result{RemovedInactive: 30, RemovedActive: 20, FinalCount: 950}
	if s := autoSummary(r, false); s != "🔹 已移除未发言成员：**30** 人\n🔹 已移除低活跃成员：**20** 人\n子区当前成员约为 **950** 人" {
		t.Fatal(s)
	}
	if s := manualSummary(r, false); !strings.HasPrefix(s, "🔸 已移除未发言成员：**30** 人") || !strings.HasSuffix(s, "现在子区成员约为 **950** 人") {
		t.Fatal(s)
	}
	if s := rebuildSummary(r, 10000, true); !strings.HasPrefix(s, "📊 已统计最近 **10000** 条消息\n🔹") || !strings.Contains(s, "试运行") {
		t.Fatal(s)
	}
	if s := confirmDesc("帖", 1000, 900); !strings.Contains(s, "要清理 【帖】 里不活跃的成员吗？") || !strings.Contains(s, "**至少会移出 100 人**") {
		t.Fatal(s)
	}
	if reach, about := autoInfo(999, 950); reach != 1000 || about != 50 {
		t.Fatal(reach, about)
	}
	if s := durationText(61 * time.Second); s != "1分1秒" {
		t.Fatal(s)
	}
}

func TestIsAdmin(t *testing.T) {
	cfg := &config.Config{SuperUsers: []string{"su"}}
	cfg.ThreadClean.Admins = []string{"roleA", "userA"}
	cfg.Grants = []config.Grant{
		{Name: "帖主", Roles: []string{"verified"}, Actions: map[string]config.Rule{"thread_kick": {OwnThread: true}}},
		{Name: "版主", Roles: []string{"mod"}, Actions: map[string]config.Rule{"thread_kick": {Scope: []string{"forumX"}}}},
		{Name: "管理", Roles: []string{"admin"}, Actions: map[string]config.Rule{"thread_kick": {}}},
	}
	chain := []string{"thread", "forumY", "cat"}
	cases := []struct {
		s     policy.Subject
		perms int64
		want  bool
	}{
		{policy.Subject{UserID: "u"}, discordgo.PermissionAdministrator, true},
		{policy.Subject{UserID: "su"}, 0, true},
		{policy.Subject{UserID: "userA"}, 0, true},
		{policy.Subject{UserID: "u", RoleIDs: []string{"roleA"}}, 0, true},
		{policy.Subject{UserID: "u", RoleIDs: []string{"verified"}}, 0, false}, // 只能管自己帖子
		{policy.Subject{UserID: "u", RoleIDs: []string{"mod"}}, 0, false},      // 不在管辖范围
		{policy.Subject{UserID: "u", RoleIDs: []string{"admin"}}, 0, true},
		{policy.Subject{UserID: "u"}, discordgo.PermissionManageThreads, false},
	}
	for i, c := range cases {
		if got := isAdmin(cfg, c.s, c.perms, chain); got != c.want {
			t.Errorf("第 %d 个：得到 %v", i, got)
		}
	}
	if !isAdmin(cfg, policy.Subject{UserID: "u", RoleIDs: []string{"mod"}}, 0, []string{"thread", "forumX"}) {
		t.Error("版主在自己的论坛里应该算管理员")
	}
}
