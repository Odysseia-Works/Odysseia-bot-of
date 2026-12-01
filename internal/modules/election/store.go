package election

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// 表：election_settings / pool / round / nomination / vote / admin_thread，
// 时间存 Unix 秒。投票表大众、管理同表，kind 区分；多选＝多行；改票先删后插。
const schema = `
CREATE TABLE IF NOT EXISTS election_settings (
  guild_id   TEXT PRIMARY KEY,
  data       TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS election_pool (
  guild_id     TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  display_name TEXT NOT NULL DEFAULT '',
  passed_at    INTEGER NOT NULL DEFAULT 0,   -- 通过时间（Unix 秒），0＝不知道
  in_pool      INTEGER NOT NULL DEFAULT 1,   -- 1 在池 0 已离池（保留历史）
  synced_at    INTEGER NOT NULL,
  PRIMARY KEY (guild_id, user_id)
);

CREATE TABLE IF NOT EXISTS election_rounds (
  id                   INTEGER PRIMARY KEY AUTOINCREMENT,
  guild_id             TEXT NOT NULL,
  title                TEXT NOT NULL,
  status               TEXT NOT NULL,   -- nominating / publicity / voting / pending_confirm / closed / cancelled
  created_by           TEXT NOT NULL,
  created_at           INTEGER NOT NULL,
  nominate_deadline    INTEGER NOT NULL,
  publicity_deadline   INTEGER NOT NULL,
  vote_deadline        INTEGER NOT NULL,
  enable_public        INTEGER NOT NULL,
  enable_admin         INTEGER NOT NULL,
  weight_public        REAL NOT NULL,
  weight_admin         REAL NOT NULL,
  vacancy_count        INTEGER NOT NULL,
  tie_break            TEXT NOT NULL,
  require_confirm      INTEGER NOT NULL,
  entry_channel_id     TEXT NOT NULL DEFAULT '',
  entry_message_id     TEXT NOT NULL DEFAULT '',
  public_channel_id    TEXT NOT NULL DEFAULT '',
  public_message_id    TEXT NOT NULL DEFAULT '',
  publicity_channel_id TEXT NOT NULL DEFAULT '',
  publicity_message_id TEXT NOT NULL DEFAULT '',
  result_channel_id    TEXT NOT NULL DEFAULT '',
  result_message_id    TEXT NOT NULL DEFAULT '',
  nominate_notify_message_id TEXT NOT NULL DEFAULT '',
  vote_notify_message_id     TEXT NOT NULL DEFAULT '',
  winner_user_ids      TEXT NOT NULL DEFAULT ''   -- JSON 数组，结算后写入
);
CREATE INDEX IF NOT EXISTS election_rounds_status ON election_rounds(guild_id, status);

CREATE TABLE IF NOT EXISTS election_nominations (
  round_id      INTEGER NOT NULL,
  user_id       TEXT NOT NULL,
  statement     TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  seq           INTEGER NOT NULL DEFAULT 0,      -- 报名先后（同一秒内也能排序）
  rejected      INTEGER NOT NULL DEFAULT 0,      -- 1＝被管理打回（本场作废参选资格）
  reject_reason TEXT NOT NULL DEFAULT '',
  rejected_by   TEXT NOT NULL DEFAULT '',
  rejected_at   INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (round_id, user_id)
);

CREATE TABLE IF NOT EXISTS election_votes (
  round_id     INTEGER NOT NULL,
  kind         TEXT NOT NULL,     -- public | admin
  voter_id     TEXT NOT NULL,
  candidate_id TEXT NOT NULL,
  created_at   INTEGER NOT NULL,  -- Unix 毫秒（得票明细按投票先后排）
  PRIMARY KEY (round_id, kind, voter_id, candidate_id)
);

CREATE TABLE IF NOT EXISTS election_admin_threads (
  round_id   INTEGER NOT NULL,
  channel_id TEXT NOT NULL,
  thread_id  TEXT NOT NULL,
  message_id TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (round_id, channel_id)
);
`

// 场次状态。
const (
	StNominating = "nominating"
	StPublicity  = "publicity"
	StVoting     = "voting"
	StPending    = "pending_confirm"
	StClosed     = "closed"
	StCancelled  = "cancelled"
)

var statusLabel = map[string]string{
	StNominating: "自荐中",
	StPublicity:  "公示中",
	StVoting:     "投票中",
	StPending:    "待确认公示",
	StClosed:     "已结束",
	StCancelled:  "已取消",
}

func label(status string) string {
	if s := statusLabel[status]; s != "" {
		return s
	}
	return status
}

// 投票种类。
const (
	KindPublic = "public"
	KindAdmin  = "admin"
)

func kindLabel(k string) string {
	if k == KindAdmin {
		return "管理内部投票"
	}
	return "大众投票"
}

var errNoRound = errors.New("募选不存在")

// PoolEntry 候选池里的一个人（从 API 或旧 bot 名单解析出来）。
type PoolEntry struct {
	UserID      string
	DisplayName string
	PassedAt    int64 // Unix 秒，0＝不知道
}

// Round 一场募选。
type Round struct {
	ID                 int64
	GuildID            string
	Title              string
	Status             string
	CreatedBy          string
	CreatedAt          time.Time
	NominateDeadline   time.Time
	PublicityDeadline  time.Time
	VoteDeadline       time.Time
	EnablePublic       bool
	EnableAdmin        bool
	WeightPublic       float64
	WeightAdmin        float64
	VacancyCount       int
	TieBreak           string
	RequireConfirm     bool
	EntryChannelID     string
	EntryMessageID     string
	PublicChannelID    string
	PublicMessageID    string
	PublicityChannelID string
	PublicityMessageID string
	ResultChannelID    string
	ResultMessageID    string
	NominateNotifyID   string
	VoteNotifyID       string
	Winners            []string
}

// Nomination 一条自荐。
type Nomination struct {
	UserID       string
	Statement    string
	CreatedAt    time.Time
	Rejected     bool
	RejectReason string
	RejectedBy   string
}

// Tally 某场某类的票。
type Tally struct {
	Counts     map[string]int // 每个候选人被多少票选中
	TotalVotes int            // 所有选择次数之和（得票率分母）
	Voters     int            // 投票人数（去重）
}

// AdminThread 管理内投面板所在的子区（建不了子区时就是频道本身）。
type AdminThread struct {
	ChannelID string
	ThreadID  string
	MessageID string
}

type electionStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func (s *electionStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

// ---- 配置 ----

func (s *electionStore) settings(ctx context.Context, guildID string) (Settings, error) {
	if err := s.init(); err != nil {
		return DefaultSettings(), err
	}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM election_settings WHERE guild_id=?`, guildID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSettings(), nil
	}
	if err != nil {
		return DefaultSettings(), err
	}
	return DecodeSettings(raw), nil
}

func (s *electionStore) saveSettings(ctx context.Context, guildID string, st Settings) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO election_settings(guild_id,data,updated_at) VALUES(?,?,?)
ON CONFLICT(guild_id) DO UPDATE SET data=excluded.data, updated_at=excluded.updated_at`, guildID, EncodeSettings(st), time.Now().Unix())
	return err
}

// ---- 候选池 ----

// SyncResult 全量对账的结果。
type SyncResult struct{ Total, Added, Removed, Kept int }

// syncPool 用名单对候选池全量对账：名单里有 → 进/留池；没有 → 标成离池（保留历史行）。一个事务里做完。
func (s *electionStore) syncPool(ctx context.Context, guildID string, entries []PoolEntry) (SyncResult, error) {
	if err := s.init(); err != nil {
		return SyncResult{}, err
	}
	before, err := s.poolIDs(ctx, guildID)
	if err != nil {
		return SyncResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SyncResult{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE election_pool SET in_pool=0 WHERE guild_id=?`, guildID); err != nil {
		return SyncResult{}, err
	}
	next := map[string]bool{}
	now := time.Now().Unix()
	for _, e := range entries {
		if e.UserID == "" || next[e.UserID] {
			continue
		}
		next[e.UserID] = true
		if err := upsertPool(ctx, tx, guildID, e, now); err != nil {
			return SyncResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return SyncResult{}, err
	}
	r := SyncResult{Total: len(next)}
	for id := range next {
		if before[id] {
			r.Kept++
		} else {
			r.Added++
		}
	}
	for id := range before {
		if !next[id] {
			r.Removed++
		}
	}
	return r, nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func upsertPool(ctx context.Context, x execer, guildID string, e PoolEntry, now int64) error {
	_, err := x.ExecContext(ctx, `INSERT INTO election_pool(guild_id,user_id,display_name,passed_at,in_pool,synced_at) VALUES(?,?,?,?,1,?)
ON CONFLICT(guild_id,user_id) DO UPDATE SET display_name=excluded.display_name, passed_at=excluded.passed_at, in_pool=1, synced_at=excluded.synced_at`,
		guildID, e.UserID, e.DisplayName, e.PassedAt, now)
	return err
}

// addToPool 往候选池追加（不对账，测试用）。
func (s *electionStore) addToPool(ctx context.Context, guildID string, entries []PoolEntry) error {
	if err := s.init(); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, e := range entries {
		if err := upsertPool(ctx, s.db, guildID, e, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *electionStore) poolIDs(ctx context.Context, guildID string) (map[string]bool, error) {
	list, err := s.listPool(ctx, guildID)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range list {
		out[e.UserID] = true
	}
	return out, nil
}

// listPool 在池成员，按通过时间先后。
func (s *electionStore) listPool(ctx context.Context, guildID string) ([]PoolEntry, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, display_name, passed_at FROM election_pool WHERE guild_id=? AND in_pool=1 ORDER BY passed_at, user_id`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PoolEntry
	for rows.Next() {
		var e PoolEntry
		if err := rows.Scan(&e.UserID, &e.DisplayName, &e.PassedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *electionStore) inPool(ctx context.Context, guildID, userID string) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM election_pool WHERE guild_id=? AND user_id=? AND in_pool=1`, guildID, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *electionStore) clearPool(ctx context.Context, guildID string) (int64, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM election_pool WHERE guild_id=?`, guildID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- 场次 ----

const roundCols = `id,guild_id,title,status,created_by,created_at,nominate_deadline,publicity_deadline,vote_deadline,
enable_public,enable_admin,weight_public,weight_admin,vacancy_count,tie_break,require_confirm,
entry_channel_id,entry_message_id,public_channel_id,public_message_id,publicity_channel_id,publicity_message_id,
result_channel_id,result_message_id,nominate_notify_message_id,vote_notify_message_id,winner_user_ids`

func scanRound(sc interface{ Scan(...any) error }) (*Round, error) {
	var r Round
	var created, nom, pub, vote int64
	var winners string
	if err := sc.Scan(&r.ID, &r.GuildID, &r.Title, &r.Status, &r.CreatedBy, &created, &nom, &pub, &vote,
		&r.EnablePublic, &r.EnableAdmin, &r.WeightPublic, &r.WeightAdmin, &r.VacancyCount, &r.TieBreak, &r.RequireConfirm,
		&r.EntryChannelID, &r.EntryMessageID, &r.PublicChannelID, &r.PublicMessageID, &r.PublicityChannelID, &r.PublicityMessageID,
		&r.ResultChannelID, &r.ResultMessageID, &r.NominateNotifyID, &r.VoteNotifyID, &winners); err != nil {
		return nil, err
	}
	r.CreatedAt, r.NominateDeadline, r.PublicityDeadline, r.VoteDeadline = time.Unix(created, 0), time.Unix(nom, 0), time.Unix(pub, 0), time.Unix(vote, 0)
	if winners != "" {
		_ = json.Unmarshal([]byte(winners), &r.Winners)
	}
	return &r, nil
}

// createRound 新建一场（状态 nominating），返回编号。
func (s *electionStore) createRound(ctx context.Context, r *Round) (int64, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO election_rounds(guild_id,title,status,created_by,created_at,nominate_deadline,publicity_deadline,vote_deadline,
enable_public,enable_admin,weight_public,weight_admin,vacancy_count,tie_break,require_confirm,entry_channel_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.GuildID, r.Title, StNominating, r.CreatedBy, r.CreatedAt.Unix(), r.NominateDeadline.Unix(), r.PublicityDeadline.Unix(), r.VoteDeadline.Unix(),
		r.EnablePublic, r.EnableAdmin, r.WeightPublic, r.WeightAdmin, r.VacancyCount, r.TieBreak, r.RequireConfirm, r.EntryChannelID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *electionStore) round(ctx context.Context, id int64) (*Round, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	r, err := scanRound(s.db.QueryRowContext(ctx, `SELECT `+roundCols+` FROM election_rounds WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoRound
	}
	return r, err
}

// rounds 按状态列出（guildID 为空＝所有服务器）。新的在前；byAge 为真时旧的在前（调度器用）。
func (s *electionStore) rounds(ctx context.Context, guildID string, statuses []string, oldFirst bool) ([]*Round, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	if len(statuses) == 0 {
		return nil, nil
	}
	q := `SELECT ` + roundCols + ` FROM election_rounds WHERE status IN (?` + strings.Repeat(",?", len(statuses)-1) + `)`
	args := make([]any, 0, len(statuses)+1)
	for _, st := range statuses {
		args = append(args, st)
	}
	if guildID != "" {
		q += ` AND guild_id=?`
		args = append(args, guildID)
	}
	if oldFirst {
		q += ` ORDER BY created_at, id`
	} else {
		q += ` ORDER BY created_at DESC, id DESC`
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Round
	for rows.Next() {
		r, err := scanRound(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// 能被 setField 改的列（防止拼错列名）。
var roundFields = map[string]bool{
	"entry_message_id": true, "public_channel_id": true, "public_message_id": true,
	"publicity_channel_id": true, "publicity_message_id": true, "result_channel_id": true, "result_message_id": true,
	"nominate_notify_message_id": true, "vote_notify_message_id": true,
}

func (s *electionStore) setField(ctx context.Context, id int64, col, val string) error {
	if !roundFields[col] {
		return errors.New("不能改的列 " + col)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE election_rounds SET `+col+`=? WHERE id=?`, val, id)
	return err
}

// transition 只在当前状态是 from 之一时改成 to。返回是否改了（保证同一步只推进一次）。
func (s *electionStore) transition(ctx context.Context, id int64, to string, from ...string) (bool, error) {
	if len(from) == 0 {
		return false, errors.New("没写原状态")
	}
	args := []any{to, id}
	for _, f := range from {
		args = append(args, f)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE election_rounds SET status=? WHERE id=? AND status IN (?`+strings.Repeat(",?", len(from)-1)+`)`, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *electionStore) setVoteDeadline(ctx context.Context, id int64, t time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE election_rounds SET vote_deadline=? WHERE id=?`, t.Unix(), id)
	return err
}

func (s *electionStore) setWinners(ctx context.Context, id int64, winners []string) error {
	b, _ := json.Marshal(append([]string{}, winners...))
	_, err := s.db.ExecContext(ctx, `UPDATE election_rounds SET winner_user_ids=? WHERE id=?`, string(b), id)
	return err
}

// ---- 自荐 ----

// upsertNomination 新增或改自荐宣言（改宣言保留原报名时间和先后）。返回是不是第一次报名。
func (s *electionStore) upsertNomination(ctx context.Context, roundID int64, userID, statement string) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	now := time.Now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO election_nominations(round_id,user_id,statement,created_at,seq) VALUES(?,?,?,?,?)
ON CONFLICT(round_id,user_id) DO NOTHING`, roundID, userID, statement, now.Unix(), now.UnixNano())
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return true, nil
	}
	_, err = s.db.ExecContext(ctx, `UPDATE election_nominations SET statement=? WHERE round_id=? AND user_id=?`, statement, roundID, userID)
	return false, err
}

// nominations 一场的自荐（activeOnly＝只要没被打回的），按报名先后。
func (s *electionStore) nominations(ctx context.Context, roundID int64, activeOnly bool) ([]Nomination, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	q := `SELECT user_id,statement,created_at,rejected,reject_reason,rejected_by FROM election_nominations WHERE round_id=?`
	if activeOnly {
		q += ` AND rejected=0`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY seq, created_at, user_id`, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Nomination
	for rows.Next() {
		var n Nomination
		var created int64
		if err := rows.Scan(&n.UserID, &n.Statement, &created, &n.Rejected, &n.RejectReason, &n.RejectedBy); err != nil {
			return nil, err
		}
		n.CreatedAt = time.Unix(created, 0)
		out = append(out, n)
	}
	return out, rows.Err()
}

// nomination 某人的自荐；没有返回 nil。
func (s *electionStore) nomination(ctx context.Context, roundID int64, userID string) (*Nomination, error) {
	list, err := s.nominations(ctx, roundID, false)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].UserID == userID {
			return &list[i], nil
		}
	}
	return nil, nil
}

func (s *electionStore) countNominations(ctx context.Context, roundID int64, activeOnly bool) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	q := `SELECT COUNT(*) FROM election_nominations WHERE round_id=?`
	if activeOnly {
		q += ` AND rejected=0`
	}
	var n int
	err := s.db.QueryRowContext(ctx, q, roundID).Scan(&n)
	return n, err
}

// reject 打回；restore 恢复。返回是否有变化。
func (s *electionStore) reject(ctx context.Context, roundID int64, userID, by, reason string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE election_nominations SET rejected=1, reject_reason=?, rejected_by=?, rejected_at=?
WHERE round_id=? AND user_id=? AND rejected=0`, reason, by, time.Now().Unix(), roundID, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *electionStore) restore(ctx context.Context, roundID int64, userID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE election_nominations SET rejected=0, reject_reason='', rejected_by='', rejected_at=0
WHERE round_id=? AND user_id=? AND rejected=1`, roundID, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *electionStore) clearNominations(ctx context.Context, roundID int64) (int64, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM election_nominations WHERE round_id=?`, roundID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- 投票 ----

// replaceVotes 记录或覆盖某人某类的票（一人一票，多选）。candidates 为空＝清空。
func (s *electionStore) replaceVotes(ctx context.Context, roundID int64, kind, voterID string, candidates []string) error {
	if err := s.init(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM election_votes WHERE round_id=? AND kind=? AND voter_id=?`, roundID, kind, voterID); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	for _, c := range candidates {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO election_votes(round_id,kind,voter_id,candidate_id,created_at) VALUES(?,?,?,?,?)`,
			roundID, kind, voterID, c, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// castIfVoting 只在场次还在投票中、没过截止时记票（防止结算那一刻还在写票）。返回 false＝不在投票阶段。
func (s *electionStore) castIfVoting(ctx context.Context, roundID int64, kind, voterID string, candidates []string, now time.Time) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var status string
	var deadline int64
	if err := tx.QueryRowContext(ctx, `SELECT status, vote_deadline FROM election_rounds WHERE id=?`, roundID).Scan(&status, &deadline); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, errNoRound
		}
		return false, err
	}
	if status != StVoting || now.Unix() > deadline {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM election_votes WHERE round_id=? AND kind=? AND voter_id=?`, roundID, kind, voterID); err != nil {
		return false, err
	}
	for _, c := range candidates {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO election_votes(round_id,kind,voter_id,candidate_id,created_at) VALUES(?,?,?,?,?)`,
			roundID, kind, voterID, c, now.UnixMilli()); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (s *electionStore) selections(ctx context.Context, roundID int64, kind, voterID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT candidate_id FROM election_votes WHERE round_id=? AND kind=? AND voter_id=?`, roundID, kind, voterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *electionStore) tally(ctx context.Context, roundID int64, kind string) (Tally, error) {
	t := Tally{Counts: map[string]int{}}
	if err := s.init(); err != nil {
		return t, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT candidate_id, COUNT(*) FROM election_votes WHERE round_id=? AND kind=? GROUP BY candidate_id`, roundID, kind)
	if err != nil {
		return t, err
	}
	for rows.Next() {
		var c string
		var n int
		if err := rows.Scan(&c, &n); err != nil {
			rows.Close()
			return t, err
		}
		t.Counts[c] = n
		t.TotalVotes += n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return t, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT voter_id) FROM election_votes WHERE round_id=? AND kind=?`, roundID, kind).Scan(&t.Voters)
	return t, err
}

// votersByCandidate 每个候选人的投票人（按投票先后），实名公示用。
func (s *electionStore) votersByCandidate(ctx context.Context, roundID int64, kind string) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT candidate_id, voter_id FROM election_votes WHERE round_id=? AND kind=? ORDER BY created_at, voter_id`, roundID, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var c, v string
		if err := rows.Scan(&c, &v); err != nil {
			return nil, err
		}
		out[c] = append(out[c], v)
	}
	return out, rows.Err()
}

func (s *electionStore) clearVotes(ctx context.Context, roundID int64) (int64, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM election_votes WHERE round_id=?`, roundID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- 管理内投子区 ----

func (s *electionStore) saveAdminThread(ctx context.Context, roundID int64, t AdminThread) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO election_admin_threads(round_id,channel_id,thread_id,message_id) VALUES(?,?,?,?)
ON CONFLICT(round_id,channel_id) DO UPDATE SET thread_id=excluded.thread_id, message_id=excluded.message_id`, roundID, t.ChannelID, t.ThreadID, t.MessageID)
	return err
}

func (s *electionStore) adminThreads(ctx context.Context, roundID int64) ([]AdminThread, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id, thread_id, message_id FROM election_admin_threads WHERE round_id=?`, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminThread
	for rows.Next() {
		var t AdminThread
		if err := rows.Scan(&t.ChannelID, &t.ThreadID, &t.MessageID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
