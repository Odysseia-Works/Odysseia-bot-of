package issuesync

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

func testCfg() *config.IssueSync {
	return &config.IssueSync{
		Guild: "1", Forum: "2",
		Targets: []config.IssueTarget{
			{Key: "web", Repo: "example-org/web", Name: "前端", Tags: []string{"前端"}},
			{Key: "api", Repo: "example-org/api", Name: "后端", Tags: []string{"后端"}, Keywords: []string{"登录", "500", "验证码"}},
		},
	}
}

func TestClassify(t *testing.T) {
	c := testCfg()
	cases := []struct {
		tags        []string
		title, body string
		want        string
	}{
		{nil, "按钮点不动", "", "web"},
		{nil, "DC 登录后跳回首页", "", "api"},
		{[]string{"前端"}, "登录页按钮歪了", "", "web"}, // 标签优先于关键词
		{[]string{"后端"}, "按钮", "", "api"},
		{nil, "发帖报错", "接口返回 500", "api"},
	}
	for _, tc := range cases {
		if got := classify(c, tc.tags, tc.title, tc.body); got != tc.want {
			t.Errorf("classify(%v,%q,%q)=%s，要 %s", tc.tags, tc.title, tc.body, got, tc.want)
		}
	}
}

func TestSimilarity(t *testing.T) {
	if s := similarity("聊天向上翻消息锚点乱飘", "向上翻消息时锚点乱飘"); s < similarThreshold {
		t.Errorf("相近标题相似度太低：%.2f", s)
	}
	if s := similarity("聊天向上翻消息锚点乱飘", "头像上传失败"); s >= similarThreshold {
		t.Errorf("不相干标题相似度太高：%.2f", s)
	}
	if s := similarity("Login button broken", "login button is broken"); s < similarThreshold {
		t.Errorf("英文相近标题相似度太低：%.2f", s)
	}
	if similarity("", "x") != 0 {
		t.Error("空标题应为 0")
	}
}

func TestCleanText(t *testing.T) {
	names := func(id string) string {
		if id == "42" {
			return "alice"
		}
		return ""
	}
	got := cleanText("<@42> 和 <@!7> 看 <#9> <@&5> <:ok:123> @everyone", names)
	for _, bad := range []string{"<@", "<#", "<:", "@everyone", "@alice"} {
		if strings.Contains(got, bad) {
			t.Errorf("清理后还有 %q：%s", bad, got)
		}
	}
	if !strings.Contains(got, "@\u200balice") || !strings.Contains(got, ":ok:") || !strings.Contains(got, "@\u200b用户") {
		t.Errorf("清理结果不对：%s", got)
	}
}

func TestIssueBody(t *testing.T) {
	b := issueBody("某人（someone）", "https://discord.com/channels/1/3", "第一行\n第二行", []string{"前端"}, []asset{
		{Name: "a.png", URL: "https://github.com/o/r/blob/HEAD/a.png?raw=true", Image: true},
		{Name: "b.mp4", URL: "https://cdn.discordapp.com/x", Video: true, Stale: true},
	}, "修好后在 PR 里写 Fixes #编号")
	for _, want := range []string{syncMarker, "https://discord.com/channels/1/3", "> 第一行\n> 第二行", "![a.png]", "视频：[b.mp4]", "一天后失效", "前端", "_修好后在 PR 里写 Fixes #编号_"} {
		if !strings.Contains(b, want) {
			t.Errorf("正文缺 %q：\n%s", want, b)
		}
	}
	long := clip(strings.Repeat("字", 30000), 60000)
	if len(long) > 60100 || !strings.Contains(long, "截掉") {
		t.Error("截断不对")
	}
}

func openDB(t *testing.T) *syncStore {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	s := &syncStore{db: db}
	if err := s.init(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStoreMergeAndMove(t *testing.T) {
	ctx := context.Background()
	s := openDB(t)
	now := time.Now()
	for _, r := range []threadRow{
		{ThreadID: "10", Title: "a", Target: "web", Number: 1, Own: true, CreatedAt: now},
		{ThreadID: "11", Title: "b", Target: "web", Number: 2, Own: true, CreatedAt: now},
	} {
		if err := s.insertThread(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.mergeInto(ctx, "web", 2, "web", 1, "N1"); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.threadsOf(ctx, "web", 1)
	if len(rows) != 2 {
		t.Fatalf("并完 web#1 应挂两个帖子，实际 %d", len(rows))
	}
	if r, _, _ := s.thread(ctx, "11"); r.Own {
		t.Error("并过去的帖子应该 own=0")
	}
	if err := s.moveIssue(ctx, "web", 1, "api", 7, "N7"); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.threadsOf(ctx, "api", 7)
	if len(rows) != 2 {
		t.Fatalf("搬完两个帖子都该指 api#7，实际 %d", len(rows))
	}
	own, _ := s.openOwn(ctx)
	if len(own) != 1 || own[0].ThreadID != "10" {
		t.Errorf("openOwn 不对：%+v", own)
	}
	_ = s.setNotified(ctx, "10", 99)
	if own, _ := s.openOwn(ctx); len(own) != 0 {
		t.Error("通知过的不该算开着")
	}
	_ = s.reopen(ctx, "api", 7)
	if r, _, _ := s.thread(ctx, "10"); r.NotifiedAt != 0 {
		t.Error("重新打开后应清掉通知记录")
	}
	if ok, _ := s.msgSynced(ctx, "m1"); ok {
		t.Error("没同步过的消息")
	}
	_ = s.markMsg(ctx, "m1", "10")
	_ = s.markMsg(ctx, "m1", "10")
	if ok, _ := s.msgSynced(ctx, "m1"); !ok {
		t.Error("同步过的消息要记住")
	}
	_ = s.set(ctx, "k", "v1")
	_ = s.set(ctx, "k", "v2")
	if v, _ := s.get(ctx, "k"); v != "v2" {
		t.Errorf("state 覆盖不对：%s", v)
	}
}

func TestAppJWT(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	tok, err := appJWT("123", key, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT 段数不对：%s", tok)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("签名验不过：%v", err)
	}
	var claims map[string]any
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(raw, &claims)
	if claims["iss"] != "123" || claims["exp"].(float64)-claims["iat"].(float64) > 600 {
		t.Errorf("claims 不对：%v", claims)
	}
	// PKCS1 / PKCS8 两种 PEM 都要认
	p1 := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	p8 := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	for _, p := range [][]byte{p1, p8} {
		if _, err := parseRSAKey(p); err != nil {
			t.Errorf("私钥解析失败：%v", err)
		}
	}
	if _, err := parseRSAKey([]byte("nope")); err == nil {
		t.Error("乱写的私钥应该报错")
	}
}

func TestGitHubFlow(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	var tokenCalls atomic.Int32
	var gotIssue map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch {
		case r.URL.Path == "/repos/example-org/web/installation":
			if !strings.HasPrefix(auth, "Bearer ") {
				w.WriteHeader(401)
				return
			}
			io.WriteString(w, `{"id":77}`)
		case r.URL.Path == "/app/installations/77/access_tokens":
			tokenCalls.Add(1)
			io.WriteString(w, `{"token":"ghs_x","expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`)
		case r.URL.Path == "/repos/example-org/web/issues" && r.Method == "POST":
			if auth != "token ghs_x" {
				w.WriteHeader(401)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotIssue)
			w.WriteHeader(201)
			io.WriteString(w, `{"number":12,"node_id":"I_12","html_url":"x"}`)
		case r.URL.Path == "/repos/example-org/web/issues/12/timeline":
			io.WriteString(w, `[{"event":"cross-referenced","source":{"issue":{"number":300,"pull_request":{"merged_at":"2026-12-19T00:00:00Z"},"repository":{"full_name":"example-org/web"}}}},
			{"event":"cross-referenced","source":{"issue":{"number":301,"pull_request":{"merged_at":null},"repository":{"full_name":"example-org/web"}}}},
			{"event":"labeled"}]`)
		case strings.HasPrefix(r.URL.Path, "/repos/example-org/issue-assets/contents/"):
			w.WriteHeader(422) // 已存在也算成功
			io.WriteString(w, `{"message":"sha wasn't supplied"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	g := newGH("1", key)
	g.base = srv.URL
	ctx := context.Background()
	is, err := g.createIssue(ctx, "example-org/web", "标题", "正文", []string{"dc-bug"})
	if err != nil || is.Number != 12 || is.NodeID != "I_12" {
		t.Fatalf("开 issue：%+v %v", is, err)
	}
	if gotIssue["title"] != "标题" || gotIssue["labels"].([]any)[0] != "dc-bug" {
		t.Errorf("请求体不对：%v", gotIssue)
	}
	prs, err := g.fixPRs(ctx, "example-org/web", 12)
	if err != nil || len(prs) != 1 || prs[0] != "web PR #300" {
		t.Errorf("fixPRs：%v %v", prs, err)
	}
	if tokenCalls.Load() != 1 {
		t.Errorf("令牌应该缓存，实际换了 %d 次", tokenCalls.Load())
	}
	u, err := g.putFile(ctx, "example-org/issue-assets", "2026-12/3/9-a b.png", []byte("x"), "m")
	if err != nil || !strings.Contains(u, "a%20b.png?raw=true") {
		t.Errorf("putFile：%s %v", u, err)
	}
}
