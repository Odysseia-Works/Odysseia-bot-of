package summary

// 纯函数：时间解析、消息整理、提示词、输出格式。

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// 时间一律按北京时间解析、显示。中国没有夏令时，用固定时区。
var cst = time.FixedZone("CST", 8*3600)

// ---- 时间 ----

var (
	reDateTime = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$`)
	reDate     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	reMonthDay = regexp.MustCompile(`^\d{2}-\d{2}$`)
	reClock    = regexp.MustCompile(`^\d{2}:\d{2}$`)
)

// timeError 是可以原样给成员看的时间错误（格式不对、范围不对）。
type timeError struct{ msg string }

func (e timeError) Error() string { return e.msg }

func isTimeError(err error) bool { var t timeError; return errors.As(err, &t) }

// parseTimeInput 认四种写法：YYYY-MM-DD HH:mm、YYYY-MM-DD、MM-DD（今年）、HH:mm（今天）。
func parseTimeInput(s string, now time.Time) (time.Time, error) {
	now = now.In(cst)
	var layout, v string
	switch {
	case reDateTime.MatchString(s):
		layout, v = "2006-01-02 15:04", s
	case reDate.MatchString(s):
		layout, v = "2006-01-02 15:04", s+" 00:00"
	case reMonthDay.MatchString(s):
		layout, v = "2006-01-02 15:04", fmt.Sprintf("%d-%s 00:00", now.Year(), s)
	case reClock.MatchString(s):
		layout, v = "2006-01-02 15:04", now.Format("2006-01-02")+" "+s
	default:
		return time.Time{}, timeError{fmt.Sprintf("不支持的时间格式: %s\n支持格式: YYYY-MM-DD, YYYY-MM-DD HH:mm, MM-DD, HH:mm", s)}
	}
	t, err := time.ParseInLocation(layout, v, cst)
	if err != nil {
		return time.Time{}, timeError{"无效的时间: " + s}
	}
	return t, nil
}

// validateTimeRange 开始早于结束、跨度不超过 maxDays 天、结束不晚于现在。
func validateTimeRange(start, end, now time.Time, maxDays int) error {
	if !start.Before(end) {
		return timeError{"开始时间必须早于结束时间"}
	}
	if end.Sub(start) > time.Duration(maxDays)*24*time.Hour {
		return timeError{fmt.Sprintf("时间范围不能超过 %d 天", maxDays)}
	}
	if end.After(now) {
		return timeError{"结束时间不能是未来时间"}
	}
	return nil
}

func formatDateTime(t time.Time) string { return t.In(cst).Format("2006-01-02 15:04") }

// applyTimeDefaults 没填结束时间用现在，没填开始时间用 defaultDays 天前。
func applyTimeDefaults(start, end string, now time.Time, defaultDays int) (string, string, bool) {
	used := false
	if strings.TrimSpace(end) == "" {
		end = formatDateTime(now)
		used = true
	}
	if strings.TrimSpace(start) == "" {
		start = formatDateTime(now.Add(-time.Duration(defaultDays) * 24 * time.Hour))
		used = true
	}
	return start, end, used
}

// resolveRange 补默认值、解析、检查。返回开始、结束（字符串和时间）以及有没有用默认时间。
type timeRange struct {
	StartStr, EndStr string
	Start, End       time.Time
	UsedDefault      bool
}

func resolveRange(start, end string, now time.Time, defaultDays, maxDays int) (timeRange, error) {
	s, e, used := applyTimeDefaults(start, end, now, defaultDays)
	r := timeRange{StartStr: s, EndStr: e, UsedDefault: used}
	var err error
	if r.Start, err = parseTimeInput(s, now); err != nil {
		return r, err
	}
	if r.End, err = parseTimeInput(e, now); err != nil {
		return r, err
	}
	return r, validateTimeRange(r.Start, r.End, now, maxDays)
}

// zhCN 模仿 JS 的 toLocaleString("zh-CN")：2026/11/24 13:05:00。
func zhCN(t time.Time) string { return t.In(cst).Format("2006/01/02 15:04:05") }

// zhCNShort 不带秒：2026/11/24 13:05。
func zhCNShort(t time.Time) string { return t.In(cst).Format("2006/01/02 15:04") }

// ---- 消息 ----

// message 一条消息，也是导出的 JSON 文件里每条消息的字段。
type message struct {
	MessageID string `json:"message_id"`
	Author    struct {
		DisplayName string `json:"display_name"`
		UserID      string `json:"user_id"`
		Username    string `json:"username"`
	} `json:"author"`
	Content         string    `json:"content"`
	Timestamp       time.Time `json:"timestamp"`
	HasAttachments  bool      `json:"has_attachments"`
	AttachmentCount int       `json:"attachment_count"`
	ReplyTo         *string   `json:"reply_to"`
}

// collectState 是按页往前翻消息时的状态（从新往旧翻，早于开始时间就停）。
type collectState struct {
	start, end time.Time
	max        int
	out        []message // 新的在前
	before     string
	done       bool
}

// add 处理一页（Discord 返回的一页是新的在前）。返回还要不要接着翻。
func (c *collectState) add(page []message) bool {
	if len(page) == 0 {
		c.done = true
		return false
	}
	for _, m := range page {
		if len(c.out) >= c.max {
			c.done = true
			return false
		}
		c.before = m.MessageID
		if m.Timestamp.Before(c.start) {
			c.done = true
			return false
		}
		if !m.Timestamp.After(c.end) {
			c.out = append(c.out, m)
		}
	}
	if len(c.out) >= c.max {
		c.done = true
		return false
	}
	return true
}

// pageSize 下一页要多少条：min(100, 还差几条)。
func (c *collectState) pageSize() int { return min(100, c.max-len(c.out)) }

// chronological 按时间从早到晚排，交给 AI 时读起来顺。
func (c *collectState) chronological() []message {
	out := make([]message, len(c.out))
	for i, m := range c.out {
		out[len(c.out)-1-i] = m
	}
	return out
}

// snowflakeAt 某个时间点对应的消息 ID 下界，用来从结束时间往前翻（不用从最新一条翻起）。
func snowflakeAt(t time.Time) string {
	const discordEpoch = 1420070400000
	ms := t.UnixMilli() - discordEpoch
	if ms < 0 {
		ms = 0
	}
	return fmt.Sprint(uint64(ms) << 22)
}

// ---- 统计 ----

type userCount struct {
	Name  string
	Count int
}

// stats 每人发言条数，按条数从多到少（同样多的按第一次出现的先后）。
func stats(msgs []message) []userCount {
	idx := map[string]int{}
	var out []userCount
	for _, m := range msgs {
		n := m.Author.DisplayName
		if i, ok := idx[n]; ok {
			out[i].Count++
			continue
		}
		idx[n] = len(out)
		out = append(out, userCount{Name: n, Count: 1})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}

// ---- 提示词 ----

const systemPrompt = `下面是一个 Discord 频道里一段时间的聊天记录，已经按发言人整理好。读完后用中文写一份总结，分成下面四节：

## 整体情况
这段时间大家主要在聊什么，讨论是怎么展开的，气氛如何。

## 各人观点
说得多、说得有内容的人，一人一段，写清楚他们的主要看法和在意的点。只说了几句闲话的人可以不写。

## 主要话题
挑出最重要的两三个话题，每个写一下讨论到了哪一步、有没有结论。

## 结论和约定
列出讨论里定下来的事、计划、分工、约定和其他有用的结论。没有就写「无」。

只根据聊天记录写，记录里没有的不要补。写得具体一些，让没看过原帖的人读完也能明白发生了什么。`

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type channelInfo struct {
	ID, Name string
	Type     int
	Start    time.Time
	End      time.Time
}

// buildPrompt 按人把发言连起来（按第一次发言的先后），额外提示词接在系统提示词后面。
func buildPrompt(msgs []message, ch channelInfo, extra string) []chatMessage {
	extra = strings.TrimSpace(extra)
	var order []string
	by := map[string][]string{}
	for _, m := range msgs {
		n := m.Author.DisplayName
		if _, ok := by[n]; !ok {
			order = append(order, n)
		}
		by[n] = append(by[n], m.Content)
	}
	parts := make([]string, 0, len(order))
	for _, n := range order {
		parts = append(parts, n+": "+strings.Join(by[n], " "))
	}
	user := fmt.Sprintf("频道：%s\n时间：%s 到 %s\n共 %d 条消息，%d 人发言\n\n聊天记录（每人一段，发言按时间先后接在一起）：\n%s",
		ch.Name, zhCN(ch.Start), zhCN(ch.End), len(msgs), len(order), strings.Join(parts, "\n\n"))
	sys := systemPrompt
	if extra != "" {
		sys += "\n\n发起人另外的要求：\n" + extra
	}
	return []chatMessage{{Role: "system", Content: sys}, {Role: "user", Content: user}}
}

// fallbackOverview AI 失败时发的基础总结：只有条数和人数。
func fallbackOverview(msgs []message) string {
	return fmt.Sprintf("本频道在指定时间段内共有 %d 条消息，由 %d 位用户参与讨论。", len(msgs), len(stats(msgs)))
}

// privateErrorMessage AI 出错时私下告诉发起人。
func privateErrorMessage(err string) string {
	if err == "" {
		err = "未知错误"
	}
	return "⚠️ AI总结生成时发生错误，已回退为基础总结。\n\n错误信息：\n```" + truncRunes(err, 1500) + "```"
}

// ---- 输出 ----

func formatTimeRange(ch channelInfo) string {
	return zhCNShort(ch.Start) + " 至 " + zhCNShort(ch.End)
}

// plainTextSummary 公开发出的总结正文：抬头几行统计，后面接 AI 写的内容。
func plainTextSummary(overview string, ch channelInfo, count, participants int) string {
	return fmt.Sprintf("📋 **%s 频道总结**\n⏰ 时间范围: %s\n📊 消息数量: %d 条\n👥 参与用户: %d 人\n\n%s",
		ch.Name, formatTimeRange(ch), count, participants, overview)
}

// summaryTextFile 完整总结的 txt：文件名和内容。
func summaryTextFile(overview string, ch channelInfo, msgs []message, now time.Time) (string, string) {
	var b strings.Builder
	sep := strings.Repeat("=", 50)
	st := stats(msgs)
	fmt.Fprintf(&b, "%s 频道总结\n生成时间: %s\n时间范围: %s\n消息数量: %d 条\n参与用户: %d 人\n\n%s\n\n%s\n\n%s\n\n参与用户统计:\n",
		ch.Name, zhCN(now), formatTimeRange(ch), len(msgs), len(st), sep, overview, sep)
	lines := make([]string, len(st))
	for i, u := range st {
		lines[i] = fmt.Sprintf("%s: %d 条消息", u.Name, u.Count)
	}
	b.WriteString(strings.Join(lines, "\n"))
	stamp := strings.NewReplacer(":", "-", "/", "-").Replace(zhCN(now))
	return sanitizeFileName(ch.Name, "未命名频道", 80) + "_总结_" + stamp + ".txt", b.String()
}

// messagesJSON 原始消息导出成 JSON：文件名和内容（不落盘，直接作为附件发）。
func messagesJSON(ch channelInfo, msgs []message, now time.Time) (string, []byte) {
	type exportInfo struct {
		ChannelID   string `json:"channel_id"`
		ChannelName string `json:"channel_name"`
		ChannelType int    `json:"channel_type"`
		TimeRange   struct {
			Start string `json:"start"`
			End   string `json:"end"`
		} `json:"time_range"`
		MessageCount int    `json:"message_count"`
		ExportedAt   string `json:"exported_at"`
		Generator    string `json:"generator"`
	}
	var info exportInfo
	info.ChannelID, info.ChannelName, info.ChannelType = ch.ID, ch.Name, ch.Type
	info.TimeRange.Start = ch.Start.UTC().Format("2006-01-02T15:04:05.000Z")
	info.TimeRange.End = ch.End.UTC().Format("2006-01-02T15:04:05.000Z")
	info.MessageCount = len(msgs)
	info.ExportedAt = now.UTC().Format("2006-01-02T15:04:05.000Z")
	info.Generator = "odysseia-bot /总结"
	if msgs == nil {
		msgs = []message{}
	}
	body, _ := json.MarshalIndent(struct {
		ExportInfo exportInfo `json:"export_info"`
		Messages   []message  `json:"messages"`
	}{info, msgs}, "", "  ")
	stamp := strings.NewReplacer(":", "-", ".", "-").Replace(now.UTC().Format("2006-01-02T15:04:05.000Z"))
	return sanitizeFileName(ch.Name, "未命名频道", 80) + "-messages-" + stamp + ".json", body
}

var (
	reBadFileChars = regexp.MustCompile(`[\\/:*?"<>|]`)
	reCtrl         = regexp.MustCompile(`[\x00-\x1f\x7f]`)
	reSpaces       = regexp.MustCompile(`\s+`)
)

// sanitizeFileName 去掉文件名里不能用的字符、控制字符和首尾的点和空格，太长就截断。
func sanitizeFileName(name, fallback string, maxLen int) string {
	s := reBadFileChars.ReplaceAllString(name, "_")
	s = reCtrl.ReplaceAllString(s, "")
	s = strings.TrimSpace(reSpaces.ReplaceAllString(s, " "))
	s = strings.TrimRight(s, ". ")
	if utf8.RuneCountInString(s) > maxLen {
		s = strings.TrimRight(string([]rune(s)[:maxLen]), ". ")
	}
	if s == "" {
		return fallback
	}
	return s
}

// splitLongText 按行切成不超过 maxLen 字的几段，单行太长按空格切。
func splitLongText(text string, maxLen int) []string {
	n := utf8.RuneCountInString
	if n(text) <= maxLen {
		return []string{text}
	}
	var parts []string
	cur := ""
	for _, line := range strings.Split(text, "\n") {
		if n(cur+line) > maxLen {
			if cur != "" {
				parts = append(parts, strings.TrimSpace(cur))
				cur = ""
			}
			if n(line) > maxLen {
				curLine := ""
				for _, w := range strings.Split(line, " ") {
					if n(curLine+w) > maxLen && curLine != "" {
						parts = append(parts, strings.TrimSpace(curLine))
						curLine = ""
					}
					// 没有空格的超长一段（中文常见）：按字数硬切，免得超过 Discord 单条上限
					for n(w) > maxLen {
						r := []rune(w)
						parts = append(parts, string(r[:maxLen]))
						w = string(r[maxLen:])
					}
					curLine += w + " "
				}
				cur = curLine
			} else {
				cur = line + "\n"
			}
		} else {
			cur += line + "\n"
		}
	}
	if strings.TrimSpace(cur) != "" {
		parts = append(parts, strings.TrimSpace(cur))
	}
	return parts
}

func truncRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// truncField embed 字段最多 1024 字。
func truncField(s string) string {
	if utf8.RuneCountInString(s) > 1024 {
		return string([]rune(s)[:1021]) + "..."
	}
	return s
}
