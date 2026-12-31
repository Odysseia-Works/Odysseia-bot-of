package roles

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const day = 24 * time.Hour

func termRule(ask time.Duration) *config.RoleApply {
	return &config.RoleApply{Term: &config.ApplyTerm{AskEvery: config.Duration(ask)}}
}

// 任期状态机：用可注入的时钟一步步走。每 30 天问一次，一直不点也不会自动卸任。
func TestNextLifeStepTerm(t *testing.T) {
	r := termRule(30 * day)
	start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	var lastAsk time.Time
	step := func(at time.Duration) lifeStep { return nextLifeStep(r, start, lastAsk, start.Add(at)) }
	for k := time.Duration(1); k <= 12; k++ {
		if s := step(k*30*day - time.Second); s != stepNone {
			t.Fatalf("第 %d 次之前不问：%v", k, s)
		}
		if s := step(k * 30 * day); s != stepAsk {
			t.Fatalf("第 %d 次只该问，不能卸任：%v", k, s)
		}
		lastAsk = start.Add(k * 30 * day)
	}
	// 暂停期间错过的只补问一次
	lastAsk = time.Time{}
	if s := step(95 * day); s != stepAsk {
		t.Fatalf("错过了要补问：%v", s)
	}
	lastAsk = start.Add(95 * day)
	if s := step(119 * day); s != stepNone {
		t.Fatalf("补问后到下一个 30 天点之前不问：%v", s)
	}
	if s := step(120 * day); s != stepAsk {
		t.Fatalf("第 4 次：%v", s)
	}
	// 上次问的时间比起点还早（重新发放过）不算问过
	lastAsk = start.Add(-day)
	if s := step(31 * day); s != stepAsk {
		t.Fatalf("旧的问询时间不算：%v", s)
	}
}

// 留任改由别的 bot 问：到点也不问；规则存库再读出来还在。
func TestTermHandledBy(t *testing.T) {
	r := termRule(30 * day)
	r.Term.HandledBy = "『某』"
	start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	if s := nextLifeStep(r, start, time.Time{}, start.Add(95*day)); s != stepNone {
		t.Fatalf("不该再问：%v", s)
	}
	b, _ := json.Marshal(r)
	back, _ := decodeRule("1", b)
	if back.Term == nil || back.Term.HandledBy != "『某』" || !strings.Contains(timeLimitText(&back), "『某』") {
		t.Fatalf("存库后丢了：%+v", back.Term)
	}
}

// 点了留任：从点击时重新计期，30 天后再问。
func TestRenewRestartsTerm(t *testing.T) {
	r := termRule(30 * day)
	start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	g := store.RoleGrant{GrantedAt: start, LastAskAt: start.Add(30 * day), RenewedAt: start.Add(35 * day)}
	step := func(d time.Duration) lifeStep { return nextLifeStep(r, g.TermStart(), g.LastAskAt, start.Add(d*day)) }
	if step(60) != stepNone || step(64) != stepNone {
		t.Fatal("续期后不按原来的日子问")
	}
	if step(65) != stepAsk {
		t.Fatal("点击后满 30 天再问")
	}
}

func TestTermTexts(t *testing.T) {
	r := termRule(30 * day)
	start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	if s := askText("类脑", "类脑记者", r.Term, start, start.Add(30*day)); !contains(s, "请问是否继续留任") || !contains(s, "不会自动卸任") {
		t.Fatal(s)
	}
	if s := keepText(r.Term, start); !contains(s, "再问你") {
		t.Fatal(s)
	}
	if s := keepText(nil, start); contains(s, "再问你") {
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
		"mid":  *termRule(30 * day),
		"temp": {ExpireAfter: config.Duration(7 * day)},
	}
	g := func(id int64, role string, age time.Duration) store.RoleGrant {
		return store.RoleGrant{ID: id, RoleID: role, GrantedAt: now.Add(-age)}
	}
	grants := []store.RoleGrant{
		g(1, "mid", 31*day),   // 问
		g(2, "mid", 61*day),   // 满 60 天也只问
		g(3, "temp", 8*day),   // 到期
		g(4, "temp", 1*day),   // 不动
		g(5, "other", 99*day), // 没规则
	}
	plan := planLifecycle(rules, grants, now, 0)
	if len(plan) != 3 || plan[0].Grant.ID != 3 || plan[0].Step != stepExpire || plan[1].Step != stepAsk || plan[2].Step != stepAsk {
		t.Fatalf("先收回再问：%+v", plan)
	}
	if p := planLifecycle(rules, grants, now, 2); len(p) != 2 || p[0].Step != stepExpire {
		t.Fatalf("分批：%+v", p)
	}
	if ids := timedRoles(rules); len(ids) != 2 || ids[0] != "mid" {
		t.Fatal(ids)
	}
	if stepAsk.String() != "ask" || stepExpire.String() != "expire" {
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
	for _, k := range []noticeKind{noticeExpire, noticeResign} {
		n := notice{Kind: k, UserID: "1", RoleID: "2", RoleName: "类脑记者", ActionID: "x", Reason: "测试"}
		e := n.embed()
		if e.Title == "" || !hasField(e.Fields, "操作人", "系统自动") || n.dm() == "" {
			t.Errorf("%v：%+v %q", k, e, n.dm())
		}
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

func TestStillHolds(t *testing.T) {
	if stillHolds(nil, "1") {
		t.Fatal("人不在服务器")
	}
	m := &discordgo.Member{Roles: []string{"1", "2"}}
	if !stillHolds(m, "1") || stillHolds(m, "3") {
		t.Fatal("按现有身份组判断")
	}
}

// 改由别的 bot 问以后点旧私信的「卸任」「留任」：记录不变、不续期。
func TestHandledByButtons(t *testing.T) {
	ctx := context.Background()
	rt := staleRuntime(t, memberFake{"keeps": `"10"`})
	registry.set(map[string]config.RoleApply{"10": {Term: &config.ApplyTerm{AskEvery: config.Duration(30 * day), HandledBy: "『某』"}}})
	list, _ := rt.Store.UserGrants(ctx, "g", "keeps")
	for _, prefix := range []string{TermKeepPrefix, TermQuitPrefix} {
		onTermButton(ctx, rt, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{ID: "1", Token: "t", User: &discordgo.User{ID: "keeps"}}},
			prefix+strconv.FormatInt(list[0].ID, 10))
		g, active, err := rt.Store.GetGrant(ctx, list[0].ID)
		if err != nil || !active || !g.RenewedAt.IsZero() {
			t.Fatalf("%s 改了状态：%+v active=%v err=%v", prefix, g, active, err)
		}
	}
}
