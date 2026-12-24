package rolesync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const mainG, cardG = "1", "2"

// fake 两个服务器：guild → 成员 ID → 身份组。
type fake struct {
	roles   map[string][]string
	members map[string]map[string][]string
	joined  map[string]time.Time // 主服加入时间，不写＝很久以前
	pageErr string               // 这个服务器列成员失败
	editErr error
	edits   []string
}

func (f *fake) Roles(_ context.Context, g string) ([]string, error) { return f.roles[g], nil }
func (f *fake) member(g, u string) *discordgo.Member {
	rs, ok := f.members[g][u]
	if !ok {
		return nil
	}
	j := time.Now().AddDate(-1, 0, 0)
	if t, ok := f.joined[u]; ok {
		j = t
	}
	return &discordgo.Member{User: &discordgo.User{ID: u, Bot: strings.HasPrefix(u, "9")}, Roles: rs, JoinedAt: j}
}
func (f *fake) Page(_ context.Context, g, after string) ([]*discordgo.Member, error) {
	if f.pageErr == g {
		return nil, errors.New("boom")
	}
	var ids []string
	for id := range f.members[g] {
		if id > after {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) > core.MemberPageSize {
		ids = ids[:core.MemberPageSize]
	}
	var out []*discordgo.Member
	for _, id := range ids {
		out = append(out, f.member(g, id))
	}
	return out, nil
}
func (f *fake) Member(_ context.Context, g, u string) (*discordgo.Member, error) {
	return f.member(g, u), nil
}
func (f *fake) Add(_ context.Context, g, u, r, _ string) error {
	if f.editErr != nil {
		return f.editErr
	}
	f.edits = append(f.edits, "+"+g+u+r)
	f.members[g][u] = append(slices.Clone(f.members[g][u]), r)
	return nil
}
func (f *fake) Remove(_ context.Context, g, u, r, _ string) error {
	if f.editErr != nil {
		return f.editErr
	}
	f.edits = append(f.edits, "-"+g+u+r)
	f.members[g][u] = slices.DeleteFunc(slices.Clone(f.members[g][u]), func(x string) bool { return x == r })
	return nil
}

var (
	job  = config.RoleSyncPair{Name: "记者", Main: "mj", Target: "cj", Fix: config.RoleSyncBoth}
	warn = config.RoleSyncPair{Name: "被警告者", Main: "mw", Target: "cw", Fix: config.RoleSyncBoth, Warn: true}
)

func world() *fake {
	return &fake{
		roles: map[string][]string{mainG: {"mj", "mw"}, cardG: {"cj", "cw"}},
		members: map[string]map[string][]string{
			mainG: {"101": {"mj"}, "102": {"mj"}, "103": {}, "105": {"mj"}, "106": {}, "107": {}, "901": {"mj"}},
			cardG: {"101": {"cj"}, "102": {}, "103": {"cj"}, "104": {"cj", "cw"}, "106": {"cw"}, "107": {"cw"}, "901": {}},
		},
		joined: map[string]time.Time{"107": time.Now().AddDate(0, 0, -3)},
	}
}

func never() bool { return false }

func doScan(t *testing.T, f *fake) *result {
	t.Helper()
	r, err := scan(context.Background(), f, mainG, cardG, []config.RoleSyncPair{job, warn}, never, 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestScan(t *testing.T) {
	r := doScan(t, world())
	eq := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s：%v，应为 %v", what, got, want)
		}
	}
	j, w := r.Diffs[0], r.Diffs[1]
	if j.Same != 1 {
		t.Errorf("一致 %d", j.Same)
	}
	eq("补发", j.Add, "102") // 105 不在分服、901 是 bot，都不算
	eq("多余", j.Remove, "103")
	eq("已退出", j.Left, "104")
	eq("警告多余", w.Remove, "106")
	eq("警告重进", w.Rejoin, "107")
	eq("警告已退出", w.Left, "104")
}

func TestScanPages(t *testing.T) {
	f := world()
	f.members = map[string]map[string][]string{mainG: {}, cardG: {}}
	for i := range 2500 {
		id := fmt.Sprintf("1%05d", i)
		f.members[mainG][id] = []string{"mj"}
		f.members[cardG][id] = []string{"cj"}
	}
	f.members[cardG]["102400"] = nil
	r := doScan(t, f)
	if r.Main != 2500 || r.Diffs[0].Same != 2499 || !slices.Equal(r.Diffs[0].Add, []string{"102400"}) {
		t.Fatalf("翻页漏人：%d %d %v", r.Main, r.Diffs[0].Same, r.Diffs[0].Add)
	}
}

// 名单没列全就不能出结果：主服只列到一半时，后面的人都会被当成「已退出主服」。
func TestScanFailsWhole(t *testing.T) {
	for _, g := range []string{mainG, cardG} {
		f := world()
		f.pageErr = g
		if r, err := scan(context.Background(), f, mainG, cardG, []config.RoleSyncPair{job}, never, 0, time.Now()); err == nil || r != nil {
			t.Errorf("服务器 %s 列成员失败还出了结果", g)
		}
	}
	if _, err := scan(context.Background(), world(), mainG, cardG, []config.RoleSyncPair{job}, func() bool { return true }, 0, time.Now()); err == nil {
		t.Error("暂停时还出了结果")
	}
}

// 主服的身份组被删了：不能把分服所有人都当成多余的。
func TestRoleDeleted(t *testing.T) {
	f := world()
	f.roles[mainG] = []string{"mw"}
	d := doScan(t, f).Diffs[0]
	if d.Missing == "" || d.drift() != 0 || len(d.Left) != 0 {
		t.Fatalf("身份组不存在还给出了名单：%+v", d)
	}
	if got := newTestFixer(f, false).run(context.Background(), job, dirRemove, []string{"103"}, ""); got.Done != 0 || got.Stop == "" || len(f.edits) != 0 {
		t.Fatalf("身份组不存在还动了手：%+v %v", got, f.edits)
	}
}

func newTestFixer(f *fake, active bool) fixer {
	return fixer{api: f, mainID: mainG, target: cardG, paused: never, log: func(string, error) {},
		activeWarn: func(context.Context, string) (bool, error) { return active, nil }}
}

func TestFix(t *testing.T) {
	all := []string{"101", "102", "103", "104", "105", "106", "107"}
	for _, c := range []struct {
		name   string
		p      config.RoleSyncPair
		dir    string
		active bool
		want   []string
	}{
		{"补发", job, dirAdd, false, []string{"+2102cj"}},
		{"摘除", job, dirRemove, false, []string{"-2103cj"}},
		{"已退出", job, dirLeft, false, []string{"-2104cj"}},
		{"警告只摘老成员", warn, dirRemove, false, []string{"-2106cw"}},
		{"警告还有效不摘", warn, dirRemove, true, nil},
		{"警告不摘已退出的", warn, dirLeft, false, nil},
		{"只报告的不动", config.RoleSyncPair{Main: "mj", Target: "cj", Fix: config.RoleSyncNone}, dirAdd, false, nil},
		{"只补发的不摘", config.RoleSyncPair{Main: "mj", Target: "cj", Fix: config.RoleSyncAdd}, dirRemove, false, nil},
	} {
		f := world()
		// 名单故意给全部人（当作过时的名单）：只有现在真对不上的才动
		newTestFixer(f, c.active).run(context.Background(), c.p, c.dir, all, "")
		if !slices.Equal(f.edits, c.want) {
			t.Errorf("%s：%v，应为 %v", c.name, f.edits, c.want)
		}
	}
}

func TestFixStopsOnRepeatedFailure(t *testing.T) {
	f := world()
	f.editErr = errors.New("403")
	var ids []string
	for i := range 20 {
		id := fmt.Sprint(200 + i)
		f.members[mainG][id], f.members[cardG][id] = []string{"mj"}, nil
		ids = append(ids, id)
	}
	got := newTestFixer(f, false).run(context.Background(), job, dirAdd, ids, "")
	if got.Failed != failStop || got.Rest != 20-failStop {
		t.Fatalf("%+v", got)
	}
}

func TestRecheckDropsChanged(t *testing.T) {
	f := world()
	r := doScan(t, f)
	f.members[cardG]["102"] = []string{"cj"} // 扫描后别的 bot 补上了
	recheck(context.Background(), f, mainG, cardG, r, 0)
	if len(r.Diffs[0].Add) != 0 || !slices.Equal(r.Diffs[0].Remove, []string{"103"}) {
		t.Fatalf("%+v", r.Diffs[0])
	}
}

func TestReport(t *testing.T) {
	r := doScan(t, world())
	s := strings.Join(reportLines(r), "\n")
	for _, w := range []string{"**记者**", "分服少1人（<@102>）", "分服多1人（<@103>）", "最近重进过主服"} {
		if !strings.Contains(s, w) {
			t.Errorf("报告里没有 %q：\n%s", w, s)
		}
	}
	if !r.hasDrift() {
		t.Error("应该算有问题")
	}
	if (&result{Diffs: []pairDiff{{Left: []string{"1"}}}}).hasDrift() {
		t.Error("只有退出主服的人不单独报告")
	}
	for _, m := range chunk(slices.Repeat([]string{strings.Repeat("组", 200)}, 10), msgBytes) {
		if len(m) > msgBytes {
			t.Errorf("一条 %d 字节", len(m))
		}
	}
}

func TestAutoPlan(t *testing.T) {
	d := &pairDiff{Pair: job, Add: []string{"1"}, Remove: []string{"2"}, Left: []string{"3"}}
	if got := autoPlan(d); !slices.Equal(got, []string{dirAdd, dirRemove}) {
		t.Error(got)
	}
	d.Pair.Fix = config.RoleSyncNone
	if got := autoPlan(d); got != nil {
		t.Error(got)
	}
}

func TestCheckText(t *testing.T) {
	f := world()
	pairs := []config.RoleSyncPair{job, warn}
	for u, want := range map[string]string{"101": "没有对不上的", "102": "主服有、分服没有：记者", "104": "已不在主服", "105": "不在分服", "999": "两边都不在"} {
		if got := checkText(pairs, u, f.member(mainG, u), f.member(cardG, u)); !strings.Contains(got, want) {
			t.Errorf("%s：%s", u, got)
		}
	}
}

func TestDisabledHasNoCommand(t *testing.T) {
	if New(&config.Config{}).Commands() != nil {
		t.Error("没启用不该注册指令")
	}
}
