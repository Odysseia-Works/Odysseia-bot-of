package engine

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// 标题改写的机制层。只管「怎么动字」，不管「该不该动」。
// 模型只能对程序已经圈出来的那几处命中表态（删除 / 替换 / 保留），标题由程序拼出来。

// SpanEdit 是一处编辑（归一化坐标）。Replacement 为空表示删除。
type SpanEdit struct {
	Start, End  int
	Replacement string
}

// ApplySpanEdits 把一组编辑应用到原文
func ApplySpanEdits(r *DetectResult, edits []SpanEdit) string {
	if len(edits) == 0 {
		return r.Normalized.Original
	}
	type mapped struct {
		start, end int
		rep        string
	}
	ms := make([]mapped, 0, len(edits))
	for _, e := range edits {
		s, en := r.Normalized.ToSourceRange(e.Start, e.End)
		ms = append(ms, mapped{s, en, e.Replacement})
	}
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].start < ms[j].start })
	src := r.Normalized.orig
	var out strings.Builder
	cursor := 0
	for _, e := range ms {
		if e.start < cursor {
			continue // 重叠编辑，跳过后来的
		}
		out.WriteString(string(src[cursor:e.start]))
		out.WriteString(e.rep)
		cursor = e.end
	}
	out.WriteString(string(src[cursor:]))
	return out.String()
}

const wsClass = `\s\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

var tidyRules = []struct {
	re  *regexp.Regexp
	rep string
}{
	// 空括号
	{regexp.MustCompile(`【[` + wsClass + `]*】|\[[` + wsClass + `]*\]|（[` + wsClass + `]*）|\([` + wsClass + `]*\)|〖[` + wsClass + `]*〗|〔[` + wsClass + `]*〕`), ""},
	// 括号内首尾多余的分隔符
	{regexp.MustCompile(`([【\[（(〖〔])[` + wsClass + `]*[+、,，/|·&~；;]+[` + wsClass + `]*`), "${1}"},
	{regexp.MustCompile(`[` + wsClass + `]*[+、,，/|·&~；;]+[` + wsClass + `]*([】\]）)〗〕])`), "${1}"},
	// 连续分隔符压成一个
	{regexp.MustCompile(`([+、,，/|·&~；;])[` + wsClass + `]*(?:[+、,，/|·&~；;][` + wsClass + `]*)+`), "${1}"},
	// 括号内侧的残留空白
	{regexp.MustCompile(`([【\[（(〖〔])[` + wsClass + `]+`), "${1}"},
	{regexp.MustCompile(`[` + wsClass + `]+([】\]）)〗〕])`), "${1}"},
	{regexp.MustCompile(`[` + wsClass + `]{2,}`), " "},
}

// TidyTitle 收尾清理：合并连续分隔符、去空括号、压空格。循环到稳定（最多 6 轮）。
func TidyTitle(title string) string {
	current := title
	for round := 0; round < 6; round++ {
		next := current
		for _, r := range tidyRules {
			next = r.re.ReplaceAllString(next, r.rep)
		}
		next = TrimJS(next)
		if next == current {
			break
		}
		current = next
	}
	return current
}

// 小句的边界。删主体段里的分类词时，删到这些符号为止
var clauseBreaks = runeSet("，,。！!？?；;：:…、~～—-/|·")

// EnclosingToken 找出包着这个命中的那一整块（删除动作真正删掉的范围）。
// 标记段里是 token；主体段里是小句。
func EnclosingToken(r *DetectResult, m *Match) (int, int, bool) {
	if m.SegmentIndex >= len(r.Segments) {
		return 0, 0, false
	}
	seg := r.Segments[m.SegmentIndex]
	if m.SegmentKind == SegMarker {
		for _, t := range TokenizeMarker(seg) {
			if t.Start <= m.Start && t.End >= m.End {
				return t.Start, t.End, true
			}
		}
		return 0, 0, false
	}
	text := r.Normalized.Text
	start := m.Start
	for start > seg.Start && !clauseBreaks[text[start-1]] {
		start--
	}
	end := m.End
	for end < seg.End && !clauseBreaks[text[end]] {
		end++
	}
	for start < m.Start && text[start] == ' ' {
		start++
	}
	for end > m.End && text[end-1] == ' ' {
		end--
	}
	return start, end, true
}

func enclosingOrSelf(r *DetectResult, m *Match) (int, int) {
	if s, e, ok := EnclosingToken(r, m); ok {
		return s, e
	}
	return m.Start, m.End
}

// DeletionPreview 是删掉这处命中会连带删掉的原文
func DeletionPreview(r *DetectResult, m *Match) string {
	s, e := enclosingOrSelf(r, m)
	return r.Normalized.SourceSlice(s, e)
}

// HitText 是这处命中本身在原文里的样子
func HitText(r *DetectResult, m *Match) string {
	return r.Normalized.SourceSlice(m.Start, m.End)
}

// 模型的三选一
const (
	ActDelete  = "删除"
	ActReplace = "替换"
	ActKeep    = "保留"
)

// HitDecision 是模型对一处命中的处理
type HitDecision struct {
	// 命中编号，1 起
	Hit         int    `json:"hit"`
	Action      string `json:"action"`
	ReplaceWith string `json:"replaceWith,omitempty"`
	Why         string `json:"why"`
}

// ResolveReplacement：模型只能从词典里挑替换词。认出来后填回模型写的那个形（NTR 而不是 ntr）。
func ResolveReplacement(cfg *GuardConfig, wanted string) (string, error) {
	raw := TrimJS(wanted)
	want := TrimJS(NormText(raw))
	if want == "" {
		return "", fmt.Errorf("替换词是空的")
	}
	for _, e := range cfg.Dict {
		if NormText(e.Word) == want {
			return raw, nil
		}
		if e.ReplaceTo != "" && NormText(e.ReplaceTo) == want {
			return raw, nil
		}
	}
	return "", fmt.Errorf("「%s」不在词表里。替换词只能从词表里挑，不能自己编", wanted)
}

// AppliedDecisions 是模型处理落成的编辑
type AppliedDecisions struct {
	Edits    []SpanEdit
	Kept     []*Match
	Touched  []*Match
	Problems []string
}

// ApplyDecisions 把模型的三选一落成编辑。没被提到的命中按保留处理，但记一条 problem。
func ApplyDecisions(r *DetectResult, hits []*Match, decisions []HitDecision, cfg *GuardConfig) AppliedDecisions {
	var out AppliedDecisions
	byHit := map[int]HitDecision{}
	for _, d := range decisions {
		if d.Hit < 1 || d.Hit > len(hits) {
			out.Problems = append(out.Problems, fmt.Sprintf("没有第 %d 处命中，编号只到 %d", d.Hit, len(hits)))
			continue
		}
		if _, ok := byHit[d.Hit]; ok {
			out.Problems = append(out.Problems, fmt.Sprintf("第 %d 处给了两个互相打架的处理方式", d.Hit))
			continue
		}
		byHit[d.Hit] = d
	}
	for i, m := range hits {
		d, ok := byHit[i+1]
		if !ok {
			out.Problems = append(out.Problems, fmt.Sprintf("第 %d 处命中「%s」没给处理方式", i+1, m.Entry.Word))
			out.Kept = append(out.Kept, m)
			continue
		}
		switch d.Action {
		case ActKeep:
			if TrimJS(d.Why) == "" {
				out.Problems = append(out.Problems, fmt.Sprintf("第 %d 处判了保留却没说理由", i+1))
			}
			out.Kept = append(out.Kept, m)
		case ActDelete:
			s, e := enclosingOrSelf(r, m)
			out.Edits = append(out.Edits, SpanEdit{Start: s, End: e})
			out.Touched = append(out.Touched, m)
		default:
			word, err := ResolveReplacement(cfg, d.ReplaceWith)
			if err != nil {
				out.Problems = append(out.Problems, fmt.Sprintf("第 %d 处要替换，但%s", i+1, err.Error()))
				out.Kept = append(out.Kept, m)
				continue
			}
			out.Edits = append(out.Edits, SpanEdit{Start: m.Start, End: m.End, Replacement: word})
			out.Touched = append(out.Touched, m)
		}
	}
	return out
}

// IsDeletionOnly：candidate 是否是 original 删去若干字符的结果（归一化后比较）
func IsDeletionOnly(original, candidate string) bool {
	a := Normalize(original).Text
	b := Normalize(candidate).Text
	if len(b) > len(a) {
		return false
	}
	i := 0
	for _, ch := range b {
		found := -1
		for j := i; j < len(a); j++ {
			if a[j] == ch {
				found = j
				break
			}
		}
		if found < 0 {
			return false
		}
		i = found + 1
	}
	return true
}
