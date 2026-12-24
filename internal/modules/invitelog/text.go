package invitelog

import (
	"fmt"
	"strings"
	"time"
)

// 播报三行：谁进来了／日期和次数／怎么进来的。
// 日期用 Discord 的时间标记（<t:…>），每个人看到的都是自己时区的时间。

var mdEscaper = strings.NewReplacer(
	`\`, `\\`, `*`, `\*`, `_`, `\_`, `~`, `\~`, "`", "\\`", `|`, `\|`, `>`, `\>`, `<`, `\<`, `@`, `\@`, `[`, `\[`, `]`, `\]`, `#`, `\#`,
	"\n", " ", "\r", " ",
)

// plain 把名字里的 Markdown 符号转义掉，免得别人的昵称把播报的格式弄乱。
// < 和 @ 也转义：播报本来就不会真的 @ 到人，但名字里的 <@&身份组ID>、<#频道ID>、@everyone 不转义会显示成提及的样子。
func plain(s string) string {
	s = strings.TrimSpace(mdEscaper.Replace(s))
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80]) + "…"
	}
	if s == "" {
		return "（没有名字）"
	}
	return s
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "**无**"
	}
	return fmt.Sprintf("<t:%d:f>", t.Unix())
}

// stay 把待了多久写成「3 天 4 小时」这样，最多两段。
func stay(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int64(d / time.Second)
	units := []struct {
		n    int64
		name string
	}{{365 * 86400, "年"}, {86400, "天"}, {3600, "小时"}, {60, "分钟"}, {1, "秒"}}
	var parts []string
	for _, u := range units {
		if sec >= u.n {
			parts = append(parts, fmt.Sprintf("%d %s", sec/u.n, u.name))
			sec %= u.n
		}
		if len(parts) == 2 {
			break
		}
	}
	if len(parts) == 0 {
		return "不到 1 秒"
	}
	return strings.Join(parts, " ")
}

func head(userID, username, verb string) string {
	return fmt.Sprintf("<@%s>**（%s）** %s！", userID, plain(username), verb)
}

// viaLine 第三行：怎么进来的。
func viaLine(source, code, inviterName string, total int, hasTotal, guess bool, vanityUses int) string {
	var s string
	switch source {
	case srcInvite:
		who := "被**" + plain(inviterName) + "**"
		if inviterName == "" {
			who = "被**（查不到邀请人）**"
		}
		if hasTotal {
			who += fmt.Sprintf("（总邀请人数：**%d**）", total)
		}
		s = who + "通过链接**" + plain(code) + "**邀请。"
	case srcVanity:
		s = "通过服务器专属链接**" + plain(code) + "**加入"
		if vanityUses > 0 {
			s += fmt.Sprintf("（这个链接累计用了 **%d** 次）", vanityUses)
		}
		s += "。"
	case srcBot:
		s = "这是机器人，由管理员添加。"
	default:
		s = "没查到是通过哪个链接加入的。"
	}
	if guess {
		s += "（同一时间有多人进服，链接可能配错了人）"
	}
	return s
}

func joinText(userID, username string, at time.Time, h hit, rec joinRecord) string {
	return head(userID, username, "已加入") + "\n" +
		fmt.Sprintf("加入日期：%s，首次加入：%s，上一次加入：%s，加入次数：**%d**。\n", stamp(at), stamp(rec.First), stamp(rec.Prev), rec.Count) +
		viaLine(h.Source, h.Code, h.InviterName, rec.Total, rec.HasTotal, h.Guess, h.VanityUses)
}

func leaveText(userID, username string, at time.Time, rec leaveRecord) string {
	if !rec.Found {
		return head(userID, username, "已离开") + "\n没有这位成员的进服记录。"
	}
	return head(userID, username, "已离开") + "\n" +
		fmt.Sprintf("加入日期：%s，首次加入：%s，上一次加入：%s，本次加入时长：**%s**，加入次数：**%d**。\n",
			stamp(rec.JoinedAt), stamp(rec.First), stamp(rec.Prev), stay(at.Sub(rec.JoinedAt)), rec.Count) +
		viaLine(rec.Source, rec.Code, rec.InviterName, rec.Total, rec.HasTotal, rec.Guess, 0)
}

// pack 把几条播报拼成尽量少的消息（每条消息不超过 limit 个字），一下子进来很多人时不至于一人一条刷屏。
func pack(texts []string, limit int) []string {
	var out []string
	cur := ""
	for _, t := range texts {
		if r := []rune(t); len(r) > limit {
			t = string(r[:limit])
		}
		if cur != "" && len([]rune(cur))+2+len([]rune(t)) > limit {
			out = append(out, cur)
			cur = ""
		}
		if cur != "" {
			cur += "\n\n"
		}
		cur += t
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
