// Package wordseg 是一个纯 Go 的中文分词器，算法照 jieba（精确模式 + HMM）实现，
// 词库和 HMM 参数是 jieba 自带的那一份（MIT 许可，见 data/LICENSE）。
//
// 标题规范只拿它做一件事：判断一段文字里哪些位置是「词边界」。
// 所以这里只实现了 cut(sentence, hmm=true) 这一条路径。
package wordseg

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

//go:embed data/dict.txt.gz
var dictGz []byte

//go:embed data/hmm.model.gz
var hmmGz []byte

// 基础词库只解析一次，各个实例在它上面叠用户词。
var (
	baseOnce sync.Once
	baseErr  error
	baseFreq map[string]int
	baseMax  int

	hmmOnce sync.Once
	hmmErr  error
	hmm     *hmmModel
)

func loadBase() {
	baseFreq, baseMax, baseErr = parseDict(dictGz)
}

func parseDict(gz []byte) (map[string]int, int, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, 0, err
	}
	defer zr.Close()
	freq := make(map[string]int, 360000)
	maxLen := 0
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		n := 0
		if len(f) > 1 {
			if n, err = strconv.Atoi(f[1]); err != nil {
				return nil, 0, fmt.Errorf("词库行 %q 词频不是整数", sc.Text())
			}
		}
		freq[f[0]] = n
		if l := utf8.RuneCountInString(f[0]); l > maxLen {
			maxLen = l
		}
	}
	return freq, maxLen, sc.Err()
}

// UserWord 是叠加到基础词库上的一个词及其词频（同词覆盖基础词频）。
type UserWord struct {
	Word string
	Freq int
}

// Segmenter 是一个加载好词库的分词器实例，并发只读安全。
type Segmenter struct {
	over   map[string]int // 用户词（覆盖基础词库）
	total  float64
	maxLen int
}

// New 建一个分词器：基础词库 + 用户词。语义同 jieba 的 load_dict：
// 已有的词改词频，没有的加进去，总词频按全部词重新求和。
func New(user []UserWord) (*Segmenter, error) {
	baseOnce.Do(loadBase)
	if baseErr != nil {
		return nil, baseErr
	}
	hmmOnce.Do(loadHMM)
	if hmmErr != nil {
		return nil, hmmErr
	}
	s := &Segmenter{over: map[string]int{}, maxLen: baseMax}
	for _, u := range user {
		w := strings.TrimSpace(u.Word)
		if w == "" || strings.ContainsAny(w, " \t\r\n") {
			continue
		}
		s.over[w] = u.Freq
		if l := utf8.RuneCountInString(w); l > s.maxLen {
			s.maxLen = l
		}
	}
	var total int
	for w, f := range baseFreq {
		if o, ok := s.over[w]; ok {
			total += o
		} else {
			total += f
		}
	}
	for w, f := range s.over {
		if _, ok := baseFreq[w]; !ok {
			total += f
		}
	}
	s.total = float64(total)
	return s, nil
}

func (s *Segmenter) lookup(w string) (int, bool) {
	if f, ok := s.over[w]; ok {
		return f, true
	}
	f, ok := baseFreq[w]
	return f, ok
}

var (
	reHanDefault = regexp.MustCompile(`[\x{3400}-\x{4DBF}\x{4E00}-\x{9FFF}\x{F900}-\x{FAFF}\x{20000}-\x{2A6DF}\x{2A700}-\x{2B73F}\x{2B740}-\x{2B81F}\x{2B820}-\x{2CEAF}\x{2CEB0}-\x{2EBEF}\x{2F800}-\x{2FA1F}a-zA-Z0-9+#&._%\-]+`)
	reSkip       = regexp.MustCompile(`\r\n|\s`)
	reHan        = regexp.MustCompile(`[\x{4E00}-\x{9FD5}]+`)
	reHMMSkip    = regexp.MustCompile(`[a-zA-Z0-9]+(?:.\d+)?%?`)
)

// splitMatches 按正则把文本切成「匹配 / 未匹配」交替的块（与 jieba 的 SplitMatches 一致）。
func splitMatches(re *regexp.Regexp, text string, fn func(block string, matched bool)) {
	last := 0
	for _, m := range re.FindAllStringIndex(text, -1) {
		if m[0] > last {
			fn(text[last:m[0]], false)
		}
		if m[1] > m[0] {
			fn(text[m[0]:m[1]], true)
		}
		last = m[1]
	}
	if last < len(text) {
		fn(text[last:], false)
	}
}

// Cut 等价于 jieba 的 cut(sentence, hmm=true)。
func (s *Segmenter) Cut(sentence string) []string {
	var words []string
	splitMatches(reHanDefault, sentence, func(block string, matched bool) {
		if matched {
			words = s.cutDAGHMM(block, words)
			return
		}
		splitMatches(reSkip, block, func(w string, isSkip bool) {
			if w == "" {
				return
			}
			if isSkip {
				words = append(words, w)
				return
			}
			for _, r := range w {
				words = append(words, string(r))
			}
		})
	})
	return words
}

// Boundaries 返回各个词边界的 rune 下标（含 0 和末尾）。
func (s *Segmenter) Boundaries(text string) map[int]bool {
	out := map[int]bool{0: true}
	at := 0
	for _, t := range s.Cut(text) {
		at += utf8.RuneCountInString(t)
		out[at] = true
	}
	return out
}

func (s *Segmenter) cutDAGHMM(block string, words []string) []string {
	runes := []rune(block)
	n := len(runes)
	// DAG：每个位置出发、能组成词典词的终点（rune 下标，不含）
	dag := make([][]int, n)
	for i := 0; i < n; i++ {
		lim := i + s.maxLen
		if lim > n {
			lim = n
		}
		for j := i + 1; j <= lim; j++ {
			if _, ok := s.lookup(string(runes[i:j])); ok {
				dag[i] = append(dag[i], j)
			}
		}
	}
	// 动态规划求最大概率路径
	logTotal := math.Log(s.total)
	type step struct {
		p   float64
		end int
	}
	route := make([]step, n+1)
	for i := n - 1; i >= 0; i-- {
		if len(dag[i]) == 0 {
			route[i] = step{math.Log(1) - logTotal + route[i+1].p, i + 1}
			continue
		}
		var best step
		for k, e := range dag[i] {
			f, ok := s.lookup(string(runes[i:e]))
			if !ok {
				f = 1
			}
			cand := step{math.Log(float64(f)) - logTotal + route[e].p, e}
			if k == 0 || !(best.p > cand.p) {
				best = cand
			}
		}
		route[i] = best
	}

	flush := func(buf []rune) {
		if len(buf) == 0 {
			return
		}
		if len(buf) == 1 {
			words = append(words, string(buf))
			return
		}
		w := string(buf)
		if _, ok := s.lookup(w); !ok {
			words = hmmCut(w, words)
			return
		}
		for _, r := range buf {
			words = append(words, string(r))
		}
	}

	left := -1
	for x := 0; x < n; {
		y := route[x].end
		if y-x == 1 {
			if left < 0 {
				left = x
			}
		} else {
			if left >= 0 {
				flush(runes[left:x])
				left = -1
			}
			words = append(words, string(runes[x:y]))
		}
		x = y
	}
	if left >= 0 {
		flush(runes[left:])
	}
	return words
}

// ---------- HMM ----------

const (
	stB = iota
	stE
	stM
	stS
	numStates
)

const minFloat = -3.14e100

type hmmModel struct {
	start [numStates]float64
	trans [numStates][numStates]float64
	emit  [numStates]map[rune]float64
}

var allowedPrev = [numStates][2]int{
	stB: {stE, stS},
	stE: {stB, stM},
	stM: {stM, stB},
	stS: {stS, stE},
}

func loadHMM() {
	hmm, hmmErr = parseHMM(hmmGz)
}

func parseHMM(gz []byte) (*hmmModel, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	var lines []string
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<16), 1<<22)
	for sc.Scan() {
		l := sc.Text()
		if strings.HasPrefix(l, "#") || strings.TrimSpace(l) == "" {
			continue
		}
		lines = append(lines, l)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(lines) != 1+numStates+numStates {
		return nil, fmt.Errorf("HMM 模型行数不对：%d", len(lines))
	}
	m := &hmmModel{}
	floats := func(l string) ([]float64, error) {
		var out []float64
		for _, f := range strings.Fields(l) {
			v, err := strconv.ParseFloat(f, 64)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	st, err := floats(lines[0])
	if err != nil || len(st) != numStates {
		return nil, fmt.Errorf("HMM 初始概率解析失败")
	}
	copy(m.start[:], st)
	for i := 0; i < numStates; i++ {
		row, err := floats(lines[1+i])
		if err != nil || len(row) != numStates {
			return nil, fmt.Errorf("HMM 转移概率解析失败")
		}
		copy(m.trans[i][:], row)
	}
	for i := 0; i < numStates; i++ {
		em := map[rune]float64{}
		for _, kv := range strings.Split(lines[1+numStates+i], ",") {
			k, v, ok := strings.Cut(kv, ":")
			if !ok {
				continue
			}
			p, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return nil, fmt.Errorf("HMM 发射概率解析失败")
			}
			r, _ := utf8.DecodeRuneInString(k)
			em[r] = p
		}
		m.emit[i] = em
	}
	return m, nil
}

func emitProb(state int, r rune) float64 {
	if p, ok := hmm.emit[state][r]; ok {
		return p
	}
	return minFloat
}

func viterbi(runes []rune) []int {
	order := [numStates]int{stB, stM, stE, stS}
	c := len(runes)
	v := make([][numStates]float64, c)
	prev := make([][numStates]int, c)
	for _, y := range order {
		v[0][y] = hmm.start[y] + emitProb(y, runes[0])
		prev[0][y] = -1
	}
	for t := 1; t < c; t++ {
		for _, y := range order {
			em := emitProb(y, runes[t])
			bestP, bestS := 0.0, -1
			for k, y0 := range allowedPrev[y] {
				p := v[t-1][y0] + hmm.trans[y0][y] + em
				if k == 0 || !(bestP > p) {
					bestP, bestS = p, y0
				}
			}
			v[t][y] = bestP
			prev[t][y] = bestS
		}
	}
	state := stE
	if !(v[c-1][stE] > v[c-1][stS]) {
		state = stS
	}
	path := make([]int, c)
	path[c-1] = state
	for t := c - 1; t > 0; t-- {
		state = prev[t][state]
		path[t-1] = state
	}
	return path
}

func hmmCutInternal(runes []rune, words []string) []string {
	path := viterbi(runes)
	begin, next := 0, 0
	for i, st := range path {
		switch st {
		case stB:
			begin = i
		case stE:
			words = append(words, string(runes[begin:i+1]))
			next = i + 1
		case stS:
			words = append(words, string(runes[i]))
			next = i + 1
		}
	}
	if next < len(runes) {
		words = append(words, string(runes[next:]))
	}
	return words
}

func hmmCut(sentence string, words []string) []string {
	splitMatches(reHan, sentence, func(block string, matched bool) {
		if block == "" {
			return
		}
		if matched {
			r := []rune(block)
			if len(r) > 1 {
				words = hmmCutInternal(r, words)
			} else {
				words = append(words, block)
			}
			return
		}
		splitMatches(reHMMSkip, block, func(x string, _ bool) {
			if x != "" {
				words = append(words, x)
			}
		})
	})
	return words
}
