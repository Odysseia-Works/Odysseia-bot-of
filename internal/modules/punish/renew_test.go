package punish

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// DC 超时只设到 min(处罚到期, now+28 天)。
func TestDCTimeoutUntil(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if got := dcTimeoutUntil(now.Add(3*day), now); !got.Equal(now.Add(3 * day)) {
		t.Errorf("28 天以内照原样：%v", got)
	}
	if got := dcTimeoutUntil(now.Add(28*day), now); !got.Equal(now.Add(28 * day)) {
		t.Errorf("正好 28 天：%v", got)
	}
	if got := dcTimeoutUntil(now.Add(90*day), now); !got.Equal(now.Add(28 * day)) {
		t.Errorf("超过 28 天封顶：%v", got)
	}
	if maxMute != 365*day || discordTimeout != 28*day {
		t.Errorf("上限不对：%v %v", maxMute, discordTimeout)
	}
}

// 剩不到 1 天（或已经自然到期）才续；DC 上被取消（nil）的不续，重新加入时续；处罚到期了不续。
func TestRenewUntil(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { x := now.Add(d); return &x }
	cases := []struct {
		name    string
		end     time.Time
		current *time.Time
		rejoin  bool
		want    time.Time // 零值＝不续
	}{
		{"还剩很多", now.Add(90 * day), at(20 * day), false, time.Time{}},
		{"剩不到 1 天续 28 天", now.Add(90 * day), at(12 * time.Hour), false, now.Add(28 * day)},
		{"剩不到 1 天续到处罚结束", now.Add(10 * day), at(12 * time.Hour), false, now.Add(10 * day)},
		{"自然到期了照样续", now.Add(60 * day), at(-2 * day), false, now.Add(28 * day)},
		{"DC 上被取消了不续", now.Add(60 * day), nil, false, time.Time{}},
		{"重新加入时续", now.Add(60 * day), nil, true, now.Add(28 * day)},
		{"已经超时到处罚结束", now.Add(12 * time.Hour), at(12 * time.Hour), false, time.Time{}},
		{"处罚到期了", now.Add(-time.Minute), at(-time.Minute), false, time.Time{}},
		{"重新加入但超时还在", now.Add(60 * day), at(20 * day), true, time.Time{}},
	}
	for _, c := range cases {
		got, ok := renewUntil(c.end, c.current, now, c.rejoin)
		if ok != !c.want.IsZero() || !got.Equal(c.want) {
			t.Errorf("%s：得到 %v %v，应为 %v", c.name, got, ok, c.want)
		}
	}
}

// 同一个人在同一个服务器按最晚到期的那条续；执行范围照原处罚。
func TestRenewPlan(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	list := []*store.Punishment{
		{ID: 1, GuildID: "main", UserID: "u", ExpiresAt: now.Add(40 * day)},
		{ID: 2, GuildID: "main", UserID: "u", ExpiresAt: now.Add(90 * day)},
		{ID: 3, GuildID: "card", UserID: "v", ExpiresAt: now.Add(50 * day)},
	}
	guilds := func(gid string) []string {
		if gid == "main" {
			return []string{"main", "card"}
		}
		return []string{gid}
	}
	got := renewPlan(list, guilds)
	want := []renewTarget{
		{UserID: "u", GuildID: "main", PunishmentID: 2, End: now.Add(90 * day)},
		{UserID: "u", GuildID: "card", PunishmentID: 2, End: now.Add(90 * day)},
		{UserID: "v", GuildID: "card", PunishmentID: 3, End: now.Add(50 * day)},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("得到 %+v\n应为 %+v", got, want)
	}
}

// 审核日志理由带「续期：处罚编号 N」，联动侧靠它认出续期。
func TestRenewReason(t *testing.T) {
	end := time.Date(2027, 3, 1, 3, 0, 0, 0, time.UTC)
	r := renewReason(42, end, false)
	if !strings.HasPrefix(r, "续期：处罚编号 42（") || !strings.Contains(r, "2027-03-01 12:00") || strings.Contains(r, "重新加入") {
		t.Errorf("理由不对：%q", r)
	}
	if r := renewReason(42, end, true); !strings.HasPrefix(r, RenewTag+"42") || !strings.Contains(r, "重新加入") {
		t.Errorf("重新加入的理由不对：%q", r)
	}
}

// 改时长：长禁言改短到 28 天内，DC 超时跟着缩；改长超过 28 天，DC 超时到 now+28 天。
func TestTimeoutEditCapped(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	created := now.Add(-2 * day)
	// 原来 90 天（DC 上是 28 天），改成 10 天
	until, _ := timeoutTarget(created.Add(10*day), created.Add(90*day), created.Add(28*day), nil, now)
	if got := dcTimeoutUntil(until, now); !got.Equal(created.Add(10 * day)) {
		t.Errorf("改短：%v", got)
	}
	// 原来 7 天，改成 120 天
	until, _ = timeoutTarget(created.Add(120*day), created.Add(7*day), created.Add(7*day), nil, now)
	if got := dcTimeoutUntil(until, now); !got.Equal(now.Add(28 * day)) {
		t.Errorf("改长：%v", got)
	}
}

// 面板：普通禁言上限 365 天；中层上限可以超过 28 天。
func TestBuildViewLongMute(t *testing.T) {
	m := store.MidTier{MaxTimeoutS: int64(90 * day / time.Second), MaxWarnS: int64(60 * day / time.Second)}
	grants := func(rules map[string]time.Duration) func(string) (bool, time.Duration) {
		return func(a string) (bool, time.Duration) { d, ok := rules[a]; return ok, d }
	}
	yes := func() bool { return true }
	v := buildView(grants(map[string]time.Duration{"timeout": 0, "warn": 0}), yes, func() store.MidTier { return m })
	if v.maxDur["timeout"] != 365*day {
		t.Errorf("能力表不限的禁言上限：%v", v.maxDur["timeout"])
	}
	v = buildView(grants(map[string]time.Duration{"timeout": 60 * day}), yes, func() store.MidTier { return m })
	if v.maxDur["timeout"] != 60*day {
		t.Errorf("能力表上限：%v", v.maxDur["timeout"])
	}
	v = buildView(grants(map[string]time.Duration{KindMidTimeout: 0, KindMidWarn: 0}), yes, func() store.MidTier { return m })
	if v.maxDur["timeout"] != 90*day || !strings.Contains(v.hint["timeout"], "90 天") {
		t.Errorf("中层 90 天：%v %q", v.maxDur, v.hint["timeout"])
	}
	if why := midLimitProblem("timeout", 91*day, 0, m); !strings.Contains(why, "90 天") {
		t.Errorf("超出中层上限：%q", why)
	}
}

// renewDiscord 假 Discord：成员查询按 members 回（没有的 404），记下改超时的请求（PATCH 成员）。
type renewDiscord struct {
	mu      sync.Mutex
	members map[string]string // "服务器/用户" → communication_disabled_until（JSON 值，含引号或 null）
	patches []renewPatch
}

type renewPatch struct {
	Path, Until, Reason string
}

func (f *renewDiscord) RoundTrip(r *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion)
	status, body := 200, `{}`
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == "GET" && strings.Contains(path, "/members/"):
		parts := strings.Split(path, "/") // /guilds/g/members/u
		until, ok := f.members[parts[2]+"/"+parts[4]]
		if !ok {
			status, body = 404, `{"message":"Unknown Member","code":10007}`
		} else {
			body = `{"user":{"id":"` + parts[4] + `"},"roles":[],"communication_disabled_until":` + until + `}`
		}
	case r.Method == "PATCH" && strings.Contains(path, "/members/"):
		var v struct {
			Until *string `json:"communication_disabled_until"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &v)
		reason, _ := url.PathUnescape(r.Header.Get("X-Audit-Log-Reason"))
		p := renewPatch{Path: path, Reason: reason}
		if v.Until != nil {
			p.Until = *v.Until
		}
		f.patches = append(f.patches, p)
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func renewRuntime(t *testing.T) (*core.Runtime, *renewDiscord) {
	t.Helper()
	rt, _ := revokeRuntime(t)
	fd := &renewDiscord{members: map[string]string{}}
	rt.S.Client = &http.Client{Transport: fd}
	return rt, fd
}

func jsonTime(t time.Time) string { return `"` + t.UTC().Format(time.RFC3339) + `"` }

// 续期：剩不到 1 天的在各服务器续到 now+28 天，审核日志理由带「续期：处罚编号 N」；
// DC 上被取消了的、还剩很多的、不在服务器的、撤销了的、28 天以内的都不动。
func TestRenewTimeouts(t *testing.T) {
	ctx := context.Background()
	rt, fd := renewRuntime(t)
	now := time.Now()
	long := insPunishment(t, rt, store.Punishment{GuildID: "g1", UserID: "u1", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(90 * day)})
	fd.members["g1/u1"] = jsonTime(now.Add(12 * time.Hour)) // 剩不到 1 天：续
	fd.members["g2/u1"] = `null`                            // 卡区上被取消了：不续
	insPunishment(t, rt, store.Punishment{GuildID: "g1", UserID: "u2", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(60 * day)})
	fd.members["g1/u2"] = jsonTime(now.Add(20 * day)) // 还剩很多
	rev := insPunishment(t, rt, store.Punishment{GuildID: "g1", UserID: "u3", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(60 * day)})
	_ = rt.Store.RevokePunishment(ctx, rev.ID, "x", "撤了")
	fd.members["g1/u3"] = jsonTime(now.Add(time.Hour))
	insPunishment(t, rt, store.Punishment{GuildID: "g1", UserID: "u4", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(7 * day)})
	fd.members["g1/u4"] = jsonTime(now.Add(time.Hour))

	renewTimeouts(ctx, rt)
	if len(fd.patches) != 1 {
		t.Fatalf("应只续一次：%+v", fd.patches)
	}
	p := fd.patches[0]
	until, err := time.Parse(time.RFC3339, p.Until)
	if p.Path != "/guilds/g1/members/u1" || err != nil || until.Sub(now.Add(28*day)).Abs() > time.Minute {
		t.Fatalf("续期不对：%+v", p)
	}
	if !strings.HasPrefix(p.Reason, RenewTag+strconv.FormatInt(long.ID, 10)) {
		t.Fatalf("审核日志理由：%q", p.Reason)
	}
	// 卡区成员重新加入（离开期间超时到期了）：按记录补上
	fd.patches = nil
	onRejoin(ctx, rt, &discordgo.GuildMemberAdd{Member: &discordgo.Member{GuildID: "g2", User: &discordgo.User{ID: "u1"}}})
	if len(fd.patches) != 1 || fd.patches[0].Path != "/guilds/g2/members/u1" || !strings.Contains(fd.patches[0].Reason, "重新加入") {
		t.Fatalf("重新加入：%+v", fd.patches)
	}
}

// 撤销一条短禁言，这个人还有一条长禁言：DC 超时改成按长的（最多 28 天），不整个取消。
func TestUndoKeepsOtherTimeout(t *testing.T) {
	ctx := context.Background()
	rt, fd := renewRuntime(t)
	now := time.Now()
	insPunishment(t, rt, store.Punishment{GuildID: "g1", UserID: "u1", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(90 * day)})
	short := insPunishment(t, rt, store.Punishment{GuildID: "g1", UserID: "u1", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(3 * day)})
	_ = rt.Store.RevokePunishment(ctx, short.ID, "x", "误判")
	undoPunishment(ctx, rt, &core.Action{ID: "op", ActorID: "x", Reason: "误判"}, short)
	if len(fd.patches) != 2 {
		t.Fatalf("两个服务器都要改：%+v", fd.patches)
	}
	for _, p := range fd.patches {
		until, err := time.Parse(time.RFC3339, p.Until)
		if err != nil || until.Sub(now.Add(28*day)).Abs() > time.Minute {
			t.Fatalf("应改成按长禁言：%+v", p)
		}
	}
	// 没有别的禁言了：取消超时
	fd.patches = nil
	other, _ := rt.Store.ListPunishments(ctx, "u1", 10)
	for _, q := range other {
		_ = rt.Store.RevokePunishment(ctx, q.ID, "x", "误判")
	}
	undoPunishment(ctx, rt, &core.Action{ID: "op", ActorID: "x", Reason: "误判"}, other[len(other)-1])
	if len(fd.patches) != 2 || fd.patches[0].Until != "" {
		t.Fatalf("应取消超时：%+v", fd.patches)
	}
}

// 执行禁言：超过 28 天的 DC 超时只设到 now+28 天；28 天以内照原样。
func TestApplyLongTimeout(t *testing.T) {
	ctx := context.Background()
	rt, fd := renewRuntime(t)
	fd.members["g1/u1"] = `null`
	now := time.Now()
	for _, c := range []struct {
		d, want time.Duration
	}{{90 * day, 28 * day}, {3 * day, 3 * day}, {365 * day, 28 * day}} {
		fd.patches = nil
		a := &core.Action{ID: "op", Kind: "timeout", GuildID: "g1", ActorID: "m", Duration: c.d, Extra: map[string]string{}}
		if err := applyOne(ctx, rt, a, "g1", "u1", auditReason(a)); err != nil {
			t.Fatal(err)
		}
		until, err := time.Parse(time.RFC3339, fd.patches[0].Until)
		if len(fd.patches) != 1 || err != nil || until.Sub(now.Add(c.want)).Abs() > time.Minute || a.Extra[extraKeptUntil] != "" {
			t.Fatalf("%v：%+v", c.d, fd.patches)
		}
	}
}
