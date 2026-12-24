package manage

// /管理 身份组 荣誉名单：admin 维护荣誉身份组名单。
// 荣誉组：成员不能自己退出；职务指令、批量身份组、领取规则设置只有 admin（能力表 honor_manage）能动它；
// 正常申请、投票通过照常发。名单存在 kv 表里，没改过就是配置文件的 honor_roles。

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	honorList   = "list"
	honorAdd    = "add"
	honorRemove = "remove"

	honorUserList    = "user"
	honorUserRevoke  = "user_revoke"
	honorUserRestore = "user_restore"

	honorKeep   = "keep"   // 批量移除荣誉组时保留资格（默认）
	honorRevoke = "revoke" // 批量移除荣誉组时撤销资格
)

func honorSub() *discordgo.ApplicationCommandOption {
	return sub("荣誉名单", "查看或修改荣誉身份组名单",
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "操作", Description: "默认查看",
			Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "查看", Value: honorList}, {Name: "加入名单", Value: honorAdd}, {Name: "移出名单", Value: honorRemove},
				{Name: "查某人的荣誉记录", Value: honorUserList}, {Name: "撤销某人的资格", Value: honorUserRevoke}, {Name: "恢复某人的资格", Value: honorUserRestore}}},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: "身份组", Description: "加入或移出名单、撤销或恢复资格的身份组"},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: "用户", Description: "查记录、撤销或恢复资格的成员"})
}

func honorListText(ids []string) string {
	if len(ids) == 0 {
		return "（没有）"
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = "<@&" + id + ">"
	}
	return strings.Join(parts, "、")
}

// changeHonor 改名单（纯函数，方便测试）。返回新名单和给人看的结果；没变化时 changed 为 false。
func changeHonor(cur []string, op, roleID string) (next []string, changed bool, msg string) {
	next = slices.Clone(cur)
	switch op {
	case honorAdd:
		if slices.Contains(cur, roleID) {
			return next, false, "<@&" + roleID + "> 已经在荣誉名单里。"
		}
		return append(next, roleID), true, "已把 <@&" + roleID + "> 加入荣誉名单。"
	case honorRemove:
		if !slices.Contains(cur, roleID) {
			return next, false, "<@&" + roleID + "> 不在荣誉名单里。"
		}
		return slices.DeleteFunc(next, func(s string) bool { return s == roleID }), true, "已把 <@&" + roleID + "> 移出荣誉名单。"
	}
	return next, false, "未知操作。"
}

func onHonor(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, op, roleID, userID string) {
	cur := rt.HonorRoles(ctx)
	switch op {
	case honorUserList, honorUserRevoke, honorUserRestore:
		onHonorUser(ctx, rt, i, op, roleID, userID)
		return
	}
	if op == "" || op == honorList {
		rt.ReplyEphemeral(i, "🏅 荣誉身份组："+honorListText(cur)+
			"\n\n荣誉组成员不能自己退出；职务指令、批量身份组、领取规则设置只有 admin 能动它；正常申请、投票通过照常发。")
		return
	}
	actor := core.SubjectOf(i.Member)
	if !rt.HonorAdmin(actor) {
		rt.ReplyEphemeral(i, "❌ 只有 admin 能修改荣誉身份组名单。")
		return
	}
	if roleID == "" {
		rt.ReplyEphemeral(i, "❌ 要选一个身份组。")
		return
	}
	if roleID == i.GuildID {
		rt.ReplyEphemeral(i, "❌ @everyone 不能加入荣誉名单。")
		return
	}
	next, changed, msg := changeHonor(cur, op, roleID)
	if !changed {
		rt.ReplyEphemeral(i, "ℹ️ "+msg)
		return
	}
	if err := rt.SetHonorRoles(ctx, next); err != nil {
		rt.ReplyEphemeral(i, "❌ 保存失败："+err.Error())
		return
	}
	rt.Audit(i.GuildID, fmt.Sprintf("🏅 <@%s> %s 现在的荣誉名单：%s", actor.UserID, msg, honorListText(next)))
	rt.ReplyEphemeral(i, "✅ "+msg+"\n现在的荣誉名单："+honorListText(next))
}

// onHonorUser 查、撤销、恢复某个人的荣誉资格（永久记录）。查谁都行，撤销和恢复只有 admin。
func onHonorUser(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, op, roleID, userID string) {
	if userID == "" {
		rt.ReplyEphemeral(i, "❌ 要选一个成员。")
		return
	}
	if op == honorUserList {
		list, err := rt.Store.UserHonors(ctx, i.GuildID, userID)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ 查记录失败："+err.Error())
			return
		}
		if len(list) == 0 {
			rt.ReplyEphemeral(i, "ℹ️ <@"+userID+"> 没有荣誉记录。")
			return
		}
		var b strings.Builder
		for _, r := range list {
			b.WriteString(fmt.Sprintf("• <@&%s>：第一次 <t:%d:D>", r.RoleID, r.FirstAt.Unix()))
			if r.Revoked() {
				b.WriteString(fmt.Sprintf("，**资格已撤销**（<@%s>，<t:%d:D>）", r.RevokedBy, r.RevokedAt.Unix()))
			}
			b.WriteString("\n")
		}
		rt.ReplyEphemeral(i, "🏅 <@"+userID+"> 的荣誉记录：\n"+b.String())
		return
	}
	actor := core.SubjectOf(i.Member)
	if !rt.HonorAdmin(actor) {
		rt.ReplyEphemeral(i, "❌ 只有 admin 能撤销或恢复荣誉资格。")
		return
	}
	if roleID == "" || !rt.IsHonor(ctx, roleID) {
		rt.ReplyEphemeral(i, "❌ 要选一个荣誉身份组。")
		return
	}
	revoke := op == honorUserRevoke
	if err := rt.Store.SetHonorRevoked(ctx, i.GuildID, userID, roleID, revoke, actor.UserID, time.Now()); err != nil {
		rt.ReplyEphemeral(i, "❌ 保存失败："+err.Error())
		return
	}
	msg := fmt.Sprintf("已恢复 <@%s> 的 <@&%s> 资格，之后本人能在荣誉面板找回。", userID, roleID)
	if revoke {
		msg = fmt.Sprintf("已撤销 <@%s> 的 <@&%s> 资格，之后不能在荣誉面板找回（身份组本身没有摘，要摘请用批量身份组）。", userID, roleID)
	}
	rt.Audit(i.GuildID, fmt.Sprintf("🏅 <@%s> %s", actor.UserID, msg))
	rt.ReplyEphemeral(i, "✅ "+msg)
}
