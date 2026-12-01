package engine

import (
	"strings"
	"unicode/utf16"

	"golang.org/x/text/unicode/norm"
)

// 零宽/不可见字符，直接丢弃
func isInvisible(r rune) bool {
	return (r >= 0x200B && r <= 0x200F) || (r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2060 && r <= 0x2064) || r == 0xFEFF || r == 0x00AD
}

// 纯装饰符号，直接丢弃。不能包含任何会被当作分隔符的字符（· | / - 等）
var decorative = func() map[rune]bool {
	m := map[rune]bool{}
	for _, r := range "★☆✰✩✪✧✦❂✵✶✷❉❊❋✿❀❁✾♡♥❤❥♠♣♦◆◇◈■□▣▢▲△▼▽●○◎◉⊙※〓♪♫♬♩☀☂☁⚡✔✓✅❗❕‼" +
		"✨🌟⭐💫🔥💖💕💗💘💝🎀🎉🎊👑🏆📢📌🔖" {
		m[r] = true
	}
	return m
}()

// isSpace 与 JS 正则的 \s 一致
func isSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00A0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// trimRunes 去掉两端空白，返回剩余区间 [s, e)
func trimRunes(r []rune) (int, int) {
	s, e := 0, len(r)
	for s < e && isSpace(r[s]) {
		s++
	}
	for e > s && isSpace(r[e-1]) {
		e--
	}
	return s, e
}

// TrimJS 与 JS 的 String.prototype.trim 一致
func TrimJS(s string) string {
	r := []rune(s)
	a, b := trimRunes(r)
	return string(r[a:b])
}

// JSLen 是 JS 的 string.length（UTF-16 码元数）。Discord 的标题长度按它算。
func JSLen(s string) int {
	n := 0
	for _, r := range s {
		n += len(utf16.Encode([]rune{r}))
	}
	return n
}

// Normalize 归一化标题：NFKC、转小写、去零宽和装饰符号、连续空白压成一个空格。
// 不做繁简转换。
func Normalize(input string) *Normalized {
	n := &Normalized{Original: input, orig: []rune(input)}
	lastWasSpace := false
	for i, ch := range n.orig {
		if isInvisible(ch) || decorative[ch] {
			continue
		}
		if isSpace(ch) {
			if lastWasSpace {
				continue
			}
			n.Text = append(n.Text, ' ')
			n.SrcStart = append(n.SrcStart, i)
			n.SrcEnd = append(n.SrcEnd, i+1)
			lastWasSpace = true
			continue
		}
		lastWasSpace = false
		folded := strings.ToLower(norm.NFKC.String(string(ch)))
		for _, c := range folded {
			n.Text = append(n.Text, c)
			n.SrcStart = append(n.SrcStart, i)
			n.SrcEnd = append(n.SrcEnd, i+1)
		}
	}
	return n
}

// NormText 是归一化后的字符串
func NormText(s string) string { return string(Normalize(s).Text) }

// ToSourceRange 把归一化区间映射回原文区间（rune 下标）。空区间返回插入点。
func (n *Normalized) ToSourceRange(start, end int) (int, int) {
	if len(n.Text) == 0 {
		return 0, 0
	}
	s := clamp(start, 0, len(n.Text)-1)
	if end <= start {
		return n.SrcStart[s], n.SrcStart[s]
	}
	e := clamp(end-1, 0, len(n.Text)-1)
	return n.SrcStart[s], n.SrcEnd[e]
}

// SourceSlice 取原文里 [start, end) 对应的文字
func (n *Normalized) SourceSlice(start, end int) string {
	s, e := n.ToSourceRange(start, end)
	return string(n.orig[s:e])
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ShouldForceASCIIBoundary：纯 ASCII 的词（NTR / GL / 1v1）必须强制词边界
func ShouldForceASCIIBoundary(word string) bool {
	if word == "" {
		return false
	}
	alnum := false
	for _, r := range word {
		if r < 0x20 || r > 0x7E {
			return false
		}
		if isASCIIAlnumFold(r) {
			alnum = true
		}
	}
	return alnum
}

func isASCIIAlnumFold(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// isASCIIWordChar 只认小写字母和数字（归一化后的文本已是小写）
func isASCIIWordChar(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
}
