// Package llm 是和 OpenAI 兼容接口打交道的那一层管道，不含任何业务判断。
//
// 两种协议（Chat Completions / Responses）、三种要结构化结果的姿势（forced / auto / json）、
// 思考模式模型不支持强制 tool_choice 时自动降级、内容审核拦截的识别、从回复里抠 JSON。
// 超时算的是「闲置时间」（连续这么久一个字节都没回来），不是总时长；默认开流式，计时器才量得准。
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
)

// 调用姿势
const (
	ModeForced = "forced"
	ModeAuto   = "auto"
	ModeJSON   = "json"
)

// ModeLabel 给配置台显示用
var ModeLabel = map[string]string{
	ModeForced: "强制 tool call",
	ModeAuto:   "模型自行决定是否调用工具",
	ModeJSON:   "JSON 输出",
}

// DefaultTimeout 默认闲置超时 4 分钟
const DefaultTimeout = 240 * time.Second

// Config 一套模型接口的设置
type Config struct {
	BaseURL  string
	APIKey   string
	Model    string
	Protocol string // chat / responses
	Timeout  time.Duration
	ToolMode string // cascade / forced / auto / json
	Stream   bool
}

// Client 带「姿势记忆」：记住每个接口 + 模型实际能用哪种姿势，只存内存。
type Client struct {
	cfg  Config
	http *http.Client

	mu      sync.Mutex
	working string
}

// New 建一个客户端。cfg 不全（没有接口地址、密钥或模型）时返回 nil。
func New(cfg Config) *Client {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.Model = strings.TrimSpace(cfg.Model)
	if cfg.BaseURL == "" || cfg.APIKey == "" || cfg.Model == "" {
		return nil
	}
	if cfg.Protocol != "responses" {
		cfg.Protocol = "chat"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	switch cfg.ToolMode {
	case ModeForced, ModeAuto, ModeJSON:
	default:
		cfg.ToolMode = "cascade"
	}
	return &Client{cfg: cfg, http: &http.Client{}}
}

// Model 模型名（缓存键要用）
func (c *Client) Model() string { return c.cfg.Model }

// Describe 给配置台显示：模型、接口、协议、姿势、流式、闲置超时。
func (c *Client) Describe() string {
	if c == nil {
		return "未配置（缺接口地址、密钥或模型）"
	}
	proto := "Chat Completions"
	if c.cfg.Protocol == "responses" {
		proto = "Responses API"
	}
	s := fmt.Sprintf("%s @ %s（%s", c.cfg.Model, c.cfg.BaseURL, proto)
	if m := c.knownMode(); m != "" {
		s += " · " + ModeLabel[m]
	}
	if c.cfg.Stream {
		s += " · 流式"
	} else {
		s += " · 非流式"
	}
	return s + fmt.Sprintf(" · 闲置超时 %d 秒）", int(c.cfg.Timeout.Seconds()))
}

func (c *Client) knownMode() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.working
}

func errOf(kind, format string, a ...any) error {
	return &engine.LLMError{Kind: kind, Msg: fmt.Sprintf(format, a...)}
}

// Kind 取出错误的分类
func Kind(err error) string {
	var le *engine.LLMError
	if errors.As(err, &le) {
		return le.Kind
	}
	return engine.FailUnknown
}

// ---------- 错误分类 ----------

var (
	reModeration = regexp.MustCompile(`(?i)content[_\s-]?filter|content[_\s-]?policy|moderation|safety|risk[_\s-]?control|敏感|违规内容|内容审核`)
	reToolChoice = regexp.MustCompile(`(?i)tool_choice|tool[_\s-]?call|function[_\s-]?call(ing)?|thinking mode|reasoning mode|不支持.*工具`)
)

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// ClassifyHTTP 把失败的 HTTP 响应归类
func ClassifyHTTP(status int, text string) error {
	if status == 451 || reModeration.MatchString(text) {
		return errOf(engine.FailModeration, "HTTP %d: %s", status, cut(text, 300))
	}
	if status >= 400 && status < 500 && reToolChoice.MatchString(text) {
		return errOf(engine.FailToolUnsupported, "HTTP %d: %s", status, cut(text, 300))
	}
	return errOf(engine.FailNetwork, "HTTP %d: %s", status, cut(text, 300))
}

var reFence = regexp.MustCompile("(?is)```(?:json)?\\s*(.*?)```")

// ExtractJSON 从模型的自由文本里抠出 JSON 对象（括号配对，不被字符串里的花括号骗到）。
func ExtractJSON(text string) string {
	var cands []string
	if m := reFence.FindStringSubmatch(text); m != nil && m[1] != "" {
		cands = append(cands, m[1])
	}
	if text != "" {
		cands = append(cands, text)
	}
	for _, src := range cands {
		start := strings.IndexByte(src, '{')
		if start < 0 {
			continue
		}
		depth, inStr, esc := 0, false, false
		for i := start; i < len(src); i++ {
			ch := src[i]
			if esc {
				esc = false
				continue
			}
			if ch == '\\' {
				esc = true
				continue
			}
			if ch == '"' {
				inStr = !inStr
				continue
			}
			if inStr {
				continue
			}
			if ch == '{' {
				depth++
			} else if ch == '}' {
				depth--
				if depth == 0 {
					return src[start : i+1]
				}
			}
		}
	}
	return ""
}

// ---------- SSE ----------

func sseEvents(raw string) []string {
	var out []string
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	for _, block := range strings.Split(raw, "\n\n") {
		var data []string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "data:") {
				data = append(data, strings.TrimPrefix(line[5:], " "))
			}
		}
		if len(data) > 0 {
			out = append(out, strings.Join(data, "\n"))
		}
	}
	return out
}

// AssembleChatSSE 把 Chat Completions 的流式增量拼回成非流式响应体
func AssembleChatSSE(raw string) string {
	var content strings.Builder
	type call struct {
		name string
		args strings.Builder
	}
	calls := map[int]*call{}
	for _, data := range sseEvents(raw) {
		if data == "[DONE]" {
			break
		}
		var ev struct {
			Choices []struct {
				Delta *struct {
					Content   *string `json:"content"`
					ToolCalls []struct {
						Index    *int `json:"index"`
						Function *struct {
							Name      string  `json:"name"`
							Arguments *string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil || len(ev.Choices) == 0 || ev.Choices[0].Delta == nil {
			continue
		}
		d := ev.Choices[0].Delta
		if d.Content != nil {
			content.WriteString(*d.Content)
		}
		for _, tc := range d.ToolCalls {
			i := 0
			if tc.Index != nil {
				i = *tc.Index
			}
			cur := calls[i]
			if cur == nil {
				cur = &call{}
				calls[i] = cur
			}
			if tc.Function != nil {
				if tc.Function.Name != "" {
					cur.name = tc.Function.Name
				}
				if tc.Function.Arguments != nil {
					cur.args.WriteString(*tc.Function.Arguments)
				}
			}
		}
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	type fn struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type tcall struct {
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	msg := map[string]any{"content": content.String()}
	if len(idx) > 0 {
		var tcs []tcall
		for _, i := range idx {
			tcs = append(tcs, tcall{Type: "function", Function: fn{Name: calls[i].name, Arguments: calls[i].args.String()}})
		}
		msg["tool_calls"] = tcs
	}
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	return string(b)
}

// AssembleResponsesSSE Responses API 的流式拼装：有 response.completed 就直接用它
func AssembleResponsesSSE(raw string) string {
	var completed json.RawMessage
	var text strings.Builder
	var order []string
	args := map[string]*strings.Builder{}
	names := map[string]string{}
	for _, data := range sseEvents(raw) {
		if data == "[DONE]" {
			break
		}
		var ev struct {
			Type     string          `json:"type"`
			Delta    *string         `json:"delta"`
			ItemID   any             `json:"item_id"`
			Response json.RawMessage `json:"response"`
			Item     *struct {
				ID   any    `json:"id"`
				Type string `json:"type"`
				Name any    `json:"name"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		switch {
		case ev.Type == "response.completed" && len(ev.Response) > 0 && string(ev.Response) != "null":
			completed = ev.Response
		case ev.Type == "response.output_text.delta" && ev.Delta != nil:
			text.WriteString(*ev.Delta)
		case ev.Type == "response.function_call_arguments.delta" && ev.Delta != nil:
			id := idStr(ev.ItemID)
			if args[id] == nil {
				args[id] = &strings.Builder{}
				order = append(order, id)
			}
			args[id].WriteString(*ev.Delta)
		case ev.Type == "response.output_item.added" && ev.Item != nil && ev.Item.Type == "function_call":
			names[idStr(ev.Item.ID)] = fmt.Sprint(orEmpty(ev.Item.Name))
		}
	}
	if completed != nil {
		return string(completed)
	}
	out := []map[string]any{}
	for _, id := range order {
		out = append(out, map[string]any{"type": "function_call", "name": names[id], "arguments": args[id].String()})
	}
	b, _ := json.Marshal(map[string]any{"output": out, "output_text": text.String()})
	return string(b)
}

func idStr(v any) string {
	if v == nil {
		return "0"
	}
	return fmt.Sprint(v)
}

func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	return v
}

// ---------- HTTP ----------

// idleReader 每读到一块数据就把闲置计时器拨回去
type idleReader struct {
	r     io.Reader
	reset func()
}

func (ir idleReader) Read(p []byte) (int, error) {
	n, err := ir.r.Read(p)
	if n > 0 {
		ir.reset()
	}
	return n, err
}

func (c *Client) postJSON(ctx context.Context, path string, payload any) (int, string, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, "", err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var idle atomic.Bool
	timer := time.AfterFunc(c.cfg.Timeout, func() { idle.Store(true); cancel() })
	defer timer.Stop()
	reset := func() { timer.Reset(c.cfg.Timeout) }

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, "", errOf(engine.FailNetwork, "%s", err.Error())
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+c.cfg.APIKey)
	req.Header.Set("accept", "text/event-stream, application/json")

	idleErr := func(err error) error {
		if idle.Load() {
			return errOf(engine.FailNetwork, "连续 %d 秒没收到任何数据，判定为卡住了。（算的是两次数据之间的间隔，不是总时长；模型慢不会触发这个。）要调就改 title_guard.llm.timeout。",
				int(c.cfg.Timeout.Seconds()))
		}
		return errOf(engine.FailNetwork, "%s", err.Error())
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, "", idleErr(err)
	}
	defer res.Body.Close()
	reset()
	raw, err := io.ReadAll(bufio.NewReader(idleReader{r: res.Body, reset: reset}))
	if err != nil {
		return 0, "", idleErr(err)
	}
	text := string(raw)
	isSSE := strings.Contains(res.Header.Get("content-type"), "text/event-stream")
	if !isSSE || res.StatusCode < 200 || res.StatusCode >= 300 {
		return res.StatusCode, text, nil
	}
	if c.cfg.Protocol == "responses" {
		return res.StatusCode, AssembleResponsesSSE(text), nil
	}
	return res.StatusCode, AssembleChatSSE(text), nil
}

func noJSON(mode string) error {
	if mode == ModeJSON {
		return errOf(engine.FailParse, "回复里找不到 JSON 对象")
	}
	return errOf(engine.FailParse, "模型未调用工具，回复里也没有 JSON")
}

func (c *Client) callChat(ctx context.Context, spec engine.CallSpec, mode string) (string, error) {
	user := spec.UserPrompt
	if mode == ModeJSON {
		user += spec.JSONInstruction
	}
	payload := map[string]any{
		"model":       c.cfg.Model,
		"temperature": 0,
		"messages": []map[string]string{
			{"role": "system", "content": spec.SystemPrompt},
			{"role": "user", "content": user},
		},
	}
	if c.cfg.Stream {
		payload["stream"] = true
	}
	tool := map[string]any{"type": "function", "function": map[string]any{
		"name": spec.ToolName, "description": spec.ToolDescription, "parameters": spec.Parameters}}
	switch mode {
	case ModeForced:
		payload["tools"] = []any{tool}
		payload["tool_choice"] = map[string]any{"type": "function", "function": map[string]string{"name": spec.ToolName}}
	case ModeAuto:
		payload["tools"] = []any{tool}
		payload["tool_choice"] = "auto"
	}
	status, text, err := c.postJSON(ctx, "/chat/completions", payload)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", ClassifyHTTP(status, text)
	}
	var data struct {
		Choices []struct {
			Message struct {
				Content   *string `json:"content"`
				ToolCalls []struct {
					Function struct {
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		return "", errOf(engine.FailUnknown, "接口返回的不是 JSON：%s", cut(text, 200))
	}
	if len(data.Choices) > 0 {
		m := data.Choices[0].Message
		if len(m.ToolCalls) > 0 && m.ToolCalls[0].Function.Arguments != "" {
			return m.ToolCalls[0].Function.Arguments, nil
		}
		if m.Content != nil {
			if s := ExtractJSON(*m.Content); s != "" {
				return s, nil
			}
		}
	}
	return "", noJSON(mode)
}

func (c *Client) callResponses(ctx context.Context, spec engine.CallSpec, mode string) (string, error) {
	user := spec.UserPrompt
	if mode == ModeJSON {
		user += spec.JSONInstruction
	}
	payload := map[string]any{
		"model":        c.cfg.Model,
		"temperature":  0,
		"instructions": spec.SystemPrompt,
		"input":        []map[string]string{{"role": "user", "content": user}},
	}
	if c.cfg.Stream {
		payload["stream"] = true
	}
	if mode != ModeJSON {
		payload["tools"] = []any{map[string]any{"type": "function", "name": spec.ToolName,
			"description": spec.ToolDescription, "parameters": spec.Parameters}}
		if mode == ModeForced {
			payload["tool_choice"] = map[string]string{"type": "function", "name": spec.ToolName}
		} else {
			payload["tool_choice"] = "auto"
		}
	}
	status, text, err := c.postJSON(ctx, "/responses", payload)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", ClassifyHTTP(status, text)
	}
	var data struct {
		Output []struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		OutputText *string `json:"output_text"`
	}
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		return "", errOf(engine.FailUnknown, "接口返回的不是 JSON：%s", cut(text, 200))
	}
	var call, anyCall string
	for _, o := range data.Output {
		if o.Type != "function_call" {
			continue
		}
		if anyCall == "" {
			anyCall = o.Arguments
		}
		if o.Name == spec.ToolName && call == "" {
			call = o.Arguments
		}
	}
	if call == "" {
		call = anyCall
	}
	if call != "" {
		return call, nil
	}
	var out string
	if data.OutputText != nil {
		out = *data.OutputText
	} else {
		var parts []string
		for _, o := range data.Output {
			for _, ct := range o.Content {
				parts = append(parts, ct.Text)
			}
		}
		out = strings.Join(parts, "\n")
	}
	if s := ExtractJSON(out); s != "" {
		return s, nil
	}
	return "", noJSON(mode)
}

func (c *Client) orderedModes() []string {
	all := []string{ModeForced, ModeAuto, ModeJSON}
	known := c.knownMode()
	if known == "" {
		return all
	}
	out := []string{known}
	for _, m := range all {
		if m != known {
			out = append(out, m)
		}
	}
	return out
}

func (c *Client) callOnce(ctx context.Context, spec engine.CallSpec, mode string, retryOnParse bool) (string, error) {
	call := c.callChat
	if c.cfg.Protocol == "responses" {
		call = c.callResponses
	}
	s, err := call(ctx, spec, mode)
	if err != nil && retryOnParse && Kind(err) == engine.FailParse {
		return call(ctx, spec, mode)
	}
	return s, err
}

// Call 按 forced → auto → json 依次降级地调一次，parse 失败也算降级理由。
// 成功哪个姿势就记住哪个，下次从它开始。
func Call[T any](ctx context.Context, c *Client, spec engine.CallSpec, parse func(string) (T, error)) (T, string, error) {
	var zero T
	if c == nil {
		return zero, "", errOf(engine.FailDisabled, "未配置模型接口")
	}
	modes := []string{c.cfg.ToolMode}
	if c.cfg.ToolMode == "cascade" {
		modes = c.orderedModes()
	}
	var last error
	for i, mode := range modes {
		isLast := i == len(modes)-1
		raw, err := c.callOnce(ctx, spec, mode, isLast)
		if err == nil {
			var v T
			v, err = parse(raw)
			if err != nil && isLast && Kind(err) == engine.FailParse {
				if raw, err = c.callOnce(ctx, spec, mode, false); err == nil {
					v, err = parse(raw)
				}
			}
			if err == nil {
				c.mu.Lock()
				c.working = mode
				c.mu.Unlock()
				return v, mode, nil
			}
		}
		last = err
		k := Kind(err)
		if k != engine.FailToolUnsupported && k != engine.FailParse {
			return zero, mode, err
		}
	}
	if last == nil {
		last = errOf(engine.FailUnknown, "所有调用方式都失败了")
	}
	return zero, "", last
}
