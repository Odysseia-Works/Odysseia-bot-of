package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 健康检查：
//   - 每次 Ready 在 BOT监控室 发一条带版本号的上线消息（只发配了 bot_monitor 的服务器；处罚留痕区只放处罚，不退回 log）；
//   - 配了环境变量 HEARTBEAT_URL（healthchecks.io 风格）就每 5 分钟 GET 一次，只有网关连着才打，外部监控超时没收到就告警；
//   - 网关连续断开超过 GatewayDownExit 就让 Run 返回错误、进程退出，由 systemd 重新拉起。

const (
	heartbeatEvery = 5 * time.Minute
	// GatewayDownExit 网关连续断开多久就退出进程。discordgo 自己会重连，正常断线几十秒内就回来。
	GatewayDownExit = 10 * time.Minute
	gatewayCheck    = 30 * time.Second
)

// Version 返回编译时嵌进程序的 git 提交（vcs.revision 前 12 位，改过没提交带 -dirty）和 Go 版本。
func Version() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	rev, dirty := "", false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		rev = "unknown"
	} else if len(rev) > 12 {
		rev = rev[:12]
	}
	if dirty {
		rev += "-dirty"
	}
	return rev + " · " + bi.GoVersion
}

// gatewayWatch 记录网关从什么时候开始断开（零值＝连着）。
type gatewayWatch struct {
	mu        sync.Mutex
	downSince time.Time
}

func (g *gatewayWatch) up() {
	g.mu.Lock()
	g.downSince = time.Time{}
	g.mu.Unlock()
}

func (g *gatewayWatch) down(now time.Time) {
	g.mu.Lock()
	if g.downSince.IsZero() {
		g.downSince = now
	}
	g.mu.Unlock()
}

// downFor 断开了多久；连着返回 0。
func (g *gatewayWatch) downFor(now time.Time) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.downSince.IsZero() {
		return 0
	}
	return now.Sub(g.downSince)
}

// watchGateway 注册连接事件。返回的 channel 在断开超过 limit 时收到一个错误。
func (b *Bot) watchGateway(ctx context.Context, limit time.Duration) <-chan error {
	g := &gatewayWatch{}
	core.On(b.rt, "bot:已连接", func(*discordgo.Session, *discordgo.Connect) { g.up() })
	core.On(b.rt, "bot:已恢复", func(*discordgo.Session, *discordgo.Resumed) { g.up() })
	core.On(b.rt, "bot:断开", func(*discordgo.Session, *discordgo.Disconnect) {
		g.down(time.Now())
		b.rt.Log.Warn("网关断开，等待自动重连")
	})
	out := make(chan error, 1)
	go func() {
		t := time.NewTicker(gatewayCheck)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				if d := g.downFor(now); d > limit {
					out <- fmt.Errorf("网关已经断开 %s，退出让 systemd 重新拉起", d.Round(time.Second))
					return
				}
			}
		}
	}()
	return out
}

// onlineNotice 在配了 bot_monitor 的服务器发上线消息。first＝进程启动后第一次 Ready。
func (b *Bot) onlineNotice(first bool) {
	name := "bot"
	if u := b.rt.S.State.User; u != nil {
		name = u.Username
	}
	inst := b.rt.Cfg.Instance
	if inst == "" {
		inst = "default"
	}
	head := "✅ **" + name + " 已上线**"
	if !first {
		head = "🔄 **" + name + " 重新连上 Discord**（新会话）"
	}
	text := fmt.Sprintf("%s\n实例 `%s` · 版本 `%s` · %d 个模块", head, inst, Version(), len(b.modules))
	for _, g := range b.rt.Cfg.Guilds {
		ch := g.Channels[core.MonitorKey]
		if ch == "" {
			continue
		}
		if _, err := b.rt.S.ChannelMessageSendComplex(ch, &discordgo.MessageSend{
			Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{},
		}); err != nil {
			b.rt.Log.Warn("发上线消息失败", "guild", g.Key, "err", err)
		}
	}
}

// heartbeatLoop 网关连着时每 5 分钟 GET 一次 HEARTBEAT_URL。没配就什么都不做。
func (b *Bot) heartbeatLoop(ctx context.Context, target string) {
	target = strings.TrimSpace(target)
	if target == "" {
		b.rt.Log.Info("没有设置 HEARTBEAT_URL，不发外部心跳")
		return
	}
	if !strings.HasPrefix(target, "https://") && !strings.HasPrefix(target, "http://") {
		b.rt.Log.Warn("HEARTBEAT_URL 不是 http(s) 网址，不发外部心跳")
		return
	}
	client := &http.Client{Timeout: 15 * time.Second}
	ping := func() {
		if !b.rt.S.DataReady {
			return // 网关断着就不报平安，让外部监控超时告警
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				// 不打印网址：里面带检查的 ID。client.Do 的错误是 *url.Error，原样打会带上完整网址。
				var ue *url.Error
				if errors.As(err, &ue) {
					err = fmt.Errorf("%s: %w", ue.Op, ue.Err)
				}
				b.rt.Log.Warn("心跳发送失败", "err", err)
			}
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			b.rt.Log.Warn("心跳返回异常状态", "status", resp.StatusCode)
		}
	}
	ping()
	t := time.NewTicker(heartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			ping()
		}
	}
}
