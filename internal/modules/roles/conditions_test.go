package roles

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/worksource"
)

var condNow = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

// 用户 ID 里带注册时间：造一个在 at 注册的 ID。
func userAt(at time.Time) string {
	return strconv.FormatInt((at.UnixMilli()-1420070400000)<<22, 10)
}

func byKey(list []cond) map[string]cond {
	m := map[string]cond{}
	for _, c := range list {
		m[c.Key] = c
	}
	return m
}

func TestEvaluateBoundaries(t *testing.T) {
	rule := &config.RoleApply{
		Prerequisite: []string{"pre", "pre2"},
		Forbid:       []string{"bad"},
		JoinDays:     30,
		AccountDays:  90,
		NoPunishDays: 14,
		Activity:     &config.ApplyActivity{Channels: []string{"100"}, Messages: 500, Mentioned: 100, DailyMessages: 50, ActiveDays: 3},
		MaxMembers:   10,
	}
	uid := userAt(condNow.Add(-90 * 24 * time.Hour)) // 刚好满 90 天
	// 每一项都刚好够
	ok := facts{Now: condNow, UserID: uid, Roles: []string{"pre2"}, JoinedAt: condNow.Add(-30 * 24 * time.Hour),
		Activity: store.Activity{Messages: 500, Mentioned: 100}, ActiveDays: 3,
		LastPunish: condNow.Add(-14 * 24 * time.Hour), Holders: 8, Pending: 1}
	list := evaluate("r", rule, ok, names)
	if !passed(list) || len(failures(list)) != 0 {
		t.Fatalf("刚好够应该通过：%v", failures(list))
	}
	if len(list) != 9 {
		t.Fatalf("应该有 9 条条件，得到 %d：%+v", len(list), list)
	}
	// 每一项都差一点
	bad := ok
	bad.Roles = []string{"bad"}
	bad.JoinedAt = condNow.Add(-30*24*time.Hour + time.Minute)
	bad.UserID = userAt(condNow.Add(-90*24*time.Hour + time.Hour))
	bad.Activity = store.Activity{Messages: 499, Mentioned: 100}
	bad.ActiveDays = 2
	bad.LastPunish = condNow.Add(-14*24*time.Hour + time.Hour)
	bad.Holders = 9
	m := byKey(evaluate("r", rule, bad, names))
	for _, k := range []string{"prerequisite", "forbid", "join_days", "account_days", "no_punish_days", "messages", "active_days", "max_members"} {
		if m[k].OK {
			t.Errorf("%s 应该不满足：%+v", k, m[k])
		}
	}
	if !m["mentioned"].OK {
		t.Error("被提及数刚好够")
	}
	if !strings.Contains(m["messages"].Detail, "还差 1") || !strings.Contains(m["join_days"].Detail, "还差 1分钟") ||
		!strings.Contains(m["active_days"].Detail, "还差 1 天") || !strings.Contains(m["forbid"].Detail, "你有") {
		t.Errorf("差距写得不对：%+v", m)
	}
	if !strings.Contains(m["prerequisite"].Label, "**创作者** 或 <@&pre2>") {
		t.Errorf("前置组：%q", m["prerequisite"].Label)
	}
	// 查不到入服时间算不满足
	none := ok
	none.JoinedAt = time.Time{}
	if c := byKey(evaluate("r", rule, none, names))["join_days"]; c.OK || !strings.Contains(c.Detail, "查不到") {
		t.Errorf("没有入服时间：%+v", c)
	}
	// 处罚在 N 天之外不算
	old := ok
	old.LastPunish = condNow.Add(-30 * 24 * time.Hour)
	if c := byKey(evaluate("r", rule, old, names))["no_punish_days"]; !c.OK {
		t.Errorf("一个月前的处罚不算：%+v", c)
	}
	// 没配条件就什么都不查；nil 规则返回空
	if l := evaluate("r", &config.RoleApply{}, facts{Now: condNow}, names); len(l) != 0 || !passed(l) {
		t.Fatalf("没配条件：%+v", l)
	}
	if evaluate("r", nil, facts{}, names) != nil {
		t.Fatal("nil 规则")
	}
}

func TestEvaluateStateConditions(t *testing.T) {
	rule := &config.RoleApply{Paused: true, Activity: &config.ApplyActivity{Channels: []string{"1", "2"}, Mentioning: 5}}
	f := facts{Now: condNow, CooldownUntil: condNow.Add(2 * time.Hour), Exclusive: []string{"x"}, OfficePrereq: []string{"y"}, Activity: store.Activity{Mentioning: 5}}
	m := byKey(evaluate("r", rule, f, names))
	if m["paused"].OK || !m["paused"].Blocker || m["cooldown"].OK || m["exclusive"].OK || m["office_prerequisite"].OK {
		t.Fatalf("暂停、冷却、兼任、任职前置组都应该不满足：%+v", m)
	}
	if !strings.Contains(m["cooldown"].Detail, "2小时") || !strings.Contains(m["mentioning"].Label, "<#1>+<#2>（合计）") {
		t.Fatalf("说明：%+v", m)
	}
	// 冷却刚好结束
	f.CooldownUntil = condNow
	if _, ok := byKey(evaluate("r", rule, f, names))["cooldown"]; ok {
		t.Fatal("冷却到点就不算了")
	}
}

func TestEvaluateCreator(t *testing.T) {
	rule := &config.RoleApply{Creator: &config.ApplyCreator{Reactions: 5, MinPostAge: config.Duration(72 * time.Hour)}}
	f := facts{Now: condNow}
	l := evaluate("r", rule, f, names)
	if len(l) != 1 || !l[0].Later || !passed(l) || !hasLater(l) {
		t.Fatalf("没提交作品时是待定，不挡提交按钮：%+v", l)
	}
	f.WorkDeny = "❌ **这次没有通过**\n\n帖子现在有 **3** 位"
	l = evaluate("r", rule, f, names)
	if passed(l) || l[0].Detail != "这次没有通过" {
		t.Fatalf("作品没过：%+v", l)
	}
	f.WorkDeny, f.Work = "", &worksource.Work{Reactions: 6, Required: 5}
	l = evaluate("r", rule, f, names)
	if !passed(l) || hasLater(l) || l[0].Detail != "6/5 个反应" {
		t.Fatalf("作品过了：%+v", l)
	}
}

func TestRenderChecklist(t *testing.T) {
	got := renderChecklist([]cond{
		{Label: "入服满 30 天", OK: true, Detail: "已 45 天"},
		{Label: "发言数", Detail: "当前 3，还差 2"},
		{Label: "作品", Later: true, Detail: "提交时填"},
	})
	want := "✅ 入服满 30 天 — 已 45 天\n❌ 发言数 — 当前 3，还差 2\n📝 作品 — 提交时填"
	if got != want {
		t.Fatalf("\n%s\n应为\n%s", got, want)
	}
	if renderChecklist(nil) != "没有额外条件。" {
		t.Fatal("空清单")
	}
	if f := failures([]cond{{Label: "a", Detail: "b"}, {Label: "c", OK: true}}); len(f) != 1 || f[0] != "a（b）" {
		t.Fatal(f)
	}
}

func TestOfficeFacts(t *testing.T) {
	o := config.Offices{
		Exclusive:     [][]string{{"a", "b"}, {"a", "c", "d"}},
		Prerequisites: map[string][]string{"a": {"p1", "p2"}},
	}
	ex, pre := officeFacts(o, []string{"b", "c", "x"}, "a")
	if len(ex) != 2 || ex[0] != "b" || ex[1] != "c" || len(pre) != 2 {
		t.Fatalf("%v %v", ex, pre)
	}
	ex, pre = officeFacts(o, []string{"p2", "a"}, "a")
	if len(ex) != 0 || len(pre) != 0 {
		t.Fatalf("%v %v", ex, pre)
	}
}

func TestRuleSummaryAndCard(t *testing.T) {
	rule := &config.RoleApply{Approval: config.ApplyVote, ApproveVotes: 3, RejectVotes: 3, Prerequisite: []string{"pre"}, JoinDays: 30,
		Term: &config.ApplyTerm{AskEvery: config.Duration(30 * 24 * time.Hour), Max: config.Duration(60 * 24 * time.Hour)}, Reason: config.ReasonRequired, Category: "中层"}
	s := ruleSummary(rule, names)
	for _, want := range []string{"投票审核 3 支持/3 反对", "前置 **创作者**", "入服 30 天", "要填理由", "任期每 30 天 问留任，最长 60 天"} {
		if !strings.Contains(s, want) {
			t.Errorf("摘要缺 %q：%s", want, s)
		}
	}
	if ruleSummary(nil, names) != "直接领取" {
		t.Error("没有规则")
	}
	e := roleCard("r", "类脑记者", rule, []cond{{Label: "x", OK: false}})
	if e.Color != 0xED4245 || !strings.Contains(e.Description, "还有条件没满足") || !hasField(e.Fields, "时间限制", "60 天") || !hasField(e.Fields, "分类", "中层") {
		t.Fatalf("卡片：%+v", e)
	}
	if b := submitButton("r", false)[0].(discordgo.ActionsRow).Components[0].(discordgo.Button); !b.Disabled || b.CustomID != "rp:go:r" {
		t.Fatalf("不满足时提交按钮要灰掉：%+v", b)
	}
	if timeLimitText(&config.RoleApply{ExpireAfter: config.Duration(7 * 24 * time.Hour)}) != "发放后 7 天 自动收回" {
		t.Error("到期说明")
	}
}

func TestAccountCreated(t *testing.T) {
	at := condNow.Add(-100 * 24 * time.Hour).Truncate(time.Millisecond)
	if got := accountCreated(userAt(at)); !got.Equal(at) {
		t.Fatalf("%v != %v", got, at)
	}
	if !accountCreated("abc").IsZero() {
		t.Fatal("不是 ID")
	}
}
