package threads

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// auditReasonText 是写进 Discord 审计日志的原因（未编码）。
func auditReasonText(a *core.Action) string {
	s := fmt.Sprintf("操作编号 %s 发起人 %s", a.ID, a.ActorID)
	if ap := a.Extra["approver"]; ap != "" {
		s += " 批准人 " + ap
	}
	if a.Reason != "" {
		s += " 理由：" + a.Reason
	}
	return truncateRunes(s, 300)
}

// auditOpt 生成审计日志原因的请求选项。编码和截断统一交给 core.AuditReason。
func auditOpt(a *core.Action) discordgo.RequestOption {
	return core.AuditReason(auditReasonText(a))
}

// writeOpts 是写操作通用的请求选项：带上下文和审计原因。
func writeOpts(ctx context.Context, a *core.Action) []discordgo.RequestOption {
	return []discordgo.RequestOption{discordgo.WithContext(ctx), auditOpt(a)}
}

// truncateRunes 按字符（不是字节）截断，超出部分用「…」表示。
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

// baseRequest 组出权限检查的公共部分：实时查频道链、帖主、每个对象现在的身份组。
func baseRequest(ctx context.Context, rt *core.Runtime, a *core.Action, channelID string) (policy.Request, *discordgo.Channel, error) {
	chain, ch, err := rt.ChannelChain(ctx, channelID)
	if err != nil {
		return policy.Request{}, nil, fmt.Errorf("查频道失败：%w", err)
	}
	req := policy.Request{
		Channels: chain,
		Duration: a.Duration,
		Reason:   a.Reason,
		Ref:      a.Ref,
	}
	if ch != nil && ch.IsThread() {
		req.ThreadOwnerID = ch.OwnerID
	}
	for _, t := range a.Targets {
		s, err := rt.Subject(ctx, a.GuildID, t)
		if err != nil {
			return policy.Request{}, nil, fmt.Errorf("查成员 %s 失败：%w", t, err)
		}
		req.Targets = append(req.Targets, s)
	}
	return req, ch, nil
}

// messageLink 生成消息链接。
func messageLink(guildID, channelID, messageID string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", guildID, channelID, messageID)
}

// ---- 限速 ----

// waitError 表示 Discord 限速，要等一段时间才能再做。
type waitError struct {
	wait time.Duration
	msg  string // 已经写好的说明；为空时用默认说法
}

func (e *waitError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return fmt.Sprintf("Discord 限速中，请 %s 后再试", formatWait(e.wait))
}

// formatWait 把等待时间写成「3 分 20 秒」这样，向上取整到秒。
func formatWait(d time.Duration) string {
	if d <= 0 {
		return "0 秒"
	}
	sec := int((d + time.Second - 1) / time.Second)
	m, s := sec/60, sec%60
	switch {
	case m == 0:
		return fmt.Sprintf("%d 秒", s)
	case s == 0:
		return fmt.Sprintf("%d 分钟", m)
	default:
		return fmt.Sprintf("%d 分 %d 秒", m, s)
	}
}

// bucketWait 返回 discordgo 本地限速桶还要等多久。
// discordgo 在桶用完时会直接 Sleep 到重置，改频道名的桶可能要等将近 10 分钟，
// 所以调用前先看一眼，要等太久就直接告诉发起人，不让请求卡住。
func bucketWait(rt *core.Runtime, key string) time.Duration {
	if rt == nil || rt.S == nil || rt.S.Ratelimiter == nil {
		return 0
	}
	r := rt.S.Ratelimiter
	return r.GetWaitTime(r.GetBucket(key), 1)
}

// 本地限速桶要等超过这个时间就不等了，直接报给发起人。
const maxLocalWait = 3 * time.Second

// editChannel 修改频道或帖子。遇到限速不重试、不等待，返回 waitError。
func editChannel(ctx context.Context, rt *core.Runtime, a *core.Action, id string, data *discordgo.ChannelEdit) (*discordgo.Channel, error) {
	if w := bucketWait(rt, discordgo.EndpointChannel(id)); w > maxLocalWait {
		return nil, &waitError{wait: w}
	}
	opts := append(writeOpts(ctx, a), discordgo.WithRetryOnRatelimit(false))
	ch, err := rt.S.ChannelEdit(id, data, opts...)
	if w, ok := rateLimitWait(err); ok {
		return nil, &waitError{wait: w}
	}
	return ch, err
}

// rateLimitWait 判断是不是 429，并取出要等多久。
func rateLimitWait(err error) (time.Duration, bool) {
	var rle *discordgo.RateLimitError
	if errors.As(err, &rle) && rle.RateLimit != nil && rle.TooManyRequests != nil {
		return rle.RetryAfter, true
	}
	return 0, false
}

// restCode 取 Discord 返回的错误码，没有返回 0。
func restCode(err error) int {
	var re *discordgo.RESTError
	if errors.As(err, &re) && re.Message != nil {
		return re.Message.Code
	}
	return 0
}

// friendly 把 Discord 常见错误翻译成中文。
func friendly(err error) error {
	if err == nil {
		return nil
	}
	var we *waitError
	if errors.As(err, &we) {
		return err
	}
	if w, ok := rateLimitWait(err); ok {
		return &waitError{wait: w}
	}
	switch restCode(err) {
	case 50013:
		return errors.New("bot 在这里没有足够的权限")
	case 10003:
		return errors.New("频道或帖子已经不存在了")
	case 10008:
		return errors.New("消息已经不存在了")
	case 10007:
		return errors.New("这个人已经不在服务器里了")
	case 50083:
		return errors.New("帖子已归档，请先解除归档")
	case 30047:
		return errors.New("这个论坛已经有置顶帖了，请先取消原来的置顶")
	case 30003:
		return errors.New("这个频道的标注消息已满（最多 50 条）")
	}
	if core.IsNotFound(err) {
		return errors.New("对象已经不存在了")
	}
	return err
}

// mention 生成 <@id> 列表，最多显示 max 个。
func mentions(ids []string, max int) string {
	var b strings.Builder
	for i, id := range ids {
		if i >= max {
			fmt.Fprintf(&b, " 等 %d 人", len(ids))
			break
		}
		if i > 0 {
			b.WriteString(" ")
		}
		fmt.Fprintf(&b, "<@%s>", id)
	}
	return b.String()
}

func reasonLine(a *core.Action) []string {
	if a.Reason == "" {
		return nil
	}
	return []string{"理由：" + a.Reason}
}

func extra(a *core.Action) map[string]string {
	if a.Extra == nil {
		a.Extra = map[string]string{}
	}
	return a.Extra
}
