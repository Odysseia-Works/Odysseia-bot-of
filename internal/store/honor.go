package store

// 荣誉身份组的永久记录：成员第一次拿到荣誉组就记一条，之后丢了组、退服再回来，
// 都能在荣誉面板「找回我的荣誉」直接领回来。admin 撤销资格，或者被别人手动摘掉（roles/honoraudit.go），才标成 revoked（找不回）。

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

const honorSchema = `
CREATE TABLE IF NOT EXISTS honor_records (
  guild_id    TEXT NOT NULL,
  user_id     TEXT NOT NULL,
  role_id     TEXT NOT NULL,
  first_at    INTEGER NOT NULL,
  source      TEXT NOT NULL DEFAULT '',
  revoked_at  INTEGER NOT NULL DEFAULT 0,
  revoked_by  TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (guild_id, user_id, role_id)
);
`

var honorInit sync.Map // *sql.DB → *onceErr

func (s *Store) ensureHonor() error {
	v, _ := honorInit.LoadOrStore(s.db, &onceErr{})
	o := v.(*onceErr)
	o.once.Do(func() { _, o.err = s.db.Exec(honorSchema) })
	return o.err
}

// HonorRecord 一条荣誉记录。
type HonorRecord struct {
	GuildID, UserID, RoleID string
	FirstAt                 time.Time
	Source                  string // event 成员更新时看到、grant bot 发放记录、scan 上线补扫、restore 找回…
	RevokedAt               time.Time
	RevokedBy               string
}

// Revoked 资格被 admin 撤销了。
func (r HonorRecord) Revoked() bool { return !r.RevokedAt.IsZero() }

// RecordHonor 记下某人拿到过某个荣誉组。已经有记录（含被撤销的）就不动，返回 false。
func (s *Store) RecordHonor(ctx context.Context, guildID, userID, roleID, source string, at time.Time) (bool, error) {
	if err := s.ensureHonor(); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO honor_records(guild_id,user_id,role_id,first_at,source) VALUES(?,?,?,?,?)`,
		guildID, userID, roleID, at.Unix(), source)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// HonorRecordOf 一个人某个组的记录；没有返回 nil。
func (s *Store) HonorRecordOf(ctx context.Context, guildID, userID, roleID string) (*HonorRecord, error) {
	if err := s.ensureHonor(); err != nil {
		return nil, err
	}
	r := HonorRecord{GuildID: guildID, UserID: userID, RoleID: roleID}
	var first, rev int64
	err := s.db.QueryRowContext(ctx, `SELECT first_at,source,revoked_at,revoked_by FROM honor_records WHERE guild_id=? AND user_id=? AND role_id=?`,
		guildID, userID, roleID).Scan(&first, &r.Source, &rev, &r.RevokedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.FirstAt = time.Unix(first, 0)
	if rev > 0 {
		r.RevokedAt = time.Unix(rev, 0)
	}
	return &r, nil
}

// UserHonors 一个人在这个服务器的全部荣誉记录（含被撤销的）。
func (s *Store) UserHonors(ctx context.Context, guildID, userID string) ([]HonorRecord, error) {
	if err := s.ensureHonor(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT role_id,first_at,source,revoked_at,revoked_by FROM honor_records WHERE guild_id=? AND user_id=? ORDER BY first_at`,
		guildID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HonorRecord
	for rows.Next() {
		r := HonorRecord{GuildID: guildID, UserID: userID}
		var first, rev int64
		if err := rows.Scan(&r.RoleID, &first, &r.Source, &rev, &r.RevokedBy); err != nil {
			return nil, err
		}
		r.FirstAt = time.Unix(first, 0)
		if rev > 0 {
			r.RevokedAt = time.Unix(rev, 0)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetHonorRevoked 撤销（revoked=true）或恢复资格。恢复时没有记录就新建一条。
func (s *Store) SetHonorRevoked(ctx context.Context, guildID, userID, roleID string, revoked bool, by string, at time.Time) error {
	if err := s.ensureHonor(); err != nil {
		return err
	}
	if revoked {
		_, err := s.db.ExecContext(ctx, `INSERT INTO honor_records(guild_id,user_id,role_id,first_at,source,revoked_at,revoked_by) VALUES(?,?,?,?,'revoked',?,?)
ON CONFLICT(guild_id,user_id,role_id) DO UPDATE SET revoked_at=excluded.revoked_at, revoked_by=excluded.revoked_by`,
			guildID, userID, roleID, at.Unix(), at.Unix(), by)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO honor_records(guild_id,user_id,role_id,first_at,source) VALUES(?,?,?,?,'admin')
ON CONFLICT(guild_id,user_id,role_id) DO UPDATE SET revoked_at=0, revoked_by=''`, guildID, userID, roleID, at.Unix())
	return err
}

// CountHonors 一个组有几条没被撤销的记录（面板上显示「已获得 N 人」）。
func (s *Store) CountHonors(ctx context.Context, guildID, roleID string) (int, error) {
	if err := s.ensureHonor(); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM honor_records WHERE guild_id=? AND role_id=? AND revoked_at=0`, guildID, roleID).Scan(&n)
	return n, err
}
