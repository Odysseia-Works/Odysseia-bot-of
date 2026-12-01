// Package archive 是自动归档：接替 The Archive BOT（github.com/moonfanz/archive-bot）。
// 主服现在跑的是它 2026-03 的版本（提交 350c684），行为照那一版，由单独的「归档 bot」进程跑。
//
// 每隔 archive.interval（默认 15 分钟）对配置里的每个服务器跑一轮（每个服务器的设置见 config/archive_extra.go）：
//   - 拉全服活跃帖子；
//   - 超过 archive.inactive_after 没动静的归档（原 bot 3 月版没有这条，归档 bot 里用 inactive_off 关掉）；
//   - 全服活跃帖超过上限（默认 900）时挤掉超出的数量：优先归档频道的帖子先走（不看活跃度），其余从最久没动静的开始；
//   - 新帖保护：保护频道里创建不满 protect_new 的帖子不归档；
//   - 黑名单（exclude）频道、类别下的帖子、锁定的帖子不归档，但都计入总数；
//   - top_link 开着时，非优先频道的帖子归档前先删掉旧的回顶消息，再发一条「🚀 回到顶部」；
//   - 置顶帖不归档，被归档了立刻恢复；每 48 小时保活一次（keepalive_message 开着时发一条消息再删，和原 bot 一样）；
//   - 置顶帖发言管理（pinned_moderation）：帖主、管理员、豁免身份组和用户以外的人在置顶帖里说话会被删，
//     每轮再补查一遍最近 3 天的消息；
//   - 每轮在报告频道发报告；启动时在 startup_channel 发「已启动」。
//
// 这是自动任务，不走 rt.Propose。紧急暂停（/bot 暂停）时整轮跳过，不做任何写操作。
package archive

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 两次写操作之间的间隔。discordgo 自己会处理 429，这里再放慢一点，避免一轮里集中撞限速。
const writeGap = 400 * time.Millisecond

// 报告里最多列出多少个帖子。
const reportListMax = 30

type Module struct {
	core.Base
	mu sync.Mutex // 同一时间只跑一轮
}

func New() *Module { return &Module{} }

var _ core.Module = (*Module)(nil)

func (m *Module) Name() string { return "archive" }

// Start 启动定时任务和「置顶帖被归档就立刻恢复」的兜底监听。
func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	cfg := rt.Cfg.Archive
	if !cfg.Enabled {
		rt.Log.Info("自动归档未开启")
		return
	}
	interval := cfg.Interval.D()
	if interval <= 0 {
		interval = DefaultInterval
	}

	remove := core.On(rt, "archive:帖子更新", func(s *discordgo.Session, e *discordgo.ThreadUpdate) {
		m.onThreadUpdate(ctx, rt, e)
	})
	defer remove()
	removeMsg := core.On(rt, "archive:消息", func(s *discordgo.Session, e *discordgo.MessageCreate) {
		m.onMessage(ctx, rt, e)
	})
	defer removeMsg()
	m.startupNotice(rt)

	rt.Log.Info("自动归档已启动", "interval", interval, "dry_run", cfg.DryRun)
	// 和 archive-bot 一样，启动后马上跑一轮，然后按间隔跑。
	m.RunOnce(ctx, rt)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.RunOnce(ctx, rt)
		}
	}
}

// RunOnce 对配置里的每个服务器跑一轮。
func (m *Module) RunOnce(ctx context.Context, rt *core.Runtime) {
	if !m.mu.TryLock() {
		rt.Log.Warn("上一轮自动归档还没跑完，本轮跳过")
		return
	}
	defer m.mu.Unlock()

	if rt.Paused(ctx) {
		rt.Log.Info("bot 已暂停，本轮自动归档跳过")
		return
	}
	for i := range rt.Cfg.Guilds {
		if ctx.Err() != nil {
			return
		}
		g := &rt.Cfg.Guilds[i]
		func() {
			defer func() {
				if r := recover(); r != nil {
					rt.Log.Error("自动归档崩溃", "guild", g.Key, "panic", r)
				}
			}()
			m.runGuild(ctx, rt, g)
		}()
	}
}

// result 是一轮里实际执行的结果。
type result struct {
	plan          Plan
	set           config.ArchiveSettings
	limit         int  // 全服上限
	trigger       int  // 触发线（等于 limit 表示没有缓冲）
	capOn         bool // 全服上限开着
	manual        bool // 指令手动触发
	archived      []Planned
	archiveFail   []string // 失败的帖子和原因
	gone          int      // 归档前帖子已经被删掉
	topLinks      int      // 发了回顶消息的帖子数
	keptAlive     []Thread
	keepFail      int
	unarchived    int      // 恢复了被归档的置顶帖
	pinnedDel     int      // 置顶帖补查删掉的消息数
	threads       []Thread // 本轮全服活跃帖（报告算清理后分布和 Top 5 频道用）
	noPermParents []string // 没权限的上级频道
	elapsed       time.Duration
	dryRun        bool
}

func (m *Module) runGuild(ctx context.Context, rt *core.Runtime, g *config.Guild) {
	m.runGuildWith(ctx, rt, g, false)
}

// runGuildWith 跑一个服务器，返回结果（手动触发时给指令回话用）。
func (m *Module) runGuildWith(ctx context.Context, rt *core.Runtime, g *config.Guild, manual bool) *result {
	cfg := rt.Cfg.Archive
	set := effective(ctx, rt, g)
	list, err := rt.S.GuildThreadsActive(g.ID, discordgo.WithContext(ctx))
	if err != nil {
		rt.Log.Warn("获取活跃帖子失败", "guild", g.Key, "err", err)
		return nil
	}

	start := time.Now()
	threads := m.collect(ctx, rt, list.Threads)
	noPerm := m.markUnmanageable(ctx, rt, g, threads)
	now := time.Now()
	limit, capOn := capOf(set)
	params := Params{
		Now:           now,
		InactiveAfter: set.InactiveAfter.D(),
		InactiveOff:   set.InactiveOff,
		MaxActive:     limit,
		TriggerActive: set.TriggerActive,
		KeepAlive:     cfg.PinnedKeepAlive.D(),
		Exclude:       toSet(set.Exclude),
		LastBump:      loadBumps(ctx, rt, threads),
		Protected:     toSet(set.Protected),
		ProtectNew:    set.ProtectNew.D(),
		Priority:      toSet(set.Priority),
	}
	if !capOn {
		params.MaxActive = len(threads) + 1 // 不限：永远不超
		params.TriggerActive = 0
	}
	plan := Compute(threads, params)
	res := &result{plan: plan, set: set, limit: limit, trigger: triggerOf(set), capOn: capOn, manual: manual, dryRun: cfg.DryRun,
		threads: threads, noPermParents: noPerm}

	rt.Log.Info("自动归档规划完成", "guild", g.Key, "total", plan.Total, "pinned", plan.Pinned,
		"locked", plan.Locked, "excluded", plan.Excluded, "protected", plan.Protected, "no_perm", plan.NoPerm,
		"inactive", plan.Inactive, "over_cap", plan.OverCap,
		"keepalive", len(plan.KeepAlive), "dry_run", cfg.DryRun, "manual", manual)

	if !cfg.DryRun {
		m.unarchivePinned(ctx, rt, g, list.Threads, res)
		m.keepAlive(ctx, rt, g, res)
		if set.PinnedModeration.Enabled {
			res.pinnedDel = m.auditPinned(ctx, rt, g, set, list.Threads)
		}
		m.archive(ctx, rt, g, res)
	}
	res.elapsed = time.Since(start)

	sendReport(rt, g.ID, set.ReportChannel, reportEmbed(g, res), errorEmbed(res))
	return res
}

// markUnmanageable 给 bot 在上级频道里没有「管理子区」或「读消息历史」权限的帖子打上 NoPerm
// （原 bot 11-19 版：无权限跳过，不归档但照样占全服名额），返回这些上级频道（报告里提示补权限用）。
func (m *Module) markUnmanageable(ctx context.Context, rt *core.Runtime, g *config.Guild, threads []Thread) []string {
	me := botID(rt)
	if me == "" || rt.S.State == nil {
		return nil
	}
	ok := map[string]bool{}
	var parents []string
	n := 0
	for i := range threads {
		t := &threads[i]
		if t.ParentID == "" || t.Pinned {
			continue
		}
		allowed, seen := ok[t.ParentID]
		if !seen {
			perms, err := rt.S.State.UserChannelPermissions(me, t.ParentID)
			if err != nil {
				allowed = true
			} else {
				need := int64(discordgo.PermissionManageThreads | discordgo.PermissionReadMessageHistory | discordgo.PermissionViewChannel)
				allowed = perms&need == need || perms&discordgo.PermissionAdministrator != 0
			}
			ok[t.ParentID] = allowed
			if !allowed {
				parents = append(parents, t.ParentID)
			}
		}
		if !allowed {
			t.NoPerm = true
			n++
		}
	}
	if n > 0 {
		rt.Log.Info("没有权限的频道里的帖子不归档", "guild", g.Key, "count", n)
	}
	return parents
}

// unarchivePinned 活跃列表里如果有已经归档的置顶帖（原 bot：「发现已归档的置顶帖，进行激活」），取消归档。
func (m *Module) unarchivePinned(ctx context.Context, rt *core.Runtime, g *config.Guild, chans []*discordgo.Channel, res *result) {
	no := false
	for _, c := range chans {
		if c == nil || c.Flags&discordgo.ChannelFlagPinned == 0 || c.ThreadMetadata == nil || !c.ThreadMetadata.Archived {
			continue
		}
		if _, err := rt.S.ChannelEdit(c.ID, &discordgo.ChannelEdit{Archived: &no},
			discordgo.WithContext(ctx), core.AuditReason("[保活] 发现已归档的置顶帖，进行激活")); err != nil {
			rt.Log.Warn("恢复被归档的置顶帖失败", "guild", g.Key, "thread", c.ID, "err", err)
			continue
		}
		res.unarchived++
		saveBump(ctx, rt, c.ID, time.Now())
		sleep(ctx, writeGap)
	}
}

// collect 把 Discord 的帖子转成规划用的结构。上级频道的类别从网关缓存里查（查不到就走接口）。
func (m *Module) collect(ctx context.Context, rt *core.Runtime, chans []*discordgo.Channel) []Thread {
	category := map[string]string{} // 上级频道 → 类别，本轮内缓存
	out := make([]Thread, 0, len(chans))
	for _, c := range chans {
		if c == nil || !c.IsThread() {
			continue
		}
		t := Thread{
			ID:         c.ID,
			Name:       c.Name,
			ParentID:   c.ParentID,
			Pinned:     c.Flags&discordgo.ChannelFlagPinned != 0,
			LastActive: LastActivity(c.ID, c.LastMessageID),
			Fallback:   c.LastMessageID == "",
		}
		if c.ThreadMetadata != nil {
			t.Locked = c.ThreadMetadata.Locked
		}
		if c.ParentID != "" {
			cat, ok := category[c.ParentID]
			if !ok {
				if p, err := rt.Channel(ctx, c.ParentID); err == nil && p != nil {
					cat = p.ParentID
				} else if err != nil {
					rt.Log.Debug("查上级频道失败", "channel", c.ParentID, "err", err)
				}
				category[c.ParentID] = cat
			}
			t.CategoryID = cat
		}
		out = append(out, t)
	}
	return out
}

// keepAlive 给置顶帖保活。
//
// archive-bot 的做法（keepalive_message 开着时照做）：没锁的置顶帖发一条「置顶帖保活，稍后删除」再删掉；
// 锁定的置顶帖用 edit(locked=True) 刷新。keepalive_message 关着时统一用后一种（不发消息）。
// 另外 onThreadUpdate 兜底：置顶帖万一还是被自动归档了，立刻取消归档。
func (m *Module) keepAlive(ctx context.Context, rt *core.Runtime, g *config.Guild, res *result) {
	useMsg := rt.Cfg.Archive.KeepAliveMessage
	for _, t := range res.plan.KeepAlive {
		if ctx.Err() != nil {
			return
		}
		var err error
		if useMsg && !t.Locked {
			var msg *discordgo.Message
			msg, err = rt.S.ChannelMessageSend(t.ID, "置顶帖保活，稍后删除", discordgo.WithContext(ctx))
			if err == nil {
				if derr := rt.S.ChannelMessageDelete(t.ID, msg.ID, discordgo.WithContext(ctx)); derr != nil && !core.IsNotFound(derr) {
					rt.Log.Warn("删除保活消息失败", "thread", t.ID, "err", derr)
				}
				markPinnedSeen(ctx, rt, t.ID, msg.ID) // 保活消息本身不触发置顶帖补查
			}
		} else {
			locked := t.Locked
			_, err = rt.S.ChannelEdit(t.ID, &discordgo.ChannelEdit{Locked: &locked},
				discordgo.WithContext(ctx), core.AuditReason("[保活] 刷新置顶帖活跃度"))
		}
		if err != nil {
			if !core.IsNotFound(err) {
				res.keepFail++
				rt.Log.Warn("置顶帖保活失败", "guild", g.Key, "thread", t.ID, "name", t.Name, "err", err)
			}
		} else {
			res.keptAlive = append(res.keptAlive, t)
			saveBump(ctx, rt, t.ID, time.Now())
			_ = rt.Store.Log(ctx, "", botID(rt), "archive_keepalive", map[string]string{
				"guild": g.ID, "thread": t.ID, "name": t.Name,
			})
		}
		sleep(ctx, 2*time.Second) // 原 bot 每个置顶帖之间停 2 秒
	}
}

// archive 逐个归档，出错记日志继续。
func (m *Module) archive(ctx context.Context, rt *core.Runtime, g *config.Guild, res *result) {
	days := int(res.set.InactiveAfter.D() / (24 * time.Hour))
	if days <= 0 {
		days = int(DefaultInactiveAfter / (24 * time.Hour))
	}
	yes := true
	for _, p := range res.plan.Archive {
		if ctx.Err() != nil {
			return
		}
		var why string
		switch {
		case p.Reason == ReasonInactive:
			why = fmt.Sprintf("自动归档：%d 天无活动", days)
		case p.Priority:
			why = fmt.Sprintf("自动归档：全服活跃帖超过 %d（优先归档频道）", res.limit)
		default:
			why = fmt.Sprintf("自动归档：全服活跃帖超过 %d", res.limit)
		}
		if rt.Cfg.Archive.TopLink && !p.Priority {
			if err := m.prepareTopLink(ctx, rt, g.ID, p.ID); err != nil {
				if core.IsNotFound(err) {
					res.gone++
					continue
				}
				rt.Log.Warn("发回顶消息失败（照常归档）", "thread", p.ID, "err", err)
			} else {
				res.topLinks++
			}
		}
		_, err := rt.S.ChannelEdit(p.ID, &discordgo.ChannelEdit{Archived: &yes},
			discordgo.WithContext(ctx), core.AuditReason(why))
		switch {
		case err == nil:
			res.archived = append(res.archived, p)
			_ = rt.Store.Log(ctx, "", botID(rt), "archive", map[string]string{
				"guild":       g.ID,
				"thread":      p.ID,
				"name":        p.Name,
				"parent":      p.ParentID,
				"reason":      why,
				"last_active": p.LastActive.Format(time.RFC3339),
			})
		case core.IsNotFound(err):
			// 规划后帖子被删了，算已清理，不算失败（archive-bot 也是这样处理）。
			res.gone++
		default:
			res.archiveFail = append(res.archiveFail, fmt.Sprintf("<#%s>：%s", p.ID, truncate(err.Error(), 100)))
			rt.Log.Warn("归档帖子失败", "guild", g.Key, "thread", p.ID, "name", p.Name, "err", err)
		}
		sleep(ctx, writeGap)
	}
}

// onThreadUpdate 兜底：置顶帖被归档（多半是 Discord 按 auto_archive_duration 自动归档）时立刻取消归档。
func (m *Module) onThreadUpdate(ctx context.Context, rt *core.Runtime, e *discordgo.ThreadUpdate) {
	if e == nil || e.Channel == nil || e.ThreadMetadata == nil || !e.ThreadMetadata.Archived {
		return
	}
	if e.Flags&discordgo.ChannelFlagPinned == 0 || rt.Cfg.Guild(e.GuildID) == nil {
		return
	}
	if e.BeforeUpdate != nil && e.BeforeUpdate.ThreadMetadata != nil && e.BeforeUpdate.ThreadMetadata.Archived {
		return // 本来就是归档状态，不是这次才归档的
	}
	if rt.Cfg.Archive.DryRun || rt.Paused(ctx) {
		rt.Log.Info("置顶帖被归档（试运行或已暂停，未恢复）", "thread", e.ID, "name", e.Name)
		return
	}
	no := false
	if _, err := rt.S.ChannelEdit(e.ID, &discordgo.ChannelEdit{Archived: &no},
		discordgo.WithContext(ctx), core.AuditReason("置顶帖被归档，自动恢复")); err != nil {
		rt.Log.Warn("恢复被归档的置顶帖失败", "thread", e.ID, "name", e.Name, "err", err)
		return
	}
	saveBump(ctx, rt, e.ID, time.Now())
	_ = rt.Store.Log(ctx, "", botID(rt), "archive_unarchive_pinned", map[string]string{
		"guild": e.GuildID, "thread": e.ID, "name": e.Name,
	})
	rt.Audit(e.GuildID, fmt.Sprintf("📌 置顶帖 <#%s> 被归档了，已自动恢复。", e.ID))
}

// ---- 保活记录（存在键值表里，重启不丢） ----

func bumpKey(threadID string) string { return "archive.bump." + threadID }

// loadBumps 只读置顶帖的保活记录。
func loadBumps(ctx context.Context, rt *core.Runtime, threads []Thread) map[string]time.Time {
	out := map[string]time.Time{}
	for _, t := range threads {
		if !t.Pinned {
			continue
		}
		v, err := rt.Store.Get(ctx, bumpKey(t.ID))
		if err != nil || v == "" {
			continue
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			out[t.ID] = time.Unix(n, 0)
		}
	}
	return out
}

func saveBump(ctx context.Context, rt *core.Runtime, threadID string, at time.Time) {
	if err := rt.Store.Set(ctx, bumpKey(threadID), strconv.FormatInt(at.Unix(), 10)); err != nil {
		rt.Log.Warn("保存保活记录失败", "thread", threadID, "err", err)
	}
}

// startupNotice 原 bot 启动时在 MAIN_ADMIN_CHANNEL_ID 发「✅ 名字 已启动 (时间)」。
func (m *Module) startupNotice(rt *core.Runtime) {
	ch := rt.Cfg.Archive.StartupChannel
	if ch == "" {
		return
	}
	name := "归档 bot"
	if rt.S.State != nil && rt.S.State.User != nil {
		name = rt.S.State.User.Username
	}
	text := fmt.Sprintf("✅ **%s 已启动** (%s)", name, time.Now().In(cst).Format("2006-01-02 15:04:05"))
	if rt.Cfg.Archive.DryRun {
		text += "（试运行：只出报告，不动手）"
	}
	if _, err := rt.S.ChannelMessageSendComplex(ch, &discordgo.MessageSend{
		Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}); err != nil {
		rt.Log.Warn("发启动通知失败", "channel", ch, "err", err)
	}
}

// ---- 小工具 ----

func botID(rt *core.Runtime) string {
	if rt.S.State != nil && rt.S.State.User != nil {
		return rt.S.State.User.ID
	}
	return ""
}

func toSet(ids []string) map[string]bool {
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			m[id] = true
		}
	}
	return m
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
