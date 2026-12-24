package selfmod

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"
)

// 投票、冷却、黑名单、严肃禁言次数、频道禁言都存在 bot 的数据库里：重启后照样数票、到期照样解禁。
const schema = `
CREATE TABLE IF NOT EXISTS selfmod_votes (
  id                TEXT PRIMARY KEY,           -- 服务器_目标消息_类型（和 TPB 的键一样）
  guild_id          TEXT NOT NULL,
  channel_id        TEXT NOT NULL,              -- 发起的频道（公告、执行通知发在这里）
  target_channel_id TEXT NOT NULL,
  target_message_id TEXT NOT NULL,
  target_user_id    TEXT NOT NULL,
  type              TEXT NOT NULL,              -- delete / mute / serious_mute
  initiator_id      TEXT NOT NULL,
  initiators        TEXT NOT NULL DEFAULT '[]',
  start_at          INTEGER NOT NULL,
  end_at            INTEGER NOT NULL,
  status            TEXT NOT NULL,              -- active / completed / failed
  count             INTEGER NOT NULL DEFAULT 0,
  target_exists     INTEGER NOT NULL DEFAULT 1,
  ann_channel_id    TEXT NOT NULL DEFAULT '',
  ann_message_id    TEXT NOT NULL DEFAULT '',
  punish_message_id TEXT NOT NULL DEFAULT '',
  executed          INTEGER NOT NULL DEFAULT 0,
  muted_minutes     INTEGER NOT NULL DEFAULT 0,
  last_target_total INTEGER NOT NULL DEFAULT 0,
  mute_end_at       INTEGER NOT NULL DEFAULT 0,
  mute_channel_id   TEXT NOT NULL DEFAULT '',
  msg_deleted       INTEGER NOT NULL DEFAULT 0,
  msg_archived      INTEGER NOT NULL DEFAULT 0,
  early_delete      INTEGER NOT NULL DEFAULT 0,
  early_deleted     INTEGER NOT NULL DEFAULT 0,
  original_desc     TEXT NOT NULL DEFAULT '',
  serious_base      INTEGER NOT NULL DEFAULT 0,
  initial_prev      INTEGER NOT NULL DEFAULT 0,
  jump_multiplier   INTEGER NOT NULL DEFAULT 0,
  reason            TEXT NOT NULL DEFAULT '',
  updated_at        INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS selfmod_votes_active ON selfmod_votes(status);

CREATE TABLE IF NOT EXISTS selfmod_usage (
  guild_id TEXT NOT NULL, user_id TEXT NOT NULL, type TEXT NOT NULL, last_used INTEGER NOT NULL,
  PRIMARY KEY (guild_id, user_id, type)
);

CREATE TABLE IF NOT EXISTS selfmod_blacklist (
  guild_id   TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  banned_at  INTEGER NOT NULL,
  banned_by  TEXT NOT NULL DEFAULT '',
  reason     TEXT NOT NULL DEFAULT '',
  expires_at INTEGER NOT NULL DEFAULT 0,       -- 0＝永久
  PRIMARY KEY (guild_id, user_id)
);

CREATE TABLE IF NOT EXISTS selfmod_serious (
  vote_id     TEXT PRIMARY KEY,
  guild_id    TEXT NOT NULL,
  user_id     TEXT NOT NULL,
  executed_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS selfmod_serious_user ON selfmod_serious(guild_id, user_id, executed_at);

CREATE TABLE IF NOT EXISTS selfmod_mutes (
  vote_id    TEXT PRIMARY KEY,
  guild_id   TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  channel_id TEXT NOT NULL,                     -- 实际改权限的频道（帖子按它的论坛）
  end_at     INTEGER NOT NULL,
  had_prev   INTEGER NOT NULL DEFAULT 0,        -- 禁言前这个人在这个频道有没有单独的权限设置
  prev_allow INTEGER NOT NULL DEFAULT 0,
  prev_deny  INTEGER NOT NULL DEFAULT 0,
  status     TEXT NOT NULL DEFAULT 'active',    -- active / lifted / failed
  attempts   INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS selfmod_mutes_due ON selfmod_mutes(status, end_at);
`

const (
	statusActive    = "active"
	statusCompleted = "completed"
	statusFailed    = "failed"
)

// Vote 是一次投票。字段对应 TPB 的投票记录。
type Vote struct {
	ID              string
	GuildID         string
	ChannelID       string
	TargetChannelID string
	TargetMessageID string
	TargetUserID    string
	Type            string
	InitiatorID     string
	Initiators      []string
	StartAt         time.Time
	EndAt           time.Time
	Status          string
	Count           int
	TargetExists    bool
	AnnChannelID    string
	AnnMessageID    string
	PunishMessageID string
	Executed        bool
	MutedMinutes    int
	LastTargetTotal int
	MuteEndAt       time.Time
	MuteChannelID   string
	MsgDeleted      bool
	MsgArchived     bool
	EarlyDelete     bool
	EarlyDeleted    bool
	OriginalDesc    string
	SeriousBase     int
	InitialPrev     int
	JumpMultiplier  int
	Reason          string
}

func voteID(guildID, messageID, typ string) string { return guildID + "_" + messageID + "_" + typ }

func (v *Vote) URL() string { return messageLink(v.GuildID, v.TargetChannelID, v.TargetMessageID) }

type db struct {
	db   *sql.DB
	once sync.Once
	err  error

	// 可改设置（settings.go）
	settingsOnce sync.Once
	settingsErr  error
	cacheOnce    sync.Once
	settings     *settingsCache
}

func (s *db) init() error {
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

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

const voteCols = `id,guild_id,channel_id,target_channel_id,target_message_id,target_user_id,type,initiator_id,initiators,start_at,end_at,status,count,
target_exists,ann_channel_id,ann_message_id,punish_message_id,executed,muted_minutes,last_target_total,mute_end_at,mute_channel_id,msg_deleted,msg_archived,
early_delete,early_deleted,original_desc,serious_base,initial_prev,jump_multiplier,reason`

func voteArgs(v *Vote) []any {
	ini, _ := json.Marshal(append([]string{}, v.Initiators...))
	return []any{v.ID, v.GuildID, v.ChannelID, v.TargetChannelID, v.TargetMessageID, v.TargetUserID, v.Type, v.InitiatorID, string(ini),
		unix(v.StartAt), unix(v.EndAt), v.Status, v.Count, b2i(v.TargetExists), v.AnnChannelID, v.AnnMessageID, v.PunishMessageID,
		b2i(v.Executed), v.MutedMinutes, v.LastTargetTotal, unix(v.MuteEndAt), v.MuteChannelID, b2i(v.MsgDeleted), b2i(v.MsgArchived),
		b2i(v.EarlyDelete), b2i(v.EarlyDeleted), v.OriginalDesc, v.SeriousBase, v.InitialPrev, v.JumpMultiplier, v.Reason}
}

type scanner interface{ Scan(...any) error }

func scanVote(r scanner) (*Vote, error) {
	var v Vote
	var ini string
	var start, end, muteEnd int64
	var exists, executed, deleted, archived, early, earlyDone int
	err := r.Scan(&v.ID, &v.GuildID, &v.ChannelID, &v.TargetChannelID, &v.TargetMessageID, &v.TargetUserID, &v.Type, &v.InitiatorID, &ini,
		&start, &end, &v.Status, &v.Count, &exists, &v.AnnChannelID, &v.AnnMessageID, &v.PunishMessageID, &executed, &v.MutedMinutes,
		&v.LastTargetTotal, &muteEnd, &v.MuteChannelID, &deleted, &archived, &early, &earlyDone, &v.OriginalDesc, &v.SeriousBase,
		&v.InitialPrev, &v.JumpMultiplier, &v.Reason)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(ini), &v.Initiators)
	v.StartAt, v.EndAt, v.MuteEndAt = fromUnix(start), fromUnix(end), fromUnix(muteEnd)
	v.TargetExists, v.Executed, v.MsgDeleted, v.MsgArchived = exists == 1, executed == 1, deleted == 1, archived == 1
	v.EarlyDelete, v.EarlyDeleted = early == 1, earlyDone == 1
	return &v, nil
}

func (s *db) vote(ctx context.Context, id string) (*Vote, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	v, err := scanVote(s.db.QueryRowContext(ctx, `SELECT `+voteCols+` FROM selfmod_votes WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

func (s *db) activeVotes(ctx context.Context) ([]*Vote, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+voteCols+` FROM selfmod_votes WHERE status=? ORDER BY start_at`, statusActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Vote
	for rows.Next() {
		v, err := scanVote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// activeOn 这条消息上进行中的其他类型投票（发起公告里提示冲突用）。
func (s *db) activeOn(ctx context.Context, guildID, messageID string) ([]*Vote, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+voteCols+` FROM selfmod_votes WHERE guild_id=? AND target_message_id=? AND status=?`, guildID, messageID, statusActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Vote
	for rows.Next() {
		v, err := scanVote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *db) insertVote(ctx context.Context, v *Vote) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO selfmod_votes(`+voteCols+`,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		append(voteArgs(v), time.Now().Unix())...)
	return err
}

// saveVote 整条写回（只有数票的协程会改进行中的投票，不会互相覆盖）。
func (s *db) saveVote(ctx context.Context, v *Vote) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO selfmod_votes(`+voteCols+`,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		append(voteArgs(v), time.Now().Unix())...)
	return err
}

// addInitiator 不同的人对同一条消息发起同类投票时合并。
func (s *db) addInitiator(ctx context.Context, v *Vote, userID string) error {
	if slices.Contains(v.Initiators, userID) {
		return nil
	}
	ini, _ := json.Marshal(append(v.Initiators, userID))
	_, err := s.db.ExecContext(ctx, `UPDATE selfmod_votes SET initiators=?, updated_at=? WHERE id=?`, string(ini), time.Now().Unix(), v.ID)
	return err
}

// ---- 冷却 ----

func (s *db) lastUsed(ctx context.Context, guildID, userID, typ string) (time.Time, error) {
	if err := s.init(); err != nil {
		return time.Time{}, err
	}
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT last_used FROM selfmod_usage WHERE guild_id=? AND user_id=? AND type=?`, guildID, userID, typ).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return fromUnix(n), err
}

func (s *db) setUsed(ctx context.Context, guildID, userID, typ string, at time.Time) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO selfmod_usage(guild_id,user_id,type,last_used) VALUES(?,?,?,?)
ON CONFLICT(guild_id,user_id,type) DO UPDATE SET last_used=MAX(last_used, excluded.last_used)`, guildID, userID, typ, at.Unix())
	return err
}

// ---- 黑名单 ----

type banEntry struct {
	UserID    string
	BannedAt  time.Time
	BannedBy  string
	Reason    string
	ExpiresAt time.Time // 零值＝永久
}

func (e *banEntry) activeAt(now time.Time) bool {
	return e.ExpiresAt.IsZero() || now.Before(e.ExpiresAt)
}

func (s *db) blacklist(ctx context.Context, guildID string) ([]*banEntry, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT user_id,banned_at,banned_by,reason,expires_at FROM selfmod_blacklist WHERE guild_id=? ORDER BY banned_at`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*banEntry
	for rows.Next() {
		var e banEntry
		var at, exp int64
		if err := rows.Scan(&e.UserID, &at, &e.BannedBy, &e.Reason, &exp); err != nil {
			return nil, err
		}
		e.BannedAt, e.ExpiresAt = fromUnix(at), fromUnix(exp)
		out = append(out, &e)
	}
	return out, rows.Err()
}

// banned 这个人现在在不在黑名单里（过期的当作不在）。
func (s *db) banned(ctx context.Context, guildID, userID string, now time.Time) (*banEntry, error) {
	list, err := s.blacklist(ctx, guildID)
	if err != nil {
		return nil, err
	}
	for _, e := range list {
		if e.UserID == userID && e.activeAt(now) {
			return e, nil
		}
	}
	return nil, nil
}

func (s *db) ban(ctx context.Context, guildID string, e banEntry) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO selfmod_blacklist(guild_id,user_id,banned_at,banned_by,reason,expires_at) VALUES(?,?,?,?,?,?)`,
		guildID, e.UserID, unix(e.BannedAt), e.BannedBy, e.Reason, unix(e.ExpiresAt))
	return err
}

func (s *db) unban(ctx context.Context, guildID, userID string) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	r, err := s.db.ExecContext(ctx, `DELETE FROM selfmod_blacklist WHERE guild_id=? AND user_id=?`, guildID, userID)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

func (s *db) cleanBlacklist(ctx context.Context, guildID string, now time.Time) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	r, err := s.db.ExecContext(ctx, `DELETE FROM selfmod_blacklist WHERE guild_id=? AND expires_at>0 AND expires_at<=?`, guildID, now.Unix())
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// ---- 严肃禁言次数 ----

// seriousCount 近 15 天被严肃禁言的次数（同一次投票只算一次），不算 exceptVote。
func (s *db) seriousCount(ctx context.Context, guildID, userID, exceptVote string, now time.Time) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM selfmod_serious WHERE guild_id=? AND user_id=? AND executed_at>=? AND vote_id<>?`,
		guildID, userID, now.Add(-historyWindow).Unix(), exceptVote).Scan(&n)
	return n, err
}

func (s *db) addSerious(ctx context.Context, voteID, guildID, userID string, at time.Time) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO selfmod_serious(vote_id,guild_id,user_id,executed_at) VALUES(?,?,?,?)`, voteID, guildID, userID, at.Unix())
	return err
}

// ---- 频道禁言 ----

type muteRow struct {
	VoteID    string
	GuildID   string
	UserID    string
	ChannelID string
	EndAt     time.Time
	HadPrev   bool
	PrevAllow int64
	PrevDeny  int64
	Status    string
	Attempts  int
}

const muteCols = `vote_id,guild_id,user_id,channel_id,end_at,had_prev,prev_allow,prev_deny,status,attempts`

func scanMute(r scanner) (*muteRow, error) {
	var m muteRow
	var end int64
	var had int
	if err := r.Scan(&m.VoteID, &m.GuildID, &m.UserID, &m.ChannelID, &end, &had, &m.PrevAllow, &m.PrevDeny, &m.Status, &m.Attempts); err != nil {
		return nil, err
	}
	m.EndAt, m.HadPrev = fromUnix(end), had == 1
	return &m, nil
}

func (s *db) mute(ctx context.Context, voteID string) (*muteRow, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	m, err := scanMute(s.db.QueryRowContext(ctx, `SELECT `+muteCols+` FROM selfmod_mutes WHERE vote_id=?`, voteID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

// otherActiveMute 同一个人在同一个频道还有没有别的没解除的禁言（有的话沿用它记下的原权限）。
func (s *db) otherActiveMute(ctx context.Context, guildID, userID, channelID, exceptVote string) (*muteRow, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	m, err := scanMute(s.db.QueryRowContext(ctx, `SELECT `+muteCols+` FROM selfmod_mutes WHERE guild_id=? AND user_id=? AND channel_id=? AND status=? AND vote_id<>?
ORDER BY end_at DESC LIMIT 1`, guildID, userID, channelID, statusActive, exceptVote))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (s *db) saveMute(ctx context.Context, m *muteRow) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO selfmod_mutes(`+muteCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		m.VoteID, m.GuildID, m.UserID, m.ChannelID, unix(m.EndAt), b2i(m.HadPrev), m.PrevAllow, m.PrevDeny, m.Status, m.Attempts)
	return err
}

func (s *db) dueMutes(ctx context.Context, now time.Time) ([]*muteRow, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+muteCols+` FROM selfmod_mutes WHERE status=? AND end_at<=? ORDER BY end_at`, statusActive, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*muteRow
	for rows.Next() {
		m, err := scanMute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *db) finishMute(ctx context.Context, voteID, status, lastErr string, attempts int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE selfmod_mutes SET status=?, last_error=?, attempts=? WHERE vote_id=?`, status, lastErr, attempts, voteID)
	return err
}
