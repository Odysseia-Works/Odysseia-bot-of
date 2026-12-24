package titleguard

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
)

// 数据都在 bot 的 SQLite 里，titleguard_ 开头的表。表结构和 title-guard.sqlite 一致，便于识别已有数据。
const schema = `
CREATE TABLE IF NOT EXISTS titleguard_settings (
	guild_id TEXT PRIMARY KEY,
	data     TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS titleguard_forums (
	guild_id         TEXT NOT NULL,
	forum_id         TEXT NOT NULL,
	enabled          INTEGER NOT NULL DEFAULT 1,
	send_body_to_llm INTEGER NOT NULL DEFAULT 0,
	force_llm_review INTEGER NOT NULL DEFAULT 0,
	added_at         INTEGER NOT NULL,
	PRIMARY KEY (guild_id, forum_id)
);
CREATE TABLE IF NOT EXISTS titleguard_groups (
	guild_id  TEXT NOT NULL,
	group_id  TEXT NOT NULL,
	priority  INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (guild_id, group_id)
);
CREATE TABLE IF NOT EXISTS titleguard_exclusive (
	guild_id  TEXT NOT NULL,
	dimension TEXT NOT NULL,
	set_name  TEXT NOT NULL,
	group_id  TEXT NOT NULL,
	seq       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (guild_id, dimension, set_name, group_id)
);
CREATE TABLE IF NOT EXISTS titleguard_cross (
	guild_id   TEXT NOT NULL,
	tag_group  TEXT NOT NULL,
	word_group TEXT NOT NULL,
	note       TEXT NOT NULL DEFAULT '',
	seq        INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (guild_id, tag_group, word_group)
);
CREATE TABLE IF NOT EXISTS titleguard_dict (
	guild_id       TEXT NOT NULL,
	word           TEXT NOT NULL,
	raw_word       TEXT NOT NULL,
	kind           TEXT NOT NULL,
	group_id       TEXT NOT NULL DEFAULT '',
	tier           TEXT NOT NULL DEFAULT '关联',
	scope          TEXT NOT NULL DEFAULT '全标题',
	replace_to     TEXT NOT NULL DEFAULT '',
	ascii_boundary INTEGER NOT NULL DEFAULT 0,
	enabled        INTEGER NOT NULL DEFAULT 1,
	note           TEXT NOT NULL DEFAULT '',
	updated_at     INTEGER NOT NULL,
	PRIMARY KEY (guild_id, word)
);
CREATE TABLE IF NOT EXISTS titleguard_tag_map (
	guild_id TEXT NOT NULL,
	forum_id TEXT NOT NULL,
	tag_id   TEXT NOT NULL,
	tag_name TEXT NOT NULL,
	group_id TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (guild_id, forum_id, tag_id)
);
CREATE TABLE IF NOT EXISTS titleguard_segmenter (
	guild_id TEXT NOT NULL,
	word     TEXT NOT NULL,
	action   TEXT NOT NULL,
	note     TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (guild_id, word)
);
CREATE TABLE IF NOT EXISTS titleguard_cases (
	id                 INTEGER PRIMARY KEY AUTOINCREMENT,
	guild_id           TEXT NOT NULL,
	forum_id           TEXT NOT NULL,
	thread_id          TEXT NOT NULL,
	author_id          TEXT NOT NULL DEFAULT '',
	state              TEXT NOT NULL,
	original_title     TEXT NOT NULL,
	original_tags      TEXT NOT NULL DEFAULT '[]',
	violations         TEXT NOT NULL DEFAULT '[]',
	plan               TEXT NOT NULL DEFAULT '',
	notice_channel_id  TEXT NOT NULL DEFAULT '',
	notice_message_id  TEXT NOT NULL DEFAULT '',
	deadline           INTEGER NOT NULL DEFAULT 0,
	is_old_post        INTEGER NOT NULL DEFAULT 0,
	was_archived       INTEGER NOT NULL DEFAULT 0,
	llm_driven         INTEGER NOT NULL DEFAULT 0,
	llm_reason         TEXT NOT NULL DEFAULT '',
	appeal_text        TEXT NOT NULL DEFAULT '',
	appeal_by          TEXT NOT NULL DEFAULT '',
	appeal_at          INTEGER NOT NULL DEFAULT 0,
	ai_review_used     INTEGER NOT NULL DEFAULT 0,
	ai_review_upheld   INTEGER,
	llm_review_reason  TEXT NOT NULL DEFAULT '',
	paused_remaining_ms INTEGER NOT NULL DEFAULT 0,
	created_at         INTEGER NOT NULL,
	updated_at         INTEGER NOT NULL,
	closed_at          INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS titleguard_cases_thread ON titleguard_cases(thread_id, closed_at);
CREATE TABLE IF NOT EXISTS titleguard_actions (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	case_id      INTEGER NOT NULL DEFAULT 0,
	guild_id     TEXT NOT NULL,
	thread_id    TEXT NOT NULL,
	action       TEXT NOT NULL,
	before_title TEXT NOT NULL DEFAULT '',
	after_title  TEXT NOT NULL DEFAULT '',
	before_tags  TEXT NOT NULL DEFAULT '[]',
	after_tags   TEXT NOT NULL DEFAULT '[]',
	actor        TEXT NOT NULL,
	at           INTEGER NOT NULL,
	reverted     INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS titleguard_exempt (
	guild_id   TEXT NOT NULL,
	thread_id  TEXT NOT NULL,
	title_hash TEXT NOT NULL,
	title      TEXT NOT NULL DEFAULT '',
	note       TEXT NOT NULL DEFAULT '',
	by_user    TEXT NOT NULL,
	at         INTEGER NOT NULL,
	PRIMARY KEY (guild_id, thread_id)
);
CREATE TABLE IF NOT EXISTS titleguard_queue (
	guild_id    TEXT NOT NULL,
	thread_id   TEXT NOT NULL,
	forum_id    TEXT NOT NULL,
	lane        TEXT NOT NULL DEFAULT 'slow',
	status      TEXT NOT NULL DEFAULT 'pending',
	note        TEXT NOT NULL DEFAULT '',
	enqueued_at INTEGER NOT NULL,
	done_at     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (guild_id, thread_id)
);
CREATE TABLE IF NOT EXISTS titleguard_clean (
	guild_id   TEXT NOT NULL,
	forum_id   TEXT NOT NULL,
	thread_id  TEXT NOT NULL,
	checked_at INTEGER NOT NULL,
	PRIMARY KEY (guild_id, thread_id)
);
CREATE TABLE IF NOT EXISTS titleguard_llm_cache (
	k   TEXT PRIMARY KEY,
	v   TEXT NOT NULL,
	at  INTEGER NOT NULL
);
`

// 案件状态
const (
	stateDetected     = "detected"      // 刚检出，还没通知
	stateNotified     = "notified"      // 已通知作者，倒计时中
	statePendingAdmin = "pending_admin" // 挂起等管理组
	stateResolved     = "resolved"      // 已解决
	stateExempt       = "exempt"        // 管理组人工放行
	stateFailed       = "failed"        // 执行失败
	stateDryRun       = "dry_run"       // 试运行里走完了流程（没有真的通知或整改）
)

// Settings 是服务器级运行参数（对应 title-guard 的 tt_settings）。
type Settings struct {
	Enabled               bool   `json:"enabled"`
	AlertChannelID        string `json:"alertChannelId"`
	GraceNewHours         int    `json:"graceNewHours"`
	GraceOldHours         int    `json:"graceOldHours"`
	OldPostInactiveHours  int    `json:"oldPostInactiveHours"`
	AutoFixEnabled        bool   `json:"autoFixEnabled"`
	LLMEnabled            bool   `json:"llmEnabled"`
	LLMNeedsConfirm       bool   `json:"llmNeedsConfirm"`
	QueueIntervalMinutes  int    `json:"queueIntervalMinutes"`
	FastBatchSize         int    `json:"fastBatchSize"`
	FastBatchPauseMinutes int    `json:"fastBatchPauseMinutes"`
	QueuePaused           bool   `json:"queuePaused"`
	MultiRouteGroup       string `json:"multiRouteGroup"`
}

// DefaultSettings 默认设置（与 title-guard 的默认值一致）
func DefaultSettings() Settings {
	return Settings{
		GraceNewHours: 24, GraceOldHours: 168, OldPostInactiveHours: 72,
		LLMEnabled: true, LLMNeedsConfirm: true,
		QueueIntervalMinutes: 5, FastBatchSize: 50, FastBatchPauseMinutes: 30,
		MultiRouteGroup: "多路线",
	}
}

// Forum 是一个纳管论坛
type Forum struct {
	ForumID        string
	Enabled        bool
	SendBodyToLLM  bool
	ForceLLMReview bool
}

// DictRecord 是词典里的一条（含停用状态）
type DictRecord struct {
	engine.DictEntry
	Enabled bool `json:"enabled"`
}

// TagMapping 是论坛 TAG → 分类组
type TagMapping struct {
	ForumID, TagID, TagName, Group string
}

// StoredHit 是存档的一处命中
type StoredHit struct {
	Word        string `json:"word"`
	RawWord     string `json:"rawWord,omitempty"`
	Text        string `json:"text"` // 标题原文里的写法
	Group       string `json:"group,omitempty"`
	Kind        string `json:"kind"`
	ReplaceTo   string `json:"replaceTo,omitempty"`
	SegmentKind string `json:"segmentKind"`
}

// StoredViolation 是存档的一条违规
type StoredViolation struct {
	Rule    string      `json:"rule"`
	Message string      `json:"message"`
	Hits    []StoredHit `json:"hits"`
	Groups  []string    `json:"groups"`
	TagIDs  []string    `json:"tagIds"`
	Arbiter string      `json:"arbiter"`
}

func storeViolations(r *engine.DetectResult, vs []*engine.Violation) []StoredViolation {
	out := make([]StoredViolation, 0, len(vs))
	for _, v := range vs {
		sv := StoredViolation{Rule: v.Rule, Message: v.Message, Groups: v.Groups, TagIDs: v.TagIDs, Arbiter: v.Arbiter}
		for _, h := range v.Hits {
			text := h.Entry.Word
			if r != nil {
				if t := engine.HitText(r, h); t != "" {
					text = t
				}
			}
			sv.Hits = append(sv.Hits, StoredHit{
				Word: h.Entry.Word, RawWord: h.Entry.RawWord, Text: text, Group: h.Entry.Group,
				Kind: h.Entry.Kind, ReplaceTo: h.Entry.ReplaceTo, SegmentKind: h.SegmentKind,
			})
		}
		out = append(out, sv)
	}
	return out
}

// Case 是一个案件
type Case struct {
	ID                int64
	GuildID           string
	ForumID           string
	ThreadID          string
	AuthorID          string
	State             string
	OriginalTitle     string
	OriginalTagIDs    []string
	Violations        []StoredViolation
	Plan              *engine.RewritePlan
	NoticeChannelID   string
	NoticeMessageID   string
	Deadline          int64 // 毫秒；0 = 倒计时暂停
	IsOldPost         bool
	WasArchived       bool
	LLMDriven         bool
	LLMReason         string
	AppealText        string
	AppealBy          string
	AppealAt          int64
	AIReviewUsed      bool
	AIReviewUpheld    *bool
	LLMReviewReason   string
	PausedRemainingMs int64
	CreatedAt         int64
	UpdatedAt         int64
	ClosedAt          int64
}

// ActionRecord 是机器人对帖子的一次改动（用于还原）
type ActionRecord struct {
	ID          int64
	CaseID      int64
	ThreadID    string
	Action      string
	BeforeTitle string
	AfterTitle  string
	BeforeTags  []string
	AfterTags   []string
	Actor       string
	At          int64
}

// ExemptRecord 是一条豁免
type ExemptRecord struct {
	ThreadID, Title, Note, By string
	At                        int64
}

// QueueItem 是整改队列里的一项
type QueueItem struct {
	ThreadID, ForumID, Lane string
}

type tgStore struct {
	db   *sql.DB
	once sync.Once
	err  error
	now  func() time.Time
	// 配置版本：词典等改动后自增，让编译缓存失效
	mu      sync.Mutex
	version int
}

func newStore(db *sql.DB) *tgStore { return &tgStore{db: db, now: time.Now} }

func (s *tgStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

func (s *tgStore) bump() {
	s.mu.Lock()
	s.version++
	s.mu.Unlock()
}

func (s *tgStore) ver() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version
}

func (s *tgStore) ms() int64 { return s.now().UnixMilli() }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func jsonStr(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// ---------- 设置 ----------

func (s *tgStore) Settings(ctx context.Context, guildID string) (Settings, error) {
	st := DefaultSettings()
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM titleguard_settings WHERE guild_id=?`, guildID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	err = json.Unmarshal([]byte(data), &st)
	return st, err
}

func (s *tgStore) SaveSettings(ctx context.Context, guildID string, st Settings) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_settings(guild_id,data) VALUES(?,?)
		ON CONFLICT(guild_id) DO UPDATE SET data=excluded.data`, guildID, jsonStr(st))
	s.bump()
	return err
}

// ---------- 论坛 ----------

func (s *tgStore) Forum(ctx context.Context, guildID, forumID string) (*Forum, error) {
	f := &Forum{ForumID: forumID}
	err := s.db.QueryRowContext(ctx, `SELECT enabled,send_body_to_llm,force_llm_review FROM titleguard_forums WHERE guild_id=? AND forum_id=?`,
		guildID, forumID).Scan(&f.Enabled, &f.SendBodyToLLM, &f.ForceLLMReview)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return f, err
}

func (s *tgStore) Forums(ctx context.Context, guildID string) ([]Forum, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT forum_id,enabled,send_body_to_llm,force_llm_review FROM titleguard_forums WHERE guild_id=? ORDER BY added_at`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Forum
	for rows.Next() {
		var f Forum
		if err := rows.Scan(&f.ForumID, &f.Enabled, &f.SendBodyToLLM, &f.ForceLLMReview); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// UpsertForum 纳管论坛。sendBody/force 为 nil 时保持原样（新纳管默认 false）。
func (s *tgStore) UpsertForum(ctx context.Context, guildID, forumID string, sendBody, force *bool) error {
	cur, err := s.Forum(ctx, guildID, forumID)
	if err != nil {
		return err
	}
	f := Forum{ForumID: forumID, Enabled: true}
	if cur != nil {
		f.SendBodyToLLM, f.ForceLLMReview = cur.SendBodyToLLM, cur.ForceLLMReview
	}
	if sendBody != nil {
		f.SendBodyToLLM = *sendBody
	}
	if force != nil {
		f.ForceLLMReview = *force
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO titleguard_forums(guild_id,forum_id,enabled,send_body_to_llm,force_llm_review,added_at)
		VALUES(?,?,1,?,?,?) ON CONFLICT(guild_id,forum_id) DO UPDATE SET enabled=1,send_body_to_llm=excluded.send_body_to_llm,force_llm_review=excluded.force_llm_review`,
		guildID, forumID, b2i(f.SendBodyToLLM), b2i(f.ForceLLMReview), s.ms())
	return err
}

func (s *tgStore) RemoveForum(ctx context.Context, guildID, forumID string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM titleguard_forums WHERE guild_id=? AND forum_id=?`, guildID, forumID)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// ---------- 分类组优先级 / 互斥 / 交叉 / 分词 ----------

func (s *tgStore) Priorities(ctx context.Context, guildID string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT group_id,priority FROM titleguard_groups WHERE guild_id=?`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var g string
		var p int
		if err := rows.Scan(&g, &p); err != nil {
			return nil, err
		}
		out[g] = p
	}
	return out, rows.Err()
}

func (s *tgStore) SetPriority(ctx context.Context, guildID, group string, p int) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_groups(guild_id,group_id,priority) VALUES(?,?,?)
		ON CONFLICT(guild_id,group_id) DO UPDATE SET priority=excluded.priority`, guildID, group, p)
	s.bump()
	return err
}

// ExclusiveSetRow 是一个互斥集合（带名字）
type ExclusiveSetRow struct {
	Dimension, Name string
	Groups          []string
}

func (s *tgStore) ExclusiveSets(ctx context.Context, guildID string) ([]ExclusiveSetRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT dimension,set_name,group_id FROM titleguard_exclusive WHERE guild_id=? ORDER BY dimension,set_name,seq,rowid`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExclusiveSetRow
	for rows.Next() {
		var d, n, g string
		if err := rows.Scan(&d, &n, &g); err != nil {
			return nil, err
		}
		if k := len(out) - 1; k >= 0 && out[k].Dimension == d && out[k].Name == n {
			out[k].Groups = append(out[k].Groups, g)
		} else {
			out = append(out, ExclusiveSetRow{Dimension: d, Name: n, Groups: []string{g}})
		}
	}
	return out, rows.Err()
}

func (s *tgStore) AddToExclusiveSet(ctx context.Context, guildID, dim, name, group string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_exclusive(guild_id,dimension,set_name,group_id,seq)
		VALUES(?,?,?,?,(SELECT COALESCE(MAX(seq),0)+1 FROM titleguard_exclusive WHERE guild_id=?)) ON CONFLICT DO NOTHING`,
		guildID, dim, name, group, guildID)
	s.bump()
	return err
}

func (s *tgStore) RemoveFromExclusiveSet(ctx context.Context, guildID, dim, name, group string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM titleguard_exclusive WHERE guild_id=? AND dimension=? AND set_name=? AND group_id=?`, guildID, dim, name, group)
	s.bump()
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

func (s *tgStore) Cross(ctx context.Context, guildID string) ([]engine.CrossExclusion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tag_group,word_group,note FROM titleguard_cross WHERE guild_id=? ORDER BY seq,rowid`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []engine.CrossExclusion
	for rows.Next() {
		var c engine.CrossExclusion
		if err := rows.Scan(&c.TagGroup, &c.WordGroup, &c.Note); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *tgStore) AddCross(ctx context.Context, guildID, tagGroup, wordGroup, note string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_cross(guild_id,tag_group,word_group,note,seq)
		VALUES(?,?,?,?,(SELECT COALESCE(MAX(seq),0)+1 FROM titleguard_cross WHERE guild_id=?))
		ON CONFLICT(guild_id,tag_group,word_group) DO UPDATE SET note=excluded.note`, guildID, tagGroup, wordGroup, note, guildID)
	s.bump()
	return err
}

func (s *tgStore) RemoveCross(ctx context.Context, guildID, tagGroup, wordGroup string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM titleguard_cross WHERE guild_id=? AND tag_group=? AND word_group=?`, guildID, tagGroup, wordGroup)
	s.bump()
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

func (s *tgStore) SegmenterWords(ctx context.Context, guildID string) ([]engine.SegmenterWord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT word,action,note FROM titleguard_segmenter WHERE guild_id=? ORDER BY word`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []engine.SegmenterWord
	for rows.Next() {
		var w engine.SegmenterWord
		if err := rows.Scan(&w.Word, &w.Action, &w.Note); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *tgStore) SetSegmenterWord(ctx context.Context, guildID, word, action, note string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_segmenter(guild_id,word,action,note) VALUES(?,?,?,?)
		ON CONFLICT(guild_id,word) DO UPDATE SET action=excluded.action,note=excluded.note`, guildID, word, action, note)
	s.bump()
	return err
}

func (s *tgStore) RemoveSegmenterWord(ctx context.Context, guildID, word string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM titleguard_segmenter WHERE guild_id=? AND word=?`, guildID, word)
	s.bump()
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// ---------- 词典 ----------

func (s *tgStore) Dict(ctx context.Context, guildID string) ([]DictRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT word,raw_word,kind,group_id,tier,scope,replace_to,ascii_boundary,enabled,note
		FROM titleguard_dict WHERE guild_id=? ORDER BY kind,group_id,word`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DictRecord
	for rows.Next() {
		var d DictRecord
		if err := rows.Scan(&d.Word, &d.RawWord, &d.Kind, &d.Group, &d.Tier, &d.Scope, &d.ReplaceTo, &d.AsciiBoundary, &d.Enabled, &d.Note); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// UpsertDict 新增或修改一个词条。Word 由 RawWord 归一化得到。
func (s *tgStore) UpsertDict(ctx context.Context, guildID string, d DictRecord) (DictRecord, error) {
	d.RawWord = strings.TrimSpace(d.RawWord)
	d.Word = strings.TrimSpace(engine.NormText(d.RawWord))
	if d.Word == "" {
		return d, errors.New("词是空的")
	}
	if d.Tier == "" {
		d.Tier = engine.TierRelated
	}
	if d.Scope == "" {
		d.Scope = engine.ScopeAll
	}
	if d.Kind == engine.KindWhite {
		d.Group = ""
	}
	d.AsciiBoundary = engine.ShouldForceASCIIBoundary(d.Word)
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_dict(guild_id,word,raw_word,kind,group_id,tier,scope,replace_to,ascii_boundary,enabled,note,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(guild_id,word) DO UPDATE SET raw_word=excluded.raw_word,kind=excluded.kind,
		group_id=excluded.group_id,tier=excluded.tier,scope=excluded.scope,replace_to=excluded.replace_to,ascii_boundary=excluded.ascii_boundary,
		enabled=excluded.enabled,note=excluded.note,updated_at=excluded.updated_at`,
		guildID, d.Word, d.RawWord, d.Kind, d.Group, d.Tier, d.Scope, d.ReplaceTo, b2i(d.AsciiBoundary), b2i(d.Enabled), d.Note, s.ms())
	s.bump()
	return d, err
}

func (s *tgStore) DictEntry(ctx context.Context, guildID, word string) (*DictRecord, error) {
	all, err := s.Dict(ctx, guildID)
	if err != nil {
		return nil, err
	}
	w := strings.TrimSpace(engine.NormText(word))
	for i := range all {
		if all[i].Word == w {
			return &all[i], nil
		}
	}
	return nil, nil
}

func (s *tgStore) RemoveDict(ctx context.Context, guildID, word string) (bool, error) {
	w := strings.TrimSpace(engine.NormText(word))
	r, err := s.db.ExecContext(ctx, `DELETE FROM titleguard_dict WHERE guild_id=? AND word=?`, guildID, w)
	s.bump()
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// ---------- TAG 映射 ----------

func (s *tgStore) TagMap(ctx context.Context, guildID, forumID string) ([]TagMapping, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT forum_id,tag_id,tag_name,group_id FROM titleguard_tag_map WHERE guild_id=? AND forum_id=? ORDER BY tag_name`, guildID, forumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TagMapping
	for rows.Next() {
		var m TagMapping
		if err := rows.Scan(&m.ForumID, &m.TagID, &m.TagName, &m.Group); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *tgStore) SetTagMapping(ctx context.Context, guildID, forumID, tagID, tagName, group string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_tag_map(guild_id,forum_id,tag_id,tag_name,group_id) VALUES(?,?,?,?,?)
		ON CONFLICT(guild_id,forum_id,tag_id) DO UPDATE SET tag_name=excluded.tag_name,group_id=excluded.group_id`, guildID, forumID, tagID, tagName, group)
	s.bump()
	return err
}

// TouchTagName 只更新 TAG 名，不动已配的分类组
func (s *tgStore) TouchTagName(ctx context.Context, guildID, forumID, tagID, tagName string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE titleguard_tag_map SET tag_name=? WHERE guild_id=? AND forum_id=? AND tag_id=?`, tagName, guildID, forumID, tagID)
	return err
}

// ---------- 案件 ----------

const caseCols = `id,guild_id,forum_id,thread_id,author_id,state,original_title,original_tags,violations,plan,notice_channel_id,notice_message_id,
	deadline,is_old_post,was_archived,llm_driven,llm_reason,appeal_text,appeal_by,appeal_at,ai_review_used,ai_review_upheld,llm_review_reason,
	paused_remaining_ms,created_at,updated_at,closed_at`

type scanner interface{ Scan(...any) error }

func scanCase(r scanner) (*Case, error) {
	var c Case
	var tags, vios, plan string
	var upheld sql.NullInt64
	if err := r.Scan(&c.ID, &c.GuildID, &c.ForumID, &c.ThreadID, &c.AuthorID, &c.State, &c.OriginalTitle, &tags, &vios, &plan,
		&c.NoticeChannelID, &c.NoticeMessageID, &c.Deadline, &c.IsOldPost, &c.WasArchived, &c.LLMDriven, &c.LLMReason,
		&c.AppealText, &c.AppealBy, &c.AppealAt, &c.AIReviewUsed, &upheld, &c.LLMReviewReason, &c.PausedRemainingMs,
		&c.CreatedAt, &c.UpdatedAt, &c.ClosedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(tags), &c.OriginalTagIDs)
	_ = json.Unmarshal([]byte(vios), &c.Violations)
	if plan != "" {
		var p engine.RewritePlan
		if json.Unmarshal([]byte(plan), &p) == nil {
			c.Plan = &p
		}
	}
	if upheld.Valid {
		b := upheld.Int64 != 0
		c.AIReviewUpheld = &b
	}
	return &c, nil
}

func (s *tgStore) Case(ctx context.Context, id int64) (*Case, error) {
	c, err := scanCase(s.db.QueryRowContext(ctx, `SELECT `+caseCols+` FROM titleguard_cases WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

func (s *tgStore) OpenCase(ctx context.Context, threadID string) (*Case, error) {
	c, err := scanCase(s.db.QueryRowContext(ctx, `SELECT `+caseCols+` FROM titleguard_cases WHERE thread_id=? AND closed_at=0 ORDER BY id DESC LIMIT 1`, threadID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

func (s *tgStore) cases(ctx context.Context, q string, args ...any) ([]*Case, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+caseCols+` FROM titleguard_cases `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Case
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *tgStore) UnnotifiedCases(ctx context.Context, limit int) ([]*Case, error) {
	return s.cases(ctx, `WHERE state=? AND closed_at=0 ORDER BY id LIMIT ?`, stateDetected, limit)
}

func (s *tgStore) DueCases(ctx context.Context, nowMs int64, limit int) ([]*Case, error) {
	return s.cases(ctx, `WHERE state=? AND closed_at=0 AND deadline>0 AND deadline<=? ORDER BY deadline LIMIT ?`, stateNotified, nowMs, limit)
}

func (s *tgStore) OpenCases(ctx context.Context, guildID string, limit, offset int) ([]*Case, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM titleguard_cases WHERE guild_id=? AND closed_at=0`, guildID).Scan(&total); err != nil {
		return nil, 0, err
	}
	list, err := s.cases(ctx, `WHERE guild_id=? AND closed_at=0 ORDER BY id DESC LIMIT ? OFFSET ?`, guildID, limit, offset)
	return list, total, err
}

// CreateCase 新建案件（同一帖子同时只有一个未结案件）
func (s *tgStore) CreateCase(ctx context.Context, c *Case) (*Case, error) {
	if cur, err := s.OpenCase(ctx, c.ThreadID); err != nil || cur != nil {
		return cur, err
	}
	now := s.ms()
	plan := ""
	if c.Plan != nil {
		plan = jsonStr(c.Plan)
	}
	if c.State == "" {
		c.State = stateDetected
	}
	r, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_cases(guild_id,forum_id,thread_id,author_id,state,original_title,original_tags,violations,plan,
		deadline,is_old_post,was_archived,llm_driven,llm_reason,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.GuildID, c.ForumID, c.ThreadID, c.AuthorID, c.State, c.OriginalTitle, jsonStr(nonNil(c.OriginalTagIDs)), jsonStr(nonNilV(c.Violations)), plan,
		c.Deadline, b2i(c.IsOldPost), b2i(c.WasArchived), b2i(c.LLMDriven), c.LLMReason, now, now)
	if err != nil {
		return nil, err
	}
	id, _ := r.LastInsertId()
	return s.Case(ctx, id)
}

func nonNil(x []string) []string {
	if x == nil {
		return []string{}
	}
	return x
}

func nonNilV(x []StoredViolation) []StoredViolation {
	if x == nil {
		return []StoredViolation{}
	}
	return x
}

// SaveCase 把整条案件写回
func (s *tgStore) SaveCase(ctx context.Context, c *Case) error {
	plan := ""
	if c.Plan != nil {
		plan = jsonStr(c.Plan)
	}
	var upheld any
	if c.AIReviewUpheld != nil {
		upheld = b2i(*c.AIReviewUpheld)
	}
	c.UpdatedAt = s.ms()
	_, err := s.db.ExecContext(ctx, `UPDATE titleguard_cases SET forum_id=?,author_id=?,state=?,original_title=?,original_tags=?,violations=?,plan=?,
		notice_channel_id=?,notice_message_id=?,deadline=?,is_old_post=?,was_archived=?,llm_driven=?,llm_reason=?,appeal_text=?,appeal_by=?,appeal_at=?,
		ai_review_used=?,ai_review_upheld=?,llm_review_reason=?,paused_remaining_ms=?,updated_at=?,closed_at=? WHERE id=?`,
		c.ForumID, c.AuthorID, c.State, c.OriginalTitle, jsonStr(nonNil(c.OriginalTagIDs)), jsonStr(nonNilV(c.Violations)), plan,
		c.NoticeChannelID, c.NoticeMessageID, c.Deadline, b2i(c.IsOldPost), b2i(c.WasArchived), b2i(c.LLMDriven), c.LLMReason,
		c.AppealText, c.AppealBy, c.AppealAt, b2i(c.AIReviewUsed), upheld, c.LLMReviewReason, c.PausedRemainingMs, c.UpdatedAt, c.ClosedAt, c.ID)
	return err
}

// CloseCase 结案
func (s *tgStore) CloseCase(ctx context.Context, id int64, state string) error {
	now := s.ms()
	_, err := s.db.ExecContext(ctx, `UPDATE titleguard_cases SET state=?,deadline=0,closed_at=?,updated_at=? WHERE id=? AND closed_at=0`, state, now, now, id)
	return err
}

// ClaimAIReview 抢占这个案件唯一一次 AI 复核名额
func (s *tgStore) ClaimAIReview(ctx context.Context, id int64) (bool, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE titleguard_cases SET ai_review_used=1,updated_at=? WHERE id=? AND ai_review_used=0 AND closed_at=0`, s.ms(), id)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n == 1, nil
}

// RecoverInterruptedAIReviews 进程中断时还在跑的 AI 复核：转人工
func (s *tgStore) RecoverInterruptedAIReviews(ctx context.Context) (int64, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE titleguard_cases SET state=?,deadline=0,updated_at=? WHERE ai_review_used=1 AND ai_review_upheld IS NULL
		AND closed_at=0 AND state<>?`, statePendingAdmin, s.ms(), statePendingAdmin)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// ---------- 改动记录 ----------

func (s *tgStore) RecordAction(ctx context.Context, guildID string, a ActionRecord) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_actions(case_id,guild_id,thread_id,action,before_title,after_title,before_tags,after_tags,actor,at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, a.CaseID, guildID, a.ThreadID, a.Action, a.BeforeTitle, a.AfterTitle,
		jsonStr(nonNil(a.BeforeTags)), jsonStr(nonNil(a.AfterTags)), a.Actor, s.ms())
	return err
}

func (s *tgStore) LastAction(ctx context.Context, threadID string) (*ActionRecord, error) {
	var a ActionRecord
	var bt, at string
	err := s.db.QueryRowContext(ctx, `SELECT id,case_id,thread_id,action,before_title,after_title,before_tags,after_tags,actor,at
		FROM titleguard_actions WHERE thread_id=? AND reverted=0 ORDER BY id DESC LIMIT 1`, threadID).
		Scan(&a.ID, &a.CaseID, &a.ThreadID, &a.Action, &a.BeforeTitle, &a.AfterTitle, &bt, &at, &a.Actor, &a.At)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	_ = json.Unmarshal([]byte(bt), &a.BeforeTags)
	_ = json.Unmarshal([]byte(at), &a.AfterTags)
	return &a, err
}

func (s *tgStore) MarkReverted(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE titleguard_actions SET reverted=1 WHERE id=?`, id)
	return err
}

// ---------- 豁免 ----------

// titleHash 豁免按「帖子 + 当时的标题」记：作者再改标题就会重新检查
func titleHash(title string) string {
	sum := sha1.Sum([]byte(engine.NormText(title)))
	return hex.EncodeToString(sum[:])[:16]
}

func (s *tgStore) AddExempt(ctx context.Context, guildID, threadID, title, by, note string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_exempt(guild_id,thread_id,title_hash,title,note,by_user,at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(guild_id,thread_id) DO UPDATE SET title_hash=excluded.title_hash,title=excluded.title,note=excluded.note,by_user=excluded.by_user,at=excluded.at`,
		guildID, threadID, titleHash(title), title, note, by, s.ms())
	return err
}

func (s *tgStore) RemoveExempt(ctx context.Context, guildID, threadID string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM titleguard_exempt WHERE guild_id=? AND thread_id=?`, guildID, threadID)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

func (s *tgStore) IsExempt(ctx context.Context, guildID, threadID, title string) (bool, error) {
	var h string
	err := s.db.QueryRowContext(ctx, `SELECT title_hash FROM titleguard_exempt WHERE guild_id=? AND thread_id=?`, guildID, threadID).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && h == titleHash(title), err
}

func (s *tgStore) Exempts(ctx context.Context, guildID string, limit int) ([]ExemptRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT thread_id,title,note,by_user,at FROM titleguard_exempt WHERE guild_id=? ORDER BY at DESC LIMIT ?`, guildID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExemptRecord
	for rows.Next() {
		var e ExemptRecord
		if err := rows.Scan(&e.ThreadID, &e.Title, &e.Note, &e.By, &e.At); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------- 队列与已核查 ----------

func (s *tgStore) Enqueue(ctx context.Context, guildID, forumID, threadID, lane string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_queue(guild_id,thread_id,forum_id,lane,status,enqueued_at) VALUES(?,?,?,?,'pending',?)
		ON CONFLICT(guild_id,thread_id) DO UPDATE SET lane=excluded.lane,status='pending',note='',enqueued_at=excluded.enqueued_at,done_at=0`,
		guildID, threadID, forumID, lane, s.ms())
	return err
}

func (s *tgStore) NextQueueItem(ctx context.Context, guildID, lane string) (*QueueItem, error) {
	var q QueueItem
	err := s.db.QueryRowContext(ctx, `SELECT thread_id,forum_id,lane FROM titleguard_queue WHERE guild_id=? AND lane=? AND status='pending'
		ORDER BY enqueued_at,rowid LIMIT 1`, guildID, lane).Scan(&q.ThreadID, &q.ForumID, &q.Lane)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &q, err
}

func (s *tgStore) FinishQueueItem(ctx context.Context, guildID, threadID, status, note string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE titleguard_queue SET status=?,note=?,done_at=? WHERE guild_id=? AND thread_id=?`, status, note, s.ms(), guildID, threadID)
	return err
}

// QueueStats 各队列的进度：lane → status → 数量
func (s *tgStore) QueueStats(ctx context.Context, guildID string) (map[string]map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT lane,status,COUNT(*) FROM titleguard_queue WHERE guild_id=? GROUP BY lane,status`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]int{}
	for rows.Next() {
		var l, st string
		var n int
		if err := rows.Scan(&l, &st, &n); err != nil {
			return nil, err
		}
		if out[l] == nil {
			out[l] = map[string]int{}
		}
		out[l][st] = n
	}
	return out, rows.Err()
}

func (s *tgStore) ClearQueue(ctx context.Context, guildID string) (int64, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM titleguard_queue WHERE guild_id=?`, guildID)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

func (s *tgStore) MarkClean(ctx context.Context, guildID, forumID string, threadIDs []string) error {
	for _, id := range threadIDs {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_clean(guild_id,forum_id,thread_id,checked_at) VALUES(?,?,?,?)
			ON CONFLICT(guild_id,thread_id) DO UPDATE SET checked_at=excluded.checked_at`, guildID, forumID, id, s.ms()); err != nil {
			return err
		}
	}
	return nil
}

func (s *tgStore) UnmarkClean(ctx context.Context, guildID, threadID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM titleguard_clean WHERE guild_id=? AND thread_id=?`, guildID, threadID)
	return err
}

func (s *tgStore) IsClean(ctx context.Context, guildID, threadID string) bool {
	var n int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM titleguard_clean WHERE guild_id=? AND thread_id=?`, guildID, threadID).Scan(&n)
	return n > 0
}

func (s *tgStore) ResetClean(ctx context.Context, guildID string) (int64, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM titleguard_clean WHERE guild_id=?`, guildID)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// ---------- 模型判定缓存 ----------

func (s *tgStore) CacheGet(ctx context.Context, k string) (*engine.Judgement, bool) {
	var v string
	if err := s.db.QueryRowContext(ctx, `SELECT v FROM titleguard_llm_cache WHERE k=?`, k).Scan(&v); err != nil {
		return nil, false
	}
	var j engine.Judgement
	if json.Unmarshal([]byte(v), &j) != nil {
		return nil, false
	}
	return &j, true
}

func (s *tgStore) CacheSet(ctx context.Context, k string, j *engine.Judgement) {
	_, _ = s.db.ExecContext(ctx, `INSERT INTO titleguard_llm_cache(k,v,at) VALUES(?,?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v,at=excluded.at`, k, jsonStr(j), s.ms())
}

// ---------- 汇总成判定配置 ----------

// GuardConfig 从数据库拼出判定配置（只含启用的词条）
func (s *tgStore) GuardConfig(ctx context.Context, guildID string, st Settings) (*engine.GuardConfig, error) {
	dict, err := s.Dict(ctx, guildID)
	if err != nil {
		return nil, err
	}
	cfg := &engine.GuardConfig{MultiRouteGroup: st.MultiRouteGroup}
	for _, d := range dict {
		if d.Enabled {
			cfg.Dict = append(cfg.Dict, d.DictEntry)
		}
	}
	if cfg.SegmenterWords, err = s.SegmenterWords(ctx, guildID); err != nil {
		return nil, err
	}
	sets, err := s.ExclusiveSets(ctx, guildID)
	if err != nil {
		return nil, err
	}
	for _, x := range sets {
		cfg.ExclusiveSets = append(cfg.ExclusiveSets, engine.ExclusiveSet{Dimension: x.Dimension, Groups: x.Groups, Note: x.Name})
	}
	if cfg.CrossExclusions, err = s.Cross(ctx, guildID); err != nil {
		return nil, err
	}
	if cfg.GroupPriority, err = s.Priorities(ctx, guildID); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Groups 词典和规则里出现过的全部分类组（排序后）
func (s *tgStore) Groups(ctx context.Context, guildID string) []string {
	set := map[string]bool{}
	if dict, err := s.Dict(ctx, guildID); err == nil {
		for _, d := range dict {
			if d.Group != "" {
				set[d.Group] = true
			}
		}
	}
	if p, err := s.Priorities(ctx, guildID); err == nil {
		for g := range p {
			set[g] = true
		}
	}
	out := make([]string, 0, len(set))
	for g := range set {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

// EnsureGroup 分类组不存在就以优先级 0 建上（已有的不动）
func (s *tgStore) EnsureGroup(ctx context.Context, guildID, group string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO titleguard_groups(guild_id,group_id,priority) VALUES(?,?,0) ON CONFLICT(guild_id,group_id) DO NOTHING`, guildID, group)
	s.bump()
	return err
}
