package engine

import "sort"

// 结构切分：把标题切成「标记段」和「主体段」。
//
// 三条铁律：
//  1. 书名号和引号（《》「」『』〈〉<>）不是标记括号。
//  2. 括号嵌套时取最外层。
//  3. 词典匹配逐段独立进行，绝不跨段边界。
//
// 标签区不一定用括号：竖线夹出来的、斜杠罗列 + 紧贴括号的，也要认出来。

// 标记括号。全角圆括号经 NFKC 已变成半角。
var openToClose = map[rune]rune{'【': '】', '[': ']', '〖': '〗', '〔': '〕', '(': ')'}

var closers = map[rune]bool{'】': true, ']': true, '〗': true, '〕': true, ')': true}

// TokenSeparators 是标记段内部用来切 token 的分隔符
var tokenSeparators = runeSet(" +、/,|·&~;；")

// 区块分隔符（竖线）
var pipes = runeSet("|‖")

// 罗列条目用的分隔符（不含空格）
var listSeparators = runeSet("/、+·&")

// 句读符号（不含小数点）
var sentenceMarks = runeSet(",，。!！?？;；:：…")

// 单节标签的字数上限
const maxPieceLen = 12

// 未闭合括号往后延伸时的截断符
var edgeSeparators = runeSet("|/-—–·")

func runeSet(s string) map[rune]bool {
	m := map[rune]bool{}
	for _, r := range s {
		m[r] = true
	}
	return m
}

type rawPair struct {
	open, close          rune
	closeIdx             int
	innerStart, innerEnd int
	outerStart, outerEnd int
}

// findBracketPairs 找出所有最外层括号对。未闭合的左括号往后延伸到最近的分隔符或括号。
func findBracketPairs(text []rune) []rawPair {
	type open struct {
		r   rune
		idx int
	}
	var stack []open
	var closed []rawPair
	for i, ch := range text {
		if _, ok := openToClose[ch]; ok {
			stack = append(stack, open{ch, i})
			continue
		}
		if !closers[ch] {
			continue
		}
		for s := len(stack) - 1; s >= 0; s-- {
			if openToClose[stack[s].r] != ch {
				continue
			}
			o := stack[s]
			stack = stack[:s]
			closed = append(closed, rawPair{
				open: o.r, close: ch, closeIdx: i,
				innerStart: o.idx + 1, innerEnd: i,
				outerStart: o.idx, outerEnd: i + 1,
			})
			break
		}
	}

	var result []rawPair
	for pi, p := range closed {
		nested := false
		for qi, q := range closed {
			if qi != pi && q.outerStart <= p.outerStart && p.outerEnd <= q.outerEnd {
				nested = true
				break
			}
		}
		if !nested {
			result = append(result, p)
		}
	}

	for _, o := range stack {
		end := len(text)
		for i := o.idx + 1; i < len(text); i++ {
			ch := text[i]
			_, isOpen := openToClose[ch]
			if edgeSeparators[ch] || isOpen || closers[ch] {
				end = i
				break
			}
		}
		overlap := false
		for _, p := range result {
			if o.idx < p.outerEnd && p.outerStart < end {
				overlap = true
				break
			}
		}
		if overlap {
			continue
		}
		result = append(result, rawPair{
			open: o.r, closeIdx: -1,
			innerStart: o.idx + 1, innerEnd: end,
			outerStart: o.idx, outerEnd: end,
		})
	}
	sort.SliceStable(result, func(a, b int) bool { return result[a].outerStart < result[b].outerStart })
	return result
}

// splitPieces 按罗列分隔符把一段文字拆成若干节
func splitPieces(text []rune) [][]rune {
	var out [][]rune
	var buf []rune
	push := func() {
		s, e := trimRunes(buf)
		if e > s {
			out = append(out, append([]rune(nil), buf[s:e]...))
		}
		buf = nil
	}
	for _, ch := range text {
		if listSeparators[ch] {
			push()
			continue
		}
		buf = append(buf, ch)
	}
	push()
	return out
}

// looksLikeTagList：每一节都又短又没有句读
func looksLikeTagList(pieces [][]rune) bool {
	if len(pieces) == 0 {
		return false
	}
	for _, p := range pieces {
		if len(p) > maxPieceLen {
			return false
		}
		for _, c := range p {
			if sentenceMarks[c] {
				return false
			}
		}
	}
	return true
}

type markerSpan struct {
	start, end           int
	outerStart, outerEnd int
	wellFormed           bool
	confident            bool
	bracket              *Bracket
}

// findMarkerZones 在括号之外的一块文字里找标签区。需要形状（短、没句读）加依据
// （竖线夹住、紧贴括号、或整块就是词典词）。
func findMarkerZones(text []rune, gapStart, gapEnd int, bracketLeft, bracketRight bool, isWhole func(string) bool) []markerSpan {
	slice := text[gapStart:gapEnd]
	if s, e := trimRunes(slice); e <= s {
		return nil
	}
	type run struct {
		start, end          int
		pipeLeft, pipeRight bool
	}
	var runs []run
	runStart := 0
	pipeLeft := false
	for i, ch := range slice {
		if !pipes[ch] {
			continue
		}
		runs = append(runs, run{runStart, i, pipeLeft, true})
		runStart = i + 1
		pipeLeft = true
	}
	runs = append(runs, run{runStart, len(slice), pipeLeft, false})

	var zones []markerSpan
	for j, r := range runs {
		raw := slice[r.start:r.end]
		ls, le := trimRunes(raw)
		if le <= ls {
			continue
		}
		trimmed := raw[ls:le]
		start := gapStart + r.start + ls
		end := start + len(trimmed)

		pieces := splitPieces(trimmed)
		shaped := looksLikeTagList(pieces)
		whole := isWhole != nil && isWhole(string(trimmed))
		allDict := false
		if isWhole != nil && len(pieces) > 0 {
			allDict = true
			for _, p := range pieces {
				if !isWhole(string(p)) {
					allDict = false
					break
				}
			}
		}
		touchesBracket := (j == 0 && bracketLeft) || (j == len(runs)-1 && bracketRight)
		anchored := r.pipeLeft || r.pipeRight || touchesBracket

		var confident bool
		switch {
		case whole || allDict:
			confident = true
		case shaped && r.pipeLeft && r.pipeRight:
			confident = true
		case shaped && len(pieces) >= 2 && anchored:
			confident = false
		default:
			continue
		}
		outerStart := gapStart + r.start
		if r.pipeLeft {
			outerStart--
		}
		outerEnd := gapStart + r.end
		if r.pipeRight {
			outerEnd++
		}
		zones = append(zones, markerSpan{
			start: start, end: end, outerStart: outerStart, outerEnd: outerEnd,
			wellFormed: true, confident: confident,
		})
	}
	return zones
}

// SegmentText 把归一化后的标题切成有序的段列表。
// isWhole 判断「一整段文字是否恰好是一个词典词」，可为 nil。
func SegmentText(text []rune, isWhole func(string) bool) []Segment {
	if len(text) == 0 {
		return nil
	}
	pairs := findBracketPairs(text)

	var markers []markerSpan
	for _, p := range pairs {
		if p.innerEnd <= p.innerStart {
			continue
		}
		closeStr := ""
		if p.close != 0 {
			closeStr = string(p.close)
		}
		markers = append(markers, markerSpan{
			start: p.innerStart, end: p.innerEnd,
			outerStart: p.outerStart, outerEnd: p.outerEnd,
			wellFormed: p.closeIdx >= 0,
			confident:  p.closeIdx >= 0,
			bracket:    &Bracket{Open: string(p.open), Close: closeStr},
		})
	}

	cursor := 0
	type gap struct{ start, end int }
	var gaps []gap
	for _, p := range pairs {
		if p.outerStart > cursor {
			gaps = append(gaps, gap{cursor, p.outerStart})
		}
		if p.outerEnd > cursor {
			cursor = p.outerEnd
		}
	}
	if cursor < len(text) {
		gaps = append(gaps, gap{cursor, len(text)})
	}
	for _, g := range gaps {
		markers = append(markers, findMarkerZones(text, g.start, g.end, g.start > 0, g.end < len(text), isWhole)...)
	}
	sort.SliceStable(markers, func(a, b int) bool { return markers[a].outerStart < markers[b].outerStart })

	var segments []Segment
	at := 0
	pushBody := func(start, end int) {
		if end <= start {
			return
		}
		body := text[start:end]
		if s, e := trimRunes(body); e <= s {
			return
		}
		residue := true
		for _, c := range body {
			if !(pipes[c] || listSeparators[c] || c == ' ') {
				residue = false
				break
			}
		}
		if residue {
			return
		}
		segments = append(segments, Segment{
			Kind: SegBody, Position: PosBody, Start: start, End: end,
			Text: string(body), WellFormed: true,
		})
	}
	for _, m := range markers {
		if m.start < at {
			continue
		}
		bodyEnd := m.outerStart
		if bodyEnd < at {
			bodyEnd = at
		}
		pushBody(at, bodyEnd)
		segments = append(segments, Segment{
			Kind: SegMarker, Position: PosMiddle, Start: m.start, End: m.end,
			Text: string(text[m.start:m.end]), WellFormed: m.wellFormed,
			Confident: m.confident, Bracket: m.bracket,
		})
		if m.outerEnd > at {
			at = m.outerEnd
		}
	}
	pushBody(at, len(text))
	assignPositions(segments)
	return segments
}

func assignPositions(segments []Segment) {
	substantial := func(s Segment) bool {
		if s.Kind != SegBody {
			return false
		}
		r := []rune(s.Text)
		a, b := trimRunes(r)
		return b > a
	}
	head := 0
	for head < len(segments) && !substantial(segments[head]) {
		if segments[head].Kind == SegMarker {
			segments[head].Position = PosPrefix
		}
		head++
	}
	tail := len(segments) - 1
	for tail >= 0 && !substantial(segments[tail]) {
		if segments[tail].Kind == SegMarker && tail >= head {
			segments[tail].Position = PosSuffix
		}
		tail--
	}
	for i := head; i <= tail; i++ {
		if segments[i].Kind == SegMarker && segments[i].Position == PosBody {
			segments[i].Position = PosMiddle
		}
	}
}

// Token 是标记段里的一个 token（全串坐标）
type Token struct {
	Text       string
	Start, End int
}

// TokenizeMarker 把一个标记段按分隔符切成 token。嵌套括号里的分隔符不切。
func TokenizeMarker(seg Segment) []Token {
	var tokens []Token
	var buf []rune
	bufStart := seg.Start
	depth := 0
	flush := func(end int) {
		s, e := trimRunes(buf)
		if e > s {
			tokens = append(tokens, Token{Text: string(buf[s:e]), Start: bufStart + s, End: bufStart + e})
		}
		buf = nil
		bufStart = end + 1
	}
	text := []rune(seg.Text)
	for i, ch := range text {
		if _, ok := openToClose[ch]; ok {
			depth++
		} else if closers[ch] && depth > 0 {
			depth--
		} else if depth == 0 && tokenSeparators[ch] {
			flush(seg.Start + i)
			continue
		}
		buf = append(buf, ch)
	}
	flush(seg.End)
	return tokens
}
