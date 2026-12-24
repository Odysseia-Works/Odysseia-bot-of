package stats

// 实时记录：消息、成员加入/离开、新帖事件来了只在内存里加一下计数（不查 Discord、不碰数据库），
// 后台每分钟把攒下的计数一次性写进数据库（一个事务）。子区属于哪个论坛也是落库时才查（先查网关缓存）。

import (
	"context"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

// 日期按北京时间切（服务器成员基本在国内，「今天」要和大家理解的一致）。
var zone = time.FixedZone("UTC+8", 8*3600)

func dayOf(t time.Time) string { return t.In(zone).Format("2006-01-02") }

type recorder struct {
	mu      sync.Mutex
	pending *batch
	flushMu sync.Mutex

	// guildOK 判断这个服务器要不要统计（只统计配置里的服务器）。
	guildOK func(guildID string) bool
	// parentOf 查子区所属的论坛/频道；不是子区返回空。只在落库时调用。
	parentOf func(ctx context.Context, channelID string) string
}

func newRecorder(guildOK func(string) bool, parentOf func(context.Context, string) string) *recorder {
	return &recorder{pending: newBatch(), guildOK: guildOK, parentOf: parentOf}
}

// countable 只统计成员的普通消息和回复（不算 bot、系统消息、置顶提示之类）。
func countable(m *discordgo.Message) bool {
	if m == nil || m.Author == nil || m.Author.Bot || m.WebhookID != "" || m.GuildID == "" {
		return false
	}
	return m.Type == discordgo.MessageTypeDefault || m.Type == discordgo.MessageTypeReply
}

// message 记一条消息：这个人在这个频道今天 +1；他带着的每个身份组今天 +1。
func (r *recorder) message(m *discordgo.Message, now time.Time) {
	if !countable(m) || !r.guildOK(m.GuildID) {
		return
	}
	t := m.Timestamp
	if t.IsZero() {
		t = now
	}
	day := dayOf(t)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending.Users[userKey{m.GuildID, day, m.ChannelID, m.Author.ID}]++
	if m.Member != nil {
		seen := map[string]bool{}
		for _, id := range m.Member.Roles {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			r.pending.Roles[roleKey{m.GuildID, day, id}]++
		}
	}
}

func (r *recorder) memberJoin(guildID string, isBot bool, now time.Time) {
	if isBot || !r.guildOK(guildID) {
		return
	}
	r.mu.Lock()
	r.pending.Joins[dayKey{guildID, dayOf(now)}]++
	r.mu.Unlock()
}

func (r *recorder) memberLeave(guildID string, isBot bool, now time.Time) {
	if isBot || !r.guildOK(guildID) {
		return
	}
	r.mu.Lock()
	r.pending.Leaves[dayKey{guildID, dayOf(now)}]++
	r.mu.Unlock()
}

// thread 记一个新帖/新子区（只算新建的，不算网关同步来的旧子区）。
func (r *recorder) thread(c *discordgo.Channel, newlyCreated bool, now time.Time) {
	if c == nil || !newlyCreated || !c.IsThread() || c.ParentID == "" || !r.guildOK(c.GuildID) {
		return
	}
	r.mu.Lock()
	r.pending.Threads[threadKey{c.GuildID, dayOf(now), c.ParentID}]++
	r.pending.Parents[c.ID] = c.ParentID
	r.mu.Unlock()
}

func (r *recorder) take() *batch {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.pending
	r.pending = newBatch()
	return b
}

func (r *recorder) putBack(b *batch) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending.merge(b)
}

// flush 把攒下的计数写进数据库。失败时计数放回去，下次再试。
func (r *recorder) flush(ctx context.Context, st *statsStore) error {
	r.flushMu.Lock()
	defer r.flushMu.Unlock()
	b := r.take()
	if b.empty() {
		return nil
	}
	if r.parentOf != nil {
		for k := range b.Users {
			if _, ok := b.Parents[k.Channel]; ok {
				continue
			}
			b.Parents[k.Channel] = r.parentOf(ctx, k.Channel)
		}
	}
	if err := st.write(ctx, b, true); err != nil {
		r.putBack(b)
		return err
	}
	return nil
}

// parentCache 记住频道 → 所属论坛/频道，避免每次落库都去查 Discord。
type parentCache struct {
	mu sync.Mutex
	m  map[string]string
}

const parentCacheMax = 50000

func (c *parentCache) get(id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[id]
	return v, ok
}

func (c *parentCache) put(id, parent string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= parentCacheMax {
		c.m = map[string]string{}
	}
	c.m[id] = parent
}

// threadParent 子区返回它的上级，其他频道返回空。
func threadParent(c *discordgo.Channel) string {
	if c != nil && c.IsThread() {
		return c.ParentID
	}
	return ""
}
