package verify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// 表和 Main 的 data/verify/verify.db 对应（时间都改成毫秒时间戳）：
//
//	verify_users          每人的最后通过时间、答题冷却、重置时间，以及自动升级要用的「待升级」标记
//	verify_attempts       每次交卷的记录（对错）
//	verify_sessions       进行中的答题（抽到的题、已选答案、当前第几题），重启后按钮照样能用
//	verify_guild_settings 自动升级开关（Main 的 /验证 暂停自动升级、恢复自动升级）
//
// 表在模块启动时建，不动 store.go。
const schema = `
CREATE TABLE IF NOT EXISTS verify_users (
  guild_id        TEXT NOT NULL,
  user_id         TEXT NOT NULL,
  last_success    INTEGER NOT NULL DEFAULT 0,
  cooldown_until  INTEGER NOT NULL DEFAULT 0,
  timeout_until   INTEGER NOT NULL DEFAULT 0,
  reset_at        INTEGER NOT NULL DEFAULT 0,
  granted_role    TEXT NOT NULL DEFAULT '',
  pending_upgrade INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (guild_id, user_id)
);
CREATE INDEX IF NOT EXISTS verify_users_pending ON verify_users(guild_id, pending_upgrade, last_success);

CREATE TABLE IF NOT EXISTS verify_attempts (
  guild_id TEXT NOT NULL,
  user_id  TEXT NOT NULL,
  ts       INTEGER NOT NULL,
  success  INTEGER NOT NULL,
  UNIQUE (guild_id, user_id, ts, success)
);

CREATE TABLE IF NOT EXISTS verify_sessions (
  guild_id   TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  sid        TEXT NOT NULL,
  data       TEXT NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (guild_id, user_id)
);

CREATE TABLE IF NOT EXISTS verify_guild_settings (
  guild_id     TEXT PRIMARY KEY,
  auto_upgrade INTEGER NOT NULL
);
`

var schemaMu sync.Mutex

// EnsureSchema 建表（重复调用没关系）。
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	schemaMu.Lock()
	defer schemaMu.Unlock()
	_, err := db.ExecContext(ctx, schema)
	return err
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMs(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.UnixMilli(n)
}

// userData 是一个人的答题情况。
type userData struct {
	LastSuccess   time.Time
	CooldownUntil time.Time
	ResetAt       time.Time
	GrantedRole   string
	Pending       bool
	Total         int // 总交卷次数
	Successes     int
}

func getUser(ctx context.Context, db *sql.DB, guildID, userID string) (userData, error) {
	var u userData
	var last, cd, reset int64
	var pending int
	err := db.QueryRowContext(ctx, `SELECT last_success, cooldown_until, reset_at, granted_role, pending_upgrade FROM verify_users WHERE guild_id=? AND user_id=?`,
		guildID, userID).Scan(&last, &cd, &reset, &u.GrantedRole, &pending)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return u, err
	}
	u.LastSuccess, u.CooldownUntil, u.ResetAt, u.Pending = fromMs(last), fromMs(cd), fromMs(reset), pending == 1
	err = db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(success),0) FROM verify_attempts WHERE guild_id=? AND user_id=?`,
		guildID, userID).Scan(&u.Total, &u.Successes)
	return u, err
}

// recordAttempt 记一次交卷。通过时记下最后通过时间、发了哪个组，发的是缓冲区就标成待升级。
func recordAttempt(ctx context.Context, db *sql.DB, guildID, userID string, success bool, now time.Time, grantedRole string, pending bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO verify_users(guild_id, user_id) VALUES(?,?)`, guildID, userID); err != nil {
		return err
	}
	ok := 0
	if success {
		ok = 1
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO verify_attempts(guild_id,user_id,ts,success) VALUES(?,?,?,?)`, guildID, userID, ms(now), ok); err != nil {
		return err
	}
	if success {
		p := 0
		if pending {
			p = 1
		}
		if _, err := tx.ExecContext(ctx, `UPDATE verify_users SET last_success=?, granted_role=?, pending_upgrade=? WHERE guild_id=? AND user_id=?`,
			ms(now), grantedRole, p, guildID, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// recentFailures 最近 window 内（重置之后）从最新一次往回数，连续答错了几次（Main 的 get_recent_failed_attempts）。
func recentFailures(ctx context.Context, db *sql.DB, guildID, userID string, now time.Time, window time.Duration) (int, error) {
	since := ms(now.Add(-window))
	var reset int64
	_ = db.QueryRowContext(ctx, `SELECT reset_at FROM verify_users WHERE guild_id=? AND user_id=?`, guildID, userID).Scan(&reset)
	if reset > since {
		since = reset
	}
	rows, err := db.QueryContext(ctx, `SELECT success FROM verify_attempts WHERE guild_id=? AND user_id=? AND ts>=? ORDER BY ts DESC`, guildID, userID, since)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var seq []bool
	for rows.Next() {
		var s int
		if err := rows.Scan(&s); err != nil {
			return 0, err
		}
		seq = append(seq, s == 1)
	}
	return countFailStreak(seq), rows.Err()
}

func setCooldown(ctx context.Context, db *sql.DB, guildID, userID string, until time.Time) error {
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO verify_users(guild_id, user_id) VALUES(?,?)`, guildID, userID); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `UPDATE verify_users SET cooldown_until=? WHERE guild_id=? AND user_id=?`, ms(until), guildID, userID)
	return err
}

// resetUser 清掉答题冷却、连续答错次数和进行中的答题（答题记录本身保留）。
func resetUser(ctx context.Context, db *sql.DB, guildID, userID string, now time.Time) error {
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO verify_users(guild_id, user_id) VALUES(?,?)`, guildID, userID); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `UPDATE verify_users SET cooldown_until=0, timeout_until=0, reset_at=? WHERE guild_id=? AND user_id=?`, ms(now), guildID, userID); err != nil {
		return err
	}
	return deleteSession(ctx, db, guildID, userID)
}

// ---- 进行中的答题 ----

// session 是一次进行中的答题。题目整份存下来，题库改了也不影响已经开始的。
type session struct {
	SID       string            `json:"sid"`
	Lang      string            `json:"lang"`
	Questions []config.Question `json:"questions"`
	Answers   []*string         `json:"answers"`
	Current   int               `json:"current"`
}

func saveSession(ctx context.Context, db *sql.DB, guildID, userID string, s *session, now time.Time) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT OR REPLACE INTO verify_sessions(guild_id,user_id,sid,data,updated_at) VALUES(?,?,?,?,?)`,
		guildID, userID, s.SID, string(b), ms(now))
	return err
}

// loadSession 取进行中的答题；没有、编号对不上或者超过 ttl 没动都返回 nil。
func loadSession(ctx context.Context, db *sql.DB, guildID, userID, sid string, now time.Time, ttl time.Duration) (*session, error) {
	var raw, got string
	var upd int64
	err := db.QueryRowContext(ctx, `SELECT sid, data, updated_at FROM verify_sessions WHERE guild_id=? AND user_id=?`, guildID, userID).Scan(&got, &raw, &upd)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if got != sid || now.Sub(fromMs(upd)) > ttl {
		return nil, nil
	}
	var s session
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, err
	}
	if len(s.Questions) == 0 || len(s.Answers) != len(s.Questions) {
		return nil, nil
	}
	if s.Current < 0 || s.Current >= len(s.Questions) {
		s.Current = 0
	}
	return &s, nil
}

func deleteSession(ctx context.Context, db *sql.DB, guildID, userID string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM verify_sessions WHERE guild_id=? AND user_id=?`, guildID, userID)
	return err
}

// claimSession 交卷时把这次答题拿走（删掉）。返回 false 表示已经被别的点击交过了（防止连点交两次）。
func claimSession(ctx context.Context, db *sql.DB, guildID, userID, sid string) (bool, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM verify_sessions WHERE guild_id=? AND user_id=? AND sid=?`, guildID, userID, sid)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// purgeSessions 删掉过期很久的答题，免得表越来越大。
func purgeSessions(ctx context.Context, db *sql.DB, before time.Time) error {
	_, err := db.ExecContext(ctx, `DELETE FROM verify_sessions WHERE updated_at<?`, ms(before))
	return err
}

// ---- 自动升级 ----

// autoUpgradeEnabled 默认开（和 Main 一样）。
func autoUpgradeEnabled(ctx context.Context, db *sql.DB, guildID string) (bool, error) {
	var v int
	err := db.QueryRowContext(ctx, `SELECT auto_upgrade FROM verify_guild_settings WHERE guild_id=?`, guildID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return v == 1, err
}

func setAutoUpgrade(ctx context.Context, db *sql.DB, guildID string, on bool) error {
	v := 0
	if on {
		v = 1
	}
	_, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO verify_guild_settings(guild_id, auto_upgrade) VALUES(?,?)`, guildID, v)
	return err
}

type pendingRow struct {
	UserID      string
	LastSuccess time.Time
}

// pendingUpgrades 待升级、而且通过时间早于 before 的人，最早的在前。
func pendingUpgrades(ctx context.Context, db *sql.DB, guildID string, before time.Time, limit int) ([]pendingRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT user_id, last_success FROM verify_users WHERE guild_id=? AND pending_upgrade=1 AND last_success<=? ORDER BY last_success LIMIT ?`,
		guildID, ms(before), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pendingRow
	for rows.Next() {
		var r pendingRow
		var t int64
		if err := rows.Scan(&r.UserID, &t); err != nil {
			return nil, err
		}
		r.LastSuccess = fromMs(t)
		out = append(out, r)
	}
	return out, rows.Err()
}

func clearPending(ctx context.Context, db *sql.DB, guildID, userID string) error {
	_, err := db.ExecContext(ctx, `UPDATE verify_users SET pending_upgrade=0 WHERE guild_id=? AND user_id=?`, guildID, userID)
	return err
}

func countPending(ctx context.Context, db *sql.DB, guildID string) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM verify_users WHERE guild_id=? AND pending_upgrade=1`, guildID).Scan(&n)
	return n, err
}
