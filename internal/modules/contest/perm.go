package contest

// 权限与 TPB 的 contestPermissions.js 对应，套进本 bot 的能力表：
//
//	管理员（TPB checkAdminPermission）     能力表里的 contest_admin（加上超管）
//	审核员（checkContestReviewPermission） 管理员，或能力表里的 contest_review，或有数据库里「审核员身份组」之一
//	                                     （TPB 的 /赛事-设置赛事审核员身份组 改的就是这份名单，导入时带过来）
//	赛事管理（checkContestManagePermission）管理员，或这个赛事的申请人（主办人）
//	参赛身份组管理（checkContestRoleManagePermission）管理员、申请人、审核员
//	申请办赛（checkContestApplicationPermission）数据库里的「申请前置身份组」（空＝不限），管理员也要有
//
// 主办人、投稿人、申请人还要过能力表的上限（contest_organize、contest_submit、contest_apply，配置里给「已验证」），
// 这样暂停开关、频道范围这些统一的限制也管得到。bot 暂停时除超管外都不能做写操作。

import (
	"context"
	"slices"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	kindSubmit   = "contest_submit"
	kindApply    = "contest_apply"
	kindOrganize = "contest_organize"
	kindReview   = "contest_review"
	kindAdmin    = "contest_admin"
)

// 没有权限时的提示
const (
	msgPermDenied        = "❌ 您没有权限执行此操作。"
	msgAdminDenied       = "❌ **权限不足**\n\n只有管理员才能使用此命令。"
	msgReviewDenied      = "❌ **权限不足**\n\n您没有权限审核赛事申请。只有管理员和赛事审核员可以进行审核操作。"
	msgRoleBindDenied    = "❌ **权限不足**\n\n您没有权限绑定赛事身份组。只有管理员和赛事审核员可以进行绑定操作。"
	msgRoleManageDenied  = "❌ **权限不足**\n\n您没有权限管理比赛身份组。只有赛事申请人、审核员和管理员可以管理赛事。"
	msgManageDenied      = "❌ **权限不足**\n\n您没有权限管理此赛事频道。只有赛事申请人和管理员可以管理赛事。"
	msgNotContestChannel = "❌ 此指令只能在赛事频道中使用。"
)

// subject 点按钮、用指令的人现在的身份组（交互里带的就是实时的）。
func subject(i *discordgo.InteractionCreate) policy.Subject {
	if i.Member == nil {
		return policy.Subject{UserID: userID(i)}
	}
	return core.SubjectOf(i.Member)
}

// can 能力表上限 + 暂停开关。返回不能用的原因。
func can(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, kind string) (bool, string) {
	actor := subject(i)
	if rt.Cfg.IsSuper(actor.UserID) {
		return true, ""
	}
	if rt.Paused(ctx) {
		return false, "bot 已被暂停，现在不能做写操作"
	}
	chain, _, _ := rt.ChannelChain(ctx, i.ChannelID)
	d := rt.Policy.Check(policy.Request{Action: kind, Actor: actor, Channels: chain})
	return d.Allowed, d.Reason
}

// isAdmin TPB 的「管理员」。
func isAdmin(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	ok, _ := can(ctx, rt, i, kindAdmin)
	return ok
}

// reviewerByRoles 有没有数据库里的审核员身份组（纯函数，便于测试）。
func reviewerByRoles(roles []string, st *Settings) bool {
	if st == nil {
		return false
	}
	for _, r := range st.ReviewerRoles {
		if slices.Contains(roles, r) {
			return true
		}
	}
	return false
}

// isReviewer TPB 的「审核员」：管理员、能力表的 contest_review、数据库里的审核员身份组。
func isReviewer(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, st *Settings) bool {
	if isAdmin(ctx, rt, i) {
		return true
	}
	if ok, _ := can(ctx, rt, i, kindReview); ok {
		return true
	}
	if rt.Paused(ctx) {
		return false
	}
	return reviewerByRoles(subject(i).RoleIDs, st)
}

// isOrganizer 是这个赛事的主办人（申请人），并且过了能力表上限。
func isOrganizer(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, c *Channel) bool {
	if c == nil || c.ApplicantID != userID(i) {
		return false
	}
	ok, _ := can(ctx, rt, i, kindOrganize)
	return ok
}

// canManageContest TPB checkContestManagePermission：管理员或申请人。
func canManageContest(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, c *Channel) bool {
	return isOrganizer(ctx, rt, i, c) || isAdmin(ctx, rt, i)
}

// canManageRole TPB checkContestRoleManagePermission：管理员、申请人、审核员。
func canManageRole(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, c *Channel, st *Settings) bool {
	return isOrganizer(ctx, rt, i, c) || isReviewer(ctx, rt, i, st)
}

// applyAllowed TPB checkContestApplicationPermission：没设前置身份组＝都能申请；设了就要有其中之一（管理员也一样）。
func applyAllowed(roles []string, st *Settings) bool {
	if st == nil {
		return false
	}
	if len(st.ApplicationPermissionRoles) == 0 {
		return true
	}
	for _, r := range st.ApplicationPermissionRoles {
		if r == "" {
			return false
		}
		if slices.Contains(roles, r) {
			return true
		}
	}
	return false
}

// applyDeniedMessage TPB getApplicationPermissionDeniedMessage。
func applyDeniedMessage(roles []string) string {
	msg := "❌ **权限不足**\n\n您没有权限申请举办赛事。"
	var lines []string
	for _, r := range roles {
		if r != "" {
			lines = append(lines, "• <@&"+r+">（ID：`"+r+"`）")
		}
	}
	if len(lines) > 0 {
		msg += "\n\n**需要持有以下前置身份组之一：**\n" + joinLines(lines)
	}
	return msg + "\n\n管理员申请同样需要前置身份组。请联系服务器管理员检查申请资格；若身份组已删除或无法显示，请重新设置或清除前置身份组限制。"
}
