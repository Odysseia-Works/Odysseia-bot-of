package archive

import (
	"context"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 置顶帖发言管理（archive-bot 的 pinned_thread_moderation）：
//   - 实时：置顶帖里有人发消息，不是帖主、不是管理员、不在豁免身份组和豁免用户里，就删掉；
//   - 每轮补查：没锁的置顶帖如果最后一条消息和上次记的不一样，拉最近 50 条，3 天内不该有的删掉。

const (
	pinnedAuditScan = 50
	pinnedAuditAge  = 3 * 24 * time.Hour
)

func pinnedSeenKey(threadID string) string { return "archive.pinned_seen." + threadID }

func markPinnedSeen(ctx context.Context, rt *core.Runtime, threadID, messageID string) {
	if prev, _ := rt.Store.Get(ctx, pinnedSeenKey(threadID)); prev == "" {
		return // 没补查过的帖子不提前记，第一次补查照常拉一遍
	}
	_ = rt.Store.Set(ctx, pinnedSeenKey(threadID), messageID)
}

// Exempt 判断发言人在置顶帖里是否豁免。纯逻辑：admin 由调用方算好。
func Exempt(userID, ownerID string, roles []string, admin bool, pm config.ArchivePinnedModeration) bool {
	if ownerID != "" && userID == ownerID {
		return true
	}
	if admin {
		return true
	}
	allowed := toSet(pm.Roles)
	for _, r := range roles {
		if allowed[r] {
			return true
		}
	}
	for _, u := range pm.Users {
		if u == userID {
			return true
		}
	}
	return false
}

// isAdmin 成员是不是服务器管理员（服主，或身份组带 Administrator）。用网关缓存里的身份组算。
func isAdmin(rt *core.Runtime, guildID string, mem *discordgo.Member) bool {
	if mem == nil || mem.User == nil || rt.S.State == nil {
		return false
	}
	if g, err := rt.S.State.Guild(guildID); err == nil && g.OwnerID == mem.User.ID {
		return true
	}
	for _, rid := range mem.Roles {
		if r, err := rt.S.State.Role(guildID, rid); err == nil && r.Permissions&discordgo.PermissionAdministrator != 0 {
			return true
		}
	}
	return false
}

// onMessage 实时删置顶帖里不该有的发言。
func (m *Module) onMessage(ctx context.Context, rt *core.Runtime, e *discordgo.MessageCreate) {
	if e == nil || e.Message == nil || e.Author == nil || e.Author.Bot || e.GuildID == "" {
		return
	}
	g := rt.Cfg.Guild(e.GuildID)
	if g == nil {
		return
	}
	set := rt.Cfg.Archive.ArchiveFor(g.Key)
	if !set.PinnedModeration.Enabled {
		return
	}
	ch, err := rt.Channel(ctx, e.ChannelID)
	if err != nil || ch == nil || !ch.IsThread() || ch.Flags&discordgo.ChannelFlagPinned == 0 {
		return
	}
	mem := e.Member
	if mem != nil && mem.User == nil {
		mem.User = e.Author
	}
	var roles []string
	if mem != nil {
		roles = mem.Roles
	}
	if Exempt(e.Author.ID, ch.OwnerID, roles, isAdmin(rt, e.GuildID, mem), set.PinnedModeration) {
		return
	}
	if rt.Cfg.Archive.DryRun || rt.Paused(ctx) {
		rt.Log.Info("置顶帖里有不该有的发言（试运行或已暂停，未删）", "thread", ch.ID, "user", e.Author.ID)
		return
	}
	if err := rt.S.ChannelMessageDelete(e.ChannelID, e.ID, discordgo.WithContext(ctx)); err != nil && !core.IsNotFound(err) {
		rt.Log.Warn("删置顶帖发言失败（可能缺「管理消息」权限）", "thread", ch.ID, "err", err)
	}
}

// auditPinned 每轮补查没锁的置顶帖，返回删掉的消息数。
func (m *Module) auditPinned(ctx context.Context, rt *core.Runtime, g *config.Guild, set config.ArchiveSettings, chans []*discordgo.Channel) int {
	deleted := 0
	now := time.Now()
	members := map[string]*discordgo.Member{} // 本轮成员缓存
	for _, c := range chans {
		if ctx.Err() != nil {
			return deleted
		}
		if c == nil || c.Flags&discordgo.ChannelFlagPinned == 0 || (c.ThreadMetadata != nil && c.ThreadMetadata.Locked) {
			continue
		}
		stored, _ := rt.Store.Get(ctx, pinnedSeenKey(c.ID))
		if stored != "" && stored == c.LastMessageID {
			continue
		}
		msgs, err := rt.S.ChannelMessages(c.ID, pinnedAuditScan, "", "", "", discordgo.WithContext(ctx))
		if err != nil {
			rt.Log.Warn("置顶帖补查拉消息失败", "thread", c.ID, "err", err)
			continue
		}
		for _, msg := range msgs {
			if msg.Author == nil || msg.Author.Bot || now.Sub(msg.Timestamp) > pinnedAuditAge {
				continue
			}
			mem, ok := members[msg.Author.ID]
			if !ok {
				mem, _ = rt.Member(ctx, g.ID, msg.Author.ID)
				members[msg.Author.ID] = mem
			}
			var roles []string
			if mem != nil {
				roles = mem.Roles
			}
			if Exempt(msg.Author.ID, c.OwnerID, roles, isAdmin(rt, g.ID, mem), set.PinnedModeration) {
				continue
			}
			if err := rt.S.ChannelMessageDelete(c.ID, msg.ID, discordgo.WithContext(ctx)); err == nil {
				deleted++
			} else if !core.IsNotFound(err) {
				rt.Log.Warn("置顶帖补查删消息失败", "thread", c.ID, "message", msg.ID, "err", err)
			}
			sleep(ctx, writeGap)
		}
		if c.LastMessageID != "" {
			_ = rt.Store.Set(ctx, pinnedSeenKey(c.ID), c.LastMessageID)
		}
	}
	return deleted
}
