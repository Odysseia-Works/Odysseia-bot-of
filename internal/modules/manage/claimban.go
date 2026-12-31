package manage

// /管理 身份组 禁止领取：不让某个人再领取某个荣誉身份组（申请和「找回我的荣誉」都拦），要写原因，能解除。
// 只管以后能不能领，不动现在身上的身份组；管理手动发组不受影响。和荣誉名单一样只有 admin 能用。

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	claimBanSet  = "b"
	claimBanLift = "l"
	claimBanList = "q"

	claimBanReasonMax = 200
	claimBanTextMax   = 1800 // 查看时一条消息最多写多少字
)

func claimBanSub() *discordgo.ApplicationCommandOption {
	return sub("禁止领取", "不让某人再领某个荣誉组",
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "操作", Description: "操作", Required: true,
			Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "禁止", Value: claimBanSet}, {Name: "解除", Value: claimBanLift}, {Name: "查看", Value: claimBanList}}},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: "用户", Description: "成员"},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: "身份组", Description: "荣誉组"},
		strOpt("原因", "禁止时必填", false, claimBanReasonMax))
}

func claimBanListText(list []store.ClaimBan) string {
	if len(list) == 0 {
		return "ℹ️ 没有符合的禁止领取记录。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "🚫 禁止领取，共 %d 条：", len(list))
	for n, x := range list {
		line := fmt.Sprintf("\n• <@%s> · <@&%s> · <@%s> 于 <t:%d:D> · 原因：%s", x.UserID, x.RoleID, x.By, x.At.Unix(), x.Reason)
		if utf8.RuneCountInString(b.String())+utf8.RuneCountInString(line) > claimBanTextMax {
			fmt.Fprintf(&b, "\n……还有 %d 条，选用户或身份组可以缩小范围", len(list)-n)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

func onClaimBan(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, op, roleID, userID, reason string) {
	actor := core.SubjectOf(i.Member)
	if !rt.HonorAdmin(actor) {
		rt.ReplyEphemeral(i, "❌ 只有 admin 能禁止或解除领取荣誉身份组。")
		return
	}
	rt.ReplyEphemeral(i, claimBan(ctx, rt, i.GuildID, actor.UserID, op, roleID, userID, reason))
}

// claimBan 做实际的事，返回给操作人看的话。权限由调用方先查。
func claimBan(ctx context.Context, rt *core.Runtime, guildID, by, op, roleID, userID, reason string) string {
	if op == claimBanList {
		list, err := rt.Store.ClaimBans(ctx, guildID, userID, roleID)
		if err != nil {
			return "❌ 查记录失败：" + err.Error()
		}
		return claimBanListText(list)
	}
	if userID == "" || roleID == "" {
		return "❌ 要选用户和身份组。"
	}
	event, msg := "", ""
	switch op {
	case claimBanSet:
		if !rt.IsHonor(ctx, roleID) {
			return "❌ 只能选荣誉身份组：" + honorListText(rt.HonorRoles(ctx))
		}
		// 原因写成一行，免得记录里换行错位
		if reason = strings.Join(strings.Fields(reason), " "); reason == "" {
			return "❌ 要写原因。"
		}
		if err := rt.Store.SetClaimBan(ctx, store.ClaimBan{GuildID: guildID, UserID: userID, RoleID: roleID, Reason: reason, By: by, At: time.Now()}); err != nil {
			return "❌ 保存失败：" + err.Error()
		}
		event, msg = "claim_ban", fmt.Sprintf("已禁止 <@%s> 再领取 <@&%s>，申请和找回都不行。原因：%s", userID, roleID, reason)
	case claimBanLift:
		ok, err := rt.Store.LiftClaimBan(ctx, guildID, userID, roleID)
		if err != nil {
			return "❌ 保存失败：" + err.Error()
		}
		if !ok {
			return fmt.Sprintf("ℹ️ <@%s> 没有被禁止领取 <@&%s>。", userID, roleID)
		}
		event, msg = "claim_ban_lift", fmt.Sprintf("已解除 <@%s> 领取 <@&%s> 的禁止", userID, roleID)
		if reason = strings.Join(strings.Fields(reason), " "); reason != "" {
			msg += "。原因：" + reason
		}
	default:
		return "❌ 未知操作。"
	}
	if err := rt.Store.Log(ctx, "", by, event, map[string]any{"guild_id": guildID, "user_id": userID, "role_id": roleID, "reason": reason}); err != nil {
		rt.Log.Warn("记禁止领取日志失败", "err", err)
	}
	rt.Audit(guildID, fmt.Sprintf("🏅 <@%s> %s", by, msg))
	if op == claimBanSet {
		msg += "\n这条指令不会摘掉TA现在身上的身份组，要摘请另外操作。"
	}
	return "✅ " + msg
}
