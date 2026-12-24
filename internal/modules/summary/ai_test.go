package summary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const fakeKey = "sk-test-DO-NOT-LEAK-123"

// fakeAI 假的 OpenAI 兼容接口：检查密钥和请求体，按 mode 回流式、整段或报错。
func fakeAI(t *testing.T, mode string, got *chatRequest) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			t.Errorf("路径不对：%s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+fakeKey {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided"}}`)
			return
		}
		if got != nil {
			_ = json.NewDecoder(r.Body).Decode(got)
		}
		switch mode {
		case "stream":
			w.Header().Set("Content-Type", "text/event-stream")
			for _, piece := range []string{"## 整体", "情况\n", "大家在聊天"} {
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": piece}}}})
				fmt.Fprintf(w, "data: %s\n\n", b)
			}
			_, _ = io.WriteString(w, ": keep-alive\n\ndata: [DONE]\n\n")
		case "whole":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"整段回复"}}]}`)
		case "empty":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case "bad_model":
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":"model not found; key `+fakeKey+`"}}`)
		}
	}))
}

func TestAIStream(t *testing.T) {
	var got chatRequest
	srv := fakeAI(t, "stream", &got)
	defer srv.Close()
	c, err := newAIClient(srv.URL+"/v1/", fakeKey, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	text, err := c.complete(context.Background(), "deepseek-v4-flash", []chatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: "u"}})
	if err != nil || text != "## 整体情况\n大家在聊天" {
		t.Fatalf("%q %v", text, err)
	}
	if got.Model != "deepseek-v4-flash" || !got.Stream || len(got.Messages) != 2 || got.Messages[1].Content != "u" {
		t.Fatalf("请求体不对：%+v", got)
	}
}

func TestAIWholeAndErrors(t *testing.T) {
	srv := fakeAI(t, "whole", nil)
	c, _ := newAIClient(srv.URL+"/v1", fakeKey, srv.Client())
	if text, err := c.complete(context.Background(), "m", nil); err != nil || text != "整段回复" {
		t.Fatalf("不支持流式的代理：%q %v", text, err)
	}
	srv.Close()

	srv = fakeAI(t, "empty", nil)
	c, _ = newAIClient(srv.URL+"/v1", fakeKey, srv.Client())
	if _, err := c.complete(context.Background(), "m", nil); err == nil || err.Error() != "AI 没有回任何内容" {
		t.Fatalf("空回复：%v", err)
	}
	srv.Close()

	srv = fakeAI(t, "bad_model", nil)
	defer srv.Close()
	c, _ = newAIClient(srv.URL+"/v1", fakeKey, srv.Client())
	_, err := c.complete(context.Background(), "m", nil)
	if err == nil || !strings.Contains(err.Error(), "400 model not found") || strings.Contains(err.Error(), fakeKey) {
		t.Fatalf("报错要有接口的说明、不能带密钥：%v", err)
	}
	// 密钥错
	c, _ = newAIClient(srv.URL+"/v1", "sk-wrong", srv.Client())
	if _, err := c.complete(context.Background(), "m", nil); err == nil || !strings.Contains(err.Error(), "401 Incorrect API key") {
		t.Fatalf("%v", err)
	}
}

func TestNoKey(t *testing.T) {
	if _, err := newAIClient("https://a.example/v1", "  ", nil); !errors.Is(err, errNoKey) {
		t.Fatalf("没填密钥应该是 errNoKey：%v", err)
	}
	rt := &core.Runtime{Cfg: &config.Config{Summary: config.Summary{BaseURL: "https://a.example/v1", Model: "m", Models: []string{"m", "n"}}}}
	m := &Module{now: time.Now}
	if got := cfgCheck(m, rt, ""); got != noKeyText || !strings.Contains(got, "set-summary-key.sh") {
		t.Fatalf("没填密钥要给友好提示：%q", got)
	}
	m.key = fakeKey
	if got := cfgCheck(m, rt, ""); got != "" {
		t.Fatal(got)
	}
	if got := cfgCheck(m, rt, "gpt-x"); !strings.Contains(got, "不在可用列表里") || !strings.Contains(got, "m、n") {
		t.Fatal(got)
	}
	rt.Cfg.Summary = config.Summary{}
	if got := cfgCheck(m, rt, ""); got != notConfiguredText {
		t.Fatal(got)
	}
}

// 没填密钥时 generate 不发请求，直接退回基础总结。
func TestGenerateFallback(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	m := &Module{now: time.Now}
	msgs := []message{msg(1, now, "甲", "x")}
	text, why := m.generate(context.Background(), endpoint{BaseURL: srv.URL}, "m", msgs, channelInfo{}, "", time.Second)
	if called || why == "" || text != fallbackOverview(msgs) {
		t.Fatalf("%v %q %q", called, text, why)
	}
	// 有密钥：走接口
	srv2 := fakeAI(t, "stream", nil)
	defer srv2.Close()
	old := httpClient
	httpClient = srv2.Client()
	defer func() { httpClient = old }()
	text, why = m.generate(context.Background(), endpoint{BaseURL: srv2.URL + "/v1", Key: fakeKey}, "m", msgs, channelInfo{Start: now, End: now}, "", 5*time.Second)
	if why != "" || !strings.Contains(text, "大家在聊天") {
		t.Fatalf("%q %q", text, why)
	}
}

func cfgCheck(m *Module, rt *core.Runtime, model string) string {
	ep, why := m.configEndpoint(rt)
	return precheck(ep, why, model)
}
