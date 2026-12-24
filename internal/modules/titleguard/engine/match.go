package engine

import (
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/wordseg"
)

// 段内词典匹配。
//  1. 逐段独立匹配，物理上不可能跨段误匹配。
//  2. 用「最大覆盖」而不是「最左最长」挑选最终切分。
//  3. 主体段的命中还要过一道中文分词闸：起止必须落在词边界上。

// 分类词典里的行话灌进分词器时的词频
const jargonFrequency = 50

// 「补词」的词频
const addFrequency = 500

// 「拆词」的词频
const splitFrequency = 0

// 分词器实例缓存上限
const maxCachedOracles = 4

// BoundaryOracle 判定词边界。不可用时 Boundaries 返回 nil，调用方放行全部命中。
type BoundaryOracle struct {
	seg *wordseg.Segmenter
}

// Available 表示分词器是否真的加载起来了
func (b *BoundaryOracle) Available() bool { return b != nil && b.seg != nil }

// Boundaries 返回词边界的 rune 下标集合（含 0 和末尾）
func (b *BoundaryOracle) Boundaries(text string) map[int]bool {
	if !b.Available() {
		return nil
	}
	return b.seg.Boundaries(text)
}

// Cut 把一段文字切开给人看（调试用）；不可用时返回 nil
func (b *BoundaryOracle) Cut(text string) []string {
	if !b.Available() {
		return nil
	}
	return b.seg.Cut(text)
}

var (
	oracleMu    sync.Mutex
	oracleCache = map[string]*BoundaryOracle{}
	oracleOrder []string
	loadWarned  bool
)

// GetBoundaryOracle 按一份词表建一个边界判定器，同一份词表复用同一个实例。
func GetBoundaryOracle(jargon []string, tuning []SegmenterWord) *BoundaryOracle {
	uniq := map[string]bool{}
	var words []string
	for _, w := range jargon {
		w = strings.TrimSpace(w)
		if w != "" && !uniq[w] {
			uniq[w] = true
			words = append(words, w)
		}
	}
	sort.Strings(words)
	var user []wordseg.UserWord
	var key strings.Builder
	for _, w := range words {
		user = append(user, wordseg.UserWord{Word: w, Freq: jargonFrequency})
	}
	// 手工配的排在后面：同一个词重复出现时后来者覆盖前者
	for _, t := range tuning {
		w := strings.TrimSpace(t.Word)
		if w == "" {
			continue
		}
		f := addFrequency
		if t.Action == SegSplit {
			f = splitFrequency
		}
		user = append(user, wordseg.UserWord{Word: w, Freq: f})
	}
	for _, u := range user {
		key.WriteString(u.Word + " " + strconv.Itoa(u.Freq) + "\n")
	}
	k := key.String()

	oracleMu.Lock()
	defer oracleMu.Unlock()
	if o, ok := oracleCache[k]; ok {
		return o
	}
	seg, err := wordseg.New(user)
	o := &BoundaryOracle{seg: seg}
	if err != nil {
		o.seg = nil
		if !loadWarned {
			loadWarned = true
			slog.Warn("标题规范：中文分词器加载失败，主体段的词边界检查已关闭", "err", err)
		}
	}
	if len(oracleOrder) >= maxCachedOracles {
		delete(oracleCache, oracleOrder[0])
		oracleOrder = oracleOrder[1:]
	}
	oracleCache[k] = o
	oracleOrder = append(oracleOrder, k)
	return o
}

// CompiledDict 是编译好的词典
type CompiledDict struct {
	byFirst  map[rune][]*DictEntry
	byWord   map[string]*DictEntry
	Boundary *BoundaryOracle
}

// CompileDict 编译词典。黑名单词不灌进分词器。
func CompileDict(entries []DictEntry, segWords []SegmenterWord) *CompiledDict {
	d := &CompiledDict{byFirst: map[rune][]*DictEntry{}, byWord: map[string]*DictEntry{}}
	var jargon []string
	for i := range entries {
		e := &entries[i]
		if e.Word == "" {
			continue
		}
		d.byWord[e.Word] = e
		head := []rune(e.Word)[0]
		d.byFirst[head] = append(d.byFirst[head], e)
		if e.Kind != KindBlack {
			jargon = append(jargon, e.Word)
		}
	}
	for _, b := range d.byFirst {
		sort.SliceStable(b, func(i, j int) bool { return len([]rune(b[i].Word)) > len([]rune(b[j].Word)) })
	}
	d.Boundary = GetBoundaryOracle(jargon, segWords)
	return d
}

func inScope(e *DictEntry, kind string) bool {
	switch e.Scope {
	case ScopeMarker:
		return kind == SegMarker
	case ScopeBody:
		return kind == SegBody
	}
	return true
}

type rawHit struct {
	entry      *DictEntry
	start, end int
}

func collectHits(text []rune, d *CompiledDict, kind string) []rawHit {
	var hits []rawHit
	var bounds map[int]bool
	if kind == SegBody {
		bounds = d.Boundary.Boundaries(string(text))
	}
	for i := range text {
		for _, e := range d.byFirst[text[i]] {
			w := []rune(e.Word)
			end := i + len(w)
			if end > len(text) || string(text[i:end]) != e.Word {
				continue
			}
			if !inScope(e, kind) {
				continue
			}
			if e.AsciiBoundary {
				if i > 0 && isASCIIWordChar(text[i-1]) {
					continue
				}
				if end < len(text) && isASCIIWordChar(text[end]) {
					continue
				}
			}
			if bounds != nil && !(bounds[i] && bounds[end]) {
				continue
			}
			hits = append(hits, rawHit{e, i, end})
		}
	}
	return hits
}

// pickMaxCoverage 挑出覆盖字符数最多的一组互不重叠的命中；覆盖相同时取条数更少的。
func pickMaxCoverage(hits []rawHit, length int) []rawHit {
	if len(hits) == 0 {
		return nil
	}
	endingAt := map[int][]int{}
	for i, h := range hits {
		endingAt[h.end] = append(endingAt[h.end], i)
	}
	coverage := make([]int, length+1)
	count := make([]int, length+1)
	from := make([]int, length+1)
	from[0] = -1
	for i := 1; i <= length; i++ {
		coverage[i] = coverage[i-1]
		count[i] = count[i-1]
		from[i] = -1
		for _, hi := range endingAt[i] {
			h := hits[hi]
			cov := coverage[h.start] + (h.end - h.start)
			cnt := count[h.start] + 1
			if cov > coverage[i] || (cov == coverage[i] && cnt < count[i]) {
				coverage[i] = cov
				count[i] = cnt
				from[i] = hi
			}
		}
	}
	var chosen []rawHit
	for i := length; i > 0; {
		if hi := from[i]; hi >= 0 {
			chosen = append(chosen, hits[hi])
			i = hits[hi].start
		} else {
			i--
		}
	}
	for l, r := 0, len(chosen)-1; l < r; l, r = l+1, r-1 {
		chosen[l], chosen[r] = chosen[r], chosen[l]
	}
	return chosen
}

// Candidate 是一个候选命中及其去留（调试用）
type Candidate struct {
	Word         string
	Kind         string
	Group        string
	Start, End   int
	SegmentIndex int
	SegmentKind  string
	Chosen       bool
	SupersededBy string
}

// MatchSegments 对切好的段跑匹配，返回最终采纳的命中（全串坐标）和全部候选。
func MatchSegments(segments []Segment, d *CompiledDict) ([]*Match, []Candidate) {
	var matches []*Match
	var cands []Candidate
	for si, seg := range segments {
		text := []rune(seg.Text)
		hits := collectHits(text, d, seg.Kind)
		chosen := pickMaxCoverage(hits, len(text))
		isChosen := map[rawHit]bool{}
		for _, h := range chosen {
			isChosen[h] = true
			matches = append(matches, &Match{
				Entry: h.entry, Start: seg.Start + h.start, End: seg.Start + h.end,
				SegmentIndex: si, SegmentKind: seg.Kind,
			})
		}
		for _, h := range hits {
			c := Candidate{
				Word: h.entry.Word, Kind: h.entry.Kind, Group: h.entry.Group,
				Start: seg.Start + h.start, End: seg.Start + h.end,
				SegmentIndex: si, SegmentKind: seg.Kind, Chosen: isChosen[h],
			}
			if !c.Chosen {
				for _, x := range chosen {
					if x.start <= h.start && x.end >= h.end {
						c.SupersededBy = x.entry.Word
						break
					}
				}
				if c.SupersededBy == "" {
					for _, x := range chosen {
						if x.start < h.end && x.end > h.start {
							c.SupersededBy = x.entry.Word
							break
						}
					}
				}
			}
			cands = append(cands, c)
		}
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].Start < matches[j].Start })
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Start != cands[j].Start {
			return cands[i].Start < cands[j].Start
		}
		return cands[i].End-cands[i].Start > cands[j].End-cands[j].Start
	})
	return matches, cands
}

// IsWholeDictWord：一整段文字是否恰好等于某个非白名单词典词
func (d *CompiledDict) IsWholeDictWord(text string) bool {
	e := d.byWord[text]
	return e != nil && e.Kind != KindWhite
}
