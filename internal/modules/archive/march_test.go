package archive

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// 以下测试覆盖 archive-bot 3 月版（350c684）的可选规则（新帖保护、优先频道、回顶消息），以及 11-19 版的报告格式。

// thAt 造一个帖子：帖子 ID 的雪花时间是 created，最后活动在 lastAgo 之前，上级频道 parent。
func thAt(seq uint64, parent string, created time.Time, lastAgo time.Duration) Thread {
	return Thread{ID: snow(created, seq), Name: fmt.Sprint("帖", seq), ParentID: parent, LastActive: now.Add(-lastAgo)}
}

func marchParams(max int) Params {
	return Params{
		Now:         now,
		InactiveOff: true,
		MaxActive:   max,
		Protected:   map[string]bool{"protected": true},
		ProtectNew:  7 * 24 * time.Hour,
		Priority:    map[string]bool{"priority": true},
	}
}

func TestMarchNoInactiveRule(t *testing.T) {
	// 没超上限时，哪怕 30 天没动静也不归档（3 月版没有「多少天没动静」这条）。
	threads := []Thread{th(1, 30*24*time.Hour), th(2, time.Hour)}
	p := Compute(threads, marchParams(10))
	if len(p.Archive) != 0 || p.Inactive != 0 {
		t.Fatalf("没超上限不该归档：%v", ids(p.Archive))
	}
}

func TestMarchPriorityFirst(t *testing.T) {
	old := now.Add(-60 * 24 * time.Hour)
	threads := []Thread{
		thAt(1, "forum", old, 20*24*time.Hour), // 最旧的普通帖
		thAt(2, "priority", old, time.Minute),  // 刚有人说话的优先频道帖
		thAt(3, "forum", old, 10*24*time.Hour),
		thAt(4, "priority", old, 2*time.Hour),
	}
	p := Compute(threads, marchParams(1)) // 要挤 3 个
	got := ids(p.Archive)
	want := []string{threads[3].ID, threads[1].ID, threads[0].ID} // 优先频道两个（按旧到新）+ 最旧的普通帖
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("优先频道应先挤：得到 %v，想要 %v", got, want)
	}
	if !p.Archive[0].Priority || !p.Archive[1].Priority || p.Archive[2].Priority {
		t.Fatalf("Priority 标记不对：%+v", p.Archive)
	}
	if p.OverCap != 3 {
		t.Fatalf("OverCap=%d", p.OverCap)
	}
}

func TestMarchNewThreadProtection(t *testing.T) {
	threads := []Thread{
		thAt(1, "protected", now.Add(-2*24*time.Hour), 2*24*time.Hour),   // 保护频道、2 天的新帖：不能动
		thAt(2, "protected", now.Add(-30*24*time.Hour), 20*24*time.Hour), // 保护频道、老帖：可以挤
		thAt(3, "forum", now.Add(-1*24*time.Hour), 1*24*time.Hour),       // 普通频道新帖：不保护
	}
	p := Compute(threads, marchParams(0+1)) // 上限 1，要挤 2 个
	got := ids(p.Archive)
	if len(got) != 2 || got[0] != threads[1].ID || got[1] != threads[2].ID {
		t.Fatalf("新帖保护不对：%v", got)
	}
	if p.Protected != 1 || p.Total != 3 {
		t.Fatalf("保护计数/总数不对：%+v", p)
	}
}

func TestApplyOverrides(t *testing.T) {
	s := config.ArchiveSettings{MaxActive: 900, ProtectNew: config.Duration(7 * 24 * time.Hour)}
	n, d := 500, 3
	got := applyOverrides(s, Overrides{MaxActive: &n, ProtectDays: &d})
	if got.MaxActive != 500 || got.ProtectNew.D() != 3*24*time.Hour {
		t.Fatalf("覆盖不对：%+v", got)
	}
	if same := applyOverrides(s, Overrides{}); same.MaxActive != 900 {
		t.Fatalf("没覆盖时应保持原值")
	}
	if l, on := capOf(config.ArchiveSettings{MaxActive: -1}); on || l != 0 {
		t.Fatalf("-1 应关掉上限")
	}
	if l, on := capOf(config.ArchiveSettings{}); !on || l != DefaultMaxActive {
		t.Fatalf("0 应用默认上限")
	}
}

func TestArchiveForGuildOverride(t *testing.T) {
	pm := config.ArchivePinnedModeration{Enabled: true, Users: []string{"u2"}}
	a := config.Archive{MaxActive: 900, ReportChannel: "r0", Protected: []string{"p0"},
		PinnedModeration: config.ArchivePinnedModeration{Enabled: true, Users: []string{"u1"}},
		Guilds: map[string]config.ArchiveGuild{
			"ilias": {ReportChannel: "r1", Protected: []string{"p1", "p2"}, PinnedModeration: &pm},
		}}
	main := a.ArchiveFor("main")
	if main.ReportChannel != "r0" || len(main.Protected) != 1 || main.PinnedModeration.Users[0] != "u1" {
		t.Fatalf("没覆盖的服务器应用顶层：%+v", main)
	}
	il := a.ArchiveFor("ilias")
	if il.ReportChannel != "r1" || len(il.Protected) != 2 || il.PinnedModeration.Users[0] != "u2" || il.MaxActive != 900 {
		t.Fatalf("覆盖不对：%+v", il)
	}
}

func TestExempt(t *testing.T) {
	pm := config.ArchivePinnedModeration{Enabled: true, Roles: []string{"r1"}, Users: []string{"u9"}}
	cases := []struct {
		name  string
		user  string
		roles []string
		admin bool
		want  bool
	}{
		{"帖主", "owner", nil, false, true},
		{"管理员", "x", nil, true, true},
		{"豁免身份组", "x", []string{"r0", "r1"}, false, true},
		{"豁免用户", "u9", nil, false, true},
		{"普通人", "x", []string{"r0"}, false, false},
	}
	for _, c := range cases {
		if got := Exempt(c.user, "owner", c.roles, c.admin, pm); got != c.want {
			t.Errorf("%s：得到 %v", c.name, got)
		}
	}
}

func TestTopLink(t *testing.T) {
	msg := TopLinkMessage("g", "t")
	if msg.Embeds[0].Footer.Text != TopLinkMarker || msg.Embeds[0].Title != "🚀 回到顶部" {
		t.Fatalf("回顶消息内容不对")
	}
	btn := msg.Components[0].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if btn.URL != "https://discord.com/channels/g/t/0" || btn.Label != "跳到第一楼" {
		t.Fatalf("按钮不对：%+v", btn)
	}
	mine := &discordgo.Message{Author: &discordgo.User{ID: "me"}, Embeds: msg.Embeds}
	old := &discordgo.Message{Author: &discordgo.User{ID: "oldbot"}, Embeds: msg.Embeds}
	other := &discordgo.Message{Author: &discordgo.User{ID: "someone"}, Embeds: msg.Embeds}
	plain := &discordgo.Message{Author: &discordgo.User{ID: "me"}, Content: "hi"}
	authors := map[string]bool{"oldbot": true}
	if !IsTopLink(mine, "me", authors) || !IsTopLink(old, "me", authors) {
		t.Fatalf("自己和原 bot 的回顶消息都应认出")
	}
	if IsTopLink(other, "me", authors) || IsTopLink(plain, "me", authors) {
		t.Fatalf("别人的消息、普通消息不能认成回顶消息")
	}
}

func TestReportEmbed(t *testing.T) {
	g := &config.Guild{Key: "main"}
	set := config.ArchiveSettings{InactiveAfter: config.Duration(7 * 24 * time.Hour), Exclude: []string{"blk"}}
	// 没有动作也照原 bot 每轮发
	if e := reportEmbed(g, &result{plan: Plan{Total: 10}, set: set, limit: 900, capOn: true}); e == nil {
		t.Fatalf("每轮都应发报告")
	}
	var list []Planned
	for i := 0; i < 30; i++ {
		list = append(list, Planned{Thread: Thread{ID: fmt.Sprint(100 + i), Name: fmt.Sprint("帖", i), LastActive: now.Add(time.Duration(i) * time.Minute)}, Reason: ReasonOverCap})
	}
	cands := append([]Thread{}, func() []Thread {
		var ts []Thread
		for _, p := range list {
			ts = append(ts, p.Thread)
		}
		return ts
	}()...)
	keep := Thread{ID: "500", ParentID: "c1", LastActive: time.Now().Add(-time.Hour)}
	cands = append(cands, keep)
	res := &result{plan: Plan{Total: 990, Pinned: 15, NoPerm: 3, Archive: list, OverCap: 30, Candidates: cands}, set: set, limit: 900, capOn: true,
		archived: list, archiveFail: []string{"<#999>：boom"}, threads: append(cands, Thread{ID: "600", ParentID: "blk"}), noPermParents: []string{"np"}}
	e := reportEmbed(g, res)
	for _, want := range []string{"高水位预警", "不活跃归档 开启 (**7 天**)", "全服目标 **900**", "**990** ➔ **960** / 1000（当前余量 **40**）",
		"置顶 **15**", "无权限跳过 **3**", "成功 **30** / 失败 **1**", "全服挤压 **30**", "巡检耗时"} {
		if !strings.Contains(e.Description, want) {
			t.Fatalf("报告缺少 %q：\n%s", want, e.Description)
		}
	}
	if e.Color != colorOrange {
		t.Fatalf("清理前 ≥980 或有失败应橙色")
	}
	names := []string{}
	for _, f := range e.Fields {
		names = append(names, f.Name)
	}
	joined := strings.Join(names, "|")
	for _, want := range []string{"当前活跃池分布", "本次归档跨度与样本（共 30 帖）", "权限跳过提示"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("缺少字段 %q：%s", want, joined)
		}
	}
	pool := e.Fields[0].Value
	if !strings.Contains(pool, "（共 1 帖）") || !strings.Contains(pool, "`<24h`: **1**") || !strings.Contains(pool, "*(黑名单)*") {
		t.Fatalf("活跃池分布不对：\n%s", pool)
	}
	sample := e.Fields[1].Value
	if !strings.Contains(sample, "<#100> 帖0") || !strings.Contains(sample, "<#129>") || strings.Contains(sample, "<#110>") || !strings.Contains(sample, "中间省略 22 个") {
		t.Fatalf("样本应只列前 4 + 后 4 并写帖子名：\n%s", sample)
	}
	if ee := errorEmbed(res); ee == nil || !strings.Contains(ee.Description, "boom") {
		t.Fatal("失败应另发错误嵌入")
	}
	// 试运行：按计划算
	res.dryRun, res.archived, res.archiveFail = true, nil, nil
	if e := reportEmbed(g, res); !strings.Contains(e.Description, "将会归档 **30**") || e.Color != colorGrey {
		t.Fatalf("试运行报告不对：\n%s", e.Description)
	}
}

func TestNoPermCountedNotArchived(t *testing.T) {
	ts := []Thread{th(1, 30*24*time.Hour), th(2, 30*24*time.Hour), th(3, time.Hour)}
	ts[0].NoPerm = true
	p := Compute(ts, Params{Now: now, InactiveAfter: 7 * 24 * time.Hour, MaxActive: 1})
	if p.Total != 3 || p.NoPerm != 1 || len(p.Archive) != 2 || p.Archive[0].ID == ts[0].ID || p.Archive[1].ID == ts[0].ID {
		t.Fatalf("无权限帖应计入总数但不归档：%+v", p)
	}
}

func TestDistribution(t *testing.T) {
	threads := []Thread{th(1, time.Hour), th(2, 24*time.Hour), th(3, 2*24*time.Hour), th(4, 5*24*time.Hour), th(5, 7*24*time.Hour),
		th(6, 91*24*time.Hour), {ID: "9", Pinned: true, LastActive: now.Add(-100 * 24 * time.Hour)}}
	d := Distribute(threads, now)
	want := Distribution{2, 1, 2, 1}
	for i := range want {
		if d[i] != want[i] {
			t.Fatalf("分布不对：%v", d)
		}
	}
}

func TestTriggerOverridesAndConfig(t *testing.T) {
	s := config.ArchiveSettings{MaxActive: 800}
	if got := triggerOf(s); got != 800 {
		t.Fatalf("没设触发线应等于上限：%d", got)
	}
	n := 900
	s = applyOverrides(s, Overrides{TriggerActive: &n})
	if got := triggerOf(s); got != 900 {
		t.Fatalf("指令设的触发线没生效：%d", got)
	}
	if got := triggerOf(config.ArchiveSettings{MaxActive: -1, TriggerActive: 900}); got != 0 {
		t.Fatalf("上限关着时触发线应为 0：%d", got)
	}
	a := config.Archive{MaxActive: 900, TriggerActive: 950, Guilds: map[string]config.ArchiveGuild{"ilias": {MaxActive: 800, TriggerActive: 900}}}
	if m, il := a.ArchiveFor("main"), a.ArchiveFor("ilias"); m.TriggerActive != 950 || il.TriggerActive != 900 || il.MaxActive != 800 {
		t.Fatalf("按服务器覆盖不对：%+v %+v", m, il)
	}
}
