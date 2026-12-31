package botmsg

// /机器人消息 呼叫所有人（原 /呼叫所有人）：在当前频道 @everyone，附一张「📢 讨论呼叫」卡片（TPB 的 shared/commands/callEveryone）。
// TPB 里这条指令没有任何权限限制；这里走能力表的 call_everyone。

import (
	"context"
	"fmt"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	subCall   = "呼叫所有人"
	kindCall  = "call_everyone"
	optReason = "原因"

	callPermError = "❌ 呼叫失败，请检查机器人是否拥有“提及 @everyone、@here 和所有身份组”的权限。"
)

// callOption 是 /机器人消息 下的「呼叫所有人」子指令。
func callOption() *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{
		Type:        discordgo.ApplicationCommandOptionSubCommand,
		Name:        subCall,
		Description: "在当前频道呼叫所有人参与讨论（@everyone）",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionString, Name: optReason, Description: "讨论呼叫的原因", MaxLength: 1024},
		},
	}
}

func handleCall(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	// Discord 可能收下消息但不触发提及，所以先看 bot 在这个频道有没有这个权限
	if i.AppPermissions&discordgo.PermissionMentionEveryone == 0 {
		rt.ReplyEphemeral(i, callPermError)
		return
	}
	_, o := core.Options(i)
	rt.Propose(ctx, i, &core.Action{Kind: kindCall, Reason: o.String(optReason)})
}

type callHandler struct{}

func (callHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain, Reason: a.Reason}, nil
}

func (callHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	lines := []string{fmt.Sprintf("在 <#%s> @everyone 呼叫所有人参与讨论（会提醒到频道里的每一个人）", a.ChannelID)}
	if a.Reason != "" {
		lines = append(lines, "原因："+a.Reason)
	}
	return lines
}

func callEmbed(a *core.Action) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{Color: 0x3498DB, Title: "📢 讨论呼叫"}
	if a.Reason != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "原因", Value: a.Reason})
	}
	e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "发起人", Value: fmt.Sprintf("<@%s>", a.ActorID)})
	return e
}

func (callHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	_, err := rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{
		Content: "@everyone",
		Embeds:  []*discordgo.MessageEmbed{callEmbed(a)},
		AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{
			discordgo.AllowedMentionTypeEveryone, discordgo.AllowedMentionTypeUsers}},
	}, discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("呼叫失败，请检查机器人能否在当前频道发送消息和嵌入链接：%w", err)
	}
	return "已呼叫所有人。", nil
}
