package roles

import (
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const day = 24 * time.Hour

func termRule(ask, max time.Duration) *config.RoleApply {
	return &config.RoleApply{Term: &config.ApplyTerm{AskEvery: config.Duration(ask), Max: config.Duration(max)}}
}

// 任期状态机：用可注入的时钟一步步走（30 天问、60 天卸任）。
func TestNextLifeStepTerm(t *testing.T) {
	r := termRule(30*day, 60*day)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var lastAsk time.Time
	step := func(at time.Duration) lifeStep { return nextLifeStep(r, start, lastAsk, start.Add(at)) }
	if s := step(30*day - time.Second); s != stepNone {
		t.Fatalf("30 天前不问：%v", s)
	}
	if s := step(30 * day); s != stepAsk {
		t.Fatalf("满 30 天要问：%v", s)
	}
	lastAsk = start.Add(30 * day) // 问过了
	if s := step(45 * day); s != stepNone {
		t.Fatalf("问过就不再问：%v", s)
	}
	if s := step(60*day - time.Second); s != stepNone {
		t.Fatalf("差一秒到 max：%v", s)
	}
	if s := step(60 * day); s != stepTermEnd {
		t.Fatalf("满 60 天卸任：%v", s)
	}
	// 暂停了很久：恢复后先补卸任（不会先问一次再卸任）
	lastAsk = time.Time{}
	if s := step(75 * day); s != stepTermEnd {
		t.Fatalf("暂停后补做：%v", s)
	}
	// 没有 max：每 30 天问一次；暂停期间错过的只补问一次
	r2 := termRule(30*day, 0)
	if s := nextLifeStep(r2, start, time.Time{}, start.Add(95*day)); s != stepAsk {
		t.Fatalf("错过了要补问：%v", s)
	}
	if s := nextLifeStep(r2, start, start.Add(95*day), start.Add(119*day)); s != stepNone {
		t.Fatalf("补问后到下一个 30 天点之前不问：%v", s)
	}
	if s := nextLifeStep(r2, start, start.Add(95*day), start.Add(120*day)); s != stepAsk {
		t.Fatalf("第 4 次：%v", s)
	}
	// 上次问的时间比起点还早（重新发放过）不算问过
	if s := nextLifeStep(r2, start, start.Add(-day), start.Add(31*day)); s != stepAsk {
		t.Fatalf("旧的问询时间不算：%v", s)
	}
	// 只有 max
	if s := nextLifeStep(termRule(0, 3*time.Minute), start, time.Time{}, start.Add(2*time.Minute)); s != stepNone {
		t.Fatal(s)
	}
}

func TestNextLifeStepExpire(t *testing.T) {
	r := &config.RoleApply{ExpireAfter: config.Duration(7 * day)}
	start := time.Unix(1_000_000, 0)
	if s := nextLifeStep(r, start, time.Time{}, start.Add(7*day-time.Second)); s != stepNone {
		t.Fatal(s)
	}
	if s := nextLifeStep(r, start, time.Time{}, start.Add(7*day)); s != stepExpire {
		t.Fatal(s)
	}
	if nextLifeStep(&config.RoleApply{}, start, time.Time{}, start.Add(1000*day)) != stepNone || nextLifeStep(nil, start, time.Time{}, start) != stepNone ||
		nextLifeStep(r, time.Time{}, time.Time{}, start) != stepNone {
		t.Fatal("没有时间限制、没有规则、没有起点都不处理")
	}
}

func TestPlanLifecycle(t *testing.T) {
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	rules := map[string]config.RoleApply{
		"mid":  *termRule(30*day, 60*day),
		"temp": {ExpireAfter: config.Duration(7 * day)},
	}
	g := func(id int64, role string, age time.Duration) store.RoleGrant {
		return store.RoleGrant{ID: id, RoleID: role, GrantedAt: now.Add(-age)}
	}
	grants := []store.RoleGrant{
		g(1, "mid", 31*day),   // 问
		g(2, "mid", 61*day),   // 卸任
		g(3, "temp", 8*day),   // 到期
		g(4, "temp", 1*day),   // 不动
		g(5, "other", 99*day), // 没规则
	}
	plan := planLifecycle(rules, grants, now, 0)
	if len(plan) != 3 || plan[0].Grant.ID != 2 || plan[0].Step != stepTermEnd || plan[1].Step != stepExpire || plan[2].Step != stepAsk {
		t.Fatalf("先收回再问：%+v", plan)
	}
	if p := planLifecycle(rules, grants, now, 2); len(p) != 2 || p[1].Step != stepExpire {
		t.Fatalf("分批：%+v", p)
	}
	if ids := timedRoles(rules); len(ids) != 2 || ids[0] != "mid" {
		t.Fatal(ids)
	}
	if stepAsk.String() != "ask" || stepTermEnd.String() != "term_end" {
		t.Fatal("名字")
	}
}

func TestBundleToRemove(t *testing.T) {
	g := store.RoleGrant{ID: 1, RoleID: "proposal", Bundle: []string{"supervisor", "secretary"}}
	others := []store.RoleGrant{g, {ID: 2, RoleID: "reporter", Bundle: []string{"secretary"}}}
	got := bundleToRemove(g, others, []string{"proposal", "supervisor", "secretary"})
	if len(got) != 1 || got[0] != "supervisor" {
		t.Fatalf("秘书组还由记者带着，不能摘：%v", got)
	}
	got = bundleToRemove(g, []store.RoleGrant{g}, []string{"secretary"})
	if len(got) != 1 || got[0] != "secretary" {
		t.Fatalf("没有的组不用摘：%v", got)
	}
}

func TestLifecycleNotices(t *testing.T) {
	for _, k := range []noticeKind{noticeExpire, noticeTermEnd, noticeResign} {
		n := notice{Kind: k, UserID: "1", RoleID: "2", RoleName: "类脑记者", ActionID: "x", Reason: "任期满 60 天"}
		e := n.embed()
		if e.Title == "" || !hasField(e.Fields, "操作人", "系统自动") || n.dm() == "" {
			t.Errorf("%v：%+v %q", k, e, n.dm())
		}
	}
	if dm := (notice{Kind: noticeTermEnd, RoleName: "类脑记者", ActionID: "x"}).dm(); !contains(dm, "可以重新申请") {
		t.Fatal(dm)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
