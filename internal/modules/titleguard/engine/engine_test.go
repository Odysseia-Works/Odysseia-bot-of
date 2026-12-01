package engine

import (
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// 引擎层回归测试。
// 词典只是测试数据；互斥关系照社区现行规则抄。

var asciiWord = regexp.MustCompile(`^[a-zA-Z0-9]+$`)

func word(w, kind, group string, opts ...func(*DictEntry)) DictEntry {
	e := DictEntry{
		Word: strings.ToLower(w), Kind: kind, Group: group, Tier: TierRelated,
		Scope: ScopeAll, AsciiBoundary: asciiWord.MatchString(w),
	}
	for _, o := range opts {
		o(&e)
	}
	return e
}

func core(w, group string) DictEntry {
	return word(w, KindClassify, group, func(e *DictEntry) { e.Tier = TierCore })
}

func replaceTo(t string) func(*DictEntry) { return func(e *DictEntry) { e.ReplaceTo = t } }

func testConfig() *GuardConfig {
	return &GuardConfig{
		Dict: []DictEntry{
			core("纯爱", "纯爱"),
			word("纯爱向", KindClassify, "纯爱"),
			word("真爱", KindClassify, "纯爱"),
			word("1v1", KindClassify, "纯爱"),
			core("NTR", "NTR"),
			word("NTRS", KindClassify, "NTR"),
			word("牛头人", KindClassify, "NTR"),
			word("绿帽", KindClassify, "NTR"),
			word("出轨", KindClassify, "NTR"),
			word("苦主", KindClassify, "NTR"),
			word("逆NTR", KindClassify, "NTR"),
			core("NTL", "NTL"),
			word("黄毛", KindClassify, "NTL"),
			core("百合", "百合"),
			word("GL", KindClassify, "百合"),
			word("女同", KindClassify, "百合"),
			core("百破", "百破"),
			core("百合破坏", "百破"),
			word("纯爱牛", KindBlack, "NTR", replaceTo("NTR")),
			word("真爱牛", KindBlack, "NTR", replaceTo("NTR")),
			word("纯爱NTR", KindBlack, "NTR", replaceTo("NTR")),
			word("纯爱战士", KindWhite, ""),
			word("拉拉队", KindWhite, ""),
			word("多路线", KindNeutral, ""),
		},
		ExclusiveSets: []ExclusiveSet{
			{Dimension: DimTag, Groups: []string{"纯爱", "NTR", "NTL"}},
			{Dimension: DimWord, Groups: []string{"纯爱", "NTR"}},
			{Dimension: DimWord, Groups: []string{"纯爱", "NTL"}},
		},
		CrossExclusions: []CrossExclusion{
			{TagGroup: "纯爱", WordGroup: "NTR"},
			{TagGroup: "纯爱", WordGroup: "NTL"},
			{TagGroup: "NTR", WordGroup: "纯爱"},
			{TagGroup: "NTL", WordGroup: "纯爱"},
			{TagGroup: "百合", WordGroup: "百破"},
		},
		GroupPriority: map[string]int{"NTR": 40, "NTL": 20, "纯爱": 10},
		SegmenterWords: []SegmenterWord{
			{Word: "牛逼", Action: SegAdd},
			{Word: "戴绿帽", Action: SegSplit},
		},
		MultiRouteGroup: "多路线",
	}
}

var engCompiled = Compile(testConfig())

func tg(name, group string) AppliedTag {
	return AppliedTag{TagID: "tag_" + name, TagName: name, Group: group}
}

func run(title string, tags ...AppliedTag) *DetectResult { return Detect(title, tags, engCompiled) }

func rules(title string, tags ...AppliedTag) []string {
	set := map[string]bool{}
	for _, v := range run(title, tags...).Violations {
		set[v.Rule] = true
	}
	out := []string{}
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func words(r *DetectResult) []string {
	var out []string
	for _, m := range r.Matches {
		out = append(out, m.Entry.Word)
	}
	return out
}

func hasWord(r *DetectResult, w string) bool {
	for _, m := range r.Matches {
		if m.Entry.Word == w {
			return true
		}
	}
	return false
}

func findRule(r *DetectResult, rule string) *Violation {
	for _, v := range r.Violations {
		if v.Rule == rule {
			return v
		}
	}
	return nil
}

func sortedCopy(xs []string) []string {
	c := append([]string(nil), xs...)
	sort.Strings(c)
	return c
}

func eq(t *testing.T, got, want any, msg ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s 得到 %#v，想要 %#v", strings.Join(msg, " "), got, want)
	}
}

func markers(segs []Segment) []Segment {
	var out []Segment
	for _, s := range segs {
		if s.Kind == SegMarker {
			out = append(out, s)
		}
	}
	return out
}

// ---------- 归一化 ----------

func TestNormalizeFullwidth(t *testing.T) {
	eq(t, NormText("【ＮＴＲ】"), "【ntr】")
}

func TestNormalizeDecorative(t *testing.T) {
	eq(t, NormText("纯★爱"), "纯爱")
	eq(t, rules("【纯★爱 NTR】某某"), []string{"W"})
}

func TestNormalizeMapping(t *testing.T) {
	n := Normalize("【ＮＴＲ】故事")
	eq(t, string(n.orig[n.SrcStart[1]:n.SrcEnd[3]]), "ＮＴＲ")
}

// ---------- 结构切分 ----------

func TestSegmentBracket(t *testing.T) {
	segs := SegmentText(Normalize("【ntr 长篇】某某的故事").Text, nil)
	eq(t, segs[0].Kind, SegMarker)
	eq(t, segs[0].Text, "ntr 长篇")
	eq(t, segs[1].Kind, SegBody)
}

func TestSegmentBookTitleNotMarker(t *testing.T) {
	segs := SegmentText(Normalize("《真正的橘子味世界不允许百合破坏的存在！》").Text, nil)
	eq(t, len(segs), 1)
	eq(t, segs[0].Kind, SegBody)
}

func TestSegmentQuoteNotMarker(t *testing.T) {
	for _, s := range SegmentText(Normalize("「百合」的日常").Text, nil) {
		eq(t, s.Kind, SegBody)
	}
}

func TestSegmentUnclosed(t *testing.T) {
	m := markers(SegmentText(Normalize("【ntr 某某的故事").Text, nil))
	if len(m) == 0 {
		t.Fatal("应有标记段")
	}
	eq(t, m[0].WellFormed, false)
}

func TestSegmentLeadingWholeWord(t *testing.T) {
	segs := SegmentText(Normalize("NTR | 某某的故事").Text, engCompiled.Dict.IsWholeDictWord)
	eq(t, segs[0].Kind, SegMarker)
	eq(t, segs[0].Text, "ntr")
}

func TestSegmentOutermost(t *testing.T) {
	title := "【摇滚主唱/前任文学/狗(形容词)/不洁/内含abo 伪骨 ntr(？)/音乐播放器】好的前任就应该像是死了一样，前任草草你呀"
	m := markers(SegmentText(Normalize(title).Text, nil))
	eq(t, len(m), 1)
	eq(t, m[0].Position, PosPrefix)
	if !strings.Contains(m[0].Text, "ntr(?)") {
		t.Errorf("标记段应含 ntr(?)：%s", m[0].Text)
	}
	var toks []string
	for _, tk := range TokenizeMarker(m[0]) {
		toks = append(toks, tk.Text)
	}
	if !containsStr(toks, "狗(形容词)") || !containsStr(toks, "ntr(?)") {
		t.Errorf("嵌套括号不应拆开：%v", toks)
	}
}

func TestSegmentPipeZone(t *testing.T) {
	title := "【牛头人杯】|手枪卡/纯爱战神/NTR|身为ntr本子男主的我，在高维善意存在的帮助下将女主夺回"
	segs := SegmentText(Normalize(title).Text, engCompiled.Dict.IsWholeDictWord)
	m := markers(segs)
	eq(t, len(m), 2)
	eq(t, m[1].Text, "手枪卡/纯爱战神/ntr")
	eq(t, m[1].Confident, true)
	var bodies []Segment
	for _, s := range segs {
		if s.Kind == SegBody {
			bodies = append(bodies, s)
		}
	}
	eq(t, len(bodies), 1)
	if !strings.HasPrefix(bodies[0].Text, "身为") {
		t.Errorf("主体应以「身为」开头：%s", bodies[0].Text)
	}
}

func TestSegmentSlashWithoutAnchor(t *testing.T) {
	for _, s := range SegmentText(Normalize("他不是纯爱战神/而是ntr之王").Text, engCompiled.Dict.IsWholeDictWord) {
		eq(t, s.Kind, SegBody)
	}
}

func TestSegmentSinglePipe(t *testing.T) {
	segs := SegmentText(Normalize("NTR | 某某的故事").Text, engCompiled.Dict.IsWholeDictWord)
	eq(t, segs[0].Kind, SegMarker)
	eq(t, segs[1].Kind, SegBody)
	eq(t, strings.TrimSpace(segs[1].Text), "某某的故事")
}

// ---------- 中文词边界 ----------

func TestBoundaryFlower(t *testing.T) {
	if r := run("绽放在深渊光芒之上的百合花"); hasWord(r, "百合") {
		t.Errorf("百合花里的百合不该命中：%v", words(r))
	}
}

func TestBoundaryMarkerExempt(t *testing.T) {
	if !hasWord(run("【百合花/纯爱】某某"), "百合") {
		t.Error("标记段里的百合应照常命中")
	}
}

func TestBoundaryNormalHits(t *testing.T) {
	eq(t, sortedCopy(words(run("纯爱牛头人日记"))), []string{"牛头人", "纯爱"})
}

func TestSegmenterAddWord(t *testing.T) {
	noTuning := testConfig()
	noTuning.SegmenterWords = nil
	c1 := Compile(noTuning)
	if !hasWord(Detect("我说纯爱牛逼", nil, c1), "纯爱牛") {
		t.Error("不补词时会误命中")
	}
	r2 := run("我说纯爱牛逼")
	if hasWord(r2, "纯爱牛") {
		t.Error("补词后不该再命中")
	}
	if !hasWord(r2, "纯爱") {
		t.Error("「纯爱」本身应照常命中")
	}
}

func TestSegmenterSplitWord(t *testing.T) {
	noTuning := testConfig()
	noTuning.SegmenterWords = nil
	c1 := Compile(noTuning)
	if hasWord(Detect("爱他就给他戴绿帽", nil, c1), "绿帽") {
		t.Error("不拆词时会漏判")
	}
	if !hasWord(run("爱他就给他戴绿帽"), "绿帽") {
		t.Error("拆词后应命中")
	}
}

// ---------- 匹配 ----------

func TestMatchNoCrossSegment(t *testing.T) {
	r := run("【治愈 百合】破坏了美好的一天")
	if !hasWord(r, "百合") || hasWord(r, "百合破坏") {
		t.Errorf("不得跨段：%v", words(r))
	}
}

func TestMatchMaxCoverage(t *testing.T) {
	eq(t, sortedCopy(words(run("纯爱牛头人日记"))), []string{"牛头人", "纯爱"})
}

func TestMatchBlackAlone(t *testing.T) {
	eq(t, words(run("【纯爱牛】某某")), []string{"纯爱牛"})
}

func TestMatchWhitelist(t *testing.T) {
	eq(t, rules("纯爱战士的日常"), []string{})
	eq(t, rules("拉拉队的夏天"), []string{})
}

func TestMatchReverseNTR(t *testing.T) {
	eq(t, words(run("【逆NTR】某某")), []string{"逆ntr"})
	eq(t, rules("【逆NTR】某某"), []string{})
	eq(t, rules("【NTR/逆NTR】某某"), []string{})
}

func TestMatchASCIIBoundary(t *testing.T) {
	eq(t, rules("English Diary 纯爱"), []string{})
	eq(t, words(run("【NTRS】某某")), []string{"ntrs"})
}

// ---------- 词档 / 声明力 ----------

func TestTier(t *testing.T) {
	r := run("【纯爱】戴绿帽的日子")
	by := map[string]string{}
	for _, m := range r.Matches {
		by[m.Entry.Word] = TierOf(m)
	}
	eq(t, by["纯爱"], TierCore)
	eq(t, by["绿帽"], TierRelated)
}

func matchOf(r *DetectResult, w string) *Match {
	for _, m := range r.Matches {
		if m.Entry.Word == w {
			return m
		}
	}
	return nil
}

func TestDeclaration(t *testing.T) {
	r := run("【纯爱】某某的故事")
	eq(t, DeclarationOf(matchOf(r, "纯爱"), r.Segments), DeclDeclared)

	r = run("某某的故事[纯爱/救赎]")
	h := matchOf(r, "纯爱")
	eq(t, h.SegmentKind, SegMarker)
	eq(t, DeclarationOf(h, r.Segments), DeclDeclared)

	r = run("这辈子好像只能搞纯爱了")
	eq(t, DeclarationOf(matchOf(r, "纯爱"), r.Segments), DeclPending)
}

// ---------- 路由 ----------

func TestRoutingProgram(t *testing.T) {
	for _, title := range []string{"【NTL 纯爱】某某", "某某【NTL+纯爱+多路线】", "【纯爱】某某（NTR）", "某某的故事[纯爱/NTR]"} {
		v := findRule(run(title), RuleW)
		if v == nil {
			t.Errorf("应判 W：%s", title)
			continue
		}
		eq(t, v.Arbiter, ArbiterProgram, title)
	}
}

func TestRoutingCrossSegmentLLM(t *testing.T) {
	v := findRule(run("【纯爱】某某其实是ntr的故事"), RuleW)
	if v == nil {
		t.Fatal("应判 W")
	}
	eq(t, v.Arbiter, ArbiterLLM)
}

func TestRoutingBodyLLM(t *testing.T) {
	v := findRule(run("纯爱牛头人日记"), RuleW)
	if v == nil {
		t.Fatal("应判 W")
	}
	eq(t, v.Arbiter, ArbiterLLM)
	eq(t, sortedCopy(v.Groups), []string{"NTR", "纯爱"})
}

func TestRoutingGuessedZone(t *testing.T) {
	title := "8.31补全所有立绘/纯爱人设阶段已加入【二创/古风/武侠/NTL/母猪】作为三流武者的你"
	m := markers(SegmentText(Normalize(title).Text, engCompiled.Dict.IsWholeDictWord))
	if len(m) < 2 {
		t.Fatalf("应有两个标记段：%v", m)
	}
	eq(t, m[0].Confident, false)
	eq(t, m[1].Confident, true)
	v := findRule(run(title), RuleW)
	if v == nil {
		t.Fatal("应判 W")
	}
	eq(t, sortedCopy(v.Groups), []string{"NTL", "纯爱"})
	eq(t, v.Arbiter, ArbiterLLM)
}

func TestRoutingSettledElsewhere(t *testing.T) {
	v := findRule(run("【NTR】这辈子好像只能搞纯爱了"), RuleW)
	if v == nil {
		t.Fatal("应判 W")
	}
	eq(t, v.Arbiter, ArbiterLLM)
}

func TestRoutingTagClash(t *testing.T) {
	v := findRule(run("某某的故事", tg("纯爱", "纯爱"), tg("NTR", "NTR")), RuleG)
	if v == nil {
		t.Fatal("应判 G")
	}
	eq(t, v.Arbiter, ArbiterProgram)
	eq(t, len(v.TagIDs), 2)
}

func TestRoutingPollutionInMarker(t *testing.T) {
	v := findRule(run("【纯爱牛】某某"), RuleB)
	if v == nil {
		t.Fatal("应判 B")
	}
	eq(t, v.Arbiter, ArbiterProgram)
	eq(t, v.Hits[0].Entry.ReplaceTo, "NTR")
}

// ---------- 互斥关系 ----------

func TestNTRNTL(t *testing.T) {
	eq(t, rules("【NTR/NTL】某某"), []string{}, "关键字层面两个词可以并排写")
	if findRule(run("某某的故事", tg("NTR", "NTR"), tg("NTL", "NTL")), RuleG) == nil {
		t.Error("TAG 层面只能挂一个")
	}
}

func TestCrossDirection(t *testing.T) {
	eq(t, rules("【NTL】某某", tg("NTR", "NTR")), []string{})
	eq(t, rules("【NTR】某某", tg("NTL", "NTL")), []string{})
}

func TestCrossPureLove(t *testing.T) {
	cases := [][2]string{{"【NTR】某某", "纯爱"}, {"【纯爱】某某", "NTR"}, {"【NTL】某某", "纯爱"}, {"【纯爱】某某", "NTL"}}
	for _, c := range cases {
		if !containsStr(rules(c[0], tg(c[1], c[1])), RuleX) {
			t.Errorf("应判 X：%s + %s TAG", c[0], c[1])
		}
	}
}

func TestMultiRouteNeutral(t *testing.T) {
	if !containsStr(rules("【NTL 纯爱 多路线】某某"), RuleW) {
		t.Error("多路线不能豁免冲突")
	}
	eq(t, rules("【NTR 多路线】某某"), []string{})
}

// ---------- 百合 / 百破 ----------

func TestYuriAndBreakCoexist(t *testing.T) {
	r := run("【百合/百合破坏】某某")
	eq(t, len(r.Violations), 0)
}

func TestYuriBreakInMarker(t *testing.T) {
	v := findRule(run("【百合破坏】某某", tg("百合", "百合")), RuleX)
	if v == nil {
		t.Fatal("应判 X")
	}
	eq(t, v.Arbiter, ArbiterProgram)
	eq(t, v.Groups, []string{"百破", "百合"})
}

func TestYuriBreakInBody(t *testing.T) {
	r := run("《真正的橘子味世界不允许百合破坏的存在！》", tg("百合", "百合"))
	h := matchOf(r, "百合破坏")
	if h == nil {
		t.Fatal("应命中「百合破坏」")
	}
	eq(t, h.SegmentKind, SegBody)
	v := findRule(r, RuleX)
	if v == nil {
		t.Fatal("应触发交叉互斥")
	}
	eq(t, v.Arbiter, ArbiterLLM)
	for _, x := range r.Violations {
		eq(t, x.Arbiter, ArbiterLLM, "不得存在程序可直接执行的违规")
	}
}

// ---------- 两套配置 ----------

func TestTwoDimensions(t *testing.T) {
	both := run("【纯爱/NTR】某某", tg("纯爱", "纯爱"), tg("NTR", "NTR"))
	if findRule(both, RuleW) == nil || findRule(both, RuleG) == nil {
		t.Error("应同时报 W 和 G")
	}
	only := run("某某的故事", tg("纯爱", "纯爱"), tg("NTR", "NTR"))
	eq(t, len(only.Violations), 1)
	eq(t, only.Violations[0].Rule, RuleG)
	eq(t, only.Violations[0].Arbiter, ArbiterProgram)
}

// ---------- 合规标题 ----------

func TestCleanTitles(t *testing.T) {
	clean := []struct {
		title string
		tags  []AppliedTag
	}{
		{"【NTR】某某的故事", []AppliedTag{tg("NTR", "NTR")}},
		{"【NTL 多路线】某某", []AppliedTag{tg("NTL", "NTL")}},
		{"【百合】某某的日常", []AppliedTag{tg("百合", "百合")}},
		{"某某的故事（完结）", []AppliedTag{tg("纯爱", "纯爱")}},
		{"纯爱战士的日常", []AppliedTag{tg("纯爱", "纯爱")}},
		{"某某的故事[NTR/NTL]", []AppliedTag{tg("NTR", "NTR")}},
	}
	for _, c := range clean {
		eq(t, rules(c.title, c.tags...), []string{}, "不该报违规："+c.title)
	}
}
