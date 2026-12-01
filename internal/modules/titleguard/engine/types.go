// Package engine 是标题规范的判定引擎：纯逻辑，不碰 Discord、不碰数据库。
// 输入标题 + TAG + 配置，输出违规清单和整改方案。
//
// 所有下标都是 rune 下标（不是字节下标）。
package engine

// 词典条目的类型
const (
	KindClassify = "分类词"  // 映射到某个分类组，参与互斥判定
	KindBlack    = "黑名单"  // 污染词：词面含别组的受保护关键字，命中后替换为 ReplaceTo
	KindWhite    = "白名单"  // 明确「不算分类标记」，用于吃掉误判
	KindNeutral  = "中性标记" // 如「多路线」，不属于任何互斥集合
)

// 词档。只在标题主体里起作用：本体词从严，关联词结合上下文。
const (
	TierCore    = "本体"
	TierRelated = "关联"
)

// 生效范围
const (
	ScopeAll    = "全标题"
	ScopeMarker = "仅标记段"
	ScopeBody   = "仅主体段"
)

// DictEntry 是一条词典记录。Word 是归一化形式（小写、NFKC）。
type DictEntry struct {
	Word string `json:"word"`
	// 管理组录入时的原始写法；显示给人看、写回标题时用它
	RawWord string `json:"rawWord,omitempty"`
	Kind    string `json:"kind"`
	// 所属分类组；白名单为空
	Group string `json:"group,omitempty"`
	Tier  string `json:"tier"`
	Scope string `json:"scope"`
	// 污染词的替换目标。为空则直接删除
	ReplaceTo string `json:"replaceTo,omitempty"`
	// 强制 ASCII 词边界（GL 不命中 english）
	AsciiBoundary bool   `json:"asciiBoundary"`
	Note          string `json:"note,omitempty"`
}

// Display 是给人看的写法
func (e *DictEntry) Display() string {
	if e.RawWord != "" {
		return e.RawWord
	}
	return e.Word
}

// 互斥维度
const (
	DimTag  = "tag"
	DimWord = "word"
)

// ExclusiveSet：一个集合内的分类组只能出现一个。
type ExclusiveSet struct {
	Dimension string   `json:"dimension"`
	Groups    []string `json:"groups"`
	Note      string   `json:"note,omitempty"`
}

// CrossExclusion：挂了 TagGroup 的 TAG，标题里就不许出现 WordGroup 的关键字。有方向。
type CrossExclusion struct {
	TagGroup  string `json:"tagGroup"`
	WordGroup string `json:"wordGroup"`
	Note      string `json:"note,omitempty"`
}

// 分词词库动作
const (
	SegAdd   = "补词"
	SegSplit = "拆词"
)

// SegmenterWord 是喂给中文分词器、纠正它切分的词。
type SegmenterWord struct {
	Word   string `json:"word"`
	Action string `json:"action"`
	Note   string `json:"note,omitempty"`
}

// GuardConfig 是判定所需的全部配置。
type GuardConfig struct {
	Dict            []DictEntry
	SegmenterWords  []SegmenterWord
	ExclusiveSets   []ExclusiveSet
	CrossExclusions []CrossExclusion
	// 分类组优先级，数值大的优先保留（NTR > NTL > 纯爱）
	GroupPriority map[string]int
	// 「多路线」这个中性 TAG 对应的分类组名；空 = 不补
	MultiRouteGroup string
}

// Normalized 是归一化后的标题，带回原文的坐标映射。
type Normalized struct {
	Original string
	orig     []rune
	Text     []rune
	// SrcStart[i] = Text[i] 在原文中的起始 rune 下标；SrcEnd 为结束（不含）
	SrcStart []int
	SrcEnd   []int
}

// 段类型 / 位置
const (
	SegMarker = "marker"
	SegBody   = "body"

	PosPrefix = "prefix"
	PosMiddle = "middle"
	PosSuffix = "suffix"
	PosBody   = "body"
)

// PositionLabel 是位置的中文名
var PositionLabel = map[string]string{
	PosPrefix: "前缀标记",
	PosMiddle: "中部标记",
	PosSuffix: "后缀标记",
	PosBody:   "主体",
}

// Bracket 是标记段来自的括号
type Bracket struct{ Open, Close string }

// Segment 是标题切出来的一段（标记段或主体段）。区间是归一化文本里的 [Start, End)。
type Segment struct {
	Kind       string
	Position   string
	Start, End int
	Text       string
	// 括号是否闭合
	WellFormed bool
	// 有多确信这真是一个标签区；主体段恒为 false
	Confident bool
	Bracket   *Bracket
}

// Match 是一处最终采纳的命中（归一化坐标）。
type Match struct {
	Entry        *DictEntry
	Start, End   int
	SegmentIndex int
	SegmentKind  string
}

// 声明力
const (
	DeclDeclared = "声明"
	DeclPending  = "待定"
)

// 规则码
const (
	RuleW = "W" // 关键字 × 关键字
	RuleG = "G" // TAG × TAG
	RuleX = "X" // TAG × 关键字
	RuleB = "B" // 污染词
)

// 裁决方
const (
	ArbiterProgram = "程序"
	ArbiterLLM     = "LLM"
)

// Violation 是一条违规。
type Violation struct {
	Rule    string
	Message string
	Hits    []*Match
	// X 的顺序固定为 [关键字侧, TAG 侧]
	Groups  []string
	TagIDs  []string
	Arbiter string
}

// AppliedTag 是一个 TAG 及其映射到的分类组（未映射为空）。
type AppliedTag struct {
	TagID   string
	TagName string
	Group   string
}

// DetectResult 是一次检测的完整结果。
type DetectResult struct {
	Normalized *Normalized
	Segments   []Segment
	Matches    []*Match
	Violations []*Violation
	NeedsLLM   bool
}
