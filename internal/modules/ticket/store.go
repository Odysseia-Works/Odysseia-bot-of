package ticket

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// 工单自己的表，用 bot 同一个 SQLite 文件。
//
//	ticket_tickets      每个工单频道一行：编号、投诉人、类型、表单内容、语言、来源（入口面板 / 平台举报）、
//	                    归档结果。频道删了行也留着（deleted_at），平台晚到的处理结果能对上号。
//	ticket_intake       平台举报转开单的去重：同一个 reportId 只开一个工单。
//	ticket_intake_msgs  收件频道里处理完（已回复）的消息（重启后补收时不重复处理）。
const schema = `
CREATE TABLE IF NOT EXISTS ticket_tickets (
  channel_id      TEXT PRIMARY KEY,
  guild_id        TEXT NOT NULL,
  number          INTEGER NOT NULL,
  complainant_id  TEXT NOT NULL,
  type_id         TEXT NOT NULL,
  form            TEXT NOT NULL DEFAULT '{}',   -- JSON：表单 key → 填的内容
  locale          TEXT NOT NULL DEFAULT 'zh',
  source          TEXT NOT NULL DEFAULT 'panel', -- panel / platform
  report_id       TEXT NOT NULL DEFAULT '',      -- 平台举报的编号
  created_at      INTEGER NOT NULL,
  archived_at     INTEGER NOT NULL DEFAULT 0,    -- 归档文件成功发到归档频道的时间；0＝还没归档
  archive_url     TEXT NOT NULL DEFAULT '',
  deleted_at      INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS ticket_tickets_user ON ticket_tickets(complainant_id, created_at);
CREATE INDEX IF NOT EXISTS ticket_tickets_report ON ticket_tickets(report_id) WHERE report_id <> '';

CREATE TABLE IF NOT EXISTS ticket_intake (
  report_id   TEXT PRIMARY KEY,
  status      TEXT NOT NULL,                 -- pending 处理中 / ok 已开单 / failed 没开成（可以重发）
  channel_id  TEXT NOT NULL DEFAULT '',
  number      INTEGER NOT NULL DEFAULT 0,
  error       TEXT NOT NULL DEFAULT '',
  updated_at  INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS ticket_intake_msgs (
  message_id  TEXT PRIMARY KEY,
  at          INTEGER NOT NULL
) WITHOUT ROWID;
`

const (
	sourcePanel    = "panel"
	sourcePlatform = "platform"

	intakePending = "pending"
	intakeOK      = "ok"
	intakeFailed  = "failed"
)

// ticketRow 一个工单。
type ticketRow struct {
	ChannelID, GuildID    string
	Number                int
	ComplainantID, TypeID string
	Form                  map[string]string
	Locale, Source        string
	ReportID              string
	CreatedAt, ArchivedAt time.Time
	ArchiveURL            string
	DeletedAt             time.Time
}

func (t *ticketRow) en() bool { return t != nil && t.Locale == "en" }

type ticketStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func (s *ticketStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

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

func (s *ticketStore) insert(ctx context.Context, t *ticketRow) error {
	if err := s.init(); err != nil {
		return err
	}
	form, _ := json.Marshal(t.Form)
	_, err := s.db.ExecContext(ctx, `INSERT INTO ticket_tickets(channel_id,guild_id,number,complainant_id,type_id,form,locale,source,report_id,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, t.ChannelID, t.GuildID, t.Number, t.ComplainantID, t.TypeID, string(form), t.Locale, t.Source, t.ReportID, unix(t.CreatedAt))
	return err
}

const ticketCols = `channel_id,guild_id,number,complainant_id,type_id,form,locale,source,report_id,created_at,archived_at,archive_url,deleted_at`

func scanTicket(sc interface{ Scan(...any) error }) (*ticketRow, error) {
	var t ticketRow
	var form string
	var created, archived, deleted int64
	if err := sc.Scan(&t.ChannelID, &t.GuildID, &t.Number, &t.ComplainantID, &t.TypeID, &form, &t.Locale, &t.Source, &t.ReportID,
		&created, &archived, &t.ArchiveURL, &deleted); err != nil {
		return nil, err
	}
	t.Form = map[string]string{}
	_ = json.Unmarshal([]byte(form), &t.Form)
	t.CreatedAt, t.ArchivedAt, t.DeletedAt = fromUnix(created), fromUnix(archived), fromUnix(deleted)
	return &t, nil
}

// get 按频道找工单（包括频道已经删掉的）。没有返回 nil, nil。
func (s *ticketStore) get(ctx context.Context, channelID string) (*ticketRow, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	t, err := scanTicket(s.db.QueryRowContext(ctx, `SELECT `+ticketCols+` FROM ticket_tickets WHERE channel_id=?`, channelID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// byReport 按平台举报编号找工单。没有返回 nil, nil。
func (s *ticketStore) byReport(ctx context.Context, reportID string) (*ticketRow, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	t, err := scanTicket(s.db.QueryRowContext(ctx, `SELECT `+ticketCols+` FROM ticket_tickets WHERE report_id=? ORDER BY created_at DESC LIMIT 1`, reportID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

func (s *ticketStore) setType(ctx context.Context, channelID, typeID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE ticket_tickets SET type_id=? WHERE channel_id=?`, typeID, channelID)
	return err
}

func (s *ticketStore) setArchived(ctx context.Context, channelID, url string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE ticket_tickets SET archived_at=?, archive_url=? WHERE channel_id=?`, unix(at), url, channelID)
	return err
}

func (s *ticketStore) setDeleted(ctx context.Context, channelID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE ticket_tickets SET deleted_at=? WHERE channel_id=?`, unix(at), channelID)
	return err
}

// remove 建单失败回滚时把行删掉。
func (s *ticketStore) remove(ctx context.Context, channelID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM ticket_tickets WHERE channel_id=?`, channelID)
	return err
}

// countRecent 这个人从 since 起在入口面板开了几个工单（限频用，平台转来的不算）。
func (s *ticketStore) countRecent(ctx context.Context, userID string, since time.Time) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ticket_tickets WHERE complainant_id=? AND source=? AND created_at>=?`,
		userID, sourcePanel, unix(since)).Scan(&n)
	return n, err
}

// intakeRow 一个平台举报的开单状态。
type intakeRow struct {
	ReportID, Status, ChannelID, Error string
	Number                             int
	UpdatedAt                          time.Time
}

func (s *ticketStore) intake(ctx context.Context, reportID string) (*intakeRow, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	var r intakeRow
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT report_id,status,channel_id,number,error,updated_at FROM ticket_intake WHERE report_id=?`, reportID).
		Scan(&r.ReportID, &r.Status, &r.ChannelID, &r.Number, &r.Error, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	r.UpdatedAt = fromUnix(at)
	return &r, err
}

// intakeBegin 开始处理一个 reportId。返回：
//   - 可以开单（ok=true）：以前没见过，或者上次没开成、处理到一半断了且确实没有建出工单；
//   - 不能开（ok=false）：prev 是已有的成功结果（同一个 reportId 已经开过工单，照原样回复）。
//
// 收件在进程里是一条一条排队处理的（intakeMu），同一时间只有一个进程跑工单模块（模块锁），
// 所以这里看到「处理中」只可能是上次中途断了：照「没开成」处理，先看工单是不是其实已经建出来了。
func (s *ticketStore) intakeBegin(ctx context.Context, reportID string, now time.Time) (ok bool, prev *intakeRow, err error) {
	if err := s.init(); err != nil {
		return false, nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var r intakeRow
	var at int64
	err = tx.QueryRowContext(ctx, `SELECT report_id,status,channel_id,number,error,updated_at FROM ticket_intake WHERE report_id=?`, reportID).
		Scan(&r.ReportID, &r.Status, &r.ChannelID, &r.Number, &r.Error, &at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err = tx.ExecContext(ctx, `INSERT INTO ticket_intake(report_id,status,updated_at) VALUES(?,?,?)`, reportID, intakePending, unix(now)); err != nil {
			return false, nil, err
		}
		return true, nil, tx.Commit()
	case err != nil:
		return false, nil, err
	}
	r.UpdatedAt = fromUnix(at)
	if r.Status == intakeOK {
		return false, &r, nil
	}
	// 上次没开成，或者处理到一半断了：要是工单其实已经建出来了，就补记成已开单，不再开
	if t, err := scanTicket(tx.QueryRowContext(ctx, `SELECT `+ticketCols+` FROM ticket_tickets WHERE report_id=? ORDER BY created_at DESC LIMIT 1`, reportID)); err == nil {
		if _, err := tx.ExecContext(ctx, `UPDATE ticket_intake SET status=?, channel_id=?, number=?, error='', updated_at=? WHERE report_id=?`,
			intakeOK, t.ChannelID, t.Number, unix(now), reportID); err != nil {
			return false, nil, err
		}
		r.Status, r.ChannelID, r.Number, r.Error = intakeOK, t.ChannelID, t.Number, ""
		return false, &r, tx.Commit()
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ticket_intake SET status=?, error='', updated_at=? WHERE report_id=?`, intakePending, unix(now), reportID); err != nil {
		return false, nil, err
	}
	return true, nil, tx.Commit()
}

func (s *ticketStore) intakeDone(ctx context.Context, reportID, channelID string, number int, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE ticket_intake SET status=?, channel_id=?, number=?, error='', updated_at=? WHERE report_id=?`,
		intakeOK, channelID, number, unix(now), reportID)
	return err
}

func (s *ticketStore) intakeFail(ctx context.Context, reportID, code string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE ticket_intake SET status=?, error=?, updated_at=? WHERE report_id=?`, intakeFailed, code, unix(now), reportID)
	return err
}

// messageDone 收件频道里的这条消息是不是已经处理完（回复过）了。
func (s *ticketStore) messageDone(ctx context.Context, messageID string) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ticket_intake_msgs WHERE message_id=?`, messageID).Scan(&n)
	return n > 0, err
}

// markMessage 记下这条消息处理完了（回复发出去以后才记：回复没发出去，重启后补收时还会再处理一次，
// 靠 reportId 去重不会重复开单）。
func (s *ticketStore) markMessage(ctx context.Context, messageID string, now time.Time) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO ticket_intake_msgs(message_id,at) VALUES(?,?)`, messageID, unix(now))
	return err
}

// pruneMessages 清掉很久以前的收件记录（只是防止表一直长）。
func (s *ticketStore) pruneMessages(ctx context.Context, before time.Time) {
	if s.init() == nil {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM ticket_intake_msgs WHERE at<?`, unix(before))
	}
}
