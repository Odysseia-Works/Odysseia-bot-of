// Package autodelete 是「频道自动删消息」：
// 配置里列出的频道，除了 bot 和保留身份组（keep_roles）、保留成员（keep_users），
// 其他人发的消息 bot 直接删掉，不拔发言权限（像子区禁言那样，只删不提示）。
// 用在搜索频道这类只给 bot 指令用的频道：成员照样能用搜索 bot 的斜杠指令，直接打字的会被删。
//
// 频道和保留的组都写在配置的 auto_delete 里，可以写任意多个频道；不写＝不启用。
// bot 暂停（/bot 暂停）时不删。
package autodelete

import (
	"context"
	"slices"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

type Module struct{ core.Base }

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "autodelete" }

// rule 找这个频道的设置；不在列表里返回 nil。
func rule(list []config.AutoDelete, channelID string) *config.AutoDelete {
	for i := range list {
		if list[i].Channel == channelID {
			return &list[i]
		}
	}
	return nil
}

// shouldDelete 这条消息要不要删：只删普通成员在列表频道里发的普通消息和回复。
// bot、webhook、系统消息（置顶提示、指令回复之类）都不删；有保留身份组或在保留成员里的不删。
func shouldDelete(list []config.AutoDelete, m *discordgo.Message, memberRoles []string) bool {
	if m == nil || m.Author == nil || m.Author.Bot || m.WebhookID != "" || m.GuildID == "" {
		return false
	}
	if m.Type != discordgo.MessageTypeDefault && m.Type != discordgo.MessageTypeReply {
		return false
	}
	r := rule(list, m.ChannelID)
	if r == nil {
		return false
	}
	if slices.Contains(r.KeepUsers, m.Author.ID) {
		return false
	}
	for _, role := range memberRoles {
		if slices.Contains(r.KeepRoles, role) {
			return false
		}
	}
	return true
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if len(rt.Cfg.AutoDelete) == 0 {
		return
	}
	remove := core.On(rt, "autodelete:消息", func(_ *discordgo.Session, ev *discordgo.MessageCreate) {
		if ev.Message == nil {
			return
		}
		var roles []string
		if ev.Member != nil {
			roles = ev.Member.Roles
		} else if r := rule(rt.Cfg.AutoDelete, ev.ChannelID); r != nil && ev.Author != nil {
			// 消息事件一般带成员信息；没带就查一次，查不到宁可不删
			mem, err := rt.Member(ctx, ev.GuildID, ev.Author.ID)
			if err != nil || mem == nil {
				return
			}
			roles = mem.Roles
		}
		if !shouldDelete(rt.Cfg.AutoDelete, ev.Message, roles) || rt.Paused(ctx) {
			return
		}
		if err := rt.S.ChannelMessageDelete(ev.ChannelID, ev.ID, core.AuditReason("频道自动删消息（只允许保留身份组发言）")); err != nil && !core.IsNotFound(err) {
			rt.Log.Warn("自动删消息失败", "channel", ev.ChannelID, "user", ev.Author.ID, "err", core.ExplainError(err))
		}
	})
	<-ctx.Done()
	remove()
}
