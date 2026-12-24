package ticket

// 归档网页里的消息格式：把 Discord 的 Markdown 换成 HTML。不求和 Discord 一模一样，只求看着差不多、
// 并且安全：所有文字先转义再加标签，链接只认 http、https，网址放进 href 前也转义。

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	mdURL      = regexp.MustCompile(`https?://[^\s<>"` + "`" + `\x{E000}-\x{E002}]+`)
	mdInline   = regexp.MustCompile("`([^`\n]+)`")
	mdBold     = regexp.MustCompile(`\*\*([^\n]+?)\*\*`)
	mdUnder    = regexp.MustCompile(`__([^\n]+?)__`)
	mdItalic   = regexp.MustCompile(`\*([^*\n]+)\*`)
	mdStrike   = regexp.MustCompile(`~~([^\n]+?)~~`)
	mdSpoiler  = regexp.MustCompile(`\|\|([^\n]+?)\|\|`)
	mdUser     = regexp.MustCompile(`&lt;@!?(\d{15,22})&gt;`)
	mdRole     = regexp.MustCompile(`&lt;@&amp;(\d{15,22})&gt;`)
	mdChannel  = regexp.MustCompile(`&lt;#(\d{15,22})&gt;`)
	mdEmoji    = regexp.MustCompile(`&lt;a?:([A-Za-z0-9_]{1,40}):\d{15,22}&gt;`)
	mdTime     = regexp.MustCompile(`&lt;t:(-?\d{1,13})(?::[tTdDfFR])?&gt;`)
	mdHeading  = regexp.MustCompile(`^#{1,3} (.+)$`)
	mdHolder   = regexp.MustCompile(`\x{E000}(\d+)\x{E001}`)
	mdReserved = strings.NewReplacer("\uE000", "", "\uE001", "", "\uE002", "")
)

// names 提及换成名字用：用户 ID → 显示名，身份组 ID → 名字。可以是 nil。
type names struct {
	Users map[string]string
	Roles map[string]string
}

// renderMarkdown 一段消息文字 → HTML。
func renderMarkdown(text string, nm *names) string {
	if text == "" {
		return ""
	}
	text = mdReserved.Replace(strings.ReplaceAll(text, "\r\n", "\n"))
	var b strings.Builder
	for i, part := range strings.Split(text, "```") {
		if i%2 == 1 {
			// 代码块：第一行如果只是语言名就去掉
			if nl := strings.IndexByte(part, '\n'); nl >= 0 && nl <= 20 && !strings.ContainsAny(part[:nl], " \t") {
				part = part[nl+1:]
			}
			b.WriteString(`<pre class="codeblock"><code>` + html.EscapeString(strings.Trim(part, "\n")) + `</code></pre>`)
			continue
		}
		b.WriteString(renderInline(part, nm))
	}
	return b.String()
}

func renderInline(s string, nm *names) string {
	// 行内代码和网址先拿出来放占位符，里面的 * _ 不当格式处理，最后原样放回去
	var held []string
	hold := func(h string) string {
		held = append(held, h)
		return "\uE000" + strconv.Itoa(len(held)-1) + "\uE001"
	}
	s = mdInline.ReplaceAllStringFunc(s, func(m string) string {
		return hold(`<code class="inline">` + html.EscapeString(m[1:len(m)-1]) + `</code>`)
	})
	s = mdURL.ReplaceAllStringFunc(s, func(u string) string {
		// 句尾的标点不算网址的一部分
		tail := ""
		for len(u) > 0 && strings.ContainsRune(".,;:!?)]}>。，；：！？）】》", lastRune(u)) {
			r := lastRune(u)
			u, tail = u[:len(u)-len(string(r))], string(r)+tail
		}
		e := html.EscapeString(u)
		return hold(`<a href="`+e+`" target="_blank" rel="noreferrer noopener">`+e+`</a>`) + tail
	})
	s = html.EscapeString(s)
	s = mdBold.ReplaceAllString(s, "<strong>$1</strong>")
	s = mdUnder.ReplaceAllString(s, "<u>$1</u>")
	s = mdItalic.ReplaceAllString(s, "<em>$1</em>")
	s = mdStrike.ReplaceAllString(s, "<del>$1</del>")
	s = mdSpoiler.ReplaceAllString(s, `<span class="spoiler">$1</span>`)
	s = mdUser.ReplaceAllStringFunc(s, func(m string) string {
		id := mdUser.FindStringSubmatch(m)[1]
		name := id
		if nm != nil && nm.Users[id] != "" {
			name = nm.Users[id]
		}
		return `<span class="mention">@` + html.EscapeString(name) + `</span>`
	})
	s = mdRole.ReplaceAllStringFunc(s, func(m string) string {
		id := mdRole.FindStringSubmatch(m)[1]
		name := "身份组 " + id
		if nm != nil && nm.Roles[id] != "" {
			name = nm.Roles[id]
		}
		return `<span class="mention">@` + html.EscapeString(name) + `</span>`
	})
	s = mdChannel.ReplaceAllString(s, `<span class="mention">#频道 $1</span>`)
	s = mdEmoji.ReplaceAllString(s, ":$1:")
	s = mdTime.ReplaceAllStringFunc(s, func(m string) string {
		n, err := strconv.ParseInt(mdTime.FindStringSubmatch(m)[1], 10, 64)
		if err != nil {
			return m
		}
		return fmtTime(time.Unix(n, 0))
	})
	lines := strings.Split(s, "\n")
	var out strings.Builder
	for i, ln := range lines {
		switch {
		case strings.HasPrefix(ln, "&gt; "):
			out.WriteString("<blockquote>" + ln[5:] + "</blockquote>")
			continue
		case mdHeading.MatchString(ln):
			out.WriteString(`<div class="heading">` + mdHeading.FindStringSubmatch(ln)[1] + "</div>")
			continue
		}
		out.WriteString(ln)
		if i < len(lines)-1 {
			out.WriteString("<br>")
		}
	}
	return mdHolder.ReplaceAllStringFunc(out.String(), func(m string) string {
		n, err := strconv.Atoi(mdHolder.FindStringSubmatch(m)[1])
		if err != nil || n < 0 || n >= len(held) {
			return ""
		}
		return held[n]
	})
}

func lastRune(s string) rune {
	r := []rune(s)
	if len(r) == 0 {
		return 0
	}
	return r[len(r)-1]
}

// fmtTime 归档里的时间写法（UTC）。
func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006/01/02 15:04")
}

// safeURL 只放行 http、https 的网址；别的（javascript: 等）返回空。
func safeURL(u string) string {
	u = strings.TrimSpace(u)
	l := strings.ToLower(u)
	if strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://") {
		return u
	}
	return ""
}

func esc(s string) string { return html.EscapeString(s) }

func colorHex(c int) string { return fmt.Sprintf("#%06x", c&0xFFFFFF) }
