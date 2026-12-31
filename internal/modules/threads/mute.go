package threads

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 帖内禁言：Discord 没有原生功能，bot 自己记下「帖子 + 人 + 到期时间」，
// 被禁的人在这个帖子里发言就删掉，到期自动失效。

const muteSchema = `
CREATE TABLE IF NOT EXISTS threads_mutes (
  thread_id    TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  guild_id     TEXT NOT NULL,
  until_unix   INTEGER NOT NULL,
  actor_id     TEXT NOT NULL DEFAULT '',
  action_id    TEXT NOT NULL DEFAULT '',
  reason       TEXT NOT NULL DEFAULT '',
  created_unix INTEGER NOT NULL,
  PRIMARY KEY (thread_id, user_id)
);
CREATE INDEX IF NOT EXISTS threads_mutes_until ON threads_mutes(until_unix);
`

var schemaMu sync.Mutex
var schemaDone = map[*sql.DB]bool{}

// ensureSchema 建表（每个数据库只做一次）。Start 和 Execute 都会调，谁先到谁建。
func ensureSchema(ctx context.Context, db *sql.DB) error {
	schemaMu.Lock()
	defer schemaMu.Unlock()
	if schemaDone[db] {
		return nil
	}
	if _, err := db.ExecContext(ctx, muteSchema); err != nil {
		return fmt.Errorf("建帖内禁言表失败：%w", err)
	}
	schemaDone[db] = true
	return nil
}

type muteRow struct {
	GuildID, ThreadID, UserID string
	Until                     time.Time
	ActorID, ActionID, Reason string
}

func saveMute(ctx context.Context, db *sql.DB, r muteRow) error {
	if err := ensureSchema(ctx, db); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO threads_mutes (thread_id, user_id, guild_id, until_unix, actor_id, action_id, reason, created_unix)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(thread_id, user_id) DO UPDATE SET guild_id=excluded.guild_id, until_unix=excluded.until_unix,
  actor_id=excluded.actor_id, action_id=excluded.action_id, reason=excluded.reason, created_unix=excluded.created_unix`,
		r.ThreadID, r.UserID, r.GuildID, r.Until.Unix(), r.ActorID, r.ActionID, r.Reason, time.Now().Unix())
	return err
}

// deleteMute 解除。返回原来是否有（未到期的）禁言。
func deleteMute(ctx context.Context, db *sql.DB, threadID, userID string, now time.Time) (bool, error) {
	if err := ensureSchema(ctx, db); err != nil {
		return false, err
	}
	var until int64
	err := db.QueryRowContext(ctx, `SELECT until_unix FROM threads_mutes WHERE thread_id=? AND user_id=?`, threadID, userID).Scan(&until)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM threads_mutes WHERE thread_id=? AND user_id=?`, threadID, userID); err != nil {
		return false, err
	}
	return muteActive(time.Unix(until, 0), now), nil
}

func loadMutes(ctx context.Context, db *sql.DB, now time.Time) ([]muteRow, error) {
	if err := ensureSchema(ctx, db); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT guild_id, thread_id, user_id, until_unix, actor_id, action_id, reason FROM threads_mutes WHERE until_unix > ?`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []muteRow
	for rows.Next() {
		var r muteRow
		var until int64
		if err := rows.Scan(&r.GuildID, &r.ThreadID, &r.UserID, &until, &r.ActorID, &r.ActionID, &r.Reason); err != nil {
			return nil, err
		}
		r.Until = time.Unix(until, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

func pruneMutes(ctx context.Context, db *sql.DB, now time.Time) (int64, error) {
	if err := ensureSchema(ctx, db); err != nil {
		return 0, err
	}
	res, err := db.ExecContext(ctx, `DELETE FROM threads_mutes WHERE until_unix <= ?`, now.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// muteActive 禁言是否还在生效：到期那一刻起失效。
func muteActive(until, now time.Time) bool { return now.Before(until) }

// ---- 内存索引：每条消息都要查，不能每次都打数据库 ----

type muteEntry struct {
	Until    time.Time
	ActionID string
}

type muteSet struct {
	mu sync.Mutex
	m  map[string]map[string]muteEntry // 帖子 → 人 → 禁言
}

func newMuteSet() *muteSet { return &muteSet{m: map[string]map[string]muteEntry{}} }

var mutes = newMuteSet()

func (s *muteSet) set(threadID, userID string, e muteEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[threadID] == nil {
		s.m[threadID] = map[string]muteEntry{}
	}
	s.m[threadID][userID] = e
}

func (s *muteSet) remove(threadID, userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m[threadID], userID)
	if len(s.m[threadID]) == 0 {
		delete(s.m, threadID)
	}
}

// active 查一个人在这个帖子里是否被禁言；已到期的顺手删掉。
func (s *muteSet) active(threadID, userID string, now time.Time) (muteEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[threadID][userID]
	if !ok {
		return muteEntry{}, false
	}
	if !muteActive(e.Until, now) {
		delete(s.m[threadID], userID)
		if len(s.m[threadID]) == 0 {
			delete(s.m, threadID)
		}
		return muteEntry{}, false
	}
	return e, true
}

// prune 清掉所有已到期的，返回清掉几条。
func (s *muteSet) prune(now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for th, users := range s.m {
		for u, e := range users {
			if !muteActive(e.Until, now) {
				delete(users, u)
				n++
			}
		}
		if len(users) == 0 {
			delete(s.m, th)
		}
	}
	return n
}

// ---- 后台：加载、监听消息、定时清理 ----

func startMutes(ctx context.Context, rt *core.Runtime) {
	db := rt.Store.DB()
	if err := ensureSchema(ctx, db); err != nil {
		rt.Log.Error("帖内禁言：建表失败，功能不可用", "err", err)
		return
	}
	list, err := loadMutes(ctx, db, time.Now())
	if err != nil {
		rt.Log.Error("帖内禁言：读取失败", "err", err)
	}
	for _, r := range list {
		mutes.set(r.ThreadID, r.UserID, muteEntry{Until: r.Until, ActionID: r.ActionID})
	}
	rt.Log.Info("帖内禁言已加载", "count", len(list))

	remove := core.On(rt, "threads:帖内禁言", func(s *discordgo.Session, m *discordgo.MessageCreate) {
		onMessageForMute(rt, m)
	})
	defer remove()

	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now := time.Now()
			mutes.prune(now)
			if _, err := pruneMutes(ctx, db, now); err != nil && ctx.Err() == nil {
				rt.Log.Warn("帖内禁言：清理到期记录失败", "err", err)
			}
		}
	}
}

func onMessageForMute(rt *core.Runtime, m *discordgo.MessageCreate) {
	if m.Message == nil || m.Author == nil || m.Author.Bot || m.GuildID == "" || m.WebhookID != "" {
		return
	}
	e, ok := mutes.active(m.ChannelID, m.Author.ID, time.Now())
	if !ok {
		return
	}
	reason := fmt.Sprintf("帖内禁言中 操作编号 %s", e.ActionID)
	if err := rt.S.ChannelMessageDelete(m.ChannelID, m.ID, core.AuditReason(reason)); err != nil && restCode(err) != 10008 {
		rt.Log.Warn("帖内禁言：删消息失败", "thread", m.ChannelID, "user", m.Author.ID, "err", err)
	}
}

// MuteAction 组一个帖内禁言（lift=true 时是解除）操作，交给 rt.Propose。
// /处罚 面板的「帖内禁言」「解除帖内禁言」（原 /帖子 禁言、/帖子 解除禁言）用它；
// threadID 是帖子 ID，执行、能力检查（thread_mute）都走 thread_mute 动作。
func MuteAction(threadID, userID string, d time.Duration, reason string, lift bool) *core.Action {
	a := &core.Action{Kind: "thread_mute", ChannelID: threadID, Targets: []string{userID}, Reason: reason}
	if lift {
		a.Extra = map[string]string{"lift": "1"}
	} else {
		a.Duration = d
	}
	return a
}
