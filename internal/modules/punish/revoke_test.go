package punish

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// fakeDiscord 记下 bot 发给 Discord 的请求，按路径回假数据（成员查不到一律 404）。
type fakeDiscord struct {
	mu   sync.Mutex
	reqs []string // "METHOD /path"
	// unbanFails 接下来几次解封请求（DELETE …/bans/…）回 500；负数＝一直失败。
	unbanFails int
	// banFails 封禁请求（PUT …/bans/…）回 500。
	banFails bool
	// banned 已封禁的 "guild/user"：GET …/bans/… 对这些回 200，别的回 404。
	banned map[string]bool
	// banFailsN 接下来几次封禁请求回 500（和 banFails 一起用时以 banFails 为准）。
	banFailsN int
	// bodies 每个 "METHOD /path" 最后一次请求的内容。
	bodies map[string]string
}

func (f *fakeDiscord) RoundTrip(r *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion)
	var sent []byte
	if r.Body != nil {
		sent, _ = io.ReadAll(r.Body)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, r.Method+" "+path)
	if f.bodies == nil {
		f.bodies = map[string]string{}
	}
	f.bodies[r.Method+" "+path] = string(sent)
	failUnban := r.Method == "DELETE" && strings.Contains(path, "/bans/") && f.unbanFails != 0
	if failUnban && f.unbanFails > 0 {
		f.unbanFails--
	}
	failBan := r.Method == "PUT" && strings.Contains(path, "/bans/") && (f.banFails || f.banFailsN > 0)
	if failBan && !f.banFails {
		f.banFailsN--
	}
	isBanned := false
	if strings.Contains(path, "/bans/") {
		parts := strings.Split(path, "/") // ["", "guilds", gid, "bans", uid]
		if len(parts) == 5 {
			k := parts[2] + "/" + parts[4]
			isBanned = f.banned[k]
			if f.banned != nil && !failBan && !failUnban {
				switch r.Method {
				case "PUT":
					f.banned[k] = true
				case "DELETE":
					delete(f.banned, k)
				}
			}
		}
	}
	f.mu.Unlock()
	status, body := 200, `{}`
	switch {
	case failUnban, failBan:
		status, body = 500, `{"message":"Internal Server Error","code":0}`
	case r.Method == "GET" && strings.Contains(path, "/bans/"):
		if isBanned {
			body = `{"reason":"x","user":{"id":"u"}}`
		} else {
			status, body = 404, `{"message":"Unknown Ban","code":10026}`
		}
	case r.Method == "GET" && strings.Contains(path, "/members/"):
		status, body = 404, `{"message":"Unknown Member","code":10007}`
	case r.Method == "DELETE":
		status, body = 204, ``
	case r.Method == "POST" && path == "/users/@me/channels":
		body = `{"id":"dm1"}`
	case r.Method == "POST" && strings.HasSuffix(path, "/messages"):
		body = `{"id":"m1","channel_id":"` + strings.Split(path, "/")[2] + `"}`
	case r.Method == "GET" && strings.HasPrefix(path, "/users/"):
		body = `{"id":"` + strings.TrimPrefix(path, "/users/") + `"}`
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func (f *fakeDiscord) body(req string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[req]
}

func (f *fakeDiscord) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

// revokeRuntime 两个服务器（主服 g1、卡区 g2），禁言、警告都同步；各有公示、留痕频道和被警告者身份组。
func revokeRuntime(t *testing.T) (*core.Runtime, *fakeDiscord) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, _ := discordgo.New("Bot test")
	fd := &fakeDiscord{}
	s.Client = &http.Client{Transport: fd}
	s.MaxRestRetries = 0
	cfg := &config.Config{
		Sync: config.Sync{Timeout: true, Warn: true},
		Guilds: []config.Guild{
			{Key: "main", ID: "g1", Primary: true, Channels: map[string]string{"announce": "ann1", "log": "log1"}, Roles: map[string]string{"warned": "w1"}},
			{Key: "card", ID: "g2", Channels: map[string]string{"announce": "ann2", "log": "log2"}, Roles: map[string]string{"warned": "w2"}},
		},
	}
	return &core.Runtime{S: s, Cfg: cfg, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, fd
}

func insPunishment(t *testing.T, rt *core.Runtime, p store.Punishment) *store.Punishment {
	t.Helper()
	id, err := rt.Store.InsertPunishment(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := rt.Store.GetPunishment(context.Background(), id)
	return q
}

// 同一次处罚的禁言和附加警告互为一对；aff、历史记录、别人的、已撤销的不算。
func TestRevokePair(t *testing.T) {
	ctx := context.Background()
	rt := affRuntime(t)
	to := insPunishment(t, rt, store.Punishment{ActionID: "a1", GuildID: "g", UserID: "u", Kind: "timeout", ActorID: "m"})
	w := insPunishment(t, rt, store.Punishment{ActionID: "a1", GuildID: "g", UserID: "u", Kind: "warn", ActorID: "m"})
	if g := revokePair(ctx, rt, to); len(g) != 1 || g[0].ID != w.ID {
		t.Fatalf("禁言要配上附加警告：%v", g)
	}
	if g := revokePair(ctx, rt, w); len(g) != 1 || g[0].ID != to.ID {
		t.Fatalf("警告要配上禁言：%v", g)
	}
	_ = rt.Store.RevokePunishment(ctx, w.ID, "x", "y")
	if g := revokePair(ctx, rt, to); g != nil {
		t.Fatalf("警告已撤，禁言没有可一起撤的：%v", g)
	}
	// 单独的警告、aff、别人的记录不配对
	solo := insPunishment(t, rt, store.Punishment{ActionID: "a2", GuildID: "g", UserID: "u", Kind: "warn"})
	insPunishment(t, rt, store.Punishment{ActionID: "a2", GuildID: "g", UserID: "other", Kind: "timeout"})
	if g := revokePair(ctx, rt, solo); g != nil {
		t.Fatalf("别人的记录不能配：%v", g)
	}
	af := insPunishment(t, rt, store.Punishment{ActionID: "a3", GuildID: "g", UserID: "u", Kind: "timeout"})
	insPunishment(t, rt, store.Punishment{ActionID: "a3", GuildID: "g", UserID: "u", Kind: "warn"})
	insPunishment(t, rt, store.Punishment{ActionID: "a3", GuildID: "g", UserID: "u", Kind: kindAffMark})
	if g := revokePair(ctx, rt, af); g != nil {
		t.Fatalf("aff 处罚本来就整组撤，不另配：%v", g)
	}
	hist := insPunishment(t, rt, store.Punishment{ActionID: "a4", GuildID: "g", UserID: "u", Kind: "timeout", Source: store.HistorySourcePrefix + "x"})
	insPunishment(t, rt, store.Punishment{ActionID: "a4", GuildID: "g", UserID: "u", Kind: "warn", Source: store.HistorySourcePrefix + "x"})
	if g := revokePair(ctx, rt, hist); g != nil {
		t.Fatalf("历史记录不配：%v", g)
	}
}

// 一起撤销：确认卡写两条；两条都撤，两个服务器都解除禁言、摘身份组；公示和留痕各只发一次，写着禁言 + 警告。
func TestRevokeTogether(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	to := insPunishment(t, rt, store.Punishment{ActionID: "a1", GuildID: "g1", UserID: "u1", Kind: "timeout", ActorID: "mod1", Reason: "刷屏"})
	w := insPunishment(t, rt, store.Punishment{ActionID: "a1", GuildID: "g1", UserID: "u1", Kind: "warn", ActorID: "mod1", Reason: "刷屏"})

	a := revokeAction{}.newAction(to.ID, "误判")
	a.Extra[extraTogether] = "1"
	a.ID, a.GuildID, a.ActorID = "op9", "g1", "admin"
	req, err := revokeAction{}.Request(ctx, rt, a, policySubject("admin"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Extra[extraAlso] != itoa(w.ID) {
		t.Fatalf("一起撤的编号要记下：%q", a.Extra[extraAlso])
	}
	if len(req.Targets) != 2 || req.Targets[1].UserID != "mod1" {
		t.Fatalf("要和原处罚人比排位（同一个人只查一次）：%+v", req.Targets)
	}
	if d := strings.Join(revokeAction{}.Describe(rt, a), "\n"); !strings.Contains(d, "一起撤销：处罚编号 "+itoa(w.ID)) {
		t.Fatalf("确认卡要写一起撤的警告：\n%s", d)
	}

	res, err := revokeAction{}.Execute(ctx, rt, a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, itoa(to.ID)+"（禁言）和"+itoa(w.ID)+"（警告）") {
		t.Fatalf("结果：%s", res)
	}
	for _, p := range []*store.Punishment{to, w} {
		q, _ := rt.Store.GetPunishment(ctx, p.ID)
		if q.RevokedAt.IsZero() || q.RevokedBy != "admin" || q.RevokeReason != "误判" {
			t.Fatalf("处罚 %d 没撤：%+v", p.ID, q)
		}
	}
	for _, want := range []string{"PATCH /guilds/g1/members/u1", "PATCH /guilds/g2/members/u1", "DELETE /guilds/g1/members/u1/roles/w1", "DELETE /guilds/g2/members/u1/roles/w2"} {
		if fd.count(want) != 1 {
			t.Errorf("%s 应该正好 1 次：%v", want, fd.reqs)
		}
	}
	if n := fd.count("POST /channels/ann1/messages"); n != 1 {
		t.Errorf("公示只发一次：%d", n)
	}
	if n := fd.count("POST /channels/log1/messages"); n != 1 {
		t.Errorf("留痕只发一次：%d", n)
	}
	if n := fd.count("POST /channels/dm1/messages"); n != 1 {
		t.Errorf("私信只发一次：%d", n)
	}

	// 已经撤了的不能再一起撤
	b := revokeAction{}.newAction(w.ID, "再撤")
	b.Extra[extraTogether] = "1"
	if _, err := (revokeAction{}).Request(ctx, rt, b, policySubject("admin")); err == nil {
		t.Fatal("已撤销的不能再撤")
	}
}

// 两条不是同一个人发的：两个原处罚人都要比排位。另一半已撤时一起撤销报错，单独撤照旧。
func TestRevokeTogetherChecksBothActors(t *testing.T) {
	ctx := context.Background()
	rt, _ := revokeRuntime(t)
	to := insPunishment(t, rt, store.Punishment{ActionID: "a1", GuildID: "g1", UserID: "u1", Kind: "timeout", ActorID: "mod1"})
	w := insPunishment(t, rt, store.Punishment{ActionID: "a1", GuildID: "g1", UserID: "u1", Kind: "warn", ActorID: "mod2"})
	a := revokeAction{}.newAction(w.ID, "误判")
	a.Extra[extraTogether] = "1"
	a.GuildID = "g1"
	req, err := revokeAction{}.Request(ctx, rt, a, policySubject("admin"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range req.Targets {
		ids = append(ids, s.UserID)
	}
	if !slices.Equal(ids, []string{"u1", "mod2", "mod1"}) {
		t.Fatalf("两条的原处罚人都要比：%v", ids)
	}
	_ = rt.Store.RevokePunishment(ctx, to.ID, "x", "y")
	if _, err := (revokeAction{}).Request(ctx, rt, a, policySubject("admin")); err == nil || !strings.Contains(err.Error(), "单独撤") {
		t.Fatalf("另一半已撤要提示单独撤：%v", err)
	}
	single := revokeAction{}.newAction(w.ID, "误判")
	single.GuildID = "g1"
	if req, err := (revokeAction{}).Request(ctx, rt, single, policySubject("admin")); err != nil || len(req.Targets) != 2 || single.Extra[extraAlso] != "" {
		t.Fatalf("单独撤照旧：%+v %v", req.Targets, err)
	}
}

// 公示：一起撤的写成「禁言 + 警告处罚」，编号两个都列。
func TestPublicEmbedRevokeTogether(t *testing.T) {
	e := PublicEmbed(Announcement{Kind: "revoke", UserID: "u", ActorID: "a", Reason: "误判", OrigKind: "timeout", OrigID: 12,
		Also: []OrigRef{{Kind: "warn", ID: 13}}})
	got := map[string]string{}
	for _, f := range e.Fields {
		got[f.Name] = f.Value
	}
	if got["处罚类型"] != "禁言 + 警告处罚" || got["原处罚ID"] != "`12`、`13`" {
		t.Fatalf("%v", got)
	}
}

// 有一对禁言 + 警告时：「只撤禁言」+「一起撤销禁言和警告」，按钮 custom_id 能解析回来。
func TestRecordButtonsPair(t *testing.T) {
	var labels []string
	var ids []string
	for _, b := range recordButtons(7, "timeout", true, false, true)[0].(discordgo.ActionsRow).Components {
		labels = append(labels, b.(discordgo.Button).Label)
		ids = append(ids, b.(discordgo.Button).CustomID)
	}
	if !slices.Equal(labels, []string{"改理由", "只撤禁言", "一起撤销禁言和警告", "提前解除"}) {
		t.Fatalf("%v", labels)
	}
	if op, pid, ok := parseRevokeID(ids[2]); !ok || op != "g" || pid != 7 {
		t.Fatalf("一起撤销按钮解析不回来：%s", ids[2])
	}
	if op, pid, ok := parseRevokeID(revokeID("mg", 9)); !ok || op != "mg" || pid != 9 {
		t.Fatal("一起撤销表单解析不回来")
	}
}

func policySubject(id string) policy.Subject { return policy.Subject{UserID: id} }

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
