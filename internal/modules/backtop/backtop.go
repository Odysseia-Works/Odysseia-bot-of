// Package backtop 是「回到顶部」：给用的人回一条只有自己看得到的消息，带一个跳到第一条消息的按钮。
//
//   - 在帖子里用：跳到帖子第一条消息。论坛帖的首楼消息 ID 就是帖子 ID；
//     文字频道里的普通帖子先查开帖的那条消息（starter message，在上级频道里，ID 等于帖子 ID），
//     查不到就用帖子里最早的一条。
//   - 不在帖子里用：跳到当前频道最早的一条消息。
//
// 只读，任何人都能用，不走权限检查也不走 rt.Propose。back_to_top.enabled=false 时不注册命令。
package backtop

import (
	"context"
	"fmt"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	// SlashName 斜杠命令名。
	SlashName = "回到顶部"
	// MenuName 消息右键菜单名。
	// bot.go 按命令名去重（不区分命令类型），所以不能和斜杠命令同名，加了一个箭头区分。
	MenuName = "回到顶部 ↑"
)

type Module struct {
	core.Base
	cfg *config.Config
}

func New() *Module { return &Module{} }

var _ core.Module = (*Module)(nil)

// WithConfig 让 Commands() 能看到配置（Commands 调用时拿不到 Runtime）。
// 设置后 back_to_top.enabled=false 时不注册命令；不设置则总是注册，但处理时仍会检查开关。
func (m *Module) WithConfig(cfg *config.Config) *Module {
	m.cfg = cfg
	return m
}

func (m *Module) Name() string { return "backtop" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	if m.cfg != nil && !m.cfg.BackTop.Enabled {
		return nil
	}
	return []*discordgo.ApplicationCommand{
		{
			Name:        SlashName,
			Description: "跳到本帖（或本频道）的第一条消息，只有你自己看得到",
		},
		{
			Type: discordgo.MessageApplicationCommand,
			Name: MenuName,
		},
	}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	name := i.ApplicationCommandData().Name
	if name != SlashName && name != MenuName {
		return false
	}
	if !rt.Cfg.BackTop.Enabled {
		rt.ReplyEphemeral(i, "「回到顶部」功能没有开启。")
		return true
	}

	// 先占住回应（只有自己看得到），查消息可能超过 3 秒。
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral},
	}); err != nil {
		rt.Log.Warn("回到顶部：回应失败", "err", err)
		return true
	}

	text, url := m.resolve(ctx, rt, i.GuildID, i.ChannelID)
	edit := &discordgo.WebhookEdit{Content: &text, AllowedMentions: &discordgo.MessageAllowedMentions{}}
	if url != "" {
		comps := []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Style: discordgo.LinkButton, Label: "跳到第一条消息", URL: url},
		}}}
		edit.Components = &comps
	}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, edit); err != nil {
		rt.Log.Warn("回到顶部：编辑回应失败", "err", err)
	}
	return true
}

// Target 是要跳到的消息位置。
type Target struct {
	ChannelID string
	MessageID string
}

// URL 生成消息链接。
func (t Target) URL(guildID string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", guildID, t.ChannelID, t.MessageID)
}

// resolve 找到第一条消息，返回给用户看的文字和链接（找不到时链接为空）。
func (m *Module) resolve(ctx context.Context, rt *core.Runtime, guildID, channelID string) (string, string) {
	ch, err := rt.Channel(ctx, channelID)
	if err != nil || ch == nil {
		rt.Log.Warn("回到顶部：查频道失败", "channel", channelID, "err", err)
		return "查不到这个频道的信息，稍后再试。", ""
	}
	var parent *discordgo.Channel
	if ch.IsThread() && ch.ParentID != "" {
		parent, _ = rt.Channel(ctx, ch.ParentID)
	}
	t, ok := findFirst(ctx, rt.S, ch, parent)
	if !ok {
		if ch.IsThread() {
			return "这个帖子里找不到消息。", ""
		}
		return "这个频道里还没有消息（或者 bot 看不到历史消息）。", ""
	}
	if ch.IsThread() {
		return "点下面的按钮回到帖子第一条消息：", t.URL(guildID)
	}
	return "点下面的按钮回到本频道最早的一条消息：", t.URL(guildID)
}

// messageReader 是查消息用到的 Discord 接口（方便测试替换）。
type messageReader interface {
	ChannelMessage(channelID, messageID string, options ...discordgo.RequestOption) (*discordgo.Message, error)
	ChannelMessages(channelID string, limit int, beforeID, afterID, aroundID string, options ...discordgo.RequestOption) ([]*discordgo.Message, error)
}

// findFirst 找第一条消息的位置。parent 是帖子的上级频道（不是帖子时为 nil，查不到也可以是 nil）。
func findFirst(ctx context.Context, api messageReader, ch, parent *discordgo.Channel) (Target, bool) {
	if ch.IsThread() {
		// 论坛（和媒体频道）帖：首楼消息 ID 等于帖子 ID，就在帖子里。
		if parent != nil && (parent.Type == discordgo.ChannelTypeGuildForum || parent.Type == discordgo.ChannelTypeGuildMedia) {
			return Target{ChannelID: ch.ID, MessageID: ch.ID}, true
		}
		// 文字频道里从消息开出来的帖子：开帖消息在上级频道里，ID 等于帖子 ID。
		if ch.ParentID != "" {
			if msg, err := api.ChannelMessage(ch.ParentID, ch.ID, discordgo.WithContext(ctx)); err == nil && msg != nil {
				return Target{ChannelID: ch.ParentID, MessageID: msg.ID}, true
			}
		}
		// 查不到开帖消息（没有开帖消息的帖子、开帖消息被删了）：用帖子里最早的一条。
	}
	return earliest(ctx, api, ch.ID)
}

// earliest 用 after=0 limit=1 查频道里最早的一条消息。
func earliest(ctx context.Context, api messageReader, channelID string) (Target, bool) {
	msgs, err := api.ChannelMessages(channelID, 1, "", "0", "", discordgo.WithContext(ctx))
	if err != nil || len(msgs) == 0 || msgs[0] == nil {
		return Target{}, false
	}
	return Target{ChannelID: channelID, MessageID: msgs[0].ID}, true
}
