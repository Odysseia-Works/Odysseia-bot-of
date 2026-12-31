package roles

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// memberFake 按人返回成员接口的结果；没列出来的人回「不在服务器」。
type memberFake map[string]string

func (f memberFake) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := 200, `{}`
	if _, uid, ok := strings.Cut(r.URL.Path, "/members/"); ok {
		switch v := f[uid]; v {
		case "":
			status, body = 404, `{"message":"Unknown Member","code":10007}`
		case "error":
			status, body = 500, `{"message":"oops"}`
		default:
			body = `{"user":{"id":"` + uid + `"},"roles":[` + v + `]}`
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func staleRuntime(t *testing.T, f memberFake) *core.Runtime {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, _ := discordgo.New("Bot test")
	s.Client = &http.Client{Transport: f}
	s.MaxRestRetries = 0
	cfg := &config.Config{Guilds: []config.Guild{{ID: "g", Primary: true}}}
	cfg.RoleApply = map[string]config.RoleApply{
		"10": {Term: &config.ApplyTerm{AskEvery: config.Duration(30 * 24 * time.Hour)}}, // 中层：有任期、没有名额上限
		"20": {},                                                                        // 没有期限和名额
	}
	rt := core.NewRuntime(s, cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := loadRules(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	for _, g := range [][2]string{{"keeps", "10"}, {"promoted", "10"}, {"left", "10"}, {"error", "10"}, {"promoted", "20"}} {
		if err := st.AddGrant(context.Background(), store.RoleGrant{GuildID: "g", UserID: g[0], RoleID: g[1]}); err != nil {
			t.Fatal(err)
		}
	}
	return rt
}

func holders(t *testing.T, rt *core.Runtime, role string) string {
	t.Helper()
	list, err := rt.Store.ActiveGrants(context.Background(), "g", role)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range list {
		out = append(out, g.UserID)
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

var staleMembers = memberFake{"keeps": `"10"`, "promoted": `"99"`, "error": "error"}

func TestReconcileEndsTermGrants(t *testing.T) {
	rt := staleRuntime(t, staleMembers)
	reconcileGrants(context.Background(), rt)
	// 升了管理的、退服的结束；还有组的、接口出错查不到的留着
	if got := holders(t, rt, "10"); got != "error,keeps" {
		t.Errorf("任期组剩下 %q", got)
	}
	if got := holders(t, rt, "20"); got != "promoted" {
		t.Errorf("没有期限和名额的组不该动，剩下 %q", got)
	}
}

func TestRolesLostEvent(t *testing.T) {
	old := staleGrace
	staleGrace = 10 * time.Millisecond
	defer func() { staleGrace = old }()
	rt := staleRuntime(t, staleMembers)
	m := New()
	// keeps 收到的是过时事件：实时查还有组，不能结束
	m.onRolesLost(context.Background(), rt, "g", "keeps", nil)
	m.onRolesLost(context.Background(), rt, "other", "left", nil)
	m.onRolesLost(context.Background(), rt, "g", "promoted", []string{"99"})
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && strings.Contains(holders(t, rt, "10"), "promoted"); {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if got := holders(t, rt, "10"); got != "error,keeps,left" {
		t.Errorf("剩下 %q", got)
	}
}

func TestStaleTextFits(t *testing.T) {
	var ended []store.RoleGrant
	for range 60 {
		ended = append(ended, store.RoleGrant{UserID: "1000000000000000001", RoleID: "1000000000000000002"})
	}
	if s := staleText(ended); len([]rune(s)) > 1900 || !strings.Contains(s, "另外35条") {
		t.Errorf("%d字：%s", len([]rune(s)), s[len(s)-60:])
	}
}

func TestTrackedRoles(t *testing.T) {
	term := &config.ApplyTerm{AskEvery: config.Duration(time.Hour)}
	rules := map[string]config.RoleApply{"1": {Term: term}, "2": {MaxMembers: 3}, "3": {}, "4": {Term: term}}
	got := trackedRoles(rules, func(id string) bool { return id == "4" })
	if !slices.Equal(got, []string{"1", "2"}) {
		t.Error(got)
	}
}
