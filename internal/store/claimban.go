package store

// 禁止领取：管理指定某个人不能再领取（申请、找回）某个身份组，写了原因，解除后才能再领。
// 和荣誉记录里的「资格撤销」分开存：重新发过组也不会自动解除。

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

const claimBanSchema = `
CREATE TABLE IF NOT EXISTS role_claim_bans (
  guild_id   TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  role_id    TEXT NOT NULL,
  reason     TEXT NOT NULL,
  banned_by  TEXT NOT NULL,
  banned_at  INTEGER NOT NULL,
  PRIMARY KEY (guild_id, user_id, role_id)
);
`

var claimBanInit sync.Map // *sql.DB → *onceErr

func (s *Store) ensureClaimBan() error {
	v, _ := claimBanInit.LoadOrStore(s.db, &onceErr{})
	o := v.(*onceErr)
	o.once.Do(func() { _, o.err = s.db.Exec(claimBanSchema) })
	return o.err
}

// ClaimBan 一条禁止领取。
type ClaimBan struct {
	GuildID, UserID, RoleID string
	Reason, By              string
	At                      time.Time
}

// SetClaimBan 禁止某人领取某个组；已经禁止的改成新的原因和操作人。
func (s *Store) SetClaimBan(ctx context.Context, b ClaimBan) error {
	if err := s.ensureClaimBan(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO role_claim_bans(guild_id,user_id,role_id,reason,banned_by,banned_at) VALUES(?,?,?,?,?,?)
ON CONFLICT(guild_id,user_id,role_id) DO UPDATE SET reason=excluded.reason, banned_by=excluded.banned_by, banned_at=excluded.banned_at`,
		b.GuildID, b.UserID, b.RoleID, b.Reason, b.By, b.At.Unix())
	return err
}

// LiftClaimBan 解除。本来就没有禁止时返回 false。
func (s *Store) LiftClaimBan(ctx context.Context, guildID, userID, roleID string) (bool, error) {
	if err := s.ensureClaimBan(); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM role_claim_bans WHERE guild_id=? AND user_id=? AND role_id=?`, guildID, userID, roleID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ClaimBanOf 某人对某个组的禁止；没有返回 nil。
func (s *Store) ClaimBanOf(ctx context.Context, guildID, userID, roleID string) (*ClaimBan, error) {
	if err := s.ensureClaimBan(); err != nil {
		return nil, err
	}
	b := ClaimBan{GuildID: guildID, UserID: userID, RoleID: roleID}
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT reason,banned_by,banned_at FROM role_claim_bans WHERE guild_id=? AND user_id=? AND role_id=?`,
		guildID, userID, roleID).Scan(&b.Reason, &b.By, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.At = time.Unix(at, 0)
	return &b, nil
}

// ClaimBans 这个服务器现在的禁止，新的在前。userID、roleID 为空就不按它筛。
func (s *Store) ClaimBans(ctx context.Context, guildID, userID, roleID string) ([]ClaimBan, error) {
	if err := s.ensureClaimBan(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT user_id,role_id,reason,banned_by,banned_at FROM role_claim_bans
WHERE guild_id=? AND (?='' OR user_id=?) AND (?='' OR role_id=?) ORDER BY banned_at DESC`, guildID, userID, userID, roleID, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClaimBan
	for rows.Next() {
		b := ClaimBan{GuildID: guildID}
		var at int64
		if err := rows.Scan(&b.UserID, &b.RoleID, &b.Reason, &b.By, &at); err != nil {
			return nil, err
		}
		b.At = time.Unix(at, 0)
		out = append(out, b)
	}
	return out, rows.Err()
}
