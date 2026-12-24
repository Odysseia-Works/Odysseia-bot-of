package selfmod

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 从 TPB 的 data 目录搬数据（启动时设环境变量 SELFMOD_IMPORT_TPB=<目录>，重复搬不会重复写）：
//   - selfModerationVotes.json：全部投票（结束了的也搬：同一条消息同类投票只能发起一次，和 TPB 一样）；
//     进行中的投票接着数票（旧公告上的反应照样算）；TPB 还没解除的频道禁言，到期由这里解除；
//     严肃禁言执行过的投票算进「近 15 天次数」（TPB 的次数记录不在 data 目录里，按投票记录还原）；
//     usage_* 是每人最后一次发起的时间（冷却）。
//   - selfModerationBlacklist.json：黑名单。

type tpbVote struct {
	GuildID         string          `json:"guildId"`
	ChannelID       string          `json:"channelId"`
	TargetChannelID string          `json:"targetChannelId"`
	TargetMessageID string          `json:"targetMessageId"`
	TargetUserID    string          `json:"targetUserId"`
	Type            string          `json:"type"`
	InitiatorID     string          `json:"initiatorId"`
	Initiators      []string        `json:"initiators"`
	StartTime       string          `json:"startTime"`
	EndTime         string          `json:"endTime"`
	Status          string          `json:"status"`
	Count           int             `json:"currentReactionCount"`
	TargetExists    *bool           `json:"targetMessageExists"`
	AnnMessageID    string          `json:"voteAnnouncementMessageId"`
	AnnChannelID    string          `json:"voteAnnouncementChannelId"`
	PunishMessageID string          `json:"punishmentNotificationMessageId"`
	Executed        bool            `json:"executed"`
	Actions         []tpbExecAction `json:"executedActions"`
	LastTarget      int             `json:"lastTargetTotalMinutes"`
	MuteEndTime     string          `json:"muteEndTime"`
	MuteChannelID   string          `json:"muteChannelId"`
	MuteStatus      string          `json:"muteStatus"`
	DeletedOnStart  bool            `json:"messageDeletedOnMuteStart"`
	MessageDeleted  bool            `json:"messageDeleted"`
	Archived        bool            `json:"messageArchived"`
	EarlyDelete     bool            `json:"earlyDelete"`
	OriginalDesc    string          `json:"originalDescription"`
	SeriousBase     int             `json:"seriousBase"`
	InitialPrev     int             `json:"initialPrev"`
	JumpMultiplier  int             `json:"jumpMultiplier"`
	CompletionWhy   string          `json:"completionReason"`
	// usage_*
	UserID   string `json:"userId"`
	LastUsed string `json:"lastUsed"`
}

type tpbExecAction struct {
	Type      string `json:"type"`
	Action    string `json:"action"`
	Timestamp string `json:"timestamp"`
	Duration  int    `json:"duration"`
}

type tpbBan struct {
	BannedAt  string `json:"bannedAt"`
	BannedBy  string `json:"bannedBy"`
	Reason    string `json:"reason"`
	ExpiresAt string `json:"expiresAt"`
}

func isoTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// fromTPB 把 TPB 的一条投票换成这里的格式。认不出的返回 nil。
func fromTPB(t *tpbVote) *Vote {
	switch t.Type {
	case typeDelete, typeMute, typeSerious:
	default:
		return nil
	}
	if t.GuildID == "" || t.TargetMessageID == "" || t.TargetChannelID == "" {
		return nil
	}
	v := &Vote{
		ID: voteID(t.GuildID, t.TargetMessageID, t.Type), GuildID: t.GuildID, ChannelID: t.ChannelID,
		TargetChannelID: t.TargetChannelID, TargetMessageID: t.TargetMessageID, TargetUserID: t.TargetUserID, Type: t.Type,
		InitiatorID: t.InitiatorID, Initiators: t.Initiators, StartAt: isoTime(t.StartTime), EndAt: isoTime(t.EndTime),
		Count: t.Count, TargetExists: t.TargetExists == nil || *t.TargetExists, AnnChannelID: t.AnnChannelID, AnnMessageID: t.AnnMessageID,
		PunishMessageID: t.PunishMessageID, Executed: t.Executed, LastTargetTotal: t.LastTarget, MuteEndAt: isoTime(t.MuteEndTime),
		MuteChannelID: t.MuteChannelID, MsgDeleted: t.DeletedOnStart || t.MessageDeleted, MsgArchived: t.Archived,
		EarlyDelete: t.EarlyDelete, OriginalDesc: t.OriginalDesc, SeriousBase: t.SeriousBase, InitialPrev: t.InitialPrev,
		JumpMultiplier: t.JumpMultiplier, Reason: t.CompletionWhy,
	}
	if v.AnnChannelID == "" {
		v.AnnChannelID = v.ChannelID
	}
	for _, a := range t.Actions {
		if a.Type == "mute" {
			v.MutedMinutes += a.Duration
		}
		if a.Action == "delete_now" {
			v.EarlyDeleted, v.MsgDeleted = true, true
		}
	}
	switch t.Status {
	case statusActive, statusCompleted, statusFailed:
		v.Status = t.Status
	default:
		v.Status = statusCompleted
	}
	if v.EndAt.IsZero() {
		v.EndAt = v.StartAt.Add(voteDuration)
	}
	return v
}

// firstMuteAt 第一次执行禁言的时间（严肃禁言次数按它算）。
func firstMuteAt(t *tpbVote) time.Time {
	var first time.Time
	for _, a := range t.Actions {
		if a.Type != "mute" {
			continue
		}
		if at := isoTime(a.Timestamp); !at.IsZero() && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	return first
}

func importTPB(ctx context.Context, st *db, dir string, known func(guildID string) bool, now time.Time) (int, error) {
	if err := st.init(); err != nil {
		return 0, err
	}
	n := 0
	b, err := os.ReadFile(filepath.Join(dir, "selfModerationVotes.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return n, err
	}
	if err == nil {
		var all map[string]json.RawMessage
		if err := json.Unmarshal(b, &all); err != nil {
			return n, err
		}
		tx, err := st.db.BeginTx(ctx, nil)
		if err != nil {
			return n, err
		}
		defer tx.Rollback()
		for key, raw := range all {
			var t tpbVote
			if json.Unmarshal(raw, &t) != nil || !known(t.GuildID) {
				continue
			}
			if strings.HasPrefix(key, "usage_") {
				if at := isoTime(t.LastUsed); !at.IsZero() && t.UserID != "" {
					if _, err := tx.ExecContext(ctx, `INSERT INTO selfmod_usage(guild_id,user_id,type,last_used) VALUES(?,?,?,?)
ON CONFLICT(guild_id,user_id,type) DO UPDATE SET last_used=MAX(last_used, excluded.last_used)`, t.GuildID, t.UserID, t.Type, at.Unix()); err != nil {
						return n, err
					}
					n++
				}
				continue
			}
			v := fromTPB(&t)
			if v == nil {
				continue
			}
			r, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO selfmod_votes(`+voteCols+`,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				append(voteArgs(v), now.Unix())...)
			if err != nil {
				return n, err
			}
			if c, _ := r.RowsAffected(); c > 0 {
				n++
			}
			if v.Type == typeSerious {
				if at := firstMuteAt(&t); !at.IsZero() {
					if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO selfmod_serious(vote_id,guild_id,user_id,executed_at) VALUES(?,?,?,?)`,
						v.ID, v.GuildID, v.TargetUserID, at.Unix()); err != nil {
						return n, err
					}
				}
			}
			// TPB 还没解除的频道禁言：TPB 解禁时直接删掉这个人的单独权限，这里也一样
			if t.MuteStatus == "active" && t.MuteChannelID != "" && !v.MuteEndAt.IsZero() {
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO selfmod_mutes(vote_id,guild_id,user_id,channel_id,end_at,status) VALUES(?,?,?,?,?,?)`,
					v.ID, v.GuildID, v.TargetUserID, t.MuteChannelID, v.MuteEndAt.Unix(), statusActive); err != nil {
					return n, err
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return n, err
		}
	}
	b, err = os.ReadFile(filepath.Join(dir, "selfModerationBlacklist.json"))
	if errors.Is(err, os.ErrNotExist) {
		return n, nil
	}
	if err != nil {
		return n, err
	}
	var bl map[string]map[string]tpbBan
	if err := json.Unmarshal(b, &bl); err != nil {
		return n, err
	}
	for g, users := range bl {
		if !known(g) {
			continue
		}
		for uid, e := range users {
			r, err := st.db.ExecContext(ctx, `INSERT OR IGNORE INTO selfmod_blacklist(guild_id,user_id,banned_at,banned_by,reason,expires_at) VALUES(?,?,?,?,?,?)`,
				g, uid, unix(isoTime(e.BannedAt)), e.BannedBy, e.Reason, unix(isoTime(e.ExpiresAt)))
			if err != nil {
				return n, err
			}
			if c, _ := r.RowsAffected(); c > 0 {
				n++
			}
		}
	}
	return n, nil
}
