package summary

// OpenAI 兼容的 /chat/completions 调用（stream: true，把每段 delta 拼起来；不支持流式的接口回整段也认）。
// 密钥只从环境变量 SUMMARY_API_KEY 来，不进配置、不进日志、不进报错。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// EnvKey 存 AI 接口密钥的环境变量。
const EnvKey = "SUMMARY_API_KEY"

// errNoKey 没填密钥。
var errNoKey = errors.New("没有设置 " + EnvKey)

// noKeyText 没填密钥时给成员看的话（不去拉消息、不调接口）。
const noKeyText = "❌ 频道总结还没有配置 AI 接口密钥，现在用不了。\n可以用 `/总结 我的接口 设置` 填你自己的 key（只对你生效）；有「接口设置」权限的身份组可以用 `/总结 接口 设置` 给全服填一个共用的；或者请服主在服务器上运行 `deploy/set-summary-key.sh`。"

// notConfiguredText 配置文件里没写 summary 时给成员看的话。
const notConfiguredText = "❌ 频道总结还没有设置 AI 接口，现在用不了。\n可以用 `/总结 我的接口 设置` 填你自己的接口（只对你生效）；有「接口设置」权限的身份组可以用 `/总结 接口 设置` 给全服填一个共用的。"

type aiClient struct {
	baseURL string
	key     string
	http    *http.Client
}

func newAIClient(baseURL, key string, hc *http.Client) (*aiClient, error) {
	if strings.TrimSpace(key) == "" {
		return nil, errNoKey
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	return &aiClient{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), key: strings.TrimSpace(key), http: hc}, nil
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
}

// complete 发一次对话补全，返回拼好的全文。
func (c *aiClient) complete(ctx context.Context, model string, msgs []chatMessage) (string, error) {
	body, _ := json.Marshal(chatRequest{Model: model, Messages: msgs, Stream: true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", errors.New("AI 接口地址不对")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", c.scrub(fmt.Errorf("连不上 AI 接口：%w", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		return "", c.scrub(fmt.Errorf("%d %s", resp.StatusCode, apiErrorText(b)))
	}
	var text string
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		// 有的代理不支持流式，直接回整段
		text, err = readWhole(resp.Body)
	} else {
		text, err = readStream(resp.Body)
	}
	if err != nil {
		return "", c.scrub(err)
	}
	if text == "" {
		return "", errors.New("AI 没有回任何内容")
	}
	return text, nil
}

// scrub 以防万一：报错里出现密钥就抹掉（报错会显示给发起人、写进日志）。
func (c *aiClient) scrub(err error) error {
	if c.key != "" && strings.Contains(err.Error(), c.key) {
		return errors.New(strings.ReplaceAll(err.Error(), c.key, "***"))
	}
	return err
}

type chatChunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// maxReplyBytes AI 回复累计上限（约 6 万汉字）。接口是使用者自填的，不设上限的话对方服务器能一直灌到内存撑爆。
const maxReplyBytes = 200 * 1024

// readStream 读 SSE：每行 data: {...}，到 data: [DONE] 为止。
func readStream(r io.Reader) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var b strings.Builder
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var ch chatChunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			continue
		}
		if ch.Error != nil && ch.Error.Message != "" {
			return "", errors.New(ch.Error.Message)
		}
		if len(ch.Choices) > 0 {
			b.WriteString(ch.Choices[0].Delta.Content)
			if b.Len() > maxReplyBytes {
				return "", errors.New("AI 回复太长，已中止")
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("读 AI 回复时断开：%w", err)
	}
	return b.String(), nil
}

func readWhole(r io.Reader) (string, error) {
	var ch chatChunk
	if err := json.NewDecoder(io.LimitReader(r, 8*1024*1024)).Decode(&ch); err != nil {
		return "", errors.New("AI 回复的格式看不懂")
	}
	if ch.Error != nil && ch.Error.Message != "" {
		return "", errors.New(ch.Error.Message)
	}
	if len(ch.Choices) == 0 {
		return "", nil
	}
	return ch.Choices[0].Message.Content, nil
}

// apiErrorText 从接口的错误回复里取出说明（OpenAI 格式 {"error":{"message":...}}），取不到就用原文。
func apiErrorText(b []byte) string {
	var ch chatChunk
	if json.Unmarshal(b, &ch) == nil && ch.Error != nil && ch.Error.Message != "" {
		return ch.Error.Message
	}
	return truncRunes(strings.TrimSpace(string(b)), 500)
}
