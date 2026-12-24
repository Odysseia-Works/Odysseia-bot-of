package ticket

// 权限：bot 自己在某个频道有哪些权限（自检用）、工单频道的权限覆盖怎么写、谁能做哪种工单操作。都是纯函数。

import (
	"slices"

	"github.com/bwmarrin/discordgo"
)

// permPin 「标注消息」（2025-08 从管理消息里拆出来的独立权限，discordgo v0.29 还没有这个常量）。
const permPin int64 = 1 << 51

const (
	// memberPerms 投诉人、处理组、被召唤的人在工单里的权限。
	memberPerms int64 = discordgo.PermissionViewChannel | discordgo.PermissionSendMessages |
		discordgo.PermissionReadMessageHistory | discordgo.PermissionAttachFiles
	// everyoneDeny @everyone 看不到工单。
	everyoneDeny int64 = discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionReadMessageHistory
	// botPerms bot 自己在工单里要的权限。
	botPerms = memberPerms | discordgo.PermissionManageChannels | permPin
	// criticalPerms bot 在工单分类里缺了就没法建工单的权限；别的（标注消息、管理权限）缺了只是少一点功能。
	criticalPerms = memberPerms | discordgo.PermissionManageChannels
	// counterPerms 在归档频道里记编号要的权限；archivePerms 发归档文件要的权限。
	counterPerms int64 = discordgo.PermissionViewChannel | discordgo.PermissionReadMessageHistory | discordgo.PermissionSendMessages
	archivePerms int64 = discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionAttachFiles
)

var permNames = []struct {
	bit  int64
	name string
}{
	{discordgo.PermissionViewChannel, "查看频道"},
	{discordgo.PermissionSendMessages, "发送消息"},
	{discordgo.PermissionReadMessageHistory, "读取消息历史"},
	{discordgo.PermissionAttachFiles, "附加文件"},
	{discordgo.PermissionEmbedLinks, "嵌入链接"},
	{discordgo.PermissionManageChannels, "管理频道"},
	{discordgo.PermissionManageRoles, "管理权限"},
	{permPin, "标注消息"},
}

// missingNames have 里缺了 need 的哪几项（中文名，和 Discord 设置页里的叫法一致）。
func missingNames(have, need int64) []string {
	var out []string
	for _, p := range permNames {
		if need&p.bit != 0 && have&p.bit == 0 {
			out = append(out, p.name)
		}
	}
	return out
}

// effectivePerms 算一个成员在频道里的实际权限：身份组权限 → @everyone 的覆盖 → 身份组覆盖 → 成员覆盖。
// 服主和有「管理员」权限的什么都能做。overwrites 是频道（帖子用它上级频道）的权限覆盖。
func effectivePerms(guildID, ownerID, userID string, roles []*discordgo.Role, memberRoles []string, overwrites []*discordgo.PermissionOverwrite) int64 {
	if userID == ownerID && ownerID != "" {
		return discordgo.PermissionAll | permPin
	}
	var perms int64
	for _, r := range roles {
		if r.ID == guildID || slices.Contains(memberRoles, r.ID) {
			perms |= r.Permissions
		}
	}
	if perms&discordgo.PermissionAdministrator != 0 {
		return discordgo.PermissionAll | permPin
	}
	for _, ow := range overwrites {
		if ow.Type == discordgo.PermissionOverwriteTypeRole && ow.ID == guildID {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	var allow, deny int64
	for _, ow := range overwrites {
		if ow.Type == discordgo.PermissionOverwriteTypeRole && ow.ID != guildID && slices.Contains(memberRoles, ow.ID) {
			allow |= ow.Allow
			deny |= ow.Deny
		}
	}
	perms = perms&^deny | allow
	for _, ow := range overwrites {
		if ow.Type == discordgo.PermissionOverwriteTypeMember && ow.ID == userID {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	return perms
}

// ticketOverwrites 新工单频道的权限覆盖：@everyone 看不到；bot、投诉人、处理组能看能发；
// pinRoles 里的处理组另外能标注消息。botHas 是 bot 在工单分类里实际有的权限：
// Discord 不让 bot 在覆盖里写它自己没有的权限（整个请求会被拒），所以没有的那几项不写。
func ticketOverwrites(guildID, botID, complainantID string, targetRoles, pinRoles []string, botHas int64) []*discordgo.PermissionOverwrite {
	out := []*discordgo.PermissionOverwrite{
		{ID: guildID, Type: discordgo.PermissionOverwriteTypeRole, Deny: everyoneDeny & botHas},
		{ID: botID, Type: discordgo.PermissionOverwriteTypeMember, Allow: botPerms & botHas},
	}
	if complainantID != "" && complainantID != botID {
		out = append(out, &discordgo.PermissionOverwrite{ID: complainantID, Type: discordgo.PermissionOverwriteTypeMember, Allow: memberPerms & botHas})
	}
	for _, r := range targetRoles {
		if r == guildID {
			continue // 处理组不能是 @everyone
		}
		allow := memberPerms
		if slices.Contains(pinRoles, r) {
			allow |= permPin
		}
		out = append(out, &discordgo.PermissionOverwrite{ID: r, Type: discordgo.PermissionOverwriteTypeRole, Allow: allow & botHas})
	}
	return out
}

// roleChange 转接时一个身份组的覆盖要怎么改。
type roleChange struct {
	RoleID string
	Remove bool  // 整条去掉
	Allow  int64 // 不去掉时：改成允许这些
}

// transferChanges 转接类型时处理组权限的差量：旧组有新组没有的去掉，新组有旧组没有的加上，
// 两边都有但标注权不一样的改标注权。
func transferChanges(oldRoles, newRoles, oldPin, newPin []string, botHas int64) []roleChange {
	var out []roleChange
	for _, r := range oldRoles {
		if !slices.Contains(newRoles, r) {
			out = append(out, roleChange{RoleID: r, Remove: true})
		}
	}
	for _, r := range newRoles {
		allow := memberPerms
		if slices.Contains(newPin, r) {
			allow |= permPin
		}
		if slices.Contains(oldRoles, r) && slices.Contains(oldPin, r) == slices.Contains(newPin, r) {
			continue
		}
		out = append(out, roleChange{RoleID: r, Allow: allow & botHas})
	}
	return out
}

// 工单里的操作。谁能做（权限矩阵）：
//
//	操作            处理组（自己的工单里）  管理员
//	召唤用户、转接          ✅               ✅
//	召唤身份组              ❌               ✅
//	关闭、归档、删除频道     ❌               ✅
//	重发管理面板、命令       ❌               ✅
//
// 「管理员」＝能力表里有 ticket_close 的人；处理组还要能力表里有对应动作（ticket_summon_user、ticket_transfer）。
const (
	opSummonUser = "summon_user"
	opTransfer   = "transfer"
	opSummonRole = "summon_role"
	opClose      = "close"
	opDelete     = "delete"
	opRepanel    = "repanel"
)

// opAllowed 管理员什么都能做；处理组只能召唤用户、转接。
func opAllowed(op string, admin, handler bool) bool {
	if admin {
		return true
	}
	switch op {
	case opSummonUser, opTransfer:
		return handler
	}
	return false
}

// isHandler 这个人是不是当前工单处理组的（有处理组里任意一个身份组）。
func isHandler(memberRoles, handlerRoles []string) bool {
	for _, r := range memberRoles {
		if slices.Contains(handlerRoles, r) {
			return true
		}
	}
	return false
}

// canSubmit 能不能在入口看到并提交这个类型：没限制＝都能；限制了就要有其中一个身份组。
func canSubmit(submitterRoles, memberRoles []string) bool {
	if len(submitterRoles) == 0 {
		return true
	}
	return isHandler(memberRoles, submitterRoles)
}
