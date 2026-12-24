package roles

// 和 TPB 留在频道里的消息兼容：本 bot 用同一个 Discord 应用账号时，TPB 发过的消息上的按钮点了会发到这里。
//
//	sr2_apply_button / self_role_apply_button        旧申请面板的按钮 → 打开申请下拉
//	self_role_approve_<身份组>_<申请人>               旧投票面板「✅ 支持」
//	self_role_reject_<身份组>_<申请人>                旧投票面板「❌ 反对」
//	self_role_reason_reject_<身份组>_<申请人>         旧投票面板「📝 反对并说明」
//	self_role_reason_reject_modal_<身份组>_<申请人>_<投票面板消息>  切换时还开着的 TPB 反对理由表单
//	open_review_form                                  创作者审核入口「🔍 提交审核」→ 弹统一申请表单（作品链接）
//	review_submission                                 切换时还开着的 TPB 创作者审核表单（post_link）
//
// 创作者审核入口按钮、表单都按「带作品条件的那个组」（见 CreatorRule）走统一申请流程。
//
// 旧面板能申请哪些组、旧投票对应哪份申请，靠离线导入（tools/tpbimport-selfrole）写进数据库的记录找回。
// 没导入过的旧申请面板，当作能申请全部配了 role_apply 的组（TPB 对没登记的面板也是这样）。

import (
	"context"
	"slices"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	tpbApplyNew    = "sr2_apply_button"
	tpbApplyOld    = "self_role_apply_button"
	tpbVoteYes     = "self_role_approve_"
	tpbVoteNo      = "self_role_reject_"
	tpbVoteReason  = "self_role_reason_reject_"
	tpbVoteModal   = "self_role_reason_reject_modal_" // TPB 弹出的表单，切换时还开着的话提交会落到这里
	tpbModalField  = "reject_reason"                  // TPB 反对理由表单里输入框的 ID
	tpbCreatorForm = "review_submission"              // TPB 创作者审核表单
	tpbCreatorLink = "post_link"                      // TPB 创作者审核表单里链接输入框的 ID

	// legacyPanelNotice TPB 最早那版面板（self_role_apply_button）点开时的提示
	legacyPanelNotice = "ℹ️ 这块申请面板是旧版的，可以找管理员换成新的。\n\n"

	// allRolesMark 面板登记成这个，表示能申请全部配了 role_apply 的组（TPB 没限定范围的面板）。
	allRolesMark = "*"
)

func isTPBID(id string) bool {
	return id == tpbApplyNew || id == tpbApplyOld || id == CreatorEntryButton || id == tpbCreatorForm ||
		strings.HasPrefix(id, tpbVoteYes) || strings.HasPrefix(id, tpbVoteNo) || strings.HasPrefix(id, tpbVoteReason)
}

// parseTPBVote 拆 TPB 投票按钮（和反对理由表单）的 custom_id。kind 是 yes / no / reason / modal；
// 不是投票按钮返回 ok=false。
func parseTPBVote(id string) (kind, roleID, applicantID string, ok bool) {
	var rest string
	switch {
	case strings.HasPrefix(id, tpbVoteModal):
		// 表单 ID 最后还带着投票面板的消息 ID，用不上（按申请人和身份组找申请）
		parts := strings.Split(strings.TrimPrefix(id, tpbVoteModal), "_")
		if len(parts) != 3 || !isID(parts[0]) || !isID(parts[1]) || !isID(parts[2]) {
			return "", "", "", false
		}
		return "modal", parts[0], parts[1], true
	case strings.HasPrefix(id, tpbVoteReason):
		kind, rest = "reason", strings.TrimPrefix(id, tpbVoteReason)
	case strings.HasPrefix(id, tpbVoteYes):
		kind, rest = "yes", strings.TrimPrefix(id, tpbVoteYes)
	case strings.HasPrefix(id, tpbVoteNo):
		kind, rest = "no", strings.TrimPrefix(id, tpbVoteNo)
	default:
		return "", "", "", false
	}
	parts := strings.Split(rest, "_")
	if len(parts) != 2 || !isID(parts[0]) || !isID(parts[1]) {
		return "", "", "", false
	}
	return kind, parts[0], parts[1], true
}

func isID(s string) bool {
	if len(s) < 15 || len(s) > 22 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func handleTPB(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	if id == tpbApplyNew || id == tpbApplyOld {
		openApply(ctx, rt, i, true)
		return
	}
	if id == CreatorEntryButton || id == tpbCreatorForm {
		creatorEntry(ctx, rt, i, id == tpbCreatorForm)
		return
	}
	kind, roleID, applicantID, ok := parseTPBVote(id)
	if ok && (kind == "modal") != (i.Type == discordgo.InteractionModalSubmit) {
		ok = false
	}
	if !ok {
		respond(rt, i, "❌ 无法解析投票信息，请重试。", nil)
		return
	}
	// 旧投票面板对应的申请：同一人同一组只会有一份进行中的
	var appID string
	list, err := rt.Store.PendingApplications(ctx, i.GuildID, applicantID)
	if err != nil {
		rt.Log.Warn("查进行中的申请失败", "err", err)
	}
	for _, a := range list {
		if a.RoleID == roleID {
			appID = a.ID
		}
	}
	if appID == "" {
		respond(rt, i, "❌ 此申请已结束或已失效，无法继续投票。", nil)
		return
	}
	switch kind {
	case "yes":
		vote(ctx, rt, i, appID, store.VoteYes, "")
	case "no":
		vote(ctx, rt, i, appID, store.VoteNo, "")
	case "reason":
		showRejectForm(ctx, rt, i, appID)
	case "modal":
		vote(ctx, rt, i, appID, store.VoteNo, modalValue(i, tpbModalField))
	}
}

// postReview 把投票面板发到审核频道。审核频道是论坛时（TPB 支持这样配），开一个帖子，首楼就是投票面板。
func postReview(ctx context.Context, rt *core.Runtime, channelID, threadName string, send *discordgo.MessageSend) (*discordgo.Message, error) {
	if ch, err := rt.Channel(ctx, channelID); err == nil && ch != nil && ch.Type == discordgo.ChannelTypeGuildForum {
		th, err := rt.S.ForumThreadStartComplex(channelID, &discordgo.ThreadStart{Name: truncate(threadName, 100), AutoArchiveDuration: 10080}, send, discordgo.WithContext(ctx))
		if err != nil {
			return nil, err
		}
		// 论坛帖子首楼的消息 ID 和帖子 ID 相同
		return &discordgo.Message{ID: th.ID, ChannelID: th.ID}, nil
	}
	return rt.S.ChannelMessageSendComplex(channelID, send, discordgo.WithContext(ctx))
}

// creatorEntry 创作者审核入口：按钮弹统一申请表单；TPB 留下的表单直接按统一流程提交。
func creatorEntry(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, submitted bool) {
	roleID, rule, ok := CreatorRule(rt)
	if !ok {
		respond(rt, i, "找不到审核设置。请联系管理员设置审核入口。", nil)
		return
	}
	if submitted {
		if i.Type != discordgo.InteractionModalSubmit {
			respond(rt, i, "❌ 无法解析提交内容，请重新点「提交审核」。", nil)
			return
		}
		submitApply(ctx, rt, i, roleID, rule, "", modalValue(i, tpbCreatorLink))
		return
	}
	if slices.Contains(i.Member.Roles, roleID) {
		respond(rt, i, "❌ 您已经拥有 <@&"+roleID+"> 身份组了。", nil)
		return
	}
	openForm(rt, i, roleID, rule)
}
