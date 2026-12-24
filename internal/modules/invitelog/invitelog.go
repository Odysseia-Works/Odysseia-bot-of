// Package invitelog 是进服、退服播报：
// 有人进服，在「进服播报」频道发一条：谁进来了、第几次加入、首次和上一次加入的时间，
// 是谁邀请的、用的哪个邀请链接、邀请人一共邀请了多少人；走服务器专属链接（vanity）进来的写专属链接。
// 有人退服，在「退服播报」频道发一条：这次待了多久，当初是怎么进来的。
//
// Discord 不告诉 bot 新成员用的是哪个链接，做法是对账（tracker.go）：记住每个链接用了几次，
// 有人进服时重读一遍邀请列表，哪个链接的次数涨了就是哪个。读邀请列表和专属链接要「管理服务器」权限。
//
// 进服记录、邀请人累计数都存在 bot 自己的数据库里（store.go）。频道写在配置的 invite_log 里，不写＝不启用。
// 这是只读加发播报的模块，没有指令，bot 暂停时照常记录和播报。
package invitelog

import (
	"context"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

type Module struct {
	core.Base
	st logStore
}

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "invitelog" }

// discordSide 是和 Discord 打交道的那一小块，测试时换成假的。
type discordSide interface {
	// snapshot 读这个服务器全部邀请链接和专属链接的使用次数。
	snapshot(ctx context.Context, guildID string) (snapshot, error)
	// send 往频道发一条播报（不 @ 任何人）。
	send(channelID, content string) error
}

type eventKind int

const (
	evJoin eventKind = iota
	evLeave
	evInvite // 有人新建了邀请链接
)

// event 是一次进服、退服，或者新建了一个邀请链接。
type event struct {
	kind     eventKind
	inv      inviteInfo // 只有 evInvite 用
	userID   string
	username string
	bot      bool
	at       time.Time
}

// retryWaits 读完列表还有人没对上链接时，隔这么久再读一次，最多读这几次。
// 专属链接的使用次数有时晚几秒才涨，只读一次会把这些人记成「没查到」。
var retryWaits = []time.Duration{4 * time.Second, 10 * time.Second}

const (
	// settle 收到进服事件后等这么久再读邀请列表：给 Discord 一点时间更新次数，也把前后脚进来的人并成一批（只读一次）。
	settle = 2 * time.Second
	// queueSize 没处理完的进退服事件最多排这么多，再多就丢（只会在被人海冲击时发生）。
	queueSize = 8192
	// maxBatch 一批最多处理这么多个事件。
	maxBatch = 200
	// msgLimit 一条播报消息最多多少字（Discord 上限 2000）。
	msgLimit = 1900
)

// worker 按顺序处理一个服务器的进退服事件。进服和退服走同一个队列，
// 这样「刚进来几秒就走」的人，退服一定排在进服记完之后。
type worker struct {
	guild   config.InviteLogGuild
	api     discordSide
	st      *logStore
	log     logger
	tr      tracker
	queue   chan event
	rebase  chan struct{}
	settle  time.Duration
	retries []time.Duration
	now     func() time.Time
	dropped int
	mu      sync.Mutex
}

type logger interface {
	Warn(msg string, args ...any)
	Info(msg string, args ...any)
}

func newWorker(g config.InviteLogGuild, api discordSide, st *logStore, log logger) *worker {
	return &worker{guild: g, api: api, st: st, log: log, queue: make(chan event, queueSize), rebase: make(chan struct{}, 1),
		settle: settle, retries: retryWaits, now: time.Now}
}

// push 把事件放进队列，满了就丢。
func (w *worker) push(ev event) {
	select {
	case w.queue <- ev:
	default:
		w.mu.Lock()
		w.dropped++
		n := w.dropped
		w.mu.Unlock()
		if n == 1 || n%500 == 0 {
			w.log.Warn("进退服事件太多，队列满了，丢掉没处理的", "guild", w.guild.Guild, "dropped", n)
		}
	}
}

// requestRebase 让处理协程重新打底（断线重连后用）。
func (w *worker) requestRebase() {
	select {
	case w.rebase <- struct{}{}:
	default:
	}
}

// baseline 重新读一遍邀请列表当底，之前记着的作废。
func (w *worker) baseline(ctx context.Context) {
	w.tr.reset()
	snap, err := w.api.snapshot(ctx, w.guild.Guild)
	if err != nil {
		w.log.Warn("读邀请列表失败，进服的人暂时对不上链接（bot 要有「管理服务器」权限）", "guild", w.guild.Guild, "err", core.ExplainError(err))
		return
	}
	w.tr.observe(snap, w.now())
	w.log.Info("邀请链接已打底", "guild", w.guild.Guild, "invites", len(snap.Invites), "vanity", snap.VanityCode)
}

func (w *worker) run(ctx context.Context) {
	w.baseline(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.rebase:
			w.baseline(ctx)
		case ev := <-w.queue:
			batch := []event{ev}
			// 只有进服要等一等；纯退服不用读邀请列表，马上处理
			if ev.kind == evJoin {
				timer := time.NewTimer(w.settle)
			collect:
				for len(batch) < maxBatch {
					select {
					case more := <-w.queue:
						batch = append(batch, more)
					case <-timer.C:
						break collect
					case <-ctx.Done():
						timer.Stop()
						return
					}
				}
				timer.Stop()
			}
			w.process(ctx, batch)
		}
	}
}

// process 处理一批事件：先给这批里进服的人对上链接，再按原来的顺序记库、出播报。
func (w *worker) process(ctx context.Context, batch []event) {
	joins := 0
	for _, ev := range batch {
		switch {
		case ev.kind == evInvite:
			w.tr.add(ev.inv) // 新建的链接先记上（0 次），下面读列表时才比得出涨没涨
		case ev.kind == evJoin && !ev.bot:
			joins++
		}
	}
	var hits []hit
	if joins > 0 {
		now := w.now()
		snap, err := w.api.snapshot(ctx, w.guild.Guild)
		switch {
		case err != nil:
			w.log.Warn("读邀请列表失败，这批进服的人对不上链接", "guild", w.guild.Guild, "err", core.ExplainError(err))
			// 这次没读到，中间涨了多少次分不清是谁的：作废重来，免得下次把这批人的链接配给后面的人
			w.tr.reset()
		case !w.tr.have:
			w.tr.observe(snap, now) // 之前没打上底：这次只能当底，这批人算没对上
		default:
			w.tr.observe(snap, now)
			hits = w.tr.claim(joins, now)
			hits = w.retryUnknown(ctx, hits)
		}
	}
	var joinMsgs, leaveMsgs []string
	next := 0
	for _, ev := range batch {
		switch ev.kind {
		case evJoin:
			h := hit{Source: srcUnknown}
			if ev.bot {
				h = hit{Source: srcBot}
			} else {
				if next < len(hits) {
					h = hits[next]
				}
				next++
			}
			rec, err := w.st.recordJoin(ctx, w.guild.Guild, ev.userID, ev.at, h, w.tr.codesOf(h.InviterID))
			if err != nil {
				w.log.Warn("记进服失败", "guild", w.guild.Guild, "user", ev.userID, "err", err)
				continue
			}
			joinMsgs = append(joinMsgs, joinText(ev.userID, ev.username, ev.at, h, rec))
		case evLeave:
			rec, err := w.st.recordLeave(ctx, w.guild.Guild, ev.userID, ev.at)
			if err != nil {
				w.log.Warn("记退服失败", "guild", w.guild.Guild, "user", ev.userID, "err", err)
				continue
			}
			leaveMsgs = append(leaveMsgs, leaveText(ev.userID, ev.username, ev.at, rec))
		}
	}
	if w.guild.Silent {
		return
	}
	w.post(w.guild.JoinChannel, joinMsgs)
	w.post(w.guild.LeaveChannel, leaveMsgs)
}

// retryUnknown 给还没对上链接的人再读几次列表。等的时候如果又有人进来排着队，
// 后涨的次数分不清是谁的，对上的就标成「可能配错」。
func (w *worker) retryUnknown(ctx context.Context, hits []hit) []hit {
	for _, wait := range w.retries {
		var missing []int
		for i, h := range hits {
			if h.Source == srcUnknown {
				missing = append(missing, i)
			}
		}
		if len(missing) == 0 {
			return hits
		}
		select {
		case <-ctx.Done():
			return hits
		case <-time.After(wait):
		}
		snap, err := w.api.snapshot(ctx, w.guild.Guild)
		if err != nil {
			w.log.Warn("再读邀请列表失败", "guild", w.guild.Guild, "err", core.ExplainError(err))
			w.tr.reset()
			return hits
		}
		now := w.now()
		w.tr.observe(snap, now)
		crowded := len(w.queue) > 0
		for k, h := range w.tr.claim(len(missing), now) {
			if h.Source == srcUnknown {
				continue
			}
			h.Guess = h.Guess || crowded
			hits[missing[k]] = h
		}
	}
	return hits
}

func (w *worker) post(channelID string, texts []string) {
	if channelID == "" {
		return
	}
	for _, msg := range pack(texts, msgLimit) {
		if err := w.api.send(channelID, msg); err != nil {
			w.log.Warn("发进退服播报失败", "guild", w.guild.Guild, "channel", channelID, "err", core.ExplainError(err))
		}
	}
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if !rt.Cfg.InviteLog.Enabled() {
		return
	}
	m.st.db = rt.Store.DB()
	if err := m.st.init(); err != nil {
		rt.Log.Error("进退服播报建表失败，不启用", "err", err)
		return
	}
	api := &discordAPI{s: rt.S, log: rt.Log}
	workers := map[string]*worker{}
	for _, g := range rt.Cfg.InviteLog.Guilds {
		w := newWorker(g, api, &m.st, rt.Log)
		workers[g.Guild] = w
		rt.Go("invitelog:处理", func() { w.run(ctx) })
	}
	remove := []func(){
		core.On(rt, "invitelog:成员加入", func(_ *discordgo.Session, ev *discordgo.GuildMemberAdd) {
			if ev == nil || ev.Member == nil || ev.User == nil {
				return
			}
			if w := workers[ev.GuildID]; w != nil {
				at := ev.JoinedAt
				if at.IsZero() {
					at = time.Now()
				}
				w.push(event{kind: evJoin, userID: ev.User.ID, username: ev.User.Username, bot: ev.User.Bot, at: at})
			}
		}),
		core.On(rt, "invitelog:成员离开", func(_ *discordgo.Session, ev *discordgo.GuildMemberRemove) {
			if ev == nil || ev.Member == nil || ev.User == nil {
				return
			}
			if w := workers[ev.GuildID]; w != nil {
				w.push(event{kind: evLeave, userID: ev.User.ID, username: ev.User.Username, bot: ev.User.Bot, at: time.Now()})
			}
		}),
		core.On(rt, "invitelog:邀请创建", func(_ *discordgo.Session, ev *discordgo.InviteCreate) {
			if ev == nil || ev.Invite == nil {
				return
			}
			if w := workers[ev.GuildID]; w != nil {
				inv := toInfo(ev.Invite)
				inv.Uses = 0
				w.push(event{kind: evInvite, inv: inv}) // tracker 只在处理协程里用，所以也走队列
			}
		}),
		// 重新连上（不是续连）以后，中间的进服事件可能漏了，记着的次数对不上：重新打底
		core.On(rt, "invitelog:重连", func(_ *discordgo.Session, _ *discordgo.Ready) {
			for _, w := range workers {
				w.requestRebase()
			}
		}),
	}
	<-ctx.Done()
	for _, f := range remove {
		f()
	}
}
