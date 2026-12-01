package threadclean

// 清理算法和增量统计，对应 Odysseia-Main 的 thread_clear.py：
//   1. 统计子区聊天记录（每批 100 条），同时记成员最后发言时间；
//   2. 统计结果缓存到 SQLite，下次只增量统计；
//   3. 按阈值先移出未发言成员，还超就按活跃度移出（见 PlanRemovals）；
//   4. 不移出帖主和 bot 自己。

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// api 是清理用到的 Discord 接口（*discordgo.Session 满足它），单测里换成假的。
type api interface {
	ChannelMessages(channelID string, limit int, beforeID, afterID, aroundID string, options ...discordgo.RequestOption) ([]*discordgo.Message, error)
	ThreadMembers(threadID string, limit int, withMember bool, afterID string, options ...discordgo.RequestOption) ([]*discordgo.ThreadMember, error)
	ThreadMemberRemove(threadID, memberID string, options ...discordgo.RequestOption) error
}

// progressFunc 进度回调：done、total、阶段（stat_start / stat_progress / stat_done / start / progress / done）。
type progressFunc func(done, total int, stage string)

// errPaused 清理中途 bot 被紧急暂停。
var errPaused = errors.New("bot 已被暂停，清理中止")

// 两次移出之间的间隔。discordgo 自己会处理 429，这里再放慢一点。
const writeGap = 400 * time.Millisecond

// cleaner 执行一次统计或清理。
type cleaner struct {
	api    api
	store  *cacheStore
	log    *slog.Logger
	botID  string
	dryRun bool
	paused func(context.Context) bool
	gap    time.Duration
}

func (c *cleaner) report(cb progressFunc, done, total int, stage string) {
	if cb != nil {
		cb(done, total, stage)
	}
}

// saveCtx 落库用的上下文：任务被取消或超时也要把已经统计的写进去。
func saveCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

func countMessage(st *Stats, m *discordgo.Message, keepNewest bool) (string, bool) {
	if m == nil || m.Author == nil || m.Author.Bot {
		return "", false
	}
	uid := m.Author.ID
	st.Counts[uid]++
	ts := m.Timestamp.UnixMilli()
	if old, ok := st.LastActive[uid]; !keepNewest || !ok || ts > old {
		st.LastActive[uid] = ts
	}
	return uid, true
}

// updateCache 增量统计：从上次统计到的消息往后，按从旧到新每批 100 条拉取。
func (c *cleaner) updateCache(ctx context.Context, threadID string, cb progressFunc) (*Stats, error) {
	lastID, st, err := c.store.load(ctx, threadID)
	if err != nil {
		return nil, err
	}
	after := lastID
	if after == "" {
		after = "0" // 从最早的消息开始
	}
	dirty := map[string]bool{}
	processed := 0
	c.report(cb, 0, 0, "stat_start")
	for ctx.Err() == nil {
		msgs, err := c.api.ChannelMessages(threadID, 100, "", after, "", discordgo.WithContext(ctx))
		if err != nil {
			if ctx.Err() == nil {
				c.log.Warn("拉取子区历史消息失败", "thread", threadID, "err", err)
			}
			break
		}
		if len(msgs) == 0 {
			break
		}
		sort.SliceStable(msgs, func(i, j int) bool { return snowflakeLess(msgs[i].ID, msgs[j].ID) })
		for _, m := range msgs {
			if uid, ok := countMessage(st, m, false); ok {
				dirty[uid] = true
			}
		}
		after = msgs[len(msgs)-1].ID
		lastID = after
		processed += len(msgs)
		c.report(cb, processed, 0, "stat_progress")
	}
	sctx, cancel := saveCtx()
	defer cancel()
	if err := c.store.save(sctx, threadID, lastID, st, dirty); err != nil {
		c.log.Error("写入子区统计缓存失败", "thread", threadID, "err", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.report(cb, processed, 0, "stat_done")
	return st, nil
}

// rebuildCache 重建缓存：以现在最新的消息为锚点，只统计最近 limit 条（从新到旧）。
// 适合消息太多、增量统计超时的老帖；之后从锚点往后照常增量统计。
func (c *cleaner) rebuildCache(ctx context.Context, threadID string, limit int, cb progressFunc) error {
	newest, err := c.api.ChannelMessages(threadID, 1, "", "", "", discordgo.WithContext(ctx))
	if err != nil || len(newest) == 0 {
		return ctx.Err() // 没有消息（或拉不到），不用统计
	}
	anchor := newest[0].ID
	st := newStats()
	processed := 0
	c.report(cb, 0, 0, "stat_start")
	before := ""
	for processed < limit && ctx.Err() == nil {
		batch := min(100, limit-processed)
		msgs, err := c.api.ChannelMessages(threadID, batch, before, "", "", discordgo.WithContext(ctx))
		if err != nil {
			if ctx.Err() == nil {
				c.log.Warn("重建缓存拉取消息失败", "thread", threadID, "err", err)
			}
			break
		}
		if len(msgs) == 0 {
			break
		}
		sort.SliceStable(msgs, func(i, j int) bool { return snowflakeLess(msgs[j].ID, msgs[i].ID) }) // 从新到旧
		for _, m := range msgs {
			countMessage(st, m, true)
		}
		before = msgs[len(msgs)-1].ID
		processed += len(msgs)
		c.report(cb, processed, 0, "stat_progress")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.store.save(ctx, threadID, anchor, st, nil); err != nil {
		c.log.Error("写入重建缓存失败", "thread", threadID, "err", err)
	}
	c.report(cb, processed, 0, "stat_done")
	c.log.Info("重建缓存完成", "thread", threadID, "anchor", anchor, "messages", processed, "users", len(st.Counts))
	return nil
}

// members 拉子区成员 ID（按 Discord 返回的顺序）。
func (c *cleaner) members(ctx context.Context, threadID string) ([]string, error) {
	list, err := c.api.ThreadMembers(threadID, 0, false, "", discordgo.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for _, m := range list {
		if m != nil && m.UserID != "" {
			out = append(out, m.UserID)
		}
	}
	return out, nil
}

// clearMembers 按阈值清理子区成员（同 clear_thread_members）。
func (c *cleaner) clearMembers(ctx context.Context, threadID, ownerID string, threshold int, reason string, cb progressFunc) (Result, error) {
	st, err := c.updateCache(ctx, threadID, cb)
	if err != nil {
		return Result{}, err
	}
	members, err := c.members(ctx, threadID)
	if err != nil {
		return Result{}, err
	}
	if len(members) <= threshold {
		c.report(cb, 0, 0, "done")
		return Result{FinalCount: len(members)}, nil
	}
	protected := map[string]bool{ownerID: true, c.botID: true}
	plan, expected := PlanRemovals(members, st, protected, threshold)
	c.report(cb, 0, len(plan), "start")

	var res Result
	for idx, r := range plan {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if c.paused != nil && c.paused(ctx) {
			return res, errPaused
		}
		ok := true
		if !c.dryRun {
			if err := c.api.ThreadMemberRemove(threadID, r.UserID, discordgo.WithContext(ctx), core.AuditReason(reason)); err != nil {
				if ctx.Err() != nil {
					return res, ctx.Err()
				}
				ok = false
				c.log.Warn("无法移出子区成员", "thread", threadID, "user", r.UserID, "err", err)
			}
		}
		if ok {
			if r.Inactive {
				res.RemovedInactive++
			} else {
				res.RemovedActive++
			}
		}
		c.report(cb, idx+1, len(plan), "progress")
		if !c.dryRun && c.gap > 0 {
			sleep(ctx, c.gap)
		}
	}
	res.FinalCount = expected
	if !c.dryRun {
		if after, err := c.members(ctx, threadID); err == nil {
			res.FinalCount = len(after)
		}
	}
	c.report(cb, len(plan), len(plan), "done")
	return res, nil
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
