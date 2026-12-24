package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// 自助身份组申请的数据（与 TPB 的 selfRole 兼容）：
//
//	role_grants     经申请流程发出去的身份组（名额只按这里的现任人数算）
//	role_cooldowns  投票被拒后的冷却期
//	activity_total  某人在某频道的累计发言数、被提及数、主动提及数
//	activity_daily  同上，按 UTC 日分开（算「活跃天数」用）
//	creator_approvals 创作者审核通过记录
//
// 表在第一次用到时才建，不动 store.go 里的建表语句。

const selfRoleSchema = `
CREATE TABLE IF NOT EXISTS role_grants (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  guild_id     TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  role_id      TEXT NOT NULL,
  bundle       TEXT NOT NULL DEFAULT '[]',
  app_id       TEXT NOT NULL DEFAULT '',
  granted_at   INTEGER NOT NULL,
  status       TEXT NOT NULL DEFAULT 'active',
  ended_at     INTEGER NOT NULL DEFAULT 0,
  ended_reason TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS role_grants_one_active ON role_grants(guild_id, user_id, role_id) WHERE status='active';
CREATE INDEX IF NOT EXISTS role_grants_role ON role_grants(guild_id, role_id, status);

CREATE TABLE IF NOT EXISTS role_cooldowns (
  guild_id   TEXT NOT NULL,
  role_id    TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  expires_at INTEGER NOT NULL,
  PRIMARY KEY (guild_id, role_id, user_id)
);

CREATE TABLE IF NOT EXISTS activity_total (
  guild_id   TEXT NOT NULL,
  channel_id TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  messages   INTEGER NOT NULL DEFAULT 0,
  mentioned  INTEGER NOT NULL DEFAULT 0,
  mentioning INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (guild_id, channel_id, user_id)
);

CREATE TABLE IF NOT EXISTS activity_daily (
  guild_id   TEXT NOT NULL,
  channel_id TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  date       TEXT NOT NULL,
  messages   INTEGER NOT NULL DEFAULT 0,
  mentioned  INTEGER NOT NULL DEFAULT 0,
  mentioning INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (guild_id, channel_id, user_id, date)
);

CREATE TABLE IF NOT EXISTS creator_approvals (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  guild_id           TEXT NOT NULL,
  user_id            TEXT NOT NULL,
  user_tag           TEXT NOT NULL DEFAULT '',
  role_id            TEXT NOT NULL,
  source_guild_id    TEXT NOT NULL,
  forum_channel_id   TEXT NOT NULL,
  thread_id          TEXT NOT NULL,
  thread_name        TEXT NOT NULL DEFAULT '',
  post_link          TEXT NOT NULL,
  unique_reactions   INTEGER NOT NULL,
  required_reactions INTEGER NOT NULL,
  thread_created_at  INTEGER NOT NULL DEFAULT 0,
  approved_at        INTEGER NOT NULL,
  action_id          TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS creator_approvals_user ON creator_approvals(guild_id, user_id);
CREATE INDEX IF NOT EXISTS creator_approvals_thread ON creator_approvals(source_guild_id, thread_id);
`

var selfRoleInit sync.Map // *sql.DB → *sync.Once

// EnsureSelfRoleTables 建上面这些表（重复调用没有副作用）。用到这些表的方法都会先调它。
func (s *Store) EnsureSelfRoleTables() error {
	v, _ := selfRoleInit.LoadOrStore(s.db, &onceErr{})
	o := v.(*onceErr)
	o.once.Do(func() {
		if _, o.err = s.db.Exec(selfRoleSchema); o.err != nil {
			return
		}
		o.err = s.migrateRoleCenter()
	})
	return o.err
}

type onceErr struct {
	once sync.Once
	err  error
}

// ---- 发放记录 ----

type RoleGrant struct {
	ID        int64
	GuildID   string
	UserID    string
	RoleID    string
	Bundle    []string
	AppID     string
	GrantedAt time.Time
	// Source 这条记录从哪来：bot 本 bot 发的，tpb 从 TPB 导入的，appoint /职务 加 任命的。
	Source string
	// LastAskAt 上一次私信问留任的时间（任期问询用），没问过是零值。
	LastAskAt time.Time
	// RenewedAt 本人上一次点「留任」的时间，没点过是零值。
	RenewedAt time.Time
}

// TermStart 任期从哪一刻算：点过留任的从点击时算，没点过的从发放时算。
func (g RoleGrant) TermStart() time.Time {
	if g.RenewedAt.After(g.GrantedAt) {
		return g.RenewedAt
	}
	return g.GrantedAt
}

// AddGrant 记下一次发放。同一人同一组已有现任记录时不重复记。
func (s *Store) AddGrant(ctx context.Context, g RoleGrant) error {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return err
	}
	if g.GrantedAt.IsZero() {
		g.GrantedAt = time.Now()
	}
	if g.Bundle == nil {
		g.Bundle = []string{}
	}
	b, _ := json.Marshal(g.Bundle)
	if g.Source == "" {
		g.Source = "bot"
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO role_grants(guild_id,user_id,role_id,bundle,app_id,granted_at,status,source) VALUES(?,?,?,?,?,?,'active',?)`,
		g.GuildID, g.UserID, g.RoleID, string(b), g.AppID, g.GrantedAt.Unix(), g.Source)
	return err
}

// EndGrant 结束一个人某个组的现任记录（卸任、退出、身份组已经不在了）。没有现任记录返回 false。
func (s *Store) EndGrant(ctx context.Context, guildID, userID, roleID, reason string) (bool, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE role_grants SET status='ended', ended_at=?, ended_reason=? WHERE guild_id=? AND user_id=? AND role_id=? AND status='active'`,
		time.Now().Unix(), reason, guildID, userID, roleID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// CountGrants 某个组的现任人数（只算经申请流程发出去的）。和 TPB 一样，作为别的组的配套身份组
// 发出去的也算，同一个人只算一次。
func (s *Store) CountGrants(ctx context.Context, guildID, roleID string) (int, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT user_id) FROM role_grants WHERE guild_id=? AND status='active'
AND (role_id=? OR EXISTS (SELECT 1 FROM json_each(role_grants.bundle) WHERE json_each.value=?))`, guildID, roleID, roleID).Scan(&n)
	return n, err
}

// ActiveGrants 某个组的全部现任记录。
func (s *Store) ActiveGrants(ctx context.Context, guildID, roleID string) ([]RoleGrant, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return nil, err
	}
	return s.listGrants(ctx, `SELECT `+grantCols+` FROM role_grants WHERE guild_id=? AND role_id=? AND status='active' ORDER BY granted_at, id`, guildID, roleID)
}

// CountPendingApplications 某个组还在审核中、没过期的申请数（占着名额）。
func (s *Store) CountPendingApplications(ctx context.Context, guildID, roleID string, now time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM role_applications WHERE guild_id=? AND role_id=? AND status='pending' AND (expires_at=0 OR expires_at>?)`,
		guildID, roleID, now.Unix()).Scan(&n)
	return n, err
}

// ---- 冷却期 ----

// SetCooldown 记下冷却期到什么时候（再记一次就覆盖）。
func (s *Store) SetCooldown(ctx context.Context, guildID, roleID, userID string, until time.Time) error {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO role_cooldowns(guild_id,role_id,user_id,expires_at) VALUES(?,?,?,?)
ON CONFLICT(guild_id,role_id,user_id) DO UPDATE SET expires_at=excluded.expires_at`, guildID, roleID, userID, until.Unix())
	return err
}

// Cooldown 返回冷却期到什么时候；没有或已经过了返回零值。
func (s *Store) Cooldown(ctx context.Context, guildID, roleID, userID string, now time.Time) (time.Time, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return time.Time{}, err
	}
	var exp int64
	err := s.db.QueryRowContext(ctx, `SELECT expires_at FROM role_cooldowns WHERE guild_id=? AND role_id=? AND user_id=?`, guildID, roleID, userID).Scan(&exp)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	if exp <= now.Unix() {
		return time.Time{}, nil
	}
	return time.Unix(exp, 0), nil
}

// ClearCooldown 清掉一个人某个组的冷却期。
func (s *Store) ClearCooldown(ctx context.Context, guildID, roleID, userID string) error {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM role_cooldowns WHERE guild_id=? AND role_id=? AND user_id=?`, guildID, roleID, userID)
	return err
}

// ---- 活跃度 ----

// Activity 是一个人在一个频道里的活跃度（累计，或者一段时间里的增量）。
type Activity struct {
	Messages   int // 发言数
	Mentioned  int // 被提及数
	Mentioning int // 主动提及数（回复或 @ 了别人的消息条数）
}

// ActivityKey 定位到某服务器某频道的某个人。
type ActivityKey struct{ GuildID, ChannelID, UserID string }

// AddActivity 把一批增量加到累计表和 date（UTC 日，YYYY-MM-DD）这一天的表里。整批要么都写进去要么都不写。
func (s *Store) AddActivity(ctx context.Context, date string, batch map[ActivityKey]Activity) error {
	if len(batch) == 0 {
		return nil
	}
	if err := s.EnsureSelfRoleTables(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, a := range batch {
		if _, err := tx.ExecContext(ctx, `INSERT INTO activity_total(guild_id,channel_id,user_id,messages,mentioned,mentioning) VALUES(?,?,?,?,?,?)
ON CONFLICT(guild_id,channel_id,user_id) DO UPDATE SET messages=messages+excluded.messages, mentioned=mentioned+excluded.mentioned, mentioning=mentioning+excluded.mentioning`,
			k.GuildID, k.ChannelID, k.UserID, a.Messages, a.Mentioned, a.Mentioning); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO activity_daily(guild_id,channel_id,user_id,date,messages,mentioned,mentioning) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(guild_id,channel_id,user_id,date) DO UPDATE SET messages=messages+excluded.messages, mentioned=mentioned+excluded.mentioned, mentioning=mentioning+excluded.mentioning`,
			k.GuildID, k.ChannelID, k.UserID, date, a.Messages, a.Mentioned, a.Mentioning); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ActivityOf 一个人在一个频道的累计活跃度；没有记录就是全 0。
func (s *Store) ActivityOf(ctx context.Context, k ActivityKey) (Activity, error) {
	var a Activity
	if err := s.EnsureSelfRoleTables(); err != nil {
		return a, err
	}
	err := s.db.QueryRowContext(ctx, `SELECT messages,mentioned,mentioning FROM activity_total WHERE guild_id=? AND channel_id=? AND user_id=?`,
		k.GuildID, k.ChannelID, k.UserID).Scan(&a.Messages, &a.Mentioned, &a.Mentioning)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	return a, err
}

// ActiveDays 一个人在一个频道里，一天发言达到 threshold 条的天数。
func (s *Store) ActiveDays(ctx context.Context, k ActivityKey, threshold int) (int, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM activity_daily WHERE guild_id=? AND channel_id=? AND user_id=? AND messages>=?`,
		k.GuildID, k.ChannelID, k.UserID, threshold).Scan(&n)
	return n, err
}

// ActivityOn 一个人在一个频道某一天（UTC 日）的活跃度；没有记录就是全 0。
func (s *Store) ActivityOn(ctx context.Context, k ActivityKey, date string) (Activity, error) {
	var a Activity
	if err := s.EnsureSelfRoleTables(); err != nil {
		return a, err
	}
	err := s.db.QueryRowContext(ctx, `SELECT messages,mentioned,mentioning FROM activity_daily WHERE guild_id=? AND channel_id=? AND user_id=? AND date=?`,
		k.GuildID, k.ChannelID, k.UserID, date).Scan(&a.Messages, &a.Mentioned, &a.Mentioning)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	return a, err
}

// DailyRange 一个人在一个频道按天记录的第一天和最后一天（UTC 日）；没有记录返回空串。
func (s *Store) DailyRange(ctx context.Context, k ActivityKey) (first, last string, err error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return "", "", err
	}
	var f, l sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT MIN(date), MAX(date) FROM activity_daily WHERE guild_id=? AND channel_id=? AND user_id=?`,
		k.GuildID, k.ChannelID, k.UserID).Scan(&f, &l)
	return f.String, l.String, err
}

// ---- 创作者审核记录 ----

type CreatorApproval struct {
	GuildID           string // 发身份组的服务器
	UserID            string
	UserTag           string
	RoleID            string
	SourceGuildID     string // 帖子所在的服务器
	ForumChannelID    string
	ThreadID          string
	ThreadName        string
	PostLink          string
	UniqueReactions   int
	RequiredReactions int
	ThreadCreatedAt   time.Time
	ApprovedAt        time.Time
	ActionID          string
}

// AddCreatorApproval 记下一次创作者审核通过（谁、凭哪个帖子、当时多少反应）。
func (s *Store) AddCreatorApproval(ctx context.Context, a CreatorApproval) error {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return err
	}
	if a.ApprovedAt.IsZero() {
		a.ApprovedAt = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO creator_approvals(guild_id,user_id,user_tag,role_id,source_guild_id,forum_channel_id,thread_id,thread_name,post_link,unique_reactions,required_reactions,thread_created_at,approved_at,action_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.GuildID, a.UserID, a.UserTag, a.RoleID, a.SourceGuildID, a.ForumChannelID, a.ThreadID, a.ThreadName, a.PostLink,
		a.UniqueReactions, a.RequiredReactions, unix(a.ThreadCreatedAt), a.ApprovedAt.Unix(), a.ActionID)
	return err
}

// CountCreatorApprovals 一共记了多少条创作者审核通过记录。
func (s *Store) CountCreatorApprovals(ctx context.Context, guildID string) (int, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM creator_approvals WHERE guild_id=?`, guildID).Scan(&n)
	return n, err
}

// AddGrantIfAbsent 同 AddGrant，但返回这次是不是真的新记了一条（已有现任记录时返回 false）。
func (s *Store) AddGrantIfAbsent(ctx context.Context, g RoleGrant) (bool, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return false, err
	}
	if g.GrantedAt.IsZero() {
		g.GrantedAt = time.Now()
	}
	if g.Source == "" {
		g.Source = "bot"
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO role_grants(guild_id,user_id,role_id,bundle,app_id,granted_at,status,source) VALUES(?,?,?,'[]',?,?,'active',?)`,
		g.GuildID, g.UserID, g.RoleID, g.AppID, g.GrantedAt.Unix(), g.Source)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
