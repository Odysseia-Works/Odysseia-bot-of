package engine

import (
	"fmt"
	"math"
	"strings"
)

// 规则判定。纯函数：标题 + TAG + 配置 → 违规清单。
//
// 归谁管只看一件事：这个冲突靠哪些命中才成立。
//   全靠明写标签区里的词就能成立  → 程序，按保留顺序直接改。
//   非得搭上标题主体里的词才成立  → LLM。程序在主体里一概不下结论。
// 词档（本体 / 关联）不参与路由，只在送进模型之后起作用。

// CompiledConfig 是预编译的配置
type CompiledConfig struct {
	Dict *CompiledDict
	// TAG 维度：分类组 → 它所属的每一个互斥集合的下标
	tagGroupToSet map[string][]int
	// 关键字维度：同上
	wordGroupToSet map[string][]int
	// 交叉互斥：TAG 分类组 → 不许出现的关键字分类组（保持配置顺序）
	crossByTag map[string][]string
	Raw        *GuardConfig
}

// Compile 预编译一次配置
func Compile(cfg *GuardConfig) *CompiledConfig {
	c := &CompiledConfig{
		Dict:           CompileDict(cfg.Dict, cfg.SegmenterWords),
		tagGroupToSet:  map[string][]int{},
		wordGroupToSet: map[string][]int{},
		crossByTag:     map[string][]string{},
		Raw:            cfg,
	}
	// 一个分类组可以同时属于好几个互斥集合（纯爱/NTR 和 纯爱/NTL）
	for idx, set := range cfg.ExclusiveSets {
		target := c.wordGroupToSet
		if set.Dimension == DimTag {
			target = c.tagGroupToSet
		}
		for _, g := range set.Groups {
			if !containsInt(target[g], idx) {
				target[g] = append(target[g], idx)
			}
		}
	}
	for _, x := range cfg.CrossExclusions {
		if !containsStr(c.crossByTag[x.TagGroup], x.WordGroup) {
			c.crossByTag[x.TagGroup] = append(c.crossByTag[x.TagGroup], x.WordGroup)
		}
	}
	return c
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func containsStr(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// TagGroupsClash：两个分类组在 TAG 维度上是不是互斥
func (c *CompiledConfig) TagGroupsClash(a, b string) bool {
	if a == b {
		return false
	}
	for _, i := range c.tagGroupToSet[a] {
		if containsInt(c.tagGroupToSet[b], i) {
			return true
		}
	}
	return false
}

// PickByPriority 多个分类组里挑优先级最高的。全部并列且都是 0 时返回空（交给人工）。
func PickByPriority(groups []string, cfg *GuardConfig) string {
	if len(groups) == 0 {
		return ""
	}
	if len(groups) == 1 {
		return groups[0]
	}
	best := ""
	bestScore := math.Inf(-1)
	tied := false
	for _, g := range groups {
		score := float64(cfg.GroupPriority[g])
		if score > bestScore {
			best, bestScore, tied = g, score, false
		} else if score == bestScore {
			tied = true
		}
	}
	if tied && bestScore == 0 {
		return ""
	}
	return best
}

// DeclarationOf：这处命中算不算「作者在盖章」
func DeclarationOf(m *Match, segments []Segment) string {
	if m.SegmentKind == SegMarker && m.SegmentIndex < len(segments) && segments[m.SegmentIndex].Confident {
		return DeclDeclared
	}
	return DeclPending
}

// TierOf：词典里没标的一律按「关联」算
func TierOf(m *Match) string {
	if m.Entry.Tier == TierCore {
		return TierCore
	}
	return TierRelated
}

// ClassifyingGroup：参与互斥判定的命中所属分类组；不参与时为空
func ClassifyingGroup(m *Match) string {
	if m.Entry.Kind == KindWhite || m.Entry.Kind == KindNeutral {
		return ""
	}
	return m.Entry.Group
}

// JudgeHitsOf：要拿去问模型的那些命中（强制模型复核时用）
func JudgeHitsOf(r *DetectResult) []*Match {
	var out []*Match
	for _, m := range r.Matches {
		if ClassifyingGroup(m) != "" {
			out = append(out, m)
		}
	}
	return out
}

// orderedGroups 是保持插入顺序的「分类组 → 命中」表
type orderedGroups struct {
	keys []string
	m    map[string][]*Match
}

func (o *orderedGroups) add(g string, m *Match) {
	if o.m == nil {
		o.m = map[string][]*Match{}
	}
	if _, ok := o.m[g]; !ok {
		o.keys = append(o.keys, g)
	}
	o.m[g] = append(o.m[g], m)
}

func whereOf(hits []*Match, segments []Segment) string {
	var kinds []string
	for _, h := range hits {
		k := "正文"
		if DeclarationOf(h, segments) == DeclDeclared {
			k = "标签区"
		}
		if !containsStr(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	return strings.Join(kinds, "和")
}

// Detect 检测一个帖子的标题与 TAG
func Detect(title string, tags []AppliedTag, c *CompiledConfig) *DetectResult {
	n := Normalize(title)
	segments := SegmentText(n.Text, c.Dict.IsWholeDictWord)
	matches, _ := MatchSegments(segments, c.Dict)
	var violations []*Violation
	declared := func(m *Match) bool { return DeclarationOf(m, segments) == DeclDeclared }

	// ---------- B 污染词 ----------
	for _, m := range matches {
		if m.Entry.Kind != KindBlack {
			continue
		}
		msg := fmt.Sprintf("标题含污染词「%s」", m.Entry.Word)
		if m.Entry.ReplaceTo != "" {
			msg += fmt.Sprintf("，应改为「%s」", m.Entry.ReplaceTo)
		} else {
			msg += "，应删除"
		}
		arb := ArbiterProgram
		if !declared(m) {
			msg += "（在正文里，待定性）"
			arb = ArbiterLLM
		}
		var groups []string
		if m.Entry.Group != "" {
			groups = []string{m.Entry.Group}
		}
		violations = append(violations, &Violation{Rule: RuleB, Message: msg, Hits: []*Match{m}, Groups: groups, Arbiter: arb})
	}

	// ---------- W 关键字 × 关键字（算整条标题，不分段）----------
	var setKeys []int
	buckets := map[int]*orderedGroups{}
	for _, m := range matches {
		g := ClassifyingGroup(m)
		if g == "" {
			continue
		}
		for _, si := range c.wordGroupToSet[g] {
			b, ok := buckets[si]
			if !ok {
				b = &orderedGroups{}
				buckets[si] = b
				setKeys = append(setKeys, si)
			}
			b.add(g, m)
		}
	}
	for _, si := range setKeys {
		byGroup := buckets[si]
		if len(byGroup.keys) < 2 {
			continue
		}
		groups := append([]string(nil), byGroup.keys...)
		var hits []*Match
		for _, g := range groups {
			hits = append(hits, byGroup.m[g]...)
		}
		var settled []string
		for _, g := range groups {
			for _, h := range byGroup.m[g] {
				if declared(h) {
					settled = append(settled, g)
					break
				}
			}
		}
		if len(settled) >= 2 {
			var zones []string
			for _, h := range hits {
				if declared(h) {
					z := segments[h.SegmentIndex].Text
					if !containsStr(zones, z) {
						zones = append(zones, z)
					}
				}
			}
			var msg string
			if len(zones) > 1 {
				msg = fmt.Sprintf("标题的标签区里同时声明了互斥分类：%s（分别位于「%s」）",
					strings.Join(settled, " / "), strings.Join(zones, "」和「"))
			} else {
				msg = fmt.Sprintf("标记段「%s」里同时声明了互斥分类：%s", zones[0], strings.Join(settled, " / "))
			}
			violations = append(violations, &Violation{Rule: RuleW, Message: msg, Hits: hits, Groups: groups, Arbiter: ArbiterProgram})
			continue
		}
		parts := make([]string, len(groups))
		for i, g := range groups {
			parts[i] = fmt.Sprintf("%s（%s）", g, whereOf(byGroup.m[g], segments))
		}
		violations = append(violations, &Violation{
			Rule: RuleW, Message: "标题里同时出现互斥分类：" + strings.Join(parts, " / "),
			Hits: hits, Groups: groups, Arbiter: ArbiterLLM,
		})
	}

	// ---------- G TAG × TAG ----------
	var tagGroupKeys []string
	byTagGroup := map[string][]AppliedTag{}
	for _, t := range tags {
		if t.Group == "" {
			continue
		}
		if _, ok := byTagGroup[t.Group]; !ok {
			tagGroupKeys = append(tagGroupKeys, t.Group)
		}
		byTagGroup[t.Group] = append(byTagGroup[t.Group], t)
	}
	var tagSetKeys []int
	tagSetBuckets := map[int][]string{}
	for _, g := range tagGroupKeys {
		for _, si := range c.tagGroupToSet[g] {
			if _, ok := tagSetBuckets[si]; !ok {
				tagSetKeys = append(tagSetKeys, si)
			}
			if !containsStr(tagSetBuckets[si], g) {
				tagSetBuckets[si] = append(tagSetBuckets[si], g)
			}
		}
	}
	for _, si := range tagSetKeys {
		groups := tagSetBuckets[si]
		if len(groups) < 2 {
			continue
		}
		var ids []string
		for _, g := range groups {
			for _, t := range byTagGroup[g] {
				ids = append(ids, t.TagID)
			}
		}
		violations = append(violations, &Violation{
			Rule: RuleG, Message: "帖子同时挂了互斥的 TAG：" + strings.Join(groups, " / "),
			Groups: append([]string(nil), groups...), TagIDs: ids, Arbiter: ArbiterProgram,
		})
	}

	// ---------- X TAG × 关键字 ----------
	for _, tagGroup := range tagGroupKeys {
		for _, wordGroup := range c.crossByTag[tagGroup] {
			var hits []*Match
			anyDeclared := false
			for _, m := range matches {
				if ClassifyingGroup(m) == wordGroup {
					hits = append(hits, m)
					if declared(m) {
						anyDeclared = true
					}
				}
			}
			if len(hits) == 0 {
				continue
			}
			var ids []string
			for _, t := range byTagGroup[tagGroup] {
				ids = append(ids, t.TagID)
			}
			v := &Violation{Rule: RuleX, Hits: hits, Groups: []string{wordGroup, tagGroup}, TagIDs: ids}
			if anyDeclared {
				v.Message = fmt.Sprintf("标题的标签区声明了「%s」，帖子却挂着「%s」TAG", wordGroup, tagGroup)
				v.Arbiter = ArbiterProgram
			} else {
				v.Message = fmt.Sprintf("标题正文提到「%s」，帖子却挂着「%s」TAG（待定性）", wordGroup, tagGroup)
				v.Arbiter = ArbiterLLM
			}
			violations = append(violations, v)
		}
	}

	needs := false
	for _, v := range violations {
		if v.Arbiter == ArbiterLLM {
			needs = true
		}
	}
	return &DetectResult{Normalized: n, Segments: segments, Matches: matches, Violations: violations, NeedsLLM: needs}
}
