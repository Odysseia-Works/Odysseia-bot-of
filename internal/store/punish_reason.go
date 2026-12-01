package store

// 处罚理由修改：处罚发出后可以改理由，旧理由不覆盖，留在 punishment_reason_edits；
// 公示和留痕区的消息记在 punishment_messages，改理由时原地改那几条消息。

import (
	"context"
	"time"
)

const reasonSchema = `
CREATE TABLE IF NOT EXISTS punishment_messages (
  punishment_id INTEGER NOT NULL,
  kind          TEXT NOT NULL,   -- announce（公示）/ log（处罚留痕区）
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
