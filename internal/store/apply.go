package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ---- 申请面板 ----

// SaveRolePanel 记下一个申请面板能申请哪些身份组。按钮的 custom_id 里只放固定前缀，靠消息 ID 找回这里。
func (s *Store) SaveRolePanel(ctx context.Context, messageID, guildID, channelID, createdBy string, roleIDs []string) error {
	b, _ := json.Marshal(roleIDs)
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO role_panels(message_id,guild_id,channel_id,role_ids,created_by,created_at) VALUES(?,?,?,?,?,?)`,
		messageID, guildID, channelID, string(b), createdBy, time.Now().Unix())
	return err
}

// RolePanel 返回面板上的身份组。找不到返回 nil, nil。
func (s *Store) RolePanel(ctx context.Context, messageID string) ([]string, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT role_ids FROM role_panels WHERE message_id=?`, messageID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, err
	}
	return ids, nil
}

// ---- 身份组申请 ----

// 申请的状态。只能从 pending 变到别的状态，而且只变一次（approved 发组失败时再变成 failed）。
const (
	AppPending   = "pending"   // 投票中
	AppApproved  = "approved"  // 够票通过
	AppRejected  = "rejected"  // 反对票够了
	AppExpired   = "expired"   // 过期没结果
	AppWithdrawn = "withdrawn" // 本人撤回
	AppFailed    = "failed"    // 通过了但发组失败（比如前置组没了）
)

// 投票
const (
	VoteYes = "yes"
	VoteNo  = "no"
)

// ErrDuplicate 同一人同一组已经有进行中的申请。
var ErrDuplicate = errors.New("已经有一个进行中的申请")

type RoleApplication struct {
	ID              string
	GuildID         string
	ChannelID       string // 在哪个频道提交的（发组时按它判断能力表的范围）
	UserID          string
	RoleID          string
	Reason          string
	Status          string
	CreatedAt       time.Time
	ExpiresAt       time.Time
	ReviewChannelID string
	ReviewMessageID string
	ResolvedAt      time.Time
	ResolvedBy      string
	Result          string
}

type Vote struct {
	VoterID string
	Vote    string
	Reason  string
}

const appCols = `id,guild_id,channel_id,user_id,role_id,reason,status,created_at,expires_at,review_channel_id,review_message_id,resolved_at,resolved_by,result`

func scanApp(sc interface{ Scan(...any) error }) (*RoleApplication, error) {
	var a RoleApplication
	var c, e, r int64
	if err := sc.Scan(&a.ID, &a.GuildID, &a.ChannelID, &a.UserID, &a.RoleID, &a.Reason, &a.Status, &c, &e,
		&a.ReviewChannelID, &a.ReviewMessageID, &r, &a.ResolvedBy, &a.Result); err != nil {
		return nil, err
	}
	a.CreatedAt, a.ExpiresAt, a.ResolvedAt = time.Unix(c, 0), fromUnix(e), fromUnix(r)
	return &a, nil
}

// CreateApplication 新建一个进行中的申请。同一人同一组已有进行中的申请时返回 ErrDuplicate。
func (s *Store) CreateApplication(ctx context.Context, a RoleApplication) error {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO role_applications(id,guild_id,channel_id,user_id,role_id,reason,status,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		a.ID, a.GuildID, a.ChannelID, a.UserID, a.RoleID, a.Reason, AppPending, a.CreatedAt.Unix(), unix(a.ExpiresAt))
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return ErrDuplicate
	}
	return err
}

// SetReviewMessage 记下投票面板发在哪条消息。
func (s *Store) SetReviewMessage(ctx context.Context, id, channelID, messageID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE role_applications SET review_channel_id=?, review_message_id=? WHERE id=?`, channelID, messageID, id)
	return err
}

func (s *Store) GetApplication(ctx context.Context, id string) (*RoleApplication, error) {
	return scanApp(s.db.QueryRowContext(ctx, `SELECT `+appCols+` FROM role_applications WHERE id=?`, id))
}

// PendingApplications 一个人在这个服务器上所有进行中的申请。
func (s *Store) PendingApplications(ctx context.Context, guildID, userID string) ([]*RoleApplication, error) {
	return s.listApps(ctx, `SELECT `+appCols+` FROM role_applications WHERE guild_id=? AND user_id=? AND status='pending' ORDER BY created_at`, guildID, userID)
}

// DueApplications 已经过了有效期、还在进行中的申请。
func (s *Store) DueApplications(ctx context.Context, now time.Time) ([]*RoleApplication, error) {
	return s.listApps(ctx, `SELECT `+appCols+` FROM role_applications WHERE status='pending' AND expires_at>0 AND expires_at<=? LIMIT 200`, now.Unix())
}

func (s *Store) listApps(ctx context.Context, q string, args ...any) ([]*RoleApplication, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*RoleApplication
	for rows.Next() {
		a, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ResolveApplication 把申请从 from 改成 to。当前不是 from（别人抢先处理了）返回 ErrStale。
// 这保证一个申请只会被通过、拒绝、撤回或过期一次。
func (s *Store) ResolveApplication(ctx context.Context, id, from, to, by, result string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE role_applications SET status=?, resolved_at=?, resolved_by=CASE WHEN ?<>'' THEN ? ELSE resolved_by END, result=? WHERE id=? AND status=?`,
		to, time.Now().Unix(), by, by, result, id, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrStale
	}
	return nil
}

// CastVote 记一票（每人一票，再投就是改票）。申请不在进行中或已过期返回 ErrStale。返回记票后的全部投票。
func (s *Store) CastVote(ctx context.Context, appID, voterID, vote, reason string, now time.Time) ([]Vote, error) {
	if vote != VoteYes && vote != VoteNo {
		return nil, errors.New("不认识的投票 " + vote)
	}
	if vote == VoteYes {
		reason = ""
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var status string
	var exp int64
	if err := tx.QueryRowContext(ctx, `SELECT status, expires_at FROM role_applications WHERE id=?`, appID).Scan(&status, &exp); err != nil {
		return nil, err
	}
	if status != AppPending || (exp > 0 && exp <= now.Unix()) {
		return nil, ErrStale
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO role_votes(app_id,voter_id,vote,reason,updated_at) VALUES(?,?,?,?,?)
ON CONFLICT(app_id,voter_id) DO UPDATE SET vote=excluded.vote, reason=excluded.reason, updated_at=excluded.updated_at`,
		appID, voterID, vote, reason, now.Unix()); err != nil {
		return nil, err
	}
	votes, err := queryVotes(ctx, tx, appID)
	if err != nil {
		return nil, err
	}
	return votes, tx.Commit()
}

// Votes 一个申请的全部投票。
func (s *Store) Votes(ctx context.Context, appID string) ([]Vote, error) {
	return queryVotes(ctx, s.db, appID)
}

type querier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

func queryVotes(ctx context.Context, q querier, appID string) ([]Vote, error) {
	rows, err := q.QueryContext(ctx, `SELECT voter_id, vote, reason FROM role_votes WHERE app_id=? ORDER BY updated_at, voter_id`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Vote
	for rows.Next() {
		var v Vote
		if err := rows.Scan(&v.VoterID, &v.Vote, &v.Reason); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
