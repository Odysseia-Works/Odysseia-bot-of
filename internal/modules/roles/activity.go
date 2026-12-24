package roles

// 活跃度统计：只统计领取规则里 activity.channels 写到的频道，
// 每条成员消息记一次发言；消息是回复、或 @ 了人或身份组，记一次「主动提及」；被 @ 到的每个人
// （不算 bot、不算自己 @ 自己）记一次「被提及」。只用消息事件里的作者、被 @ 列表和回复引用，
// 不读消息内容（不需要 Message Content 权限）。增量先放内存，每 5 分钟落库一次，申请前也会先落库。

import (
	"context"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const activityFlushEvery = 5 * time.Minute

type tracker struct {
	mu      sync.Mutex
	pending map[store.ActivityKey]store.Activity
	flushMu sync.Mutex // 落库一次只跑一个，免得失败回滚时重复累计
}

func newTracker() *tracker { return &tracker{pending: map[store.ActivityKey]store.Activity{}} }

// activity 是全模块共用的统计器。
var activity = newTracker()

// record 记一条消息。monitored 判断这个频道要不要统计。
func (t *tracker) record(monitored func(channelID string) bool, m *discordgo.Message) {
	if m == nil || m.Author == nil || m.Author.Bot || m.GuildID == "" || !monitored(m.ChannelID) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	me := store.ActivityKey{GuildID: m.GuildID, ChannelID: m.ChannelID, UserID: m.Author.ID}
	a := t.pending[me]
	a.Messages++
	if m.MessageReference != nil || len(m.Mentions) > 0 || len(m.MentionRoles) > 0 {
		a.Mentioning++
	}
	t.pending[me] = a
	seen := map[string]bool{}
	for _, u := range m.Mentions {
		if u == nil || u.Bot || u.ID == m.Author.ID || seen[u.ID] {
			continue
		}
		seen[u.ID] = true
		k := store.ActivityKey{GuildID: m.GuildID, ChannelID: m.ChannelID, UserID: u.ID}
		b := t.pending[k]
		b.Mentioned++
		t.pending[k] = b
	}
}

// take 取走内存里的全部增量。
func (t *tracker) take() map[store.ActivityKey]store.Activity {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := t.pending
	t.pending = map[store.ActivityKey]store.Activity{}
	return out
}

// putBack 落库失败时把增量并回去，下次再试。
func (t *tracker) putBack(batch map[store.ActivityKey]store.Activity) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, a := range batch {
		b := t.pending[k]
		b.Messages += a.Messages
		b.Mentioned += a.Mentioned
		b.Mentioning += a.Mentioning
		t.pending[k] = b
	}
}

// flushTo 把增量写进数据库，按 now 的 UTC 日期记到当天。
func (t *tracker) flushTo(ctx context.Context, st *store.Store, now time.Time) error {
	t.flushMu.Lock()
	defer t.flushMu.Unlock()
	batch := t.take()
	if len(batch) == 0 {
		return nil
	}
	if err := st.AddActivity(ctx, now.UTC().Format("2006-01-02"), batch); err != nil {
		t.putBack(batch)
		return err
	}
	return nil
}

func (t *tracker) flush(ctx context.Context, rt *core.Runtime) {
	if err := t.flushTo(ctx, rt.Store, time.Now()); err != nil {
		rt.Log.Warn("活跃度落库失败，下次再试", "err", err)
	}
}

// run 注册消息事件并定时落库，ctx 结束时最后落一次。要统计哪些频道看领取规则（改了规则马上生效）。
func (t *tracker) run(ctx context.Context, rt *core.Runtime) {
	watch := func(id string) bool { return monitored(rt, id) }
	remove := core.On(rt, "roles:活跃度", func(_ *discordgo.Session, ev *discordgo.MessageCreate) {
		if ev == nil || ev.Message == nil || rt.Cfg.Guild(ev.GuildID) == nil {
			return
		}
		t.record(watch, ev.Message)
	})
	defer remove()
	tick := time.NewTicker(activityFlushEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			t.flush(c, rt)
			cancel()
			return
		case <-tick.C:
			t.flush(ctx, rt)
		}
	}
}
