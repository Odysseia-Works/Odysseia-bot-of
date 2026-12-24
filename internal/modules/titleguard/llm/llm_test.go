package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
)

func spec() engine.CallSpec {
	return engine.CallSpec{ToolName: "t", ToolDescription: "d", Parameters: json.RawMessage(`{"type":"object"}`),
		SystemPrompt: "sys", UserPrompt: "user", JSONInstruction: "\nJSON!"}
}

func parseOK(s string) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, &engine.LLMError{Kind: engine.FailParse, Msg: err.Error()}
	}
	return m, nil
}

func TestExtractJSON(t *testing.T) {
	cases := map[string]string{
		"想了想……\n```json\n{\"a\":1}\n```": `{"a":1}`,
		`前缀 {"a":"}{","b":{"c":2}} 后缀`:   `{"a":"}{","b":{"c":2}}`,
		"没有":                             "",
	}
	for in, want := range cases {
		if got := ExtractJSON(in); got != want {
			t.Errorf("ExtractJSON(%q)=%q want %q", in, got, want)
		}
	}
}

func TestClassify(t *testing.T) {
	if Kind(ClassifyHTTP(451, "")) != engine.FailModeration {
		t.Fatal("451 应是 moderation")
	}
	if Kind(ClassifyHTTP(400, "content_filter triggered")) != engine.FailModeration {
		t.Fatal("content_filter 应是 moderation")
	}
	if Kind(ClassifyHTTP(400, "Thinking mode does not support this tool_choice")) != engine.FailToolUnsupported {
		t.Fatal("tool_choice 应是 tool_unsupported")
	}
	if Kind(ClassifyHTTP(500, "boom")) != engine.FailNetwork {
		t.Fatal("500 应是 network")
	}
}

func TestChatSSEAssembly(t *testing.T) {
	raw := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"t\",\"arguments\":\"{\\\"a\\\"\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\":1}\"}}]}}]}\n\n" +
		"data: [DONE]\n\n"
	out := AssembleChatSSE(raw)
	if !strings.Contains(out, `"arguments":"{\"a\":1}"`) {
		t.Fatalf("拼装结果不对：%s", out)
	}
}

func TestResponsesSSEFallback(t *testing.T) {
	raw := "data: {\"type\":\"response.output_item.added\",\"item\":{\"id\":\"x\",\"type\":\"function_call\",\"name\":\"t\"}}\n\n" +
		"data: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"x\",\"delta\":\"{\\\"b\\\":2}\"}\n\n"
	out := AssembleResponsesSSE(raw)
	if !strings.Contains(out, `"name":"t"`) || !strings.Contains(out, `{\"b\":2}`) {
		t.Fatalf("拼装结果不对：%s", out)
	}
}

// forced 被拒（思考模式）→ 降级到 auto 成功，并记住 auto。
func TestCascadeDowngradeAndRemember(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("authorization") != "Bearer k" {
			t.Errorf("没带密钥")
		}
		b, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(b, &p)
		if tc, ok := p["tool_choice"].(map[string]any); ok && tc != nil {
			w.WriteHeader(400)
			_, _ = w.Write([]byte("Thinking mode does not support this tool_choice"))
			return
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"","tool_calls":[{"function":{"arguments":"{\"ok\":true}"}}]}}]}`))
	}))
	defer srv.Close()
	c := New(Config{BaseURL: srv.URL + "/", APIKey: "k", Model: "m"})
	v, mode, err := Call(context.Background(), c, spec(), parseOK)
	if err != nil || mode != ModeAuto || v["ok"] != true {
		t.Fatalf("v=%v mode=%s err=%v", v, mode, err)
	}
	calls.Store(0)
	if _, mode, err = Call(context.Background(), c, spec(), parseOK); err != nil || mode != ModeAuto || calls.Load() != 1 {
		t.Fatalf("第二次应直接用 auto：mode=%s calls=%d err=%v", mode, calls.Load(), err)
	}
}

func TestModerationNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(451)
	}))
	defer srv.Close()
	c := New(Config{BaseURL: srv.URL, APIKey: "k", Model: "m"})
	_, _, err := Call(context.Background(), c, spec(), parseOK)
	if Kind(err) != engine.FailModeration || calls.Load() != 1 {
		t.Fatalf("kind=%s calls=%d", Kind(err), calls.Load())
	}
}

func TestIdleTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	c := New(Config{BaseURL: srv.URL, APIKey: "k", Model: "m", Timeout: 100 * time.Millisecond, ToolMode: ModeJSON, Stream: true})
	_, _, err := Call(context.Background(), c, spec(), parseOK)
	if Kind(err) != engine.FailNetwork || !strings.Contains(err.Error(), "没收到任何数据") {
		t.Fatalf("err=%v", err)
	}
}

func TestNilClientDisabled(t *testing.T) {
	if New(Config{BaseURL: "x"}) != nil {
		t.Fatal("配置不全应返回 nil")
	}
	_, _, err := Call(context.Background(), (*Client)(nil), spec(), parseOK)
	if Kind(err) != engine.FailDisabled {
		t.Fatal(err)
	}
}
