package titleguard

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
)

// 词表的导入导出格式，和内置默认词表（seed-dict.json，取自旧 bot 的 tools/seed-dict.json）同一个格式。
// 旧 bot 导出 Excel；这里用 JSON（词条、互斥关系、交叉互斥、优先级、分词词库一起走）。

//go:embed seed-dict.json
var seedDict []byte

type dictFileEntry struct {
	Word      string  `json:"word"`
	Kind      string  `json:"kind"`
	Group     *string `json:"group"`
	Tier      string  `json:"tier,omitempty"`
	Scope     string  `json:"scope,omitempty"`
	ReplaceTo *string `json:"replaceTo"`
	Enabled   *bool   `json:"enabled,omitempty"`
	Note      string  `json:"note,omitempty"`
}

type dictFileSet struct {
	Dimension string   `json:"dimension"`
	Name      string   `json:"name,omitempty"`
	Groups    []string `json:"groups"`
}

type dictFile struct {
	ExclusiveSets   []dictFileSet           `json:"exclusiveSets"`
	Dict            []dictFileEntry         `json:"dict"`
	Whitelist       []string                `json:"whitelist,omitempty"`
	GroupPriority   map[string]int          `json:"groupPriority"`
	MultiRouteGroup string                  `json:"multiRouteGroup,omitempty"`
	CrossExclusions []engine.CrossExclusion `json:"crossExclusions"`
	SegmenterWords  []engine.SegmenterWord  `json:"segmenterWords"`
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// importStats 导入了多少
type importStats struct{ dict, sets, cross, groups, seg int }

func (st importStats) String() string {
	return fmt.Sprintf("词条 %d 条、互斥集合 %d 组、交叉互斥 %d 条、分类优先级 %d 个、分词配置 %d 条", st.dict, st.sets, st.cross, st.groups, st.seg)
}

// importDict 合并导入（同名词条覆盖，已有的不删）
func (s *tgStore) importDict(ctx context.Context, guildID string, raw []byte) (importStats, error) {
	var f dictFile
	var n importStats
	if err := json.Unmarshal(raw, &f); err != nil {
		return n, fmt.Errorf("文件不是合法的词表 JSON：%w", err)
	}
	if len(f.Dict) == 0 && len(f.Whitelist) == 0 {
		return n, errors.New("文件里一条词条都没有")
	}
	for _, e := range f.Dict {
		switch e.Kind {
		case engine.KindClassify, engine.KindBlack, engine.KindWhite, engine.KindNeutral:
		default:
			return n, fmt.Errorf("词条「%s」的类型「%s」认不出来", e.Word, e.Kind)
		}
		if e.Kind != engine.KindWhite && e.Kind != engine.KindNeutral && deref(e.Group) == "" {
			return n, fmt.Errorf("词条「%s」缺分类组", e.Word)
		}
	}
	for _, e := range f.Dict {
		enabled := e.Enabled == nil || *e.Enabled
		rec := DictRecord{DictEntry: engine.DictEntry{RawWord: e.Word, Kind: e.Kind, Group: deref(e.Group), Tier: e.Tier,
			Scope: e.Scope, ReplaceTo: deref(e.ReplaceTo), Note: e.Note}, Enabled: enabled}
		if _, err := s.UpsertDict(ctx, guildID, rec); err != nil {
			return n, err
		}
		n.dict++
	}
	for _, w := range f.Whitelist {
		if _, err := s.UpsertDict(ctx, guildID, DictRecord{DictEntry: engine.DictEntry{RawWord: w, Kind: engine.KindWhite}, Enabled: true}); err != nil {
			return n, err
		}
		n.dict++
	}
	for _, x := range f.ExclusiveSets {
		name := x.Name
		if name == "" {
			name = strings.Join(x.Groups, "/")
		}
		for _, g := range x.Groups {
			if err := s.AddToExclusiveSet(ctx, guildID, x.Dimension, name, g); err != nil {
				return n, err
			}
		}
		n.sets++
	}
	for _, c := range f.CrossExclusions {
		if err := s.AddCross(ctx, guildID, c.TagGroup, c.WordGroup, c.Note); err != nil {
			return n, err
		}
		n.cross++
	}
	for g, p := range f.GroupPriority {
		if err := s.SetPriority(ctx, guildID, g, p); err != nil {
			return n, err
		}
		n.groups++
	}
	for _, w := range f.SegmenterWords {
		if err := s.SetSegmenterWord(ctx, guildID, w.Word, w.Action, w.Note); err != nil {
			return n, err
		}
		n.seg++
	}
	if f.MultiRouteGroup != "" {
		st, err := s.Settings(ctx, guildID)
		if err == nil && st.MultiRouteGroup != f.MultiRouteGroup {
			st.MultiRouteGroup = f.MultiRouteGroup
			_ = s.SaveSettings(ctx, guildID, st)
		}
	}
	return n, nil
}

// exportDict 导出成和导入一样的格式
func (s *tgStore) exportDict(ctx context.Context, guildID string) ([]byte, importStats, error) {
	var n importStats
	dict, err := s.Dict(ctx, guildID)
	if err != nil {
		return nil, n, err
	}
	f := dictFile{GroupPriority: map[string]int{}, Dict: []dictFileEntry{}, ExclusiveSets: []dictFileSet{},
		CrossExclusions: []engine.CrossExclusion{}, SegmenterWords: []engine.SegmenterWord{}}
	for _, d := range dict {
		en := d.Enabled
		w := d.RawWord
		if w == "" {
			w = d.Word
		}
		f.Dict = append(f.Dict, dictFileEntry{Word: w, Kind: d.Kind, Group: strp(d.Group), Tier: d.Tier, Scope: d.Scope,
			ReplaceTo: strp(d.ReplaceTo), Enabled: &en, Note: d.Note})
	}
	sets, err := s.ExclusiveSets(ctx, guildID)
	if err != nil {
		return nil, n, err
	}
	for _, x := range sets {
		f.ExclusiveSets = append(f.ExclusiveSets, dictFileSet{Dimension: x.Dimension, Name: x.Name, Groups: x.Groups})
	}
	if f.CrossExclusions, err = s.Cross(ctx, guildID); err != nil {
		return nil, n, err
	}
	if f.GroupPriority, err = s.Priorities(ctx, guildID); err != nil {
		return nil, n, err
	}
	if f.SegmenterWords, err = s.SegmenterWords(ctx, guildID); err != nil {
		return nil, n, err
	}
	if st, err := s.Settings(ctx, guildID); err == nil {
		f.MultiRouteGroup = st.MultiRouteGroup
	}
	sort.SliceStable(f.Dict, func(i, j int) bool { return f.Dict[i].Kind < f.Dict[j].Kind })
	b, err := json.MarshalIndent(f, "", "  ")
	n = importStats{dict: len(f.Dict), sets: len(f.ExclusiveSets), cross: len(f.CrossExclusions), groups: len(f.GroupPriority), seg: len(f.SegmenterWords)}
	return b, n, err
}

// seedIfEmpty 词典是空的时候导入内置默认词表
func (s *tgStore) seedIfEmpty(ctx context.Context, guildID string) (bool, error) {
	dict, err := s.Dict(ctx, guildID)
	if err != nil || len(dict) > 0 {
		return false, err
	}
	_, err = s.importDict(ctx, guildID, seedDict)
	return err == nil, err
}
