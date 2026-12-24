package invite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
)

// 受控邀请的数据都存在 bot 的数据库里（表结构与 TPB 的 controlledInvite.sqlite 对应，时间改成 Unix 秒）。
// 「同一人同一分服只能有一个有效邀请码」由部分唯一索引保证（TPB 用的是预占位表）。
const schema = `
CREATE TABLE IF NOT EXISTS invite_requests (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  main_guild_id TEXT NOT NULL,
  sub_guild_id  TEXT NOT NULL,
  owner_user_id TEXT NOT NULL,
  invite_code   TEXT NOT NULL,
  invite_url    TEXT NOT NULL,
  status        TEXT NOT NULL DEFAULT 'active',   -- active / consumed / expired / revoked / suspect / misused
  created_at    INTEGER NOT NULL,
  expires_at    INTEGER NOT NULL,
  consumed_at   INTEGER NOT NULL DEFAULT 0,
  suspect_at    INTEGER NOT NULL DEFAULT 0,
  misuse_at     INTEGER NOT NULL DEFAULT 0,
  tpb_id        INTEGER UNIQUE                    -- 从 TPB 导入的原编号，重复导入不重复写
);
CREATE UNIQUE INDEX IF NOT EXISTS invite_requests_one_active ON invite_requests(main_guild_id, sub_guild_id, owner_user_id) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS invite_requests_status ON invite_requests(status, expires_at);
CREATE INDEX IF NOT EXISTS invite_requests_owner ON invite_requests(main_guild_id, owner_user_id, status);

CREATE TABLE IF NOT EXISTS invite_cooldowns (
  main_guild_id TEXT NOT NULL,
  sub_guild_id  TEXT NOT NULL,
  user_id       TEXT NOT NULL,
  next_at       INTEGER NOT NULL,
  PRIMARY KEY (main_guild_id, sub_guild_id, user_id)
);

CREATE TABLE IF NOT EXISTS invite_blacklist (
  main_guild_id     TEXT NOT NULL,
  user_id           TEXT NOT NULL,
  sub_guild_id      TEXT NOT NULL DEFAULT '',     -- '' 表示全部分服
  reason            TEXT NOT NULL DEFAULT '',
  source_request_id INTEGER NOT NULL DEFAULT 0,
  created_by        TEXT NOT NULL DEFAULT 'admin', -- system / admin（TPB 导入的）/ 管理的用户 ID
  created_at        INTEGER NOT NULL,
  expires_at        INTEGER NOT NULL DEFAULT 0,   -- 0 表示永久
  PRIMARY KEY (main_guild_id, user_id, sub_guild_id)
);
`

// 邀请码记录的状态（和 TPB 一样）。
const (
	stActive   = "active"
	stConsumed = "consumed"
	stExpired  = "expired"
	stRevoked  = "revoked"
	stSuspect  = "suspect"
	stMisused  = "misused"
)

// createdBySystem 系统自动拉黑。
const createdBySystem = "system"

var errActiveExists = errors.New("已经有一个有效的邀请码")

type request struct {
	ID         int64
	MainGuild  string
	SubGuild   string
	Owner      string
	Code       string
	URL        string
	Status     string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	ConsumedAt time.Time
}

type blackEntry struct {
	UserID    string
	SubGuild  string
	Reason    string
	CreatedBy string
	CreatedAt time.Time
}

type inviteStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

// EnsureTables 建表（导入程序也用）。
func EnsureTables(db *sql.DB) error {
	_, err := db.Exec(schema)
	return err
}

func (s *inviteStore) init() error {
	s.once.Do(func() { s.err = EnsureTables(s.db) })
	return s.err
}

func unixTime(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

const reqCols = `id, main_guild_id, sub_guild_id, owner_user_id, invite_code, invite_url, status, created_at, expires_at, consumed_at`

func scanReq(sc interface{ Scan(...any) error }) (*request, error) {
	var r request
	var c, e, u int64
	if err := sc.Scan(&r.ID, &r.MainGuild, &r.SubGuild, &r.Owner, &r.Code, &r.URL, &r.Status, &c, &e, &u); err != nil {
		return nil, err
	}
	r.CreatedAt, r.ExpiresAt, r.ConsumedAt = unixTime(c), unixTime(e), unixTime(u)
	return &r, nil
}

func (s *inviteStore) queryReqs(ctx context.Context, q string, args ...any) ([]*request, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+reqCols+` FROM invite_requests `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*request
	for rows.Next() {
		r, err := scanReq(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// activeByOwner 这个人在这个分服的有效邀请码，没有返回 nil。
func (s *inviteStore) activeByOwner(ctx context.Context, main, sub, user string) (*request, error) {
	list, err := s.queryReqs(ctx, `WHERE main_guild_id=? AND sub_guild_id=? AND owner_user_id=? AND status='active' LIMIT 1`, main, sub, user)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return list[0], nil
}

// activeByOwnerAll 这个人在所有分服的有效邀请码。
func (s *inviteStore) activeByOwnerAll(ctx context.Context, main, user string) ([]*request, error) {
	return s.queryReqs(ctx, `WHERE main_guild_id=? AND owner_user_id=? AND status='active' ORDER BY id`, main, user)
}

// activeForSub 分服里还没结果的邀请码（active 和 suspect），新的在前。
func (s *inviteStore) activeForSub(ctx context.Context, sub string) ([]*request, error) {
	return s.queryReqs(ctx, `WHERE sub_guild_id=? AND status IN ('active','suspect') ORDER BY created_at DESC`, sub)
}

// activeNotExpiringSoon 离过期还有 buffer 以上的 active 邀请码（巡检用）。
func (s *inviteStore) activeNotExpiringSoon(ctx context.Context, now time.Time, buffer time.Duration) ([]*request, error) {
	return s.queryReqs(ctx, `WHERE status='active' AND expires_at > ? ORDER BY id`, now.Add(buffer).Unix())
}

func (s *inviteStore) suspects(ctx context.Context) ([]*request, error) {
	return s.queryReqs(ctx, `WHERE status='suspect' ORDER BY id`)
}

// insertRequest 记一条新邀请码。同一人同一分服已经有有效的就返回 errActiveExists。
func (s *inviteStore) insertRequest(ctx context.Context, r *request) error {
	if err := s.init(); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO invite_requests(main_guild_id,sub_guild_id,owner_user_id,invite_code,invite_url,status,created_at,expires_at) VALUES(?,?,?,?,?,'active',?,?)`,
		r.MainGuild, r.SubGuild, r.Owner, r.Code, r.URL, r.CreatedAt.Unix(), r.ExpiresAt.Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") || strings.Contains(err.Error(), "constraint") {
			return errActiveExists
		}
		return err
	}
	r.ID, _ = res.LastInsertId()
	return nil
}

// setStatus 把一条记录从 from 改成 to（只改一次）。返回是否改到了。
func (s *inviteStore) setStatus(ctx context.Context, id int64, from, to string, now time.Time) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	extra := ""
	switch to {
	case stConsumed:
		extra = ", consumed_at=?"
	case stSuspect:
		extra = ", suspect_at=?"
	case stMisused:
		extra = ", misuse_at=?"
	}
	args := []any{to}
	if extra != "" {
		args = append(args, now.Unix())
	}
	args = append(args, id, from)
	res, err := s.db.ExecContext(ctx, `UPDATE invite_requests SET status=?`+extra+` WHERE id=? AND status=?`, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// expireDue 把已经过期的 active 记录标成 expired，返回条数。
func (s *inviteStore) expireDue(ctx context.Context, now time.Time) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE invite_requests SET status='expired' WHERE status='active' AND expires_at <= ?`, now.Unix())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// revokeActive 撤销这个人的有效邀请码（sub 为空＝所有分服），返回被撤销的记录。
func (s *inviteStore) revokeActive(ctx context.Context, main, sub, user string) ([]*request, error) {
	q, args := `WHERE main_guild_id=? AND owner_user_id=? AND status='active'`, []any{main, user}
	if sub != "" {
		q += ` AND sub_guild_id=?`
		args = append(args, sub)
	}
	list, err := s.queryReqs(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	var out []*request
	for _, r := range list {
		ok, err := s.setStatus(ctx, r.ID, stActive, stRevoked, time.Now())
		if err != nil {
			return out, err
		}
		if ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// ---- 冷却 ----

func (s *inviteStore) cooldown(ctx context.Context, main, sub, user string) (time.Time, error) {
	if err := s.init(); err != nil {
		return time.Time{}, err
	}
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT next_at FROM invite_cooldowns WHERE main_guild_id=? AND sub_guild_id=? AND user_id=?`, main, sub, user).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return unixTime(n), err
}

func (s *inviteStore) setCooldown(ctx context.Context, main, sub, user string, next time.Time) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO invite_cooldowns(main_guild_id,sub_guild_id,user_id,next_at) VALUES(?,?,?,?)
ON CONFLICT(main_guild_id,sub_guild_id,user_id) DO UPDATE SET next_at=excluded.next_at`, main, sub, user, next.Unix())
	return err
}

// ---- 黑名单 ----

func (s *inviteStore) addBlacklist(ctx context.Context, main, user, sub, reason string, sourceID int64, by string, now time.Time) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO invite_blacklist(main_guild_id,user_id,sub_guild_id,reason,source_request_id,created_by,created_at,expires_at) VALUES(?,?,?,?,?,?,?,0)
ON CONFLICT(main_guild_id,user_id,sub_guild_id) DO UPDATE SET reason=excluded.reason, source_request_id=excluded.source_request_id,
  created_by=excluded.created_by, created_at=excluded.created_at, expires_at=0`, main, user, sub, reason, sourceID, by, now.Unix())
	return err
}

// removeBlacklist 移出黑名单。sub 为空＝这个人的所有条目（和 TPB 一样）。返回删了几条。
func (s *inviteStore) removeBlacklist(ctx context.Context, main, user, sub string) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	q, args := `DELETE FROM invite_blacklist WHERE main_guild_id=? AND user_id=?`, []any{main, user}
	if sub != "" {
		q += ` AND sub_guild_id=?`
		args = append(args, sub)
	}
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// blacklisted 这个人是否被禁止申请这个分服（全局条目或这个分服的条目，没过期）。
func (s *inviteStore) blacklisted(ctx context.Context, main, user, sub string, now time.Time) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM invite_blacklist WHERE main_guild_id=? AND user_id=? AND (sub_guild_id='' OR sub_guild_id=?)
AND (expires_at=0 OR expires_at > ?) LIMIT 1`, main, user, sub, now.Unix()).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *inviteStore) queryBlack(ctx context.Context, q string, args ...any) ([]blackEntry, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, sub_guild_id, reason, created_by, created_at FROM invite_blacklist `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []blackEntry
	for rows.Next() {
		var e blackEntry
		var c int64
		if err := rows.Scan(&e.UserID, &e.SubGuild, &e.Reason, &e.CreatedBy, &c); err != nil {
			return nil, err
		}
		e.CreatedAt = unixTime(c)
		out = append(out, e)
	}
	return out, rows.Err()
}

// blacklistOf 这个人的黑名单条目。
func (s *inviteStore) blacklistOf(ctx context.Context, main, user string) ([]blackEntry, error) {
	return s.queryBlack(ctx, `WHERE main_guild_id=? AND user_id=? ORDER BY created_at DESC`, main, user)
}

// blacklistList 黑名单列表：全局条目加上 sub 的条目；sub 为空列出全部。
// （TPB 不填分服时只列全局条目，而系统自动拉黑的都是分服条目，所以 TPB 那样会显示「黑名单为空」。）
func (s *inviteStore) blacklistList(ctx context.Context, main, sub string) ([]blackEntry, error) {
	if sub == "" {
		return s.queryBlack(ctx, `WHERE main_guild_id=? ORDER BY created_at DESC`, main)
	}
	return s.queryBlack(ctx, `WHERE main_guild_id=? AND (sub_guild_id='' OR sub_guild_id=?) ORDER BY created_at DESC`, main, sub)
}
