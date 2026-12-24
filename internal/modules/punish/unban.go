package punish

// /解封 用户 理由：单独的解封指令（原来只能在 /查记录 查人后点「按 ID 解封」，不好找）。
//
//   - 用户可以直接粘贴 ID（已经被封、不在服务器里的人也行）。
//   - 和 /查记录 的「按 ID 解封」、记录上的「解封」走同一个流程（动作 unban）：
//     权限、确认方式、次数上限、公示、留痕区、跨服同步都一样。
//   - 不看有没有封禁记录，别的 bot 封的、手动封的也能解；这个人其实没被封时，执行那一步会报 Discord 的错。
//   - 谁能用：能力表里有 unban 的人（管理组）；可见范围见 cmdperm。

import (
	"context"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	cmdUnban       = "解封"
	optUnbanUser   = "用户"
	optUnbanReason = "理由"
)

func unbanCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        cmdUnban,
		Description: "解封一个人（不用先查记录；别的 bot 封的也行）",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionUser, Name: optUnbanUser, Description: "要解封的人（不在服务器里的人粘贴 ID）", Required: true},
			{Type: discordgo.ApplicationCommandOptionString, Name: optUnbanReason, Description: "解封理由，会写进公示", Required: true, MaxLength: 300},
		},
	}
}

func handleUnbanCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	if !rt.Policy.Can(core.SubjectOf(i.Member), "unban") {
		rt.ReplyEphemeral(i, "❌ 你不能解封，需要的话请找管理组。")
		return
	}
	_, o := core.Options(i)
	uid := o.ID(optUnbanUser)
	if uid == "" {
		rt.ReplyEphemeral(i, "❌ 请选要解封的人。")
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: "unban", Targets: []string{uid}, Reason: o.String(optUnbanReason)})
}
