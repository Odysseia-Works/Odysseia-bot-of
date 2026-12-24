package issuesync

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// syncMarker 写在 bot 同步进 issue 的正文、评论里，用来认出哪些是 bot 写的。
const syncMarker = "<!-- odysseia-issuesync -->"

// 一个 issue 最多同步这么多张图（再多只列 DC 链接）。
const maxAssetsPerMsg = 10

// 单个附件超过这么大不上传，只放 DC 链接。
const maxAssetBytes = 25 << 20

// classify 挑仓库：帖子的论坛标签优先，其次关键词，都对不上用第一个（默认）。
func classify(cfg *config.IssueSync, tagNames []string, title, body string) string {
	for _, t := range cfg.Targets {
		for _, want := range t.Tags {
			for _, have := range tagNames {
				if strings.EqualFold(strings.TrimSpace(want), strings.TrimSpace(have)) {
					return t.Key
				}
			}
		}
	}
	text := strings.ToLower(title + "\n" + body)
	for _, t := range cfg.Targets {
		for _, k := range t.Keywords {
			k = strings.ToLower(strings.TrimSpace(k))
			if k != "" && strings.Contains(text, k) {
				return t.Key
			}
		}
	}
	return cfg.Targets[0].Key
}

// bigrams 把标题拆成相邻两字（中文按字，英文数字按词），算相似度用。
func bigrams(s string) map[string]bool {
	var toks []string
	var word []rune
	out := map[string]bool{}
	flush := func() {
		if len(word) > 0 {
			w := strings.ToLower(string(word))
			toks = append(toks, w)
			if len(word) >= 3 {
				out["w:"+w] = true // 英文、数字单词本身也算（英文词序常变）
			}
			word = word[:0]
		}
	}
	for _, r := range s {
		switch {
		case r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			word = append(word, r)
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			flush()
			toks = append(toks, string(r))
		default:
			flush()
		}
	}
	flush()
	if len(toks) == 1 {
		out[toks[0]] = true
	}
	for i := 0; i+1 < len(toks); i++ {
		out[toks[i]+"|"+toks[i+1]] = true
	}
	return out
}

// similarity 两个标题的相似度（0～1，Jaccard）。
func similarity(a, b string) float64 {
	x, y := bigrams(a), bigrams(b)
	if len(x) == 0 || len(y) == 0 {
		return 0
	}
	inter := 0
	for k := range x {
		if y[k] {
			inter++
		}
	}
	return float64(inter) / float64(len(x)+len(y)-inter)
}

// similarThreshold 标题相似度到这个就提示「可能是同一件事」。
const similarThreshold = 0.35

var (
	userMention    = regexp.MustCompile(`<@!?(\d+)>`)
	roleMention    = regexp.MustCompile(`<@&(\d+)>`)
	channelMention = regexp.MustCompile(`<#(\d+)>`)
	customEmoji    = regexp.MustCompile(`<a?(:[A-Za-z0-9_~]+:)\d+>`)
)

// cleanText 把 DC 消息原文变成适合放进 issue 的文字：
// DC 的 @人/@组/#频道 换成名字；「@」后面加零宽空格，免得在 GitHub 上 @ 到同名账号。
func cleanText(s string, names func(id string) string) string {
	s = userMention.ReplaceAllStringFunc(s, func(m string) string {
		id := userMention.FindStringSubmatch(m)[1]
		if n := names(id); n != "" {
			return "@" + n
		}
		return "@用户"
	})
	s = roleMention.ReplaceAllString(s, "@身份组")
	s = channelMention.ReplaceAllString(s, "#频道")
	s = customEmoji.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "@", "@\u200b")
	return s
}

// quote 每行前面加「> 」。
func quote(s string) string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return "> （没有文字）"
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = "> " + l
	}
	return strings.Join(lines, "\n")
}

func hashText(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// asset 是一张图或一个文件：已经存进图片仓库的用 URL，没存的用 DC 链接。
type asset struct {
	Name  string
	URL   string
	Image bool
	Video bool
	Stale bool // 只有 DC 链接（会过期）
}

func assetsMarkdown(as []asset) string {
	if len(as) == 0 {
		return ""
	}
	var b strings.Builder
	for _, a := range as {
		name := strings.NewReplacer("[", "(", "]", ")").Replace(a.Name)
		switch {
		case a.Image && !a.Stale:
			fmt.Fprintf(&b, "![%s](%s)\n", name, a.URL)
		case a.Video:
			fmt.Fprintf(&b, "- 视频：[%s](%s)\n", name, a.URL)
		default:
			fmt.Fprintf(&b, "- 附件：[%s](%s)\n", name, a.URL)
		}
		if a.Stale {
			b.WriteString("  （DC 链接，大约一天后失效）\n")
		}
	}
	return b.String()
}

// issueTitle issue 标题：帖子标题，太长截断。
func issueTitle(title string) string {
	t := strings.TrimSpace(title)
	if t == "" {
		t = "（没有标题的反馈帖）"
	}
	if utf8.RuneCountInString(t) > 200 {
		t = string([]rune(t)[:200]) + "…"
	}
	return t
}

// issueBody issue 正文。
func issueBody(author, link, text string, tags []string, as []asset, footer string) string {
	var b strings.Builder
	b.WriteString(syncMarker + "\n")
	fmt.Fprintf(&b, "**DC 原帖**：%s\n", link)
	fmt.Fprintf(&b, "**发帖人**：%s\n", strings.ReplaceAll(author, "@", "@\u200b"))
	if len(tags) > 0 {
		fmt.Fprintf(&b, "**论坛标签**：%s\n", strings.Join(tags, "、"))
	}
	b.WriteString("\n")
	b.WriteString(quote(text))
	b.WriteString("\n")
	if m := assetsMarkdown(as); m != "" {
		b.WriteString("\n" + m)
	}
	if footer != "" {
		b.WriteString("\n---\n_" + footer + "_\n")
	}
	return clip(b.String(), 60000)
}

// commentBody 补充同步成的 issue 评论。
func commentBody(author, link, text string, pinned bool, as []asset) string {
	var b strings.Builder
	b.WriteString(syncMarker + "\n")
	kind := "帖主补充"
	if pinned {
		kind = "📌 补充"
	}
	fmt.Fprintf(&b, "**%s**（%s）：%s\n\n", kind, strings.ReplaceAll(author, "@", "@\u200b"), link)
	b.WriteString(quote(text))
	b.WriteString("\n")
	if m := assetsMarkdown(as); m != "" {
		b.WriteString("\n" + m)
	}
	return clip(b.String(), 60000)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n\n…（太长，后面截掉了，看 DC 原帖）"
}

func issueRef(t *config.IssueTarget, n int) string {
	return fmt.Sprintf("%s#%d", shortRepo(t.Repo), n)
}

func issueURL(t *config.IssueTarget, n int) string {
	return fmt.Sprintf("https://github.com/%s/issues/%d", t.Repo, n)
}

// oneLine 一段话压成一行、截短（放 DC 消息里）。
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, syncMarker, "")), " ")
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n]) + "…"
	}
	return s
}
