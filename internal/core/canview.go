package core

import "github.com/bwmarrin/discordgo"

// CanView 按 Discord 的规则算一个成员看不看得到频道（帖子传它的上级频道）。
// 身份组必须是实时的。服务器所有者和管理员都看得到。
func CanView(g *discordgo.Guild, ch *discordgo.Channel, userID string, roles []string) bool {
	return ChannelPerms(g, ch, userID, roles)&discordgo.PermissionViewChannel != 0
}

// ChannelPerms 按 Discord 的规则算一个成员在频道里的权限（帖子传它的上级频道）。服务器所有者和管理员什么都有。
func ChannelPerms(g *discordgo.Guild, ch *discordgo.Channel, userID string, roles []string) int64 {
	if userID == g.OwnerID {
		return -1
	}
	has := func(id string) bool {
		for _, r := range roles {
			if r == id {
				return true
			}
		}
		return false
	}
	var perms int64
	for _, r := range g.Roles {
		if r.ID == g.ID || has(r.ID) {
			perms |= r.Permissions
		}
	}
	if perms&discordgo.PermissionAdministrator != 0 {
		return -1
	}
	var allow, deny int64
	for _, ow := range ch.PermissionOverwrites {
		if ow.Type == discordgo.PermissionOverwriteTypeRole && ow.ID == g.ID {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	for _, ow := range ch.PermissionOverwrites {
		if ow.Type == discordgo.PermissionOverwriteTypeRole && ow.ID != g.ID && has(ow.ID) {
			deny |= ow.Deny
			allow |= ow.Allow
		}
	}
	perms = perms&^deny | allow
	for _, ow := range ch.PermissionOverwrites {
		if ow.Type == discordgo.PermissionOverwriteTypeMember && ow.ID == userID {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	return perms
}
