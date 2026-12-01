// Package bot 把各模块接到 Discord 网关上：注册命令、分发交互。
package bot

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/cmdperm"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

type Bot struct {
	rt      *core.Runtime
	modules []core.Module
	owner   map[string]core.Module // 命令类型+名字 → 模块

	// Perms 有授权时按能力表设置指令可见范围；nil 或没授权就全员可见。
	Perms      *cmdperm.OAuth
	registered map[string][]*discordgo.ApplicationCommand // 服务器 → 注册好的命令（带 ID）
	nest       nestRoutes                                 // /管理、/中层 下面搬进来的项 → 原指令

	// HeartbeatURL 外部心跳网址（healthchecks.io 风格），空＝不发。
	HeartbeatURL string
}

func New(rt *core.Runtime, modules ...core.Module) *Bot {
	return &Bot{rt: rt, modules: modules, owner: map[string]core.Module{}, registered: map[string][]*discordgo.ApplicationCommand{}}
}

// Intents 只开用得到的：服务器、成员（同步和自动收回身份组要用）、消息（帖子活跃度）、封禁。
const Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMembers | discordgo.IntentsGuildMessages |
	discordgo.IntentsGuildBans

func (b *Bot) Run(ctx context.Context) error {
	s := b.rt.S
	s.Identify.Intents = Intents
	// 42 万成员不进内存：成员一律实时查。
	s.StateEnabled = true
	s.State.TrackMembers = false
	s.State.TrackPresences = false
	s.State.TrackVoice = false
	s.State.TrackEmojis = false
	s.State.TrackStickers = false
	s.State.MaxMessageCount = 0

	ready := make(chan struct{}, 1)
	var readyCount atomic.Int64
	core.On(b.rt, "bot:Ready", func(s *discordgo.Session, r *discordgo.Ready) {
		b.rt.Log.Info("已连上 Discord", "user", r.User.Username, "guilds", len(r.Guilds), "version", Version())
		first := readyCount.Add(1) == 1
		go b.onlineNotice(first)
		select {
		case ready <- struct{}{}:
		default:
		}
	})
	core.On(b.rt, "bot:交互", func(s *discordgo.Session, i *discordgo.InteractionCreate) {
		if i.Interaction == nil || (i.Type == discordgo.InteractionModalSubmit && i.Data == nil) {
			return // 带 Label 的新式表单 discordgo 解析不了，走下面的原始事件
		}
		go b.dispatch(ctx, i)
	})
	core.On(b.rt, "bot:新式表单", func(s *discordgo.Session, e *discordgo.Event) {
		if e.Type != "INTERACTION_CREATE" || !core.HasLabelModal(e.RawData) {
			return
		}
		i, err := core.NormalizeLabelModal(e.RawData)
		if err != nil {
			b.rt.Log.Warn("解析新式表单失败", "err", err)
			return
		}
		go b.dispatch(ctx, i)
	})
	gatewayDown := b.watchGateway(ctx, GatewayDownExit)
	if err := s.Open(); err != nil {
		return fmt.Errorf("连接 Discord 失败：%w", err)
	}
	defer s.Close()
	select {
	case <-ready:
	case err := <-gatewayDown:
		return err
	case <-ctx.Done():
		return nil
	}

	if err := b.registerCommands(); err != nil {
		return err
	}
	go b.rt.ExpireLoop(ctx)
	go b.permLoop(ctx)
	go b.heartbeatLoop(ctx, b.HeartbeatURL)
	for _, m := range b.modules {
		go m.Start(ctx, b.rt)
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-gatewayDown:
		return err
	}
}

func (b *Bot) registerCommands() error {
	var cmds []*discordgo.ApplicationCommand
	for _, m := range b.modules {
		for _, c := range m.Commands() {
			key := cmdKey(c.Type, c.Name)
			if prev, dup := b.owner[key]; dup {
				return fmt.Errorf("命令 %q 在 %s 和 %s 里重复", c.Name, prev.Name(), m.Name())
			}
			c.DMPermission = &core.False
			b.owner[key] = m
			cmds = append(cmds, c)
		}
	}
	cmds, routes, err := nestCommands(cmds)
	if err != nil {
		return err
	}
	b.nest = routes
	for _, c := range cmds {
		if n := commandSize(c); n > 4000 {
			return fmt.Errorf("命令 /%s 的文字总长 %d 超过 Discord 上限 4000", c.Name, n)
		}
	}
	appID := b.rt.S.State.User.ID
	// 只注册成服务器命令（立刻生效，也不会出现在别的服务器）
	for _, g := range b.rt.Cfg.Guilds {
		got, err := b.rt.S.ApplicationCommandBulkOverwrite(appID, g.ID, cmds)
		if err != nil {
			return fmt.Errorf("在服务器 %s 注册命令失败：%w", g.Key, err)
		}
		b.registered[g.ID] = got
		b.rt.Log.Info("命令已注册", "guild", g.Key, "count", len(cmds))
	}
	b.clearGlobalCommands(appID)
	return nil
}

// clearGlobalCommands 删掉这个应用的全局命令。本程序只注册服务器命令；全局命令都是旧程序（TPB）留下的，
// 比如没搬的 /创建表单，留着会出现在菜单里、点了没反应。删失败只记日志，不影响启动。
func (b *Bot) clearGlobalCommands(appID string) {
	old, err := b.rt.S.ApplicationCommands(appID, "")
	if err != nil {
		b.rt.Log.Warn("查全局命令失败", "err", err)
		return
	}
	if len(old) == 0 {
		return
	}
	names := make([]string, 0, len(old))
	for _, c := range old {
		names = append(names, c.Name)
	}
	if _, err := b.rt.S.ApplicationCommandBulkOverwrite(appID, "", []*discordgo.ApplicationCommand{}); err != nil {
		b.rt.Log.Warn("删旧的全局命令失败", "names", names, "err", err)
		return
	}
	b.rt.Log.Info("已删掉旧程序留下的全局命令", "names", names)
}

func (b *Bot) dispatch(ctx context.Context, i *discordgo.InteractionCreate) {
	defer func() {
		if r := recover(); r != nil {
			b.rt.Log.Error("处理交互时崩溃", "panic", r, "stack", string(debug.Stack()))
			b.rt.ReplyEphemeral(i, "出错了，已记录。")
		}
	}()
	// 只处理配置里的服务器
	if i.GuildID == "" || b.rt.Cfg.Guild(i.GuildID) == nil {
		return
	}
	switch i.Type {
	case discordgo.InteractionApplicationCommand, discordgo.InteractionApplicationCommandAutocomplete:
		unnest(b.nest, i)
		d := i.ApplicationCommandData()
		if m, ok := b.owner[cmdKey(d.CommandType, d.Name)]; ok {
			m.HandleCommand(ctx, b.rt, i)
		}
	case discordgo.InteractionMessageComponent, discordgo.InteractionModalSubmit:
		if i.Type == discordgo.InteractionMessageComponent && b.rt.HandleComponent(ctx, i) {
			return
		}
		for _, m := range b.modules {
			if m.HandleComponent(ctx, b.rt, i) {
				return
			}
		}
		slog.Debug("没人处理的组件", "id", customID(i))
	}
}

func customID(i *discordgo.InteractionCreate) string {
	if i.Type == discordgo.InteractionModalSubmit {
		return i.ModalSubmitData().CustomID
	}
	return i.MessageComponentData().CustomID
}

func cmdKey(t discordgo.ApplicationCommandType, name string) string {
	if t == 0 {
		t = discordgo.ChatApplicationCommand
	}
	return fmt.Sprintf("%d:%s", t, name)
}

// permLoop 启动时和之后每 12 小时同步一次指令可见范围（顺便续期授权）。
func (b *Bot) permLoop(ctx context.Context) {
	if b.Perms == nil || b.Perms.Secret == "" {
		b.rt.Log.Info("没有设置 DISCORD_CLIENT_SECRET，指令对所有人可见（权限仍由能力表把关）")
		return
	}
	sy := &cmdperm.Syncer{Bot: b.rt.S, OAuth: b.Perms, Cfg: b.rt.Cfg, Log: b.rt.Log, AppID: b.rt.S.State.User.ID}
	t := time.NewTicker(12 * time.Hour)
	defer t.Stop()
	for {
		for gid, cmds := range b.registered {
			if err := sy.Sync(ctx, gid, cmds); err != nil {
				b.rt.Log.Warn("设置指令可见范围失败，指令暂时对所有人可见", "guild", gid, "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
