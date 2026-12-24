package threads

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// Discord 对改频道名（帖子名也一样）的限制：每个频道 10 分钟内最多 2 次。
const (
	renameWindow = 10 * time.Minute
	renameLimit  = 2
)

func init() {
	core.Register("channel_rename", channelRenameHandler{})
}

// renameTracker 记下 bot 最近给每个频道改名的时间，以及 Discord 告诉我们的限速到期时间。
// 只存在内存里：重启后清空，最坏情况是多试一次被 Discord 拒绝，再按返回的时间提示。
type renameTracker struct {
	mu      sync.Mutex
	hist    map[string][]time.Time
	blocked map[string]time.Time
}

var renames = &renameTracker{hist: map[string][]time.Time{}, blocked: map[string]time.Time{}}

// wait 返回这个频道还要等多久才能改名。
func (t *renameTracker) wait(channelID string, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return renameWaitFor(t.hist[channelID], t.blocked[channelID], now)
}

func (t *renameTracker) record(channelID string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hist[channelID] = keepRecent(append(t.hist[channelID], now), now)
	// 顺手清理别的频道的旧记录，防止 map 越长越大
	for id, h := range t.hist {
		if h = keepRecent(h, now); len(h) == 0 {
			delete(t.hist, id)
		} else {
			t.hist[id] = h
		}
	}
	for id, until := range t.blocked {
		if !until.After(now) {
			delete(t.blocked, id)
		}
	}
}

func (t *renameTracker) block(channelID string, until time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if until.After(t.blocked[channelID]) {
		t.blocked[channelID] = until
	}
}

func keepRecent(h []time.Time, now time.Time) []time.Time {
	out := h[:0:0]
	for _, x := range h {
		if now.Sub(x) < renameWindow {
			out = append(out, x)
		}
	}
	return out
}

// renameWaitFor 根据最近的改名时间和已知的限速到期时间，算出还要等多久（0 表示现在就能改）。
func renameWaitFor(hist []time.Time, blockedUntil, now time.Time) time.Duration {
	var w time.Duration
	recent := keepRecent(hist, now)
	if len(recent) >= renameLimit {
		// 窗口里第 (len-limit+1) 次改名滑出窗口时才能再改
		oldest := recent[len(recent)-renameLimit]
		w = oldest.Add(renameWindow).Sub(now)
	}
	if b := blockedUntil.Sub(now); b > w {
		w = b
	}
	if w < 0 {
		w = 0
	}
	return w
}

func renameWaitMessage(w time.Duration) string {
	return fmt.Sprintf("Discord 规定每个频道（帖子）10 分钟内最多改 2 次名字，这里刚改过，请 %s 后再试。", formatWait(w))
}

// renameWaitNow 综合 bot 自己的记录和 discordgo 的限速桶，算出现在改名要等多久。
func renameWaitNow(rt *core.Runtime, channelID string) time.Duration {
	w := renames.wait(channelID, time.Now())
	if b := bucketWait(rt, discordgo.EndpointChannel(channelID)); b > w {
		w = b
	}
	return w
}

// renameChannel 改名，遇到限速立刻返回说明，不等待。
func renameChannel(ctx context.Context, rt *core.Runtime, a *core.Action, channelID, name string) error {
	if w := renameWaitNow(rt, channelID); w > maxLocalWait {
		return &waitError{wait: w, msg: renameWaitMessage(w)}
	}
	_, err := editChannel(ctx, rt, a, channelID, &discordgo.ChannelEdit{Name: name})
	var we *waitError
	if errors.As(err, &we) {
		renames.block(channelID, time.Now().Add(we.wait))
		return &waitError{wait: we.wait, msg: renameWaitMessage(we.wait)}
	}
	if err != nil {
		return friendly(err)
	}
	renames.record(channelID, time.Now())
	return nil
}

// ======== 改频道名 ========

type channelRenameHandler struct{}

func (channelRenameHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	req, _, err := baseRequest(ctx, rt, a, a.ChannelID)
	// 改的是频道而不是帖子，不按帖主算
	req.ThreadOwnerID = ""
	return req, err
}

func (channelRenameHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	return describeChannelRename(a)
}

func describeChannelRename(a *core.Action) []string {
	lines := []string{fmt.Sprintf("频道：<#%s>", a.ChannelID)}
	if old := a.Extra["old"]; old != "" {
		lines = append(lines, "原名称："+old)
	}
	lines = append(lines, "新名称："+a.Extra["name"])
	return append(lines, reasonLine(a)...)
}

func (channelRenameHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	name := a.Extra["name"]
	if name == "" {
		return "", errors.New("新名称是空的")
	}
	if err := renameChannel(ctx, rt, a, a.ChannelID, name); err != nil {
		return "", err
	}
	return fmt.Sprintf("已把 <#%s> 改名为「%s」", a.ChannelID, name), nil
}

func (m *Module) onChannelRename(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	_, o := core.Options(i)
	name := strings.TrimSpace(o.String("名称"))
	if name == "" {
		rt.ReplyEphemeral(i, "名称不能为空。")
		return
	}
	ch, err := rt.Channel(ctx, i.ChannelID)
	if err != nil {
		rt.ReplyEphemeral(i, "查频道失败："+friendly(err).Error())
		return
	}
	// 在帖子里用时，改的是帖子所在的频道（论坛）
	if ch.IsThread() && ch.ParentID != "" {
		if ch, err = rt.Channel(ctx, ch.ParentID); err != nil {
			rt.ReplyEphemeral(i, "查频道失败："+friendly(err).Error())
			return
		}
	}
	if ch.Name == name {
		rt.ReplyEphemeral(i, "名字没有变化。")
		return
	}
	// 提出前先看限速，免得确认了才发现改不了
	if w := renameWaitNow(rt, ch.ID); w > maxLocalWait {
		rt.ReplyEphemeral(i, "⏳ "+renameWaitMessage(w))
		return
	}
	a := &core.Action{Kind: "channel_rename", ChannelID: ch.ID, Reason: o.String("理由")}
	ex := extra(a)
	ex["old"] = ch.Name
	ex["name"] = name
	rt.Propose(ctx, i, a)
}
