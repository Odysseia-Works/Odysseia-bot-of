// Package system 是 bot 自己的管理命令：紧急暂停、恢复。
package system

import (
	"context"
	"fmt"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

type Module struct{ core.Base }

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "system" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	return []*discordgo.ApplicationCommand{{
		Name:                     "bot",
		Description:              "管理 bot 本身（只有超管能用）",
		DefaultMemberPermissions: core.Perm(discordgo.PermissionAdministrator),
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "暂停", Description: "紧急暂停：所有写操作停下，只留查询"},
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "恢复", Description: "解除暂停"},
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "状态", Description: "看 bot 现在是否暂停"},
		},
	}}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.ApplicationCommandData().Name != "bot" {
		return false
	}
	sub, _ := core.Options(i)
	uid := i.Member.User.ID
	if sub == "状态" {
		st := "正常运行"
		if rt.Paused(ctx) {
			st = "已暂停（只能查询）"
		}
		rt.ReplyEphemeral(i, "bot 现在："+st)
		return true
	}
	// 暂停和恢复只认配置里的超管，不看身份组，防止身份组被人改了以后绕过。
	if !rt.Cfg.IsSuper(uid) {
		rt.ReplyEphemeral(i, "❌ 只有超管能用。")
		_ = rt.Store.Log(ctx, "", uid, "denied", "bot "+sub)
		return true
	}
	v := "0"
	if sub == "暂停" {
		v = "1"
	}
	if err := rt.Store.Set(ctx, "paused", v); err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return true
	}
	_ = rt.Store.Log(ctx, "", uid, "bot_"+sub, nil)
	rt.Audit(i.GuildID, fmt.Sprintf("⚠️ <@%s> 把 bot %s了", uid, sub))
	rt.ReplyEphemeral(i, "已"+sub+"。")
	return true
}

var _ = policy.Direct
