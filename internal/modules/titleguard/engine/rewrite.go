package engine

import (
	"fmt"
	"strings"
)

// 整改方案生成。
//
// 第一段·程序：处理 Arbiter=程序 的违规，绝不碰标题主体里的一个字。
// 第二段·模型：剩下 Arbiter=LLM 的违规，模型对每处命中三选一，程序拼标题并校验。
// 两段的编辑用同一套坐标（原标题归一化后的下标），最后一次性拼出新标题。

// 保留哪个分类组是怎么定下来的
const (
	KeepAuthor   = "author"
	KeepTag      = "tag"
	KeepPriority = "priority"
	KeepRule     = "rule"
	KeepLLM      = "llm"
	KeepNone     = "none"
)

// KeepSourceLabel 是保留来源的中文说明
var KeepSourceLabel = map[string]string{
	KeepAuthor:   "按作者自己在标签区里的声明",
	KeepTag:      "按帖子挂的 TAG 推断",
	KeepPriority: "按社区既定的分类保留顺序",
	KeepRule:     "按互斥规则本身的规定",
	KeepLLM:      "按模型对作品的定性",
	KeepNone:     "未能确定",
}

// Judgement 是模型的答卷
type Judgement struct {
	// ① 定性结果（分类组名）
	Verdict       string `json:"verdict"`
	VerdictReason string `json:"verdictReason"`
	// ② 最终该挂哪些分类 TAG（分类组名）
	FinalTagGroups []string `json:"finalTagGroups"`
	// ③ 每一处命中怎么处理
	Decisions  []HitDecision `json:"decisions"`
	Confidence string        `json:"confidence"`
}

// ModelRejection：模型的答卷被打回了
type ModelRejection struct {
	TitleTried string
	Reason     string
	Remaining  []string
	TagsAfter  []string
}

// RewritePlan 是一份整改方案
type RewritePlan struct {
	OriginalTitle string
	NewTitle      string
	RemoveTagIDs  []string
	AddTagIDs     []string
	KeepGroup     string
	KeepSource    string
	AutoFixable   bool
	BlockedReason string
	Notes         []string
	// 还在等模型表态（不是转人工）
	AwaitingModel  bool
	ModelRejection *ModelRejection
}

// orderedSet 保持插入顺序的字符串集合
type orderedSet struct {
	keys []string
	has  map[string]bool
}

func (s *orderedSet) Add(k string) {
	if s.has == nil {
		s.has = map[string]bool{}
	}
	if !s.has[k] {
		s.has[k] = true
		s.keys = append(s.keys, k)
	}
}

func (s *orderedSet) Delete(k string) {
	if !s.has[k] {
		return
	}
	delete(s.has, k)
	for i, x := range s.keys {
		if x == k {
			s.keys = append(s.keys[:i:i], s.keys[i+1:]...)
			break
		}
	}
}

func (s *orderedSet) Has(k string) bool { return s.has[k] }

func (s *orderedSet) List() []string { return append([]string(nil), s.keys...) }

func tagOfGroup(forumTags []AppliedTag, group string) *AppliedTag {
	for i := range forumTags {
		if forumTags[i].Group == group {
			return &forumTags[i]
		}
	}
	return nil
}

func hasTagID(tags []AppliedTag, id string) bool {
	for _, t := range tags {
		if t.TagID == id {
			return true
		}
	}
	return false
}

// ApplyTagChanges 算出改完之后的 TAG
func ApplyTagChanges(tags []AppliedTag, remove, add []string, forumTags []AppliedTag) []AppliedTag {
	rm := map[string]bool{}
	for _, id := range remove {
		rm[id] = true
	}
	var out []AppliedTag
	for _, t := range tags {
		if !rm[t.TagID] {
			out = append(out, t)
		}
	}
	for _, id := range add {
		if hasTagID(out, id) {
			continue
		}
		for _, f := range forumTags {
			if f.TagID == id {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// ProgramStage 是第一段的结果
type ProgramStage struct {
	Edits        []SpanEdit
	Handled      map[*Match]bool
	RemoveTagIDs orderedSet
	AddTagIDs    orderedSet
	TagsAfter    []AppliedTag
	KeepGroup    string
	KeepSource   string
	Notes        []string
	Blocked      []string
}

// StageInput 是方案生成的输入
type StageInput struct {
	Detect    *DetectResult
	Tags      []AppliedTag
	ForumTags []AppliedTag
	Compiled  *CompiledConfig
	// 作者在自助面板上亲手选的分类，压过社区保留顺序
	AuthorChoice string
}

// PlanProgramStage 跑第一段
func PlanProgramStage(in StageInput) *ProgramStage {
	r := in.Detect
	cfg := in.Compiled.Raw
	segments := r.Segments
	declared := func(m *Match) bool { return DeclarationOf(m, segments) == DeclDeclared }

	st := &ProgramStage{Handled: map[*Match]bool{}, KeepSource: KeepNone}
	removed := map[*Match]bool{}

	setKeep := func(g, source string) {
		if st.KeepGroup == "" || (source == KeepAuthor && st.KeepSource != KeepAuthor) {
			st.KeepGroup = g
			st.KeepSource = source
		}
	}
	survivorOf := func(groups []string) (string, string) {
		if in.AuthorChoice != "" && containsStr(groups, in.AuthorChoice) {
			return in.AuthorChoice, KeepAuthor
		}
		return PickByPriority(groups, cfg), KeepPriority
	}
	dropToken := func(m *Match) {
		s, e := enclosingOrSelf(r, m)
		st.Edits = append(st.Edits, SpanEdit{Start: s, End: e})
		st.Handled[m] = true
		removed[m] = true
	}

	var program []*Violation
	for _, v := range r.Violations {
		if v.Arbiter == ArbiterProgram {
			program = append(program, v)
		}
	}

	// ---------- B 污染词（只处理明写在标签区里的）----------
	for _, v := range program {
		if v.Rule != RuleB {
			continue
		}
		for _, m := range v.Hits {
			if !declared(m) {
				continue
			}
			if m.Entry.ReplaceTo != "" {
				st.Edits = append(st.Edits, SpanEdit{Start: m.Start, End: m.End, Replacement: m.Entry.ReplaceTo})
				st.Handled[m] = true
				st.Notes = append(st.Notes, fmt.Sprintf("标签区的「%s」换成「%s」——这个词里带着别人的分类名，会污染那个词的搜索结果", m.Entry.Word, m.Entry.ReplaceTo))
			} else {
				dropToken(m)
				st.Notes = append(st.Notes, fmt.Sprintf("删掉标签区的「%s」", m.Entry.Word))
			}
			if m.Entry.Group != "" {
				setKeep(m.Entry.Group, KeepRule)
			}
		}
	}

	// ---------- W 标签区里自己打架 ----------
	for _, v := range program {
		if v.Rule != RuleW {
			continue
		}
		var settled []string
		for _, g := range v.Groups {
			for _, h := range v.Hits {
				if ClassifyingGroup(h) == g && declared(h) {
					settled = append(settled, g)
					break
				}
			}
		}
		survivor, source := survivorOf(settled)
		if survivor == "" {
			st.Blocked = append(st.Blocked, fmt.Sprintf("标签区里同时声明了 %s，这几类没配保留顺序，程序不替作者做主", strings.Join(settled, " / ")))
			continue
		}
		setKeep(survivor, source)
		for _, m := range v.Hits {
			if !declared(m) || ClassifyingGroup(m) == survivor {
				continue
			}
			dropToken(m)
		}
		st.Notes = append(st.Notes, fmt.Sprintf("标签区里 %s 互斥，按保留顺序留下「%s」", strings.Join(settled, " / "), survivor))
	}

	// ---------- G TAG × TAG ----------
	byGroupTag := map[string][]AppliedTag{}
	for _, t := range in.Tags {
		if t.Group != "" {
			byGroupTag[t.Group] = append(byGroupTag[t.Group], t)
		}
	}
	for _, v := range program {
		if v.Rule != RuleG {
			continue
		}
		survivor, source := survivorOf(v.Groups)
		if survivor == "" {
			st.Blocked = append(st.Blocked, fmt.Sprintf("帖子同时挂了 %s 这几个互斥 TAG，它们没配保留顺序，程序不替作者做主", strings.Join(v.Groups, " / ")))
			continue
		}
		setKeep(survivor, source)
		for _, g := range v.Groups {
			if g == survivor {
				continue
			}
			for _, t := range byGroupTag[g] {
				st.RemoveTagIDs.Add(t.TagID)
			}
		}
		st.Notes = append(st.Notes, fmt.Sprintf("TAG %s 互斥，按保留顺序留下「%s」", strings.Join(v.Groups, " / "), survivor))
		if cfg.MultiRouteGroup != "" {
			if mr := tagOfGroup(in.ForumTags, cfg.MultiRouteGroup); mr != nil && !hasTagID(in.Tags, mr.TagID) {
				st.AddTagIDs.Add(mr.TagID)
				st.Notes = append(st.Notes, fmt.Sprintf("补上「%s」TAG", mr.TagName))
			}
		}
	}

	// ---------- X TAG × 标签区里的关键字（标题赢，改 TAG）----------
	for _, v := range program {
		if v.Rule != RuleX {
			continue
		}
		wordGroup, tagGroup := v.Groups[0], v.Groups[1]
		surviving := false
		for _, m := range v.Hits {
			if declared(m) && ClassifyingGroup(m) == wordGroup && !removed[m] {
				surviving = true
				break
			}
		}
		var active []string
		for _, id := range v.TagIDs {
			if !st.RemoveTagIDs.Has(id) {
				active = append(active, id)
			}
		}
		if !surviving || len(active) == 0 {
			continue
		}
		for _, id := range active {
			st.RemoveTagIDs.Add(id)
		}
		setKeep(wordGroup, KeepAuthor)
		rep := tagOfGroup(in.ForumTags, wordGroup)
		if rep != nil && !hasTagID(in.Tags, rep.TagID) {
			st.AddTagIDs.Add(rep.TagID)
			st.Notes = append(st.Notes, fmt.Sprintf("标签区声明的是「%s」，把「%s」TAG 换成「%s」", wordGroup, tagGroup, rep.TagName))
		} else {
			n := fmt.Sprintf("标签区声明的是「%s」，摘掉冲突的「%s」TAG", wordGroup, tagGroup)
			if rep == nil {
				n += fmt.Sprintf("（本论坛没有「%s」TAG，只摘不补）", wordGroup)
			}
			st.Notes = append(st.Notes, n)
		}
	}

	// keepGroup 是唯一主分类，它已有的 TAG 不能被摘
	if st.KeepGroup != "" {
		for _, t := range in.Tags {
			if t.Group == st.KeepGroup {
				st.RemoveTagIDs.Delete(t.TagID)
			}
		}
	}

	// 补 TAG 前先看看会不会又撞上
	var keptGroups []string
	for _, t := range in.Tags {
		if t.Group != "" && !st.RemoveTagIDs.Has(t.TagID) {
			keptGroups = append(keptGroups, t.Group)
		}
	}
	for _, id := range st.AddTagIDs.List() {
		var cand *AppliedTag
		for i := range in.ForumTags {
			if in.ForumTags[i].TagID == id {
				cand = &in.ForumTags[i]
				break
			}
		}
		if cand == nil || cand.Group == "" {
			continue
		}
		for _, g := range keptGroups {
			if in.Compiled.TagGroupsClash(cand.Group, g) {
				st.AddTagIDs.Delete(id)
				st.Notes = append(st.Notes, fmt.Sprintf("本来想补「%s」TAG，但它和保留下来的「%s」互斥，作罢", cand.TagName, g))
				break
			}
		}
	}
	st.TagsAfter = ApplyTagChanges(in.Tags, st.RemoveTagIDs.List(), st.AddTagIDs.List(), in.ForumTags)
	return st
}

// TagPlanPreview 是「自动整改之后 TAG 会变成什么样」
type TagPlanPreview struct {
	After   []string
	Changes []string
}

// PreviewTagPlan 复用第一段算 TAG 方案，问模型之前要告诉它
func PreviewTagPlan(in StageInput) TagPlanPreview {
	in.AuthorChoice = ""
	st := PlanProgramStage(in)
	var p TagPlanPreview
	for _, t := range st.TagsAfter {
		p.After = append(p.After, t.TagName)
	}
	for _, id := range st.RemoveTagIDs.List() {
		for _, t := range in.Tags {
			if t.TagID == id {
				p.Changes = append(p.Changes, fmt.Sprintf("摘掉「%s」", t.TagName))
				break
			}
		}
	}
	for _, id := range st.AddTagIDs.List() {
		for _, t := range in.ForumTags {
			if t.TagID == id {
				p.Changes = append(p.Changes, fmt.Sprintf("补上「%s」", t.TagName))
				break
			}
		}
	}
	return p
}

// PendingHits：还在场、需要模型表态的命中（编号顺序的唯一来源）
func PendingHits(r *DetectResult, st *ProgramStage) []*Match {
	inPlay := map[*Match]bool{}
	for _, v := range r.Violations {
		if v.Arbiter != ArbiterLLM {
			continue
		}
		for _, h := range v.Hits {
			if !st.Handled[h] {
				inPlay[h] = true
			}
		}
	}
	var out []*Match
	for _, m := range r.Matches {
		if inPlay[m] {
			out = append(out, m)
		}
	}
	return out
}

type modelCheck struct {
	ok        bool
	reason    string
	remaining []string
}

func validateModelPlan(finalTitle string, finalTags, forumTags []AppliedTag, keptWords map[string]bool,
	verdict string, c *CompiledConfig, problems []string) modelCheck {
	if len(problems) > 0 {
		return modelCheck{reason: "处理指令本身有问题", remaining: problems}
	}
	if TrimJS(finalTitle) == "" {
		return modelCheck{reason: "改出来的标题是空的", remaining: []string{"标题不能删成空的"}}
	}
	if l := JSLen(finalTitle); l > 100 {
		return modelCheck{
			reason:    fmt.Sprintf("改出来的标题超长（%d > 100）", l),
			remaining: []string{fmt.Sprintf("Discord 帖子标题最多 100 个字符，现在是 %d 个", l)},
		}
	}
	if vt := tagOfGroup(forumTags, verdict); vt != nil {
		found := false
		for _, t := range finalTags {
			if t.Group == verdict {
				found = true
				break
			}
		}
		if !found {
			return modelCheck{
				reason:    "主分类与最终 TAG 不一致",
				remaining: []string{fmt.Sprintf("你把作品定性为「%s」，但最终 TAG 没有保留「%s」", verdict, vt.TagName)},
			}
		}
	}

	recheck := Detect(finalTitle, finalTags, c)
	var remaining []string
	for _, v := range recheck.Violations {
		if v.Arbiter == ArbiterProgram {
			remaining = append(remaining, v.Message+"——这条在标签区里，本来就该处理掉")
			continue
		}
		var offenders []string
		for _, h := range v.Hits {
			if DeclarationOf(h, recheck.Segments) == DeclDeclared {
				offenders = append(offenders, fmt.Sprintf("标签区里还留着「%s」", h.Entry.Word))
				continue
			}
			if ClassifyingGroup(h) == verdict {
				continue
			}
			if TierOf(h) == TierCore {
				offenders = append(offenders, fmt.Sprintf("正文里还留着本体词「%s」，可你把这篇定性成了「%s」"+
					"——这几个字只要在标题里，别人搜它就一定搜得到，不管它在句子里是什么成分，所以不能用「只是描述」放过；"+
					"觉得删了不通顺就用「替换」", h.Entry.Word, verdict))
				continue
			}
			if !keptWords[h.Entry.Word] {
				offenders = append(offenders, fmt.Sprintf("正文里的「%s」你一句话都没说，得表个态", h.Entry.Word))
			}
		}
		if len(offenders) > 0 {
			remaining = append(remaining, v.Message+"："+strings.Join(offenders, "；"))
		}
	}
	var groups []string
	for _, t := range finalTags {
		if t.Group != "" {
			groups = append(groups, t.Group)
		}
	}
	for i := 0; i < len(groups); i++ {
		for j := i + 1; j < len(groups); j++ {
			if c.TagGroupsClash(groups[i], groups[j]) {
				remaining = append(remaining, fmt.Sprintf("你定的 TAG 里「%s」和「%s」本身就互斥，只能留一个", groups[i], groups[j]))
			}
		}
	}
	if len(remaining) > 0 {
		return modelCheck{reason: "按你的方案改完之后还是不合规", remaining: remaining}
	}
	return modelCheck{ok: true}
}

// BuildPlanInput 是方案组装的输入
type BuildPlanInput struct {
	StageInput
	Judgement *Judgement
	// 论坛要求所有问题都交给模型时，程序只给参考方案，不先落任何改动
	ModelHandlesAll bool
}

// BuildPlan 组装整改方案
func BuildPlan(in BuildPlanInput) *RewritePlan {
	r := in.Detect
	orig := r.Normalized.Original
	stage := PlanProgramStage(in.StageInput)
	if in.ModelHandlesAll {
		stage = &ProgramStage{Handled: map[*Match]bool{}, TagsAfter: in.Tags, KeepSource: KeepNone}
	}
	var pending []*Match
	if in.ModelHandlesAll {
		pending = JudgeHitsOf(r)
	} else {
		pending = PendingHits(r, stage)
	}
	needsModel := in.ModelHandlesAll || len(pending) > 0

	plan := &RewritePlan{
		OriginalTitle: orig,
		KeepGroup:     stage.KeepGroup,
		KeepSource:    stage.KeepSource,
		Notes:         append([]string(nil), stage.Notes...),
	}

	if !needsModel {
		newTitle := TidyTitle(ApplySpanEdits(r, stage.Edits))
		finalTags := ApplyTagChanges(in.Tags, stage.RemoveTagIDs.List(), stage.AddTagIDs.List(), in.ForumTags)
		recheck := Detect(newTitle, finalTags, in.Compiled)
		blocked := append([]string(nil), stage.Blocked...)
		if len(recheck.Violations) > 0 {
			msgs := make([]string, len(recheck.Violations))
			for i, v := range recheck.Violations {
				msgs[i] = v.Message
			}
			blocked = append(blocked, "整改方案二次校验未通过："+strings.Join(msgs, "；"))
		}
		plan.NewTitle = newTitle
		plan.RemoveTagIDs = stage.RemoveTagIDs.List()
		plan.AddTagIDs = stage.AddTagIDs.List()
		plan.BlockedReason = strings.Join(blocked, "；")
		plan.AutoFixable = plan.BlockedReason == ""
		return plan
	}

	if in.Judgement == nil {
		plan.NewTitle = orig
		plan.AwaitingModel = true
		return plan
	}
	j := in.Judgement
	applied := ApplyDecisions(r, pending, j.Decisions, in.Compiled.Raw)
	allEdits := append(append([]SpanEdit(nil), stage.Edits...), applied.Edits...)
	finalTitle := TidyTitle(ApplySpanEdits(r, allEdits))

	wanted := resolveModelTags(j.FinalTagGroups, in.Tags, in.ForumTags)
	var removeIDs, addIDs []string
	for _, t := range in.Tags {
		if !hasTagID(wanted, t.TagID) {
			removeIDs = append(removeIDs, t.TagID)
		}
	}
	for _, w := range wanted {
		if !hasTagID(in.Tags, w.TagID) {
			addIDs = append(addIDs, w.TagID)
		}
	}
	problems := append([]string(nil), applied.Problems...)
	var missing []string
	for _, g := range j.FinalTagGroups {
		if tagOfGroup(in.ForumTags, g) == nil {
			missing = append(missing, g)
		}
	}
	if len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("本论坛没有 %s 这些 TAG，换一个能挂的", strings.Join(missing, " / ")))
	}
	kept := map[string]bool{}
	for _, m := range applied.Kept {
		kept[m.Entry.Word] = true
	}
	check := validateModelPlan(finalTitle, wanted, in.ForumTags, kept, j.Verdict, in.Compiled, problems)
	if !check.ok {
		var after []string
		for _, t := range wanted {
			after = append(after, t.TagName)
		}
		plan.NewTitle = orig
		plan.ModelRejection = &ModelRejection{TitleTried: finalTitle, Reason: check.reason, Remaining: check.remaining, TagsAfter: after}
		return plan
	}

	plan.Notes = append(plan.Notes, fmt.Sprintf("模型把这篇定性为「%s」：%s", j.Verdict, j.VerdictReason))
	for _, d := range j.Decisions {
		if d.Hit < 1 || d.Hit > len(pending) {
			continue
		}
		m := pending[d.Hit-1]
		switch d.Action {
		case ActKeep:
			plan.Notes = append(plan.Notes, fmt.Sprintf("正文里的「%s」不算分类声明，留着：%s", m.Entry.Word, d.Why))
		case ActReplace:
			plan.Notes = append(plan.Notes, fmt.Sprintf("「%s」换成「%s」：%s", m.Entry.Word, d.ReplaceWith, d.Why))
		default:
			plan.Notes = append(plan.Notes, fmt.Sprintf("删掉「%s」所在的那一小块：%s", m.Entry.Word, d.Why))
		}
	}
	plan.NewTitle = finalTitle
	plan.RemoveTagIDs = removeIDs
	plan.AddTagIDs = addIDs
	if j.Verdict != "" {
		plan.KeepGroup = j.Verdict
		plan.KeepSource = KeepLLM
	}
	plan.BlockedReason = strings.Join(stage.Blocked, "；")
	plan.AutoFixable = plan.BlockedReason == ""
	return plan
}

func resolveModelTags(groups []string, current, forumTags []AppliedTag) []AppliedTag {
	var out []AppliedTag
	for _, t := range current {
		if t.Group == "" {
			out = append(out, t)
		}
	}
	for _, g := range groups {
		if f := tagOfGroup(forumTags, g); f != nil && !hasTagID(out, f.TagID) {
			out = append(out, *f)
		}
	}
	return out
}

// TitleValidation 是人手敲进来的标题的校验结果
type TitleValidation struct {
	OK        bool
	Reason    string
	Remaining []string
}

// ValidateNewTitle 校验作者手敲的候选标题：只许删字、重跑检测不得违规、长度合规
func ValidateNewTitle(originalTitle, candidate string, tags []AppliedTag, c *CompiledConfig, allowAddition bool) TitleValidation {
	trimmed := TrimJS(candidate)
	if trimmed == "" {
		return TitleValidation{Reason: "新标题为空"}
	}
	if l := JSLen(trimmed); l > 100 {
		return TitleValidation{Reason: fmt.Sprintf("新标题超长（%d > 100）", l)}
	}
	if !allowAddition && !IsDeletionOnly(originalTitle, trimmed) {
		return TitleValidation{Reason: "新标题包含原标题里没有的内容（只允许删字）"}
	}
	recheck := Detect(trimmed, tags, c)
	if len(recheck.Violations) > 0 {
		codes := make([]string, len(recheck.Violations))
		msgs := make([]string, len(recheck.Violations))
		for i, v := range recheck.Violations {
			codes[i] = v.Rule
			msgs[i] = v.Message
		}
		return TitleValidation{Reason: "改后仍然违规：" + strings.Join(codes, " / "), Remaining: msgs}
	}
	return TitleValidation{OK: true}
}

// DictHasWord 词表里有没有这个词（归一化后比）
func DictHasWord(cfg *GuardConfig, word string) bool {
	want := NormText(word)
	for _, e := range cfg.Dict {
		if NormText(e.Word) == want {
			return true
		}
	}
	return false
}
