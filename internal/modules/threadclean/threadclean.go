// Package threadclean 是子区自动清理：自动清理管理器、清理算法和增量统计，以及 /子区清理 指令。
// 缓存表和默认参数兼容 Odysseia-Main 的 thread_manage。
//
// Discord 子区最多 1000 人，满了新人就进不来。这个模块：
//   - 自动清理（thread_clean.auto，默认关）：子区里有人发言时，
//     没被帖主关闭、没在清理、过了 5 分钟检查冷却，就拉一次成员列表；到 trigger（默认 999）人
//     就清到 target（默认 950）人。30 分钟没清完就改成「重建缓存（只统计最近 10000 条）再清理」。
//   - 清理时先移出从没发言的成员，不够再按活跃度移出（见 PlanRemovals），不移帖主和 bot 自己。
//   - 发言统计增量缓存在 SQLite（threadclean_ 开头的表），下次只统计新消息。
//   - 清理完在子区发结果；日志频道（thread_clean.log_channel）里一条「🤖 自动清理任务状态」，
//     有任务时每 30 秒刷新。
//   - 帖主和管理员用 /子区清理：立即清理（先确认）、自动清理（开启/关闭/查看状态）、中断、重建。
//
// 这是帖主自助功能，不走 rt.Propose。紧急暂停（/bot 暂停）时不移人、不发消息、不改面板；
// thread_clean.dry_run 时照常统计、记日志、发报告，但不移人。
package threadclean

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	cmdName = "子区清理"

	subNow     = "立即清理"
	subAuto    = "自动清理"
	subCancel  = "中断"
	subRebuild = "重建"

	optThreshold = "阈值"
	optAction    = "操作"
	optLimit     = "消息上限"

	idPrefix = "threadclean:"

	confirmTimeout = 60 * time.Second
	editEvery      = 2 * time.Second // 手动清理进度最多每 2 秒改一次（Main 每移出一人改一次，容易撞限速）
)

// 提示语
const (
	msgOnlyThread   = "这条指令只能在子区里用"
	msgNotOwn       = "这条指令不能在别人的子区里用"
	msgOwnerOrAdmin = "只有子区的主人或管理员能做这个操作"
	msgBusy         = "❌ 这个子区正在清理，等这次清理结束再来"
	msgNotForYou    = "这个按钮不是给你的～"
	msgTimeout      = "⏱ 太久没有确认，已取消。"
	msgCancelled    = "🚫 已取消。"
	msgConfirmed    = "✅ 收到，开始清理……"
	msgAutoByMain   = "本 bot 没有开启自动清理，自动清理目前由其他 bot 负责"
	msgDisabled     = "子区清理功能没有开启。"
	msgPaused       = "bot 已被暂停，现在不能做写操作"
)

type Module struct {
	core.Base
	mgr *manager

	mu      sync.Mutex
	base    context.Context // 后台任务用的上下文（Start 之前用 Background）
	store   *cacheStore
	pending map[string]*pendingClear // 等确认的手动清理
	panelID string                   // 状态面板消息 ID
}

// pendingClear 一次等确认的手动清理。
type pendingClear struct {
	orig      *discordgo.Interaction
	userID    string
	ch        *discordgo.Channel
	threshold int
}

func New() *Module {
	return &Module{mgr: newManager(), pending: map[string]*pendingClear{}}
}

var _ core.Module = (*Module)(nil)

func (m *Module) Name() string { return "threadclean" }

func floatp(f float64) *float64 { return &f }

// Commands 不设 DefaultMemberPermissions：帖主是普通成员也要能用。
func (m *Module) Commands() []*discordgo.ApplicationCommand {
	return []*discordgo.ApplicationCommand{{
		Name:        cmdName,
		Description: "清理子区内不活跃成员（帖主和管理员可用）",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subNow, Description: "清理子区内不活跃成员",
				Options: []*discordgo.ApplicationCommandOption{{Type: discordgo.ApplicationCommandOptionInteger, Name: optThreshold,
					Description: "阈值(默认900，最低800)", MinValue: floatp(800), MaxValue: 1000}}},
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subAuto, Description: "开启或关闭子区的自动清理功能",
				Options: []*discordgo.ApplicationCommandOption{{Type: discordgo.ApplicationCommandOptionString, Name: optAction,
					Description: "选择操作", Required: true, Choices: []*discordgo.ApplicationCommandOptionChoice{
						{Name: "🟢 开启自动清理", Value: "enable"},
						{Name: "🔴 关闭自动清理", Value: "disable"},
						{Name: "📊 查看状态", Value: "status"},
					}}}},
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subCancel, Description: "中断当前子区正在执行的清理任务"},
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subRebuild, Description: "重建缓存并清理子区（仅统计最近消息，适用于数据量过大的老帖）",
				Options: []*discordgo.ApplicationCommandOption{{Type: discordgo.ApplicationCommandOptionInteger, Name: optLimit,
					Description: "统计的消息数量上限（默认10000，最小1000）", MinValue: floatp(1000), MaxValue: 50000}}},
		},
	}}
}

// ---- 启动 ----

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	cfg := rt.Cfg.ThreadClean
	if !cfg.Enabled {
		rt.Log.Info("子区清理未开启")
		return
	}
	m.mu.Lock()
	m.base = ctx
	m.mu.Unlock()
	st := m.storeFor(rt)
	if err := st.init(); err != nil {
		rt.Log.Error("子区清理建表失败，不启动", "err", err)
		return
	}
	disabled, err := st.loadDisabled(ctx)
	if err != nil {
		rt.Log.Error("加载自动清理禁用列表失败", "err", err)
	}
	m.mgr.setDisabledAll(disabled)

	if cfg.Auto {
		remove := core.On(rt, "threadclean:消息", func(_ *discordgo.Session, ev *discordgo.MessageCreate) {
			if ev != nil && ev.Message != nil {
				rt.Go("threadclean:消息", func() { m.onMessage(ctx, rt, ev.Message) })
			}
		})
		defer remove()
	}
	rt.Log.Info("子区清理已启动", "auto", cfg.Auto, "trigger", cfg.TriggerOrDefault(), "target", cfg.TargetOrDefault(),
		"disabled_threads", len(disabled), "dry_run", cfg.DryRun)
	m.panelLoop(ctx, rt)
}

func (m *Module) storeFor(rt *core.Runtime) *cacheStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		m.store = newCacheStore(rt.Store.DB())
	}
	return m.store
}

func (m *Module) baseCtx() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.base == nil {
		return context.Background()
	}
	return m.base
}

func (m *Module) cleanerFor(rt *core.Runtime) *cleaner {
	return &cleaner{api: rt.S, store: m.storeFor(rt), log: rt.Log, botID: botID(rt),
		dryRun: rt.Cfg.ThreadClean.DryRun, paused: rt.Paused, gap: writeGap}
}

// ---- 自动触发（同 cog.py 的 on_message） ----

func (m *Module) onMessage(ctx context.Context, rt *core.Runtime, msg *discordgo.Message) {
	defer func() {
		if r := recover(); r != nil {
			rt.Log.Error("自动清理检测崩溃", "panic", r)
		}
	}()
	if msg.Author == nil || msg.Author.Bot || msg.GuildID == "" || rt.Cfg.Guild(msg.GuildID) == nil {
		return
	}
	// 纯内存检查，不调接口，每条消息都可以查
	if !m.mgr.canTrigger(msg.ChannelID) {
		return
	}
	ch, err := rt.Channel(ctx, msg.ChannelID)
	if err != nil || ch == nil || !ch.IsThread() {
		return
	}
	if rt.Paused(ctx) {
		return
	}
	if m.startAuto(ctx, rt, ch) {
		rt.Log.Info("检测到满员子区，开始自动清理", "thread", ch.ID, "name", ch.Name)
	}
}

// startAuto 开始自动清理：先登记任务（和检查在同一把锁里，杜绝重复），再拉成员数，不到 trigger 就撤销。
func (m *Module) startAuto(ctx context.Context, rt *core.Runtime, ch *discordgo.Channel) bool {
	t, ok := m.mgr.begin(ch.ID, ch.Name, true)
	if !ok {
		return false
	}
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	members, err := m.cleanerFor(rt).members(c, ch.ID)
	cancel()
	if err != nil || len(members) < rt.Cfg.ThreadClean.TriggerOrDefault() {
		m.mgr.drop(t)
		return false
	}
	tctx, stop := context.WithCancel(m.baseCtx())
	m.mgr.update(func() { t.cancel = stop })
	m.mgr.wake()
	go m.runAuto(tctx, stop, rt, ch, t)
	return true
}

func (m *Module) runAuto(tctx context.Context, stop context.CancelFunc, rt *core.Runtime, ch *discordgo.Channel, t *task) {
	defer stop()
	m.mgr.update(func() { t.status, t.stage = statusRunning, stageClear })
	cctx, c2 := context.WithTimeout(tctx, taskTimeout)
	defer c2()
	target := rt.Cfg.ThreadClean.TargetOrDefault()
	res, err := m.cleanerFor(rt).clearMembers(cctx, ch.ID, ch.OwnerID, target, "子区自动清理：成员数接近上限，移出不活跃成员", m.mgr.progress(t, false))
	switch {
	case err == nil:
		m.succeed(rt, t, res)
		rt.Log.Info("自动清理完成", "thread", ch.ID, "name", ch.Name, "removed", res.RemovedInactive+res.RemovedActive, "remain", res.FinalCount)
		m.logEvent(rt, "threadclean_auto", ch, res, 0)
		m.sendSummary(rt, ch, "✅ 子区已自动清理完毕", "自动清理完成 ✅", autoSummary(res, rt.Cfg.ThreadClean.DryRun))
	case isTimeout(cctx, tctx):
		// 超时多半是消息历史太长：重建缓存（只统计最近 10000 条）后再清理
		m.mgr.update(func() {
			t.status, t.stage, t.errMsg = statusFailed, stageDone, fmt.Sprintf("超时（>%d分钟），自动触发重建", int(taskTimeout/time.Minute))
		})
		rt.Log.Warn("自动清理超时，数据量可能过大，自动触发重建清理", "thread", ch.ID, "name", ch.Name)
		m.mgr.setCooldown(ch.ID, checkCooldown)
		m.mgr.drop(t)
		if !m.rebuildAndClear(rt, ch, rebuildDefault) {
			rt.Log.Error("超时后重建清理没能开始", "thread", ch.ID, "name", ch.Name)
		}
		return
	default:
		m.fail(rt, t, ch, "自动清理", err)
	}
	m.mgr.finish(t)
}

// rebuildAndClear 重建缓存并清理（同 auto_clear.py 的 rebuild_and_clear）。已经在清理就返回 false。
// rebuildCooldown 同一个子区两次手动重建至少隔多久。
const rebuildCooldown = 6 * time.Hour

var (
	rebuildMu   sync.Mutex
	rebuildLast = map[string]time.Time{}
)

// rebuildWait 这个子区还要等多久才能再手动重建（0＝现在就能）。
func (m *Module) rebuildWait(id string) time.Duration {
	rebuildMu.Lock()
	defer rebuildMu.Unlock()
	now := time.Now()
	for k, at := range rebuildLast {
		if now.Sub(at) >= rebuildCooldown {
			delete(rebuildLast, k)
		}
	}
	if at, ok := rebuildLast[id]; ok {
		return rebuildCooldown - now.Sub(at)
	}
	return 0
}

func (m *Module) rebuildMark(id string) {
	rebuildMu.Lock()
	rebuildLast[id] = time.Now()
	rebuildMu.Unlock()
}

func (m *Module) rebuildAndClear(rt *core.Runtime, ch *discordgo.Channel, limit int) bool {
	t, ok := m.mgr.begin(ch.ID, ch.Name, false)
	if !ok {
		return false
	}
	tctx, stop := context.WithCancel(m.baseCtx())
	m.mgr.update(func() { t.cancel = stop })
	m.mgr.wake()
	go m.runRebuild(tctx, stop, rt, ch, t, limit)
	return true
}

func (m *Module) runRebuild(tctx context.Context, stop context.CancelFunc, rt *core.Runtime, ch *discordgo.Channel, t *task, limit int) {
	defer stop()
	defer m.mgr.finish(t)
	m.mgr.update(func() { t.status, t.stage = statusRebuilding, stageRebuild })
	cl := m.cleanerFor(rt)
	if err := cl.rebuildCache(tctx, ch.ID, limit, m.mgr.progress(t, true)); err != nil {
		m.fail(rt, t, ch, "重建清理", err)
		return
	}
	var msgs int
	m.mgr.update(func() {
		msgs = t.messages
		if t.status != statusCancelled {
			t.status, t.stage = statusRunning, stageClear
		}
	})
	rt.Log.Info("重建缓存完成", "thread", ch.ID, "name", ch.Name, "messages", msgs)

	cctx, c2 := context.WithTimeout(tctx, taskTimeout)
	defer c2()
	res, err := cl.clearMembers(cctx, ch.ID, ch.OwnerID, rt.Cfg.ThreadClean.TargetOrDefault(),
		"子区重建清理：成员数接近上限，移出不活跃成员", m.mgr.progress(t, false))
	switch {
	case err == nil:
		m.succeed(rt, t, res)
		rt.Log.Info("重建清理完成", "thread", ch.ID, "name", ch.Name, "removed", res.RemovedInactive+res.RemovedActive, "remain", res.FinalCount)
		m.logEvent(rt, "threadclean_rebuild", ch, res, limit)
		m.sendSummary(rt, ch, "✅ 子区缓存已重建并完成清理", "重建缓存并清理完成 ✅", rebuildSummary(res, limit, rt.Cfg.ThreadClean.DryRun))
	case isTimeout(cctx, tctx):
		m.mgr.update(func() {
			t.status, t.stage, t.errMsg = statusFailed, stageDone, fmt.Sprintf("超时（>%d分钟）", int(taskTimeout/time.Minute))
		})
		rt.Log.Error("重建清理超时", "thread", ch.ID, "name", ch.Name)
	default:
		m.fail(rt, t, ch, "重建清理", err)
	}
}

// isTimeout 是清理阶段的 30 分钟超时（不是被中断、也不是进程退出）。
func isTimeout(cctx, tctx context.Context) bool {
	return errors.Is(cctx.Err(), context.DeadlineExceeded) && tctx.Err() == nil
}

func (m *Module) succeed(rt *core.Runtime, t *task, res Result) {
	m.mgr.update(func() {
		t.removed = res.RemovedInactive + res.RemovedActive
		if t.status != statusCancelled {
			t.status, t.stage = statusDone, stageDone
		}
	})
}

// fail 记下失败或被中断。
func (m *Module) fail(rt *core.Runtime, t *task, ch *discordgo.Channel, what string, err error) {
	if errors.Is(err, context.Canceled) {
		m.mgr.update(func() { t.status, t.stage, t.errMsg = statusCancelled, stageDone, "被手动中断" })
		rt.Log.Info(what+"被中断", "thread", ch.ID, "name", ch.Name)
		return
	}
	m.mgr.update(func() { t.status, t.stage, t.errMsg = statusFailed, stageDone, err.Error() })
	rt.Log.Error(what+"失败", "thread", ch.ID, "name", ch.Name, "err", err)
}

func (m *Module) logEvent(rt *core.Runtime, event string, ch *discordgo.Channel, res Result, limit int) {
	detail := map[string]string{
		"guild": ch.GuildID, "thread": ch.ID, "name": ch.Name,
		"removed_inactive": strconv.Itoa(res.RemovedInactive), "removed_active": strconv.Itoa(res.RemovedActive),
		"final_count": strconv.Itoa(res.FinalCount), "dry_run": strconv.FormatBool(rt.Cfg.ThreadClean.DryRun),
	}
	if limit > 0 {
		detail["limit"] = strconv.Itoa(limit)
	}
	_ = rt.Store.Log(context.Background(), "", botID(rt), event, detail)
}

// sendSummary 在子区里发清理结果。暂停时不发。
func (m *Module) sendSummary(rt *core.Runtime, ch *discordgo.Channel, content, title, desc string) {
	if rt.Paused(context.Background()) {
		return
	}
	_, err := rt.S.ChannelMessageSendComplex(ch.ID, &discordgo.MessageSend{
		Content: content,
		Embeds: []*discordgo.MessageEmbed{{Title: title, Color: colorGreen, Description: desc,
			Timestamp: time.Now().Format(time.RFC3339)}},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	if err != nil {
		rt.Log.Warn("发送清理完成报告失败", "thread", ch.ID, "err", err)
	}
}

// ---- 状态面板 ----

// panelLoop 有任务时每 30 秒刷新一次面板；任务全部结束后再刷新一次成「暂无」。
func (m *Module) panelLoop(ctx context.Context, rt *core.Runtime) {
	t := time.NewTicker(panelInterval)
	defer t.Stop()
	shown := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.mgr.kick:
		}
		for _, s := range m.mgr.cleanupStale() {
			rt.Log.Warn("强制清理过期任务", "thread", s.threadID, "name", s.threadName)
		}
		views := m.mgr.snapshot()
		if len(views) == 0 && !shown {
			continue
		}
		shown = len(views) > 0
		m.updatePanel(ctx, rt, views)
	}
}

func (m *Module) updatePanel(ctx context.Context, rt *core.Runtime, views []panelView) {
	chID := rt.Cfg.ThreadClean.LogChannel
	if chID == "" || rt.Paused(ctx) {
		return
	}
	title, desc, color, fields := panelEmbedFor(views, time.Now())
	e := &discordgo.MessageEmbed{Title: title, Description: desc, Color: color, Timestamp: time.Now().Format(time.RFC3339)}
	for _, f := range fields {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: f[0], Value: f[1]})
	}
	id := m.ensurePanel(ctx, rt, chID)
	if id == "" {
		return
	}
	if _, err := rt.S.ChannelMessageEditEmbed(chID, id, e, discordgo.WithContext(ctx)); err != nil {
		rt.Log.Error("更新自动清理状态消息失败", "err", err)
		if core.IsNotFound(err) {
			m.mu.Lock()
			m.panelID = ""
			m.mu.Unlock()
		}
	}
}

// ensurePanel 找到面板消息：先用记住的，再在最近 50 条里找 bot 发的同标题消息，都没有就新发一条。
func (m *Module) ensurePanel(ctx context.Context, rt *core.Runtime, chID string) string {
	m.mu.Lock()
	id := m.panelID
	m.mu.Unlock()
	if id != "" {
		return id
	}
	me := botID(rt)
	if msgs, err := rt.S.ChannelMessages(chID, 50, "", "", "", discordgo.WithContext(ctx)); err == nil {
		for _, msg := range msgs {
			if msg.Author != nil && msg.Author.ID == me && len(msg.Embeds) > 0 && msg.Embeds[0].Title == panelTitle {
				id = msg.ID
				break
			}
		}
	}
	if id == "" {
		msg, err := rt.S.ChannelMessageSendEmbed(chID, &discordgo.MessageEmbed{Title: panelTitle,
			Description: "暂无正在进行的自动清理任务", Color: colorBlue, Timestamp: time.Now().Format(time.RFC3339)},
			discordgo.WithContext(ctx))
		if err != nil {
			rt.Log.Error("创建自动清理状态消息失败", "err", err)
			return ""
		}
		id = msg.ID
	}
	m.mu.Lock()
	m.panelID = id
	m.mu.Unlock()
	return id
}

// ---- 权限：帖主或管理员（同 can_manage_thread；本项目没有子区协管） ----

// isAdmin 管理员：服务器管理员、超管、thread_clean.admins 里的身份组或人、
// 能力表里有不限于自己帖子的 thread_kick（移出帖子）的人（policy.CanAt）。
// 归档实例的配置没有能力表，所以服务器管理员权限位和 thread_clean.admins 保留。
func isAdmin(cfg *config.Config, actor policy.Subject, perms int64, chain []string) bool {
	if perms&discordgo.PermissionAdministrator != 0 || cfg.IsSuper(actor.UserID) {
		return true
	}
	if hasAny(cfg.ThreadClean.Admins, actor.UserID) || hasAny(cfg.ThreadClean.Admins, actor.RoleIDs...) {
		return true
	}
	return policy.New(cfg).CanAt(actor, "thread_kick", chain)
}

func hasAny(list []string, vals ...string) bool {
	for _, a := range list {
		for _, b := range vals {
			if a != "" && a == b {
				return true
			}
		}
	}
	return false
}

func (m *Module) canManage(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch *discordgo.Channel) bool {
	if i.Member == nil || i.Member.User == nil {
		return false
	}
	if ch.OwnerID == i.Member.User.ID {
		return true
	}
	chain, _, _ := rt.ChannelChain(ctx, ch.ID)
	return isAdmin(rt.Cfg, core.SubjectOf(i.Member), i.Member.Permissions, chain)
}

// ---- 斜杠命令 ----

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand || i.ApplicationCommandData().Name != cmdName {
		return false
	}
	rt.Defer(i) // 查频道、拉成员都可能超过 3 秒
	if !rt.Cfg.ThreadClean.Enabled {
		rt.ReplyEphemeral(i, msgDisabled)
		return true
	}
	sub, opts := core.Options(i)
	ch, err := rt.Channel(ctx, i.ChannelID)
	if err != nil || ch == nil || !ch.IsThread() {
		rt.ReplyEphemeral(i, msgOnlyThread)
		return true
	}
	if !m.canManage(ctx, rt, i, ch) {
		if sub == subNow {
			rt.ReplyEphemeral(i, msgNotOwn)
		} else {
			rt.ReplyEphemeral(i, msgOwnerOrAdmin)
		}
		return true
	}
	switch sub {
	case subNow:
		threshold := 900
		if opts.Has(optThreshold) {
			threshold = int(opts.Int(optThreshold))
		}
		m.onClearNow(ctx, rt, i, ch, threshold)
	case subAuto:
		m.onAuto(ctx, rt, i, ch, opts.String(optAction))
	case subCancel:
		if m.mgr.cancel(ch.ID) {
			rt.ReplyEphemeral(i, "✅ 已中断当前清理任务")
		} else {
			rt.ReplyEphemeral(i, "⭕ 当前没有正在执行的清理任务")
		}
	case subRebuild:
		limit := rebuildDefault
		if opts.Has(optLimit) {
			limit = int(opts.Int(optLimit))
		}
		if rt.Paused(ctx) {
			rt.ReplyEphemeral(i, "❌ "+msgPaused)
			return true
		}
		// 重建要重拉最多 5 万条历史（500 次请求），每个子区隔一段时间才能再跑（免得帖主连着跑，占住归档 bot 的请求额度）
		if left := m.rebuildWait(ch.ID); left > 0 {
			rt.ReplyEphemeral(i, fmt.Sprintf("❌ 这个子区刚重建过，约 %d 分钟后才能再重建。平时用「清理」就够了。", int(left.Minutes())+1))
			return true
		}
		if m.rebuildAndClear(rt, ch, limit) {
			m.rebuildMark(ch.ID)
			rt.ReplyEphemeral(i, fmt.Sprintf("✅ 已开始重建缓存并清理子区（统计最近 %d 条消息）\n进度可在自动清理日志频道查看", limit))
		} else {
			rt.ReplyEphemeral(i, "⚠️ 该子区已有清理任务正在执行，请先中断后再试")
		}
	default:
		rt.ReplyEphemeral(i, "未知的子指令。")
	}
	return true
}

// editEmbed 改已经回应过的交互消息：换成一张 embed（可带按钮）。
func editEmbed(rt *core.Runtime, in *discordgo.Interaction, content string, e *discordgo.MessageEmbed, comps []discordgo.MessageComponent) error {
	embeds := []*discordgo.MessageEmbed{}
	if e != nil {
		embeds = append(embeds, e)
	}
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	_, err := rt.S.InteractionResponseEdit(in, &discordgo.WebhookEdit{Content: &content, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
	return err
}

// onClearNow /子区清理 立即清理：数人，超过阈值就给确认按钮（同 /自助管理 清理子区）。
func (m *Module) onClearNow(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch *discordgo.Channel, threshold int) {
	if rt.Paused(ctx) {
		rt.ReplyEphemeral(i, "❌ "+msgPaused)
		return
	}
	if m.mgr.isActive(ch.ID) {
		rt.ReplyEphemeral(i, msgBusy)
		return
	}
	members, err := m.cleanerFor(rt).members(ctx, ch.ID)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+core.ExplainError(err))
		return
	}
	count := len(members)
	if count <= threshold {
		_ = editEmbed(rt, i.Interaction, "", &discordgo.MessageEmbed{Title: "清理子区",
			Description: fmt.Sprintf("当前子区内有%d名成员，低于阈值%d，无需清理", count, threshold), Color: colorGrey}, nil)
		return
	}
	nonce := core.NewID()
	m.mu.Lock()
	m.pending[nonce] = &pendingClear{orig: i.Interaction, userID: i.Member.User.ID, ch: ch, threshold: threshold}
	m.mu.Unlock()
	e := &discordgo.MessageEmbed{Title: "清理子区", Description: confirmDesc(ch.Name, count, threshold), Color: colorGrey,
		Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("按钮将在 %d 秒后失效", int(confirmTimeout/time.Second))}}
	comps := []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "确认", Style: discordgo.SuccessButton, CustomID: idPrefix + "yes:" + nonce},
		discordgo.Button{Label: "取消", Style: discordgo.DangerButton, CustomID: idPrefix + "no:" + nonce},
	}}}
	if err := editEmbed(rt, i.Interaction, "", e, comps); err != nil {
		rt.Log.Warn("发送清理确认失败", "err", err)
	}
	time.AfterFunc(confirmTimeout, func() {
		if p := m.takePending(nonce); p != nil {
			_ = editEmbed(rt, p.orig, msgTimeout, nil, nil)
		}
	})
}

func (m *Module) takePending(nonce string) *pendingClear {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pending[nonce]
	delete(m.pending, nonce)
	return p
}

// HandleComponent 确认/取消按钮：threadclean:yes:<编号> / threadclean:no:<编号>。
func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionMessageComponent {
		return false
	}
	id := i.MessageComponentData().CustomID
	if !strings.HasPrefix(id, idPrefix) {
		return false
	}
	op, nonce, _ := strings.Cut(strings.TrimPrefix(id, idPrefix), ":")
	m.mu.Lock()
	p := m.pending[nonce]
	m.mu.Unlock()
	if p == nil {
		m.updateMessage(rt, i, msgTimeout)
		return true
	}
	if i.Member == nil || i.Member.User == nil || i.Member.User.ID != p.userID {
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: msgNotForYou, Flags: discordgo.MessageFlagsEphemeral}})
		return true
	}
	if m.takePending(nonce) == nil {
		return true // 刚好超时
	}
	if op != "yes" {
		m.updateMessage(rt, i, msgCancelled)
		return true
	}
	m.updateMessage(rt, i, msgConfirmed)
	m.runManual(ctx, rt, i, p)
	return true
}

func (m *Module) updateMessage(rt *core.Runtime, i *discordgo.InteractionCreate, text string) {
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: text, Components: []discordgo.MessageComponent{}, Embeds: []*discordgo.MessageEmbed{}},
	})
}

// runManual 确认后执行手动清理，实时改进度（改的是确认框那条消息）。
func (m *Module) runManual(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, p *pendingClear) {
	ch := p.ch
	if rt.Paused(ctx) {
		_ = editEmbed(rt, i.Interaction, "❌ "+msgPaused, nil, nil)
		return
	}
	if !m.mgr.beginManual(ch.ID) {
		_ = editEmbed(rt, i.Interaction, msgBusy, nil, nil)
		return
	}
	defer m.mgr.endManual(ch.ID)

	prog := newManualProgress()
	show := func() {
		e := &discordgo.MessageEmbed{Title: prog.title, Color: prog.color}
		for _, f := range prog.fields {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: f.name, Value: f.value})
		}
		_ = editEmbed(rt, i.Interaction, msgConfirmed, e, nil)
	}
	show()
	var last time.Time
	hook := func(done, total int, stage string) {
		if prog.apply(done, total, stage) || time.Since(last) >= editEvery {
			show()
			last = time.Now()
		}
	}
	reason := fmt.Sprintf("子区清理：帖主/管理员手动清理不活跃成员（发起人 %s）", p.userID)
	res, err := m.cleanerFor(rt).clearMembers(ctx, ch.ID, ch.OwnerID, p.threshold, reason, hook)
	if err != nil {
		_ = editEmbed(rt, i.Interaction, msgConfirmed, &discordgo.MessageEmbed{Title: "❌ 清理失败",
			Description: fmt.Sprintf("执行清理时发生错误：\n```%s```", err.Error()), Color: colorRed}, nil)
		rt.Log.Error("手动清理失败", "thread", ch.ID, "name", ch.Name, "err", err)
		return
	}
	rt.Log.Info("手动清理完成", "thread", ch.ID, "name", ch.Name, "by", p.userID,
		"removed", res.RemovedInactive+res.RemovedActive, "remain", res.FinalCount)
	m.logEvent(rt, "threadclean_manual", ch, res, 0)
	final := &discordgo.MessageEmbed{Title: "清理完成 ✅", Color: colorGreen, Description: manualSummary(res, rt.Cfg.ThreadClean.DryRun)}
	_ = editEmbed(rt, i.Interaction, msgConfirmed, final, nil)
	if !rt.Paused(ctx) {
		if _, err := rt.S.FollowupMessageCreate(i.Interaction, false, &discordgo.WebhookParams{Content: "✅ 子区清理完成",
			Embeds: []*discordgo.MessageEmbed{final}, AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
			rt.Log.Warn("发送清理完成消息失败", "thread", ch.ID, "err", err)
		}
	}
}

// onAuto /子区清理 自动清理：开启、关闭、查看状态（同 /自助管理 自动清理）。
func (m *Module) onAuto(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch *discordgo.Channel, action string) {
	cfg := rt.Cfg.ThreadClean
	if !cfg.Auto {
		rt.ReplyEphemeral(i, msgAutoByMain)
		return
	}
	disabled := m.mgr.isDisabled(ch.ID)
	reach, about := autoInfo(cfg.TriggerOrDefault(), cfg.TargetOrDefault())
	now := time.Now().Format(time.RFC3339)
	switch action {
	case "enable":
		if !disabled {
			rt.ReplyEphemeral(i, "❓ 该子区的自动清理功能已经开启")
			return
		}
		if err := m.storeFor(rt).setDisabled(ctx, ch.ID, false); err != nil {
			rt.Log.Error("保存自动清理禁用列表失败", "err", err)
			rt.ReplyEphemeral(i, "出错了："+err.Error())
			return
		}
		m.mgr.setDisabled(ch.ID, false)
		_ = editEmbed(rt, i.Interaction, "", &discordgo.MessageEmbed{Title: "✅ 自动清理已开启", Color: colorGreen, Timestamp: now,
			Description: fmt.Sprintf("已为子区 **%s** 开启自动清理功能\n\nℹ️ **功能说明：**\n• 当子区人数达到 %d 人时自动触发清理\n• 每次清理大约 %d 名不活跃成员\n• 清理进度会在日志频道实时显示",
				ch.Name, reach, about)}, nil)
	case "disable":
		if disabled {
			rt.ReplyEphemeral(i, "❓ 该子区的自动清理功能已经关闭")
			return
		}
		if err := m.storeFor(rt).setDisabled(ctx, ch.ID, true); err != nil {
			rt.Log.Error("保存自动清理禁用列表失败", "err", err)
			rt.ReplyEphemeral(i, "出错了："+err.Error())
			return
		}
		m.mgr.setDisabled(ch.ID, true)
		_ = editEmbed(rt, i.Interaction, "", &discordgo.MessageEmbed{Title: "🔴 自动清理已关闭", Color: colorRed, Timestamp: now,
			Description: fmt.Sprintf("已为子区 **%s** 关闭自动清理功能\n\n该子区将不会再自动执行清理任务", ch.Name)}, nil)
	default: // status
		count := "未知"
		if members, err := m.cleanerFor(rt).members(ctx, ch.ID); err == nil {
			count = strconv.Itoa(len(members))
		}
		status := "🟢 已开启"
		if disabled {
			status = "🔴 已关闭"
		}
		taskText := "⭕ 暂无清理任务"
		if m.mgr.isActive(ch.ID) {
			taskText = "✅ 有正在进行的清理任务"
		}
		e := &discordgo.MessageEmbed{Title: "📊 自动清理状态", Color: colorBlue, Timestamp: now, Fields: []*discordgo.MessageEmbedField{
			{Name: "子区名称", Value: ch.Name, Inline: true},
			{Name: "当前成员数", Value: count, Inline: true},
			{Name: "自动清理状态", Value: status, Inline: true},
			{Name: "任务状态", Value: taskText},
		}}
		if !disabled {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "ℹ️ 说明",
				Value: fmt.Sprintf("当成员数达到 %d 人时将自动清理约 %d 名不活跃成员", reach, about)})
		}
		_ = editEmbed(rt, i.Interaction, "", e, nil)
	}
}

func botID(rt *core.Runtime) string {
	if rt.S != nil && rt.S.State != nil && rt.S.State.User != nil {
		return rt.S.State.User.ID
	}
	return ""
}
