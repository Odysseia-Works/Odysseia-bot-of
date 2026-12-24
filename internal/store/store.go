// Package store 是 bot 自己的 SQLite 数据库：待确认的操作、处罚记录、操作日志。
// 操作日志（oplog）只能追加，数据库触发器禁止修改和删除。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct{ db *sql.DB }

// schema 建表语句。oplog.shipped 是当初想把日志发到异地时留的列，那件事没有做，代码里不读也不写；
// 已经上线的数据库里有这一列，所以不改表结构，留着它（异地留档现在靠 deploy/ 里的定时备份）。
const schema = `
CREATE TABLE IF NOT EXISTS actions (
  id          TEXT PRIMARY KEY,
  created_at  INTEGER NOT NULL,
  guild_id    TEXT NOT NULL,
  channel_id  TEXT NOT NULL DEFAULT '',
  actor_id    TEXT NOT NULL,
  kind        TEXT NOT NULL,
  payload     TEXT NOT NULL,
  status      TEXT NOT NULL,
  approver_id TEXT NOT NULL DEFAULT '',
  updated_at  INTEGER NOT NULL,
  expires_at  INTEGER NOT NULL DEFAULT 0,
  result      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS actions_actor ON actions(actor_id, kind, created_at);
CREATE INDEX IF NOT EXISTS actions_status ON actions(status, expires_at);

CREATE TABLE IF NOT EXISTS punishments (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  action_id     TEXT NOT NULL DEFAULT '',
  guild_id      TEXT NOT NULL,
  user_id       TEXT NOT NULL,
  kind          TEXT NOT NULL,
  reason        TEXT NOT NULL DEFAULT '',
  ref           TEXT NOT NULL DEFAULT '',
  actor_id      TEXT NOT NULL,
  created_at    INTEGER NOT NULL,
  expires_at    INTEGER NOT NULL DEFAULT 0,
  revoked_at    INTEGER NOT NULL DEFAULT 0,
  revoked_by    TEXT NOT NULL DEFAULT '',
  revoke_reason TEXT NOT NULL DEFAULT '',
  lifted_at     INTEGER NOT NULL DEFAULT 0,
  source        TEXT NOT NULL DEFAULT 'bot'
);
CREATE INDEX IF NOT EXISTS punish_user ON punishments(user_id, created_at);
CREATE INDEX IF NOT EXISTS punish_expiry ON punishments(kind, expires_at, revoked_at, lifted_at);

CREATE TABLE IF NOT EXISTS oplog (
  seq       INTEGER PRIMARY KEY AUTOINCREMENT,
  ts        INTEGER NOT NULL,
  action_id TEXT NOT NULL DEFAULT '',
  actor_id  TEXT NOT NULL DEFAULT '',
  event     TEXT NOT NULL,
  detail    TEXT NOT NULL DEFAULT '',
  shipped   INTEGER NOT NULL DEFAULT 0
);
CREATE TRIGGER IF NOT EXISTS oplog_no_delete BEFORE DELETE ON oplog
BEGIN SELECT RAISE(ABORT, 'oplog 只能追加'); END;
CREATE TRIGGER IF NOT EXISTS oplog_no_update BEFORE UPDATE OF ts, action_id, actor_id, event, detail ON oplog
BEGIN SELECT RAISE(ABORT, 'oplog 只能追加'); END;

CREATE TABLE IF NOT EXISTS approvals (
  action_id TEXT NOT NULL,
  user_id   TEXT NOT NULL,
  ts        INTEGER NOT NULL,
  PRIMARY KEY (action_id, user_id)
);

CREATE TABLE IF NOT EXISTS role_panels (
  message_id TEXT PRIMARY KEY,
  guild_id   TEXT NOT NULL,
  channel_id TEXT NOT NULL,
  role_ids   TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS role_applications (
  id                TEXT PRIMARY KEY,
  guild_id          TEXT NOT NULL,
  channel_id        TEXT NOT NULL DEFAULT '',
  user_id           TEXT NOT NULL,
  role_id           TEXT NOT NULL,
  reason            TEXT NOT NULL DEFAULT '',
  status            TEXT NOT NULL,
  created_at        INTEGER NOT NULL,
  expires_at        INTEGER NOT NULL,
  review_channel_id TEXT NOT NULL DEFAULT '',
  review_message_id TEXT NOT NULL DEFAULT '',
  resolved_at       INTEGER NOT NULL DEFAULT 0,
  resolved_by       TEXT NOT NULL DEFAULT '',
  result            TEXT NOT NULL DEFAULT ''
);
-- 同一人同一组同时只能有一个进行中的申请
CREATE UNIQUE INDEX IF NOT EXISTS role_app_one_pending ON role_applications(guild_id, user_id, role_id) WHERE status='pending';
CREATE INDEX IF NOT EXISTS role_app_expiry ON role_applications(status, expires_at);

CREATE TABLE IF NOT EXISTS role_votes (
  app_id     TEXT NOT NULL,
  voter_id   TEXT NOT NULL,
  vote       TEXT NOT NULL,
  reason     TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (app_id, voter_id)
);

CREATE TABLE IF NOT EXISTS kv (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);
`

func Open(path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite 单写，避免锁冲突
	if _, err := db.Exec(schema + reasonSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("建表失败：%w", err)
	}
	st := &Store{db: db}
	if err := st.migratePunishments(); err != nil {
		db.Close()
		return nil, err
	}
	return st, nil
}

func (s *Store) Close() error { return s.db.Close() }

// ---- 操作 ----

type ActionRow struct {
	ID         string
	CreatedAt  time.Time
	GuildID    string
	ChannelID  string
	ActorID    string
	Kind       string
	Payload    json.RawMessage
	Status     string
	ApproverID string
	ExpiresAt  time.Time
	Result     string
}

const (
	StatusPending  = "pending"  // 等发起人点确认
	StatusApproval = "approval" // 等第二个人批准
	StatusRunning  = "running"
	StatusDone     = "done"
	StatusFailed   = "failed"
	StatusCanceled = "canceled"
	StatusRejected = "rejected" // 批准人驳回
	StatusExpired  = "expired"
)

func (s *Store) InsertAction(ctx context.Context, a ActionRow) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `INSERT INTO actions(id,created_at,guild_id,channel_id,actor_id,kind,payload,status,updated_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		a.ID, now, a.GuildID, a.ChannelID, a.ActorID, a.Kind, string(a.Payload), a.Status, now, unix(a.ExpiresAt))
	return err
}

var ErrStale = errors.New("这个操作已经处理过或已过期")

// Transition 把操作从 from 状态改到 to 状态；如果当前不是 from（比如被别人抢先点了），返回 ErrStale。
// 这保证同一张卡只会被执行一次。
func (s *Store) Transition(ctx context.Context, id, from, to, approver, result string, newExpiry time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE actions SET status=?, approver_id=CASE WHEN ?<>'' THEN ? ELSE approver_id END, result=?, updated_at=?, expires_at=? WHERE id=? AND status=?`,
		to, approver, approver, result, time.Now().Unix(), unix(newExpiry), id, from)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrStale
	}
	return nil
}

func (s *Store) GetAction(ctx context.Context, id string) (*ActionRow, error) {
	var a ActionRow
	var created, exp int64
	var payload string
	err := s.db.QueryRowContext(ctx, `SELECT id,created_at,guild_id,channel_id,actor_id,kind,payload,status,approver_id,expires_at,result FROM actions WHERE id=?`, id).
		Scan(&a.ID, &created, &a.GuildID, &a.ChannelID, &a.ActorID, &a.Kind, &payload, &a.Status, &a.ApproverID, &exp, &a.Result)
	if err != nil {
		return nil, err
	}
	a.CreatedAt = time.Unix(created, 0)
	a.ExpiresAt = fromUnix(exp)
	a.Payload = json.RawMessage(payload)
	return &a, nil
}

// CountRecent 发起人在 since 之后成功（或正在等批准）做了几次 kind。用来限频。
func (s *Store) CountRecent(ctx context.Context, actorID, kind string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM actions WHERE actor_id=? AND kind=? AND created_at>=? AND status IN ('done','running','approval')`,
		actorID, kind, since.Unix()).Scan(&n)
	return n, err
}

// SumTargetsRecent 发起人在 since 之后成功（或正在执行、等批准）的 kind 操作累计动了多少人（payload 里 targets 的个数）。
// exceptID 是正在判断的这一次（确认时它已经在库里），不算进去。用来限每日累计人数。
func (s *Store) SumTargetsRecent(ctx context.Context, actorID, kind string, since time.Time, exceptID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(COALESCE(json_array_length(payload,'$.targets'),0)),0) FROM actions
		WHERE actor_id=? AND kind=? AND created_at>=? AND status IN ('done','running','approval') AND id<>?`,
		actorID, kind, since.Unix(), exceptID).Scan(&n)
	return n, err
}

// ExpireStale 把过期的待确认、待批准操作标成过期，返回被标的 ID。
func (s *Store) ExpireStale(ctx context.Context, now time.Time) ([]ActionRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,actor_id,kind,status FROM actions WHERE status IN ('pending','approval') AND expires_at>0 AND expires_at<?`, now.Unix())
	if err != nil {
		return nil, err
	}
	var list []ActionRow
	for rows.Next() {
		var a ActionRow
		if err := rows.Scan(&a.ID, &a.ActorID, &a.Kind, &a.Status); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, a)
	}
	rows.Close()
	var out []ActionRow
	for _, a := range list {
		if err := s.Transition(ctx, a.ID, a.Status, StatusExpired, "", "过期", time.Time{}); err == nil {
			out = append(out, a)
		}
	}
	return out, nil
}

// ---- 处罚记录 ----

type Punishment struct {
	ID           int64
	ActionID     string
	GuildID      string
	UserID       string
	Kind         string // timeout / warn / ban / kick
	Reason       string
	Ref          string
	ActorID      string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	RevokedAt    time.Time
	RevokedBy    string
	RevokeReason string
	LiftedAt     time.Time
	Source       string
	// Quiet 不公示：公示区、发起频道都不发，只进处罚留痕区和记录。
	// 撤销、解封这条处罚时也不公开发。
	Quiet bool
}

// HistorySourcePrefix 开头的 source 是从别的 bot 的处罚公示整理导入的历史记录（如 "history:Odysseia-Main"）。
// 这些记录只供查看：到期摘警告身份组、判断「还有没有别的有效警告」都不看它们，bot 不会因为它们做任何动作。
const HistorySourcePrefix = "history:"

// IsHistorySource source 是不是导入的历史记录。
func IsHistorySource(source string) bool { return strings.HasPrefix(source, HistorySourcePrefix) }

// notHistory 拼进会触发自动动作的查询里，排除导入的历史记录。
const notHistory = ` AND source NOT LIKE 'history:%'`

func (s *Store) InsertPunishment(ctx context.Context, p Punishment) (int64, error) {
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now()
	}
	if p.Source == "" {
		p.Source = "bot"
	}
	quiet := 0
	if p.Quiet {
		quiet = 1
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO punishments(action_id,guild_id,user_id,kind,reason,ref,actor_id,created_at,expires_at,source,quiet) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		p.ActionID, p.GuildID, p.UserID, p.Kind, p.Reason, p.Ref, p.ActorID, p.CreatedAt.Unix(), unix(p.ExpiresAt), p.Source, quiet)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

const punishCols = `id,action_id,guild_id,user_id,kind,reason,ref,actor_id,created_at,expires_at,revoked_at,revoked_by,revoke_reason,lifted_at,source,quiet`

func scanPunishment(sc interface{ Scan(...any) error }) (*Punishment, error) {
	var p Punishment
	var c, e, r, l, q int64
	if err := sc.Scan(&p.ID, &p.ActionID, &p.GuildID, &p.UserID, &p.Kind, &p.Reason, &p.Ref, &p.ActorID, &c, &e, &r, &p.RevokedBy, &p.RevokeReason, &l, &p.Source, &q); err != nil {
		return nil, err
	}
	p.Quiet = q != 0
	p.CreatedAt, p.ExpiresAt, p.RevokedAt, p.LiftedAt = time.Unix(c, 0), fromUnix(e), fromUnix(r), fromUnix(l)
	return &p, nil
}

func (s *Store) GetPunishment(ctx context.Context, id int64) (*Punishment, error) {
	return scanPunishment(s.db.QueryRowContext(ctx, `SELECT `+punishCols+` FROM punishments WHERE id=?`, id))
}

func (s *Store) ListPunishments(ctx context.Context, userID string, limit int) ([]*Punishment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+punishCols+` FROM punishments WHERE user_id=? ORDER BY created_at DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Punishment
	for rows.Next() {
		p, err := scanPunishment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PunishFilter /查记录 的筛选条件。空字段不筛。
type PunishFilter struct {
	GuildID string
	UserID  string
	Kind    string
}

func (f PunishFilter) where() (string, []any) {
	w, args := " WHERE 1=1", []any{}
	if f.GuildID != "" {
		w += " AND (guild_id=? OR guild_id='')"
		args = append(args, f.GuildID)
	}
	if f.UserID != "" {
		w += " AND user_id=?"
		args = append(args, f.UserID)
	}
	if f.Kind != "" {
		w += " AND kind=?"
		args = append(args, f.Kind)
	}
	return w, args
}

// SearchPunishments 按条件从新到旧列处罚记录，返回这一页和总条数。
func (s *Store) SearchPunishments(ctx context.Context, f PunishFilter, offset, limit int) ([]*Punishment, int, error) {
	w, args := f.where()
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM punishments`+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+punishCols+` FROM punishments`+w+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []*Punishment
	for rows.Next() {
		p, err := scanPunishment(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, p)
	}
	return out, total, rows.Err()
}

// RevokePunishment 撤销一条处罚（只能撤一次）。
func (s *Store) RevokePunishment(ctx context.Context, id int64, by, reason string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE punishments SET revoked_at=?, revoked_by=?, revoke_reason=? WHERE id=? AND revoked_at=0`, time.Now().Unix(), by, reason, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrStale
	}
	return nil
}

// DueWarnings 返回已到期、还没摘掉警告身份组的警告。
func (s *Store) DueWarnings(ctx context.Context, now time.Time) ([]*Punishment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+punishCols+` FROM punishments WHERE kind='warn' AND expires_at>0 AND expires_at<=? AND revoked_at=0 AND lifted_at=0`+notHistory+` LIMIT 200`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Punishment
	for rows.Next() {
		p, err := scanPunishment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// LongTimeouts 还有效（没撤销、没解除、没到期）、时长超过 minSpan 的禁言记录，不算导入的历史记录。
// 超过 Discord 单次超时上限（28 天）的禁言要 bot 到期前续超时，续期循环用它找要看的记录。
func (s *Store) LongTimeouts(ctx context.Context, now time.Time, minSpan time.Duration) ([]*Punishment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+punishCols+` FROM punishments WHERE kind='timeout' AND expires_at>? AND expires_at-created_at>? AND revoked_at=0 AND lifted_at=0`+notHistory+` ORDER BY id LIMIT 500`,
		now.Unix(), int64(minSpan/time.Second))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Punishment
	for rows.Next() {
		p, err := scanPunishment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ActiveWarning 这个人在这个服务器上是否还有其他没到期、没撤销的警告（摘身份组前要查）。
func (s *Store) ActiveWarning(ctx context.Context, guildID, userID string, exceptID int64, now time.Time) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM punishments WHERE kind='warn' AND guild_id=? AND user_id=? AND id<>? AND revoked_at=0 AND lifted_at=0 AND (expires_at=0 OR expires_at>?)`+notHistory,
		guildID, userID, exceptID, now.Unix()).Scan(&n)
	return n > 0, err
}

// CountActiveKind 这个人某种记录（所有服务器合计）还有几条没撤销的，不算导入的历史记录（aff 记次用）。
func (s *Store) CountActiveKind(ctx context.Context, userID, kind string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM punishments WHERE kind=? AND user_id=? AND revoked_at=0`+notHistory, kind, userID).Scan(&n)
	return n, err
}

// PunishmentsByAction 同一个操作写下的全部处罚记录（比如 aff 处罚的禁言、附加警告和记次）。
func (s *Store) PunishmentsByAction(ctx context.Context, actionID string) ([]*Punishment, error) {
	if actionID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+punishCols+` FROM punishments WHERE action_id=? ORDER BY id`, actionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Punishment
	for rows.Next() {
		p, err := scanPunishment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) MarkLifted(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE punishments SET lifted_at=? WHERE id=?`, time.Now().Unix(), id)
	return err
}

// ---- 操作日志 ----

func (s *Store) Log(ctx context.Context, actionID, actorID, event string, detail any) error {
	var d string
	switch v := detail.(type) {
	case nil:
	case string:
		d = v
	default:
		b, _ := json.Marshal(v)
		d = string(b)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO oplog(ts,action_id,actor_id,event,detail) VALUES(?,?,?,?,?)`, time.Now().Unix(), actionID, actorID, event, d)
	return err
}

// ---- 键值（暂停开关等） ----

func (s *Store) Get(ctx context.Context, k string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT v FROM kv WHERE k=?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) Set(ctx context.Context, k, v string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}

func (s *Store) DB() *sql.DB { return s.db }

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// ErrAlreadyApproved 同一个人对同一个操作重复批准。
var ErrAlreadyApproved = errors.New("已经批准过了")

// AddApproval 记一位批准人，返回目前所有批准人（按时间）。
func (s *Store) AddApproval(ctx context.Context, actionID, userID string) ([]string, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO approvals(action_id, user_id, ts) VALUES(?,?,?)`, actionID, userID, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrAlreadyApproved
	}
	return s.Approvals(ctx, actionID)
}

// RemoveApproval 作废一位批准人的批准（他已经没有批准权限）。
func (s *Store) RemoveApproval(ctx context.Context, actionID, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM approvals WHERE action_id=? AND user_id=?`, actionID, userID)
	return err
}

// Approvals 一个操作目前的批准人。
func (s *Store) Approvals(ctx context.Context, actionID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id FROM approvals WHERE action_id=? ORDER BY ts, user_id`, actionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// migratePunishments 给旧库的 punishments 补 quiet 列（不公示）。重复执行没有副作用。
func (s *Store) migratePunishments() error {
	have, err := s.columns("punishments")
	if err != nil {
		return err
	}
	if !have["quiet"] {
		if _, err := s.db.Exec(`ALTER TABLE punishments ADD COLUMN quiet INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("给 punishments 补列 quiet：%w", err)
		}
	}
	return nil
}
