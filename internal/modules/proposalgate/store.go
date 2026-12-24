package proposalgate

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
)

// proposal_permits 每张提案许可一行。状态：
//
//	issued   管理在工单里发了，当事人还没在入口面板填工单号
//	entered  当事人填了工单号，已经单独给了他入口频道的查看权限
//	used     当事人的新提案出现在预审频道，权限已收回（一张许可只能进一次）
//	expired  过期（发了没用、或进了频道一直没发提案），权限已收回
//	revoked  管理撤销，权限已收回
//
// prev_* 记下发权限之前这个人在入口频道上原有的单独覆盖，收回时原样还回去（had_prev=0 就直接删掉覆盖）。
const schema = `
CREATE TABLE IF NOT EXISTS proposal_permits (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  guild_id           TEXT NOT NULL,
  ticket_channel_id  TEXT NOT NULL,
  ticket_number      INTEGER NOT NULL,
  user_id            TEXT NOT NULL,
  granted_by         TEXT NOT NULL,
  status             TEXT NOT NULL,
  created_at         INTEGER NOT NULL,
  entered_at         INTEGER NOT NULL DEFAULT 0,
  closed_at          INTEGER NOT NULL DEFAULT 0,
  closed_by          TEXT NOT NULL DEFAULT '',
  had_prev           INTEGER NOT NULL DEFAULT 0,
  prev_allow         INTEGER NOT NULL DEFAULT 0,
  prev_deny          INTEGER NOT NULL DEFAULT 0,
  proposal_ref       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS proposal_permits_user ON proposal_permits(user_id, status);
CREATE INDEX IF NOT EXISTS proposal_permits_status ON proposal_permits(status, created_at);
`

const (
	stIssued  = "issued"
	stEntered = "entered"
	stUsed    = "used"
	stExpired = "expired"
	stRevoked = "revoked"
)

type permit struct {
	ID              int64
	GuildID         string
	TicketChannelID string
	TicketNumber    int
	UserID          string
	GrantedBy       string
	Status          string
	CreatedAt       time.Time
	EnteredAt       time.Time
	ClosedAt        time.Time
	HadPrev         bool
	PrevAllow       int64
	PrevDeny        int64
	ProposalRef     string
}

func (p *permit) open() bool { return p.Status == stIssued || p.Status == stEntered }

type permitStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func (s *permitStore) init() error {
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

const cols = `id,guild_id,ticket_channel_id,ticket_number,user_id,granted_by,status,created_at,entered_at,closed_at,had_prev,prev_allow,prev_deny,proposal_ref`

func scan(sc interface{ Scan(...any) error }) (*permit, error) {
	var p permit
	var created, entered, closed, had int64
	if err := sc.Scan(&p.ID, &p.GuildID, &p.TicketChannelID, &p.TicketNumber, &p.UserID, &p.GrantedBy, &p.Status,
		&created, &entered, &closed, &had, &p.PrevAllow, &p.PrevDeny, &p.ProposalRef); err != nil {
		return nil, err
	}
	p.CreatedAt, p.EnteredAt, p.ClosedAt, p.HadPrev = fromUnix(created), fromUnix(entered), fromUnix(closed), had != 0
	return &p, nil
}

func (s *permitStore) query(ctx context.Context, where string, args ...any) ([]*permit, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM proposal_permits WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*permit
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// openOf 这个人手上还开着（issued / entered）的许可。
func (s *permitStore) openOf(ctx context.Context, userID string) ([]*permit, error) {
	return s.query(ctx, `user_id=? AND status IN ('issued','entered')`, userID)
}

// openOfTicket 这个工单发出去还开着的许可。
func (s *permitStore) openOfTicket(ctx context.Context, channelID string) ([]*permit, error) {
	return s.query(ctx, `ticket_channel_id=? AND status IN ('issued','entered')`, channelID)
}

func (s *permitStore) allOpen(ctx context.Context) ([]*permit, error) {
	return s.query(ctx, `status IN ('issued','entered')`)
}

// anyEntered 有没有人正拿着入口权限（没有的话预审频道的消息都不用细看）。
func (s *permitStore) anyEntered(ctx context.Context) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM proposal_permits WHERE status='entered'`).Scan(&n)
	return n > 0, err
}

func (s *permitStore) insert(ctx context.Context, p *permit) error {
	if err := s.init(); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO proposal_permits(guild_id,ticket_channel_id,ticket_number,user_id,granted_by,status,created_at)
		VALUES(?,?,?,?,?,?,?)`, p.GuildID, p.TicketChannelID, p.TicketNumber, p.UserID, p.GrantedBy, p.Status, unix(p.CreatedAt))
	if err != nil {
		return err
	}
	p.ID, err = res.LastInsertId()
	return err
}

var errChanged = errors.New("许可状态已经变了")

// markEntered issued → entered，同时记下原有覆盖。只在状态还是 issued 时成功。
func (s *permitStore) markEntered(ctx context.Context, id int64, at time.Time, hadPrev bool, allow, deny int64) error {
	had := 0
	if hadPrev {
		had = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE proposal_permits SET status='entered', entered_at=?, had_prev=?, prev_allow=?, prev_deny=?
		WHERE id=? AND status='issued'`, unix(at), had, allow, deny, id)
	return oneRow(res, err)
}

// close 开着的许可 → used / expired / revoked。
func (s *permitStore) close(ctx context.Context, id int64, status, by, ref string, at time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE proposal_permits SET status=?, closed_at=?, closed_by=?, proposal_ref=?
		WHERE id=? AND status IN ('issued','entered')`, status, unix(at), by, ref, id)
	return oneRow(res, err)
}

func oneRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errChanged
	}
	return nil
}

// ticketInfo 本 bot 工单模块开的工单（ticket_tickets）：编号、开单人。工单 bot 开的工单不在这张表里。
type ticketInfo struct {
	Number        int
	ComplainantID string
	TypeID        string
}

func (s *permitStore) ticket(ctx context.Context, channelID string) (*ticketInfo, error) {
	var t ticketInfo
	var deleted int64
	err := s.db.QueryRowContext(ctx, `SELECT number, complainant_id, type_id, deleted_at FROM ticket_tickets WHERE channel_id=?`, channelID).
		Scan(&t.Number, &t.ComplainantID, &t.TypeID, &deleted)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deleted != 0) || (err != nil && strings.Contains(err.Error(), "no such table")) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}
