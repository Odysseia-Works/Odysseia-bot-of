package stats

// 把查出来的数字排成给人看的文字和 CSV。都是纯函数，方便测试。

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// dayRange 返回从 n-1 天前到今天（含）的日期，旧的在前。
func dayRange(now time.Time, n int) []string {
	if n < 1 {
		n = 1
	}
	today := now.In(zone)
	base := time.Date(today.Year(), today.Month(), today.Day(), 12, 0, 0, 0, zone)
	out := make([]string, 0, n)
	for i := n - 1; i >= 0; i-- {
		out = append(out, base.AddDate(0, 0, -i).Format("2006-01-02"))
	}
	return out
}

// window 近 n 天的起止日期（含今天）。
func window(now time.Time, n int) (from, to string) {
	d := dayRange(now, n)
	return d[0], d[len(d)-1]
}

// num 千分位。
func num(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// trendMaxRows 文字里最多列多少天（多的看 CSV）。
const trendMaxRows = 31

// trendTable 按天趋势的小表（代码块，等宽对齐）。只列最近 trendMaxRows 天。
func trendTable(rows []dayRow, withThreads bool) string {
	if len(rows) > trendMaxRows {
		rows = rows[len(rows)-trendMaxRows:]
	}
	var b strings.Builder
	b.WriteString("```\n")
	// 中文表头一个字占两格，直接写死对齐好的表头
	if withThreads {
		b.WriteString("日期      发言     人数   新帖\n")
	} else {
		b.WriteString("日期      发言     人数\n")
	}
	for _, r := range rows {
		d := r.Day
		if len(d) == 10 {
			d = d[5:]
		}
		if withThreads {
			fmt.Fprintf(&b, "%-5s %8d %8d %6d\n", d, r.Messages, r.Speakers, r.Threads)
		} else {
			fmt.Fprintf(&b, "%-5s %8d %8d\n", d, r.Messages, r.Speakers)
		}
	}
	b.WriteString("```")
	return b.String()
}

// rankLines 排行榜：1. <@id> — 123 条。mention 把 ID 变成提及（<@id> 或 <#id>）。
func rankLines(list []ranked, mention func(string) string, withSpeakers bool) string {
	if len(list) == 0 {
		return "（还没有数据）"
	}
	var b strings.Builder
	for i, r := range list {
		fmt.Fprintf(&b, "%d. %s — %s 条", i+1, mention(r.ID), num(r.Messages))
		if withSpeakers {
			fmt.Fprintf(&b, "，%s 人", num(r.Speakers))
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

func userMention(id string) string    { return "<@" + id + ">" }
func channelMention(id string) string { return "<#" + id + ">" }

// csvBytes 生成 CSV（带 UTF-8 BOM，Excel 打开中文不乱码）。
func csvBytes(header []string, rows [][]string) []byte {
	var buf bytes.Buffer
	buf.WriteString("\ufeff")
	w := csv.NewWriter(&buf)
	_ = w.Write(header)
	for _, r := range rows {
		_ = w.Write(r)
	}
	w.Flush()
	return buf.Bytes()
}

// roleRow 身份组统计的一行。
type roleRow struct {
	ID       string
	Name     string
	Members  int // -1 表示取不到
	Messages int
}

// sortRoleRows 按发言数从多到少，一样多按人数，再按名字。
func sortRoleRows(rows []roleRow) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && roleLess(rows[j], rows[j-1]); j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

func roleLess(a, b roleRow) bool {
	if a.Messages != b.Messages {
		return a.Messages > b.Messages
	}
	if a.Members != b.Members {
		return a.Members > b.Members
	}
	return a.Name < b.Name
}

func membersText(n int) string {
	if n < 0 {
		return "—"
	}
	return num(n)
}

// clip 截到 Discord 嵌入说明的上限以内。
func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-20]) + "\n…（太长了，完整数据请导出 CSV）"
}
