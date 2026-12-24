package store

// 处罚理由修改：处罚发出后可以改理由，旧理由不覆盖，留在 punishment_reason_edits；
// 公示和留痕区的消息记在 punishment_messages，改理由时原地改那几条消息。
// 禁言、警告还能改时长（改到期时间），旧的到期时间留在 punishment_duration_edits。

import (
	"context"
	"time"
)

const reasonSchema = `
CREATE TABLE IF NOT EXISTS punishment_messages (
  punishment_id INTEGER NOT NULL,
  kind          TEXT NOT NULL,   -- announce（公示）/ log（处罚留痕区）/ batch_head（批量永封的汇总公示，消息 ID 也是子区 ID）
  channel_id    TEXT NOT NULL,
  message_id    TEXT NOT NULL,
  PRIMARY KEY (punishment_id, message_id)
);

CREATE TABLE IF NOT EXISTS punishment_reason_edits (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  punishment_id INTEGER NOT NULL,
  old_reason    TEXT NOT NULL,
  new_reason    TEXT NOT NULL,
  why           TEXT NOT NULL DEFAULT '',
  by            TEXT NOT NULL,
  at            INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS punish_reason_edits_pid ON punishment_reason_edits(punishment_id, id);

CREATE TABLE IF NOT EXISTS punishment_duration_edits (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  punishment_id INTEGER NOT NULL,
  old_expires   INTEGER NOT NULL,
  new_expires   INTEGER NOT NULL,
  why           TEXT NOT NULL DEFAULT '',
  by            TEXT NOT NULL,
  at            INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS punish_duration_edits_pid ON punishment_duration_edits(punishment_id, id);
`

// PunishmentMessage 一条处罚的公示或留痕消息。
type PunishmentMessage struct {
	PunishmentID int64
	Kind         string
	ChannelID    string
	MessageID    string
}

// ReasonEdit 一次理由修改。
type ReasonEdit struct {
	PunishmentID int64
	OldReason    string
	NewReason    string
	Why          string
	By           string
	At           time.Time
}

func (s *Store) AddPunishmentMessage(ctx context.Context, m PunishmentMessage) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO punishment_messages(punishment_id,kind,channel_id,message_id) VALUES(?,?,?,?)`,
		m.PunishmentID, m.Kind, m.ChannelID, m.MessageID)
	return err
}

func (s *Store) PunishmentMessages(ctx context.Context, pid int64) ([]PunishmentMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT punishment_id,kind,channel_id,message_id FROM punishment_messages WHERE punishment_id=?`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PunishmentMessage
	for rows.Next() {
		var m PunishmentMessage
		if err := rows.Scan(&m.PunishmentID, &m.Kind, &m.ChannelID, &m.MessageID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// EditPunishmentReason 改一条处罚的理由，并记下修改历史（同一个事务）。旧理由一样就什么都不做。
func (s *Store) EditPunishmentReason(ctx context.Context, pid int64, newReason, why, by string) (old string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, `SELECT reason FROM punishments WHERE id=?`, pid).Scan(&old); err != nil {
		return "", err
	}
	if old == newReason {
		return old, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE punishments SET reason=? WHERE id=?`, newReason, pid); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO punishment_reason_edits(punishment_id,old_reason,new_reason,why,by,at) VALUES(?,?,?,?,?,?)`,
		pid, old, newReason, why, by, time.Now().Unix()); err != nil {
		return "", err
	}
	return old, tx.Commit()
}

// ReasonEdits 一条处罚的理由修改历史（从早到晚）。
func (s *Store) ReasonEdits(ctx context.Context, pid int64) ([]ReasonEdit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT punishment_id,old_reason,new_reason,why,by,at FROM punishment_reason_edits WHERE punishment_id=? ORDER BY id`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReasonEdit
	for rows.Next() {
		var e ReasonEdit
		var at int64
		if err := rows.Scan(&e.PunishmentID, &e.OldReason, &e.NewReason, &e.Why, &e.By, &at); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0)
		out = append(out, e)
	}
	return out, rows.Err()
}

// DurationEdit 一次时长修改（改的是到期时间，时长＝到期时间−处罚时间）。
type DurationEdit struct {
	PunishmentID int64
	OldExpires   time.Time
	NewExpires   time.Time
	Why          string
	By           string
	At           time.Time
}

// EditPunishmentExpiry 改一条处罚的到期时间，并记下修改历史（同一个事务）。
// 只改还没撤销、没解除、到期时间还是 oldExpires 的记录（防止两个人同时改），否则返回 ErrStale。
func (s *Store) EditPunishmentExpiry(ctx context.Context, pid int64, oldExpires, newExpires time.Time, why, by string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE punishments SET expires_at=? WHERE id=? AND expires_at=? AND expires_at>0 AND revoked_at=0 AND lifted_at=0`,
		newExpires.Unix(), pid, oldExpires.Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrStale
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO punishment_duration_edits(punishment_id,old_expires,new_expires,why,by,at) VALUES(?,?,?,?,?,?)`,
		pid, oldExpires.Unix(), newExpires.Unix(), why, by, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// DurationEdits 一条处罚的时长修改历史（从早到晚）。
func (s *Store) DurationEdits(ctx context.Context, pid int64) ([]DurationEdit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT punishment_id,old_expires,new_expires,why,by,at FROM punishment_duration_edits WHERE punishment_id=? ORDER BY id`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DurationEdit
	for rows.Next() {
		var e DurationEdit
		var o, n, at int64
		if err := rows.Scan(&e.PunishmentID, &o, &n, &e.Why, &e.By, &at); err != nil {
			return nil, err
		}
		e.OldExpires, e.NewExpires, e.At = time.Unix(o, 0), time.Unix(n, 0), time.Unix(at, 0)
		out = append(out, e)
	}
	return out, rows.Err()
}

// PunishmentIDsForMessage 记在同一条消息上的处罚编号（批量永封的汇总公示、一条消息里的几张公示卡）。
func (s *Store) PunishmentIDsForMessage(ctx context.Context, messageID string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT punishment_id FROM punishment_messages WHERE message_id=? ORDER BY punishment_id`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
