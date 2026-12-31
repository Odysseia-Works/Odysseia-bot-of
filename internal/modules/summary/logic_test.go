package summary

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var now = time.Date(2026, 11, 24, 15, 30, 0, 0, cst)

func TestParseTimeInput(t *testing.T) {
	for in, want := range map[string]string{
		"2026-11-20 08:05": "2026-11-20 08:05",
		"2026-11-20":       "2026-11-20 00:00",
		"11-03":            "2026-11-03 00:00",
		"09:15":            "2026-11-24 09:15",
	} {
		got, err := parseTimeInput(in, now)
		if err != nil || got.Format("2006-01-02 15:04") != want || got.Location() != cst {
			t.Errorf("%q → %v %v，应为 %s", in, got, err, want)
		}
	}
	if _, err := parseTimeInput("2026/11/20", now); err == nil || !isTimeError(err) || !strings.Contains(err.Error(), "不支持的时间格式: 2026/11/20") {
		t.Errorf("格式不对应该报 TPB 的原话：%v", err)
	}
	if _, err := parseTimeInput("2026-13-40", now); err == nil || !strings.Contains(err.Error(), "无效的时间") {
		t.Errorf("无效日期：%v", err)
	}
}

func TestResolveRange(t *testing.T) {
	r, err := resolveRange("", "", now, 30, 30)
	if err != nil || !r.UsedDefault || r.EndStr != "2026-11-24 15:30" || r.StartStr != "2026-10-25 15:30" {
		t.Fatalf("默认时间不对：%+v %v", r, err)
	}
	r, err = resolveRange("2026-11-20 10:00", "2026-11-21 10:00", now, 30, 30)
	if err != nil || r.UsedDefault || r.End.Sub(r.Start) != 24*time.Hour {
		t.Fatalf("%+v %v", r, err)
	}
	for _, c := range []struct{ s, e, want string }{
		{"2026-11-21", "2026-11-20", "开始时间必须早于结束时间"},
		{"2026-09-01", "2026-11-20", "时间范围不能超过 30 天"},
		{"2026-11-24 10:00", "2026-11-24 16:00", "结束时间不能是未来时间"},
		// 开始和结束在同一天、只差一小时也要能认出顺序反了
		{"2026-10-07 18:36", "2026-10-07 17:36", "开始时间必须早于结束时间"},
	} {
		if _, err := resolveRange(c.s, c.e, now, 30, 30); err == nil || err.Error() != c.want || !isTimeError(err) {
			t.Errorf("%s～%s：%v，应为 %s", c.s, c.e, err, c.want)
		}
	}
}

func msg(id int, at time.Time, name, content string) message {
	var m message
	m.MessageID = fmt.Sprint(id)
	m.Author.DisplayName, m.Author.UserID, m.Author.Username = name, "u"+name, name
	m.Content, m.Timestamp = content, at
	return m
}

// fakeChannel 模拟 Discord：消息从旧到新，before 按 ID 取更早的，一页新的在前。
type fakeChannel struct {
	msgs  []message
	calls []string
}

func (f *fakeChannel) fetch(_ context.Context, _ string, limit int, before string) ([]message, error) {
	f.calls = append(f.calls, fmt.Sprintf("%d<%s", limit, before))
	var out []message
	for k := len(f.msgs) - 1; k >= 0 && len(out) < limit; k-- {
		m := f.msgs[k]
		if before != "" && !idLess(m.MessageID, before) {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func idLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

func TestCollect(t *testing.T) {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, cst)
	f := &fakeChannel{}
	for k := 0; k < 250; k++ {
		at := base.Add(time.Duration(k) * time.Hour)
		// ID 用真实的雪花，和时间对得上
		id := snowflakeAt(at)
		m := msg(0, at, fmt.Sprint("用户", k%3), fmt.Sprint("第", k, "条"))
		m.MessageID = id
		f.msgs = append(f.msgs, m)
	}
	start, end := base.Add(10*time.Hour), base.Add(200*time.Hour)
	got, err := collect(context.Background(), f.fetch, "c", start, end, 3000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 191 || !got[0].Timestamp.Equal(start) || !got[len(got)-1].Timestamp.Equal(end) {
		t.Fatalf("应收集 10～200 小时的 191 条（含两端，从早到晚），得到 %d 条：%v ～ %v", len(got), got[0].Timestamp, got[len(got)-1].Timestamp)
	}
	// 从结束时间往前翻，不从最新的翻起：第一页就从 end 开始
	if !strings.HasPrefix(f.calls[0], "100<") || len(f.calls) != 2 {
		t.Fatalf("翻页不对：%v", f.calls)
	}
	// 上限：只留最新的 50 条
	f.calls = nil
	got, _ = collect(context.Background(), f.fetch, "c", start, end, 50)
	if len(got) != 50 || !got[49].Timestamp.Equal(end) || f.calls[0] != "50<"+snowflakeAt(end.Add(time.Millisecond)) {
		t.Fatalf("上限 50 不对：%d %v", len(got), f.calls)
	}
	// 时间范围里一条都没有
	got, _ = collect(context.Background(), f.fetch, "c", base.Add(-48*time.Hour), base.Add(-24*time.Hour), 100)
	if len(got) != 0 {
		t.Fatalf("应该没有消息：%d", len(got))
	}
}

func TestSnowflakeAt(t *testing.T) {
	// 2015-01-01 00:00:00 UTC 是 Discord 纪元，2016-04-30 11:18:25.796 UTC 是文档里的示例 175928847299117063 的时间
	if snowflakeAt(time.UnixMilli(1420070400000)) != "0" {
		t.Fatal("纪元应该是 0")
	}
	if got := snowflakeAt(time.UnixMilli(1462015105796)); got != fmt.Sprint(uint64(41944705796)<<22) {
		t.Fatal(got)
	}
}

func TestBuildPrompt(t *testing.T) {
	t0 := time.Date(2026, 11, 20, 8, 0, 0, 0, cst)
	msgs := []message{msg(1, t0, "甲", "你好"), msg(2, t0, "乙", "在吗"), msg(3, t0, "甲", "说正事")}
	info := channelInfo{Name: "提案讨论", Start: t0, End: t0.Add(2 * time.Hour)}
	p := buildPrompt(msgs, info, "")
	if len(p) != 2 || p[0].Role != "system" || p[1].Role != "user" || p[0].Content != systemPrompt {
		t.Fatalf("%+v", p)
	}
	want := "频道：提案讨论\n时间：2026/11/20 08:00:00 到 2026/11/20 10:00:00\n共 3 条消息，2 人发言\n\n聊天记录（每人一段，发言按时间先后接在一起）：\n甲: 你好 说正事\n\n乙: 在吗"
	if p[1].Content != want {
		t.Fatalf("用户提示词：\n%s\n应为：\n%s", p[1].Content, want)
	}
	p = buildPrompt(msgs, info, "  只列结论  ")
	if !strings.HasSuffix(p[0].Content, "\n\n发起人另外的要求：\n只列结论") || !strings.HasPrefix(p[0].Content, systemPrompt) {
		t.Fatalf("额外提示词应接在系统提示词后面：%q", p[0].Content[len(p[0].Content)-30:])
	}
}

func TestStatsAndOutputs(t *testing.T) {
	t0 := time.Date(2026, 11, 20, 8, 0, 0, 0, cst)
	msgs := []message{msg(1, t0, "甲", "a"), msg(2, t0, "乙", "b"), msg(3, t0, "乙", "c")}
	st := stats(msgs)
	if len(st) != 2 || st[0] != (userCount{"乙", 2}) || st[1] != (userCount{"甲", 1}) {
		t.Fatalf("%+v", st)
	}
	if fallbackOverview(msgs) != "本频道在指定时间段内共有 3 条消息，由 2 位用户参与讨论。" {
		t.Fatal(fallbackOverview(msgs))
	}
	info := channelInfo{ID: "9", Name: "a/b:c", Start: t0, End: t0.Add(time.Hour)}
	if got := plainTextSummary("正文", info, 3, 2); got != "📋 **a/b:c 频道总结**\n⏰ 时间范围: 2026/11/20 08:00 至 2026/11/20 09:00\n📊 消息数量: 3 条\n👥 参与用户: 2 人\n\n正文" {
		t.Fatal(got)
	}
	name, body := summaryTextFile("正文", info, msgs, t0)
	if name != "a_b_c_总结_2026-11-20 08-00-00.txt" || !strings.Contains(body, "参与用户统计:\n乙: 2 条消息\n甲: 1 条消息") {
		t.Fatalf("%s\n%s", name, body)
	}
	jname, jbody := messagesJSON(info, msgs, t0)
	var got struct {
		ExportInfo map[string]any   `json:"export_info"`
		Messages   []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(jbody, &got); err != nil || !strings.HasPrefix(jname, "a_b_c-messages-2026-11-20T00-00-00-000Z") {
		t.Fatalf("%s %v", jname, err)
	}
	if got.ExportInfo["message_count"] != float64(3) || got.ExportInfo["generator"] != "odysseia-bot /总结" || len(got.Messages) != 3 {
		t.Fatalf("%+v", got.ExportInfo)
	}
	for _, k := range []string{"message_id", "author", "content", "timestamp", "has_attachments", "attachment_count", "reply_to"} {
		if _, ok := got.Messages[0][k]; !ok {
			t.Errorf("JSON 少了 %s（要和 TPB 的字段一样）", k)
		}
	}
	if sanitizeFileName(" ..\x01  ", "未命名频道", 80) != "未命名频道" || sanitizeFileName("a  b.", "x", 80) != "a b" {
		t.Fatal("文件名清洗不对")
	}
	if !strings.Contains(privateErrorMessage("boom"), "已回退为基础总结") {
		t.Fatal(privateErrorMessage("boom"))
	}
}

func TestSplitLongText(t *testing.T) {
	if p := splitLongText("短", 1900); len(p) != 1 || p[0] != "短" {
		t.Fatal(p)
	}
	var b strings.Builder
	for k := 0; k < 100; k++ {
		fmt.Fprintf(&b, "第%d行：%s\n", k, strings.Repeat("字", 50))
	}
	b.WriteString(strings.Repeat("长", 4500)) // 一行没有空格、超长
	text := b.String()
	parts := splitLongText(text, 1900)
	if len(parts) < 4 {
		t.Fatalf("应该切成好几段：%d", len(parts))
	}
	total := 0
	for _, p := range parts {
		if n := utf8.RuneCountInString(p); n > 1900 || n == 0 {
			t.Fatalf("有一段 %d 字", n)
		}
		total += strings.Count(p, "长")
	}
	if total != 4500 || !strings.HasPrefix(parts[0], "第0行") {
		t.Fatalf("切的时候丢了字：%d", total)
	}
}
