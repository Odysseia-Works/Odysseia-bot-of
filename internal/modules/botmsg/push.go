package botmsg

// /机器人消息 推送通知：在当前频道 @ 一个通知身份组（notify_roles 里的，成员自己领的那种），附一张「🔔 通知」卡片。
// 比如成员领了「API 重置提醒」，记者或管理看到重置了就推一条。只能 @ 通知身份组，别的组、@everyone 都不行；
// 谁能推、能在哪些频道推写在能力表的 notify_push 里（用 scope 限定频道，per_hour 限次数）。

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	subPush    = "推送通知"
	kindPush   = "notify_push"
	optRole    = "通知组"
	optContent = "内容"

	pushPermError = "❌ 没推送成功，看看 bot 有没有「提及 @everyone、@here 和所有身份组」权限（或者把这个通知组设成「允许任何人 @」）。"
)

// pushOption 是 /机器人消息 下的「推送通知」子指令。说明写得短：/机器人消息 并在 /管理 下面，
// 整条 /管理 的文字总长 Discord 限 4000 字，已经快满了（见 internal/bot 的 TestNestCommands）。
func pushOption() *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{
		Type:        discordgo.ApplicationCommandOptionSubCommand,
		Name:        subPush,
		Description: "@ 一个通知身份组推送消息",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionRole, Name: optRole, Description: "通知身份组", Required: true},
			{Type: discordgo.ApplicationCommandOptionString, Name: optContent, Description: "推送内容", Required: true, MaxLength: 1024},
		},
	}
}

// isNotifyRole 这个组是不是配置里的通知身份组。
func isNotifyRole(cfg *config.Config, roleID string) bool {
	if roleID == "" {
		return false
	}
	for _, r := range cfg.NotifyRoles {
		if r.Role == roleID {
			return true
		}
	}
	return false
}

func handlePush(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	_, o := core.Options(i)
	role := o.ID(optRole)
	if !isNotifyRole(rt.Cfg, role) {
		rt.ReplyEphemeral(i, "❌ 只能推给通知身份组（成员在「通知身份组」入口里自己领的那些），这个组不是。")
		return
	}
	content := strings.TrimSpace(o.String(optContent))
	if content == "" {
		rt.ReplyEphemeral(i, "❌ 内容不能空着。")
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindPush, RoleID: role, Reason: content})
}

type pushHandler struct{}

func (pushHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	// 确认、批准时再查一次：配置改过、这个组不再是通知组就不发
	if !isNotifyRole(rt.Cfg, a.RoleID) {
		return policy.Request{}, errors.New("这个身份组不是通知身份组，不能推送")
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	// 不填 RoleID：这不是加减身份组，能力表里不用写 roles 白名单；能推哪些组由 notify_roles 管
	return policy.Request{Channels: chain, Reason: a.Reason}, nil
}

func (pushHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	return []string{
		fmt.Sprintf("在 <#%s> @ 通知身份组 <@&%s>（会提醒到领了这个组的每一个人）", a.ChannelID, a.RoleID),
		"内容：" + a.Reason,
	}
}

func pushEmbed(a *core.Action) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{Color: 0x3498DB, Title: "🔔 通知", Description: a.Reason,
		Fields: []*discordgo.MessageEmbedField{{Name: "发送人", Value: fmt.Sprintf("<@%s>", a.ActorID)}}}
}

func (pushHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if !isNotifyRole(rt.Cfg, a.RoleID) {
		return "", errors.New("这个身份组不是通知身份组，不能推送")
	}
	_, err := rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{
		Content: fmt.Sprintf("<@&%s>", a.RoleID),
		Embeds:  []*discordgo.MessageEmbed{pushEmbed(a)},
		// 只放行这一个组：内容里写了别的 @ 也不会提醒到人
		AllowedMentions: &discordgo.MessageAllowedMentions{Roles: []string{a.RoleID}},
	}, discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("没推送成功，看看 bot 在这个频道能不能发消息、嵌入链接：%w", err)
	}
	return "推送过了。", nil
}
