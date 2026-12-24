// Package cmdperm 让每条指令只对「能力表里能用它的身份组」可见。
//
// Discord 只允许服务器管理员本人改指令的可见范围（bot token 没这个权力），
// 所以要服务器所有者授权一次（只授 applications.commands.permissions.update 这一项），
// bot 拿着这份授权，按能力表把每条指令设成：@everyone 看不到，能用的身份组和超管看得到。
// 没有对应动作的指令（比如回到顶部）保持全员可见。
//
// 只是「看不见」，真正挡人的仍然是 bot 的能力表。
package cmdperm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// 每条指令用到哪些动作。key 是「类型:名字」。不在表里的指令全员可见。
var commandActions = map[string][]string{
	// 两个右键「处罚」打开处罚面板：禁言、警告期、封禁（中层是 mid_*），
	// 加上违规类型里的 aff、四字。查记录、撤销、解除、四字恢复、aff 补录挪到 /查记录 和留痕区的按钮，不算进来；
	// 帖内禁言用右键「子区禁言/解除」。
	key(discordgo.UserApplicationCommand, "处罚"):           panelActions,
	key(discordgo.MessageApplicationCommand, "处罚这条消息的作者"): panelActions,
	key(discordgo.MessageApplicationCommand, "删除消息"):      {"delete_message", "delete_first_post"},
	key(discordgo.MessageApplicationCommand, "标注/取消标注"):   {"message_pin"},
	key(discordgo.UserApplicationCommand, "子区禁言/解除"):      {"thread_mute"},
	key(discordgo.ChatApplicationCommand, "帖子"): {"thread_lock", "thread_unlock", "thread_archive", "thread_pin", "thread_delete",
		"slowmode", "thread_rename", "thread_kick"},
	key(discordgo.ChatApplicationCommand, "自助管理"): {"thread_lock", "thread_delete", "slowmode", "thread_rename"},
	// /嵌入恢复：管理组（任何消息）和帖主（只限自己帖子的首楼）
	key(discordgo.ChatApplicationCommand, "嵌入恢复"): {"embed_restore"},
	// 管理用的指令都挂在 /管理 下面（见 bot/nest.go）：处罚、关门开门、锁帖解锁、批量身份组，
	// 加上搬进来的职务、领取面板、冲水、机器人消息、数据统计、投票、创作者审核、验证、中层配置、
	// 受控邀请管理、搬石公投配置和黑名单、bot 暂停恢复。
	// 不算 thread_lock / thread_unlock：帖主（已验证）有 own_thread 的 thread_lock，算进来所有人都会看到 /管理；
	// 能用 /管理 锁帖 的管理组本来就因为别的动作看得到。
	key(discordgo.ChatApplicationCommand, "管理"): manageActions,
	// /查记录：能查处罚记录的人（管理组、总管理、风纪委员、反商业化委员会）
	key(discordgo.ChatApplicationCommand, "查记录"): {"history"},
	// /解封：能解封的人（管理组）；和 /查记录 的「按 ID 解封」同一个动作
	key(discordgo.ChatApplicationCommand, "解封"): {"unban"},
	// /分服受控邀请 只剩成员用的「我的状态」
	key(discordgo.ChatApplicationCommand, "分服受控邀请"): {"invite_request"},
	// 频道总结（原 /总结频道内容、/总结预设、/讨论专用总结预设）
	key(discordgo.ChatApplicationCommand, "总结"): {"summary_run", "summary_admin", "summary_discussion", "summary_api"},
	// 搬石公投：只剩发起、冷却、归档查看（配置、黑名单搬进了 /管理）。右键「搬石公投」合并了 TPB 的三个右键。
	key(discordgo.ChatApplicationCommand, "搬石公投"):    {"selfmod_delete", "selfmod_mute", "selfmod_archive_view"},
	key(discordgo.MessageApplicationCommand, "搬石公投"): {"selfmod_delete", "selfmod_mute"},
	// /中层：按能力表的 mid_* 决定谁看得到（真正能不能用还要看数据库里的中层可用名单），
	// 加上有四字、aff 的人（/中层 处罚 打开的是同一个处罚面板，四字、aff 在违规类型里）。
	// 锁帖、解锁不算：帖主也有 thread_lock，算进来所有人都会看到 /中层；风纪委员本来就因为 mid_* 看得到。
	key(discordgo.ChatApplicationCommand, "中层"): {"mid_timeout", "mid_warn", "mid_untimeout",
		"fourword_punish", "aff_punish"},

	// /答疑组禁言：答疑组专用，单独一条指令（用法与 Odysseia-Main 的同名指令兼容），不挂在 /管理、/中层 下面。
	key(discordgo.ChatApplicationCommand, "答疑组禁言"): {"qa_timeout", "qa_warn"},
	// /答疑组永封目前不注册，要启用时把下面这行放回来。
	// key(discordgo.ChatApplicationCommand, "答疑组永封"): {"qa_ban"},

	// 下面这些平时搬进了 /管理；不加载 manage 模块的实例里它们照旧是单独的指令，按这里设可见范围。
	key(discordgo.ChatApplicationCommand, "职务"):    {"role_add", "role_remove"},
	key(discordgo.ChatApplicationCommand, "领取面板"):  {"role_panel", "role_rule_edit"},
	key(discordgo.ChatApplicationCommand, "冲水"):    {"purge"},
	key(discordgo.ChatApplicationCommand, "改频道名"):  {"channel_rename"}, // 单独一条：管理组、总管理、答疑协管（只限答疑区）
	key(discordgo.ChatApplicationCommand, "bot"):   {"bot_pause"},
	key(discordgo.ChatApplicationCommand, "创作者审核"): {"creator_entry"},
	key(discordgo.ChatApplicationCommand, "投票"):    {"vote_create", "notify_panel"},
	key(discordgo.ChatApplicationCommand, "机器人消息"): {"botmsg_send", "botmsg_send_ping", "botmsg_edit", "call_everyone", "notify_push"},
	// 右键消息「编辑机器人消息」：和 /管理 机器人消息 编辑 同一个功能，不搬进 /管理（右键菜单搬不了）
	key(discordgo.MessageApplicationCommand, "编辑机器人消息"): {"botmsg_edit"},
	key(discordgo.ChatApplicationCommand, "数据统计"):       {"stats_view"},
	key(discordgo.ChatApplicationCommand, "验证"):         {"verify_admin", "verify_query", "verify_reset"},
	key(discordgo.ChatApplicationCommand, "中层配置"):       {"mid_config"},
	// 子区清理（归档 bot 实例）：帖主自助用，和 /自助管理 同一批人能看到，再加上能「移出帖子」的管理
	key(discordgo.ChatApplicationCommand, "子区清理"): {"thread_lock", "thread_delete", "slowmode", "thread_rename", "thread_kick"},
	// 赛事：/赛事 留主办人用的（更新信息、更新标题、重新生成消息、比赛身份组）和审核员用的（审核、书单、
	// 绑定身份组），管理员的设置搬进了 /管理 赛事；
	// /查看赛事稿件 所有能投稿的人都能用（TPB 的 /view-submissions）。
	key(discordgo.ChatApplicationCommand, "赛事"):     {"contest_organize", "contest_review", "contest_admin"},
	key(discordgo.ChatApplicationCommand, "查看赛事稿件"): {"contest_submit"},
	// 论坛标题导出：单独一条指令，不挂 /管理（权限组也要用，但看不到 /管理）
	key(discordgo.ChatApplicationCommand, "论坛标题"): {"forum_title_export", "forum_title_edit"},
	// 分管身份组轮替：/分管轮替 给管理组、权限组、总管理；/呼唤蛙人 给能力表里有 frog_call 的组。
	// 招募面板的「申请担任」（rotation_apply）是按钮，不算在指令里。
	key(discordgo.ChatApplicationCommand, "分管轮替"): {"rotation_config", "rotation_run", "rotation_view"},
	key(discordgo.ChatApplicationCommand, "呼唤蛙人"): {"frog_call"},
	// 募选：/募选管理 给能查看、管理、改配置募选的人；/募选测试 只在测试模式注册
	key(discordgo.ChatApplicationCommand, "募选管理"): {"election_view", "election_manage", "election_config"},
	key(discordgo.ChatApplicationCommand, "募选测试"): {"election_test"},
	// 标题规范：有任一 titleguard_* 能力的人看得到（各子命令执行时再按能力细查）。
	key(discordgo.ChatApplicationCommand, "标题规范"): {"titleguard_review", "titleguard_override", "titleguard_dict", "titleguard_settings", "titleguard_alert"},
	// 工单：单独一条 /工单（/管理 已经快到 Discord 一条指令 4000 字的上限，放不下）。
	// 处理组用的召唤用户、转接是工单频道里管理面板的按钮，不算进来。
	key(discordgo.ChatApplicationCommand, "工单"): ticketActions,
	// 提案入口通行：/提案许可 给能力表里有 proposal_permit 的人（管理组）；成员填工单号用的是面板按钮，不算进来。
	key(discordgo.ChatApplicationCommand, "提案许可"): {"proposal_permit"},
	// 许愿区：/许愿区 只有发布入口面板；成员许愿、认领用的是按钮，不算进来。
	key(discordgo.ChatApplicationCommand, "许愿区"): {"wish_manage"},
	// 主服和分服身份组同步：对照、查人、修复。
	key(discordgo.ChatApplicationCommand, "身份组同步"): {"role_sync_view", "role_sync_fix"},
}

// ticketActions /工单 下面的命令用到的动作（都是管理员的）。
var ticketActions = []string{"ticket_panel", "ticket_config", "ticket_close", "ticket_delete", "ticket_summon_role"}

// manageActions 决定谁看得到 /管理：只算管理组、总管理才有的动作（/管理 只给管理看）。
// 中层也有的查记录、申请封禁、四字处罚、改频道名（答疑区）、帖主也有的锁帖都不算：中层用 /中层，帖主用 /自助管理。
// 管理组本来就因为这里的动作看得到，/管理 里那几项照样能用。
var manageActions = []string{
	"timeout", "warn", "untimeout", "ban", "unban", "revoke", "ban_batch",
	"invites_pause", "invites_resume", "role_bulk", "channel_grant", "forum_retag",
	"role_add", "role_remove", "role_panel", "role_rule_edit", "honor_manage", "purge",
	"botmsg_send", "botmsg_send_ping", "botmsg_edit", "call_everyone", "stats_view", "vote_create", "notify_panel",
	"creator_entry", "verify_admin", "verify_query", "verify_reset", "mid_config",
	"invite_view", "invite_toggle", "invite_entry", "invite_revoke", "invite_blacklist", "selfmod_config", "bot_pause",
	// 赛事系统设置（/管理 赛事 入口、轨道、名单、外部投稿、工具）。审核员的 contest_review 不算，他们用 /赛事 审核。
	"contest_admin",
}

// panelActions 处罚面板里能做的事（见上）。
var panelActions = []string{"timeout", "warn", "kick", "ban", "mid_timeout", "mid_warn", "fourword_punish", "aff_punish"}

func key(t discordgo.ApplicationCommandType, name string) string {
	if t == 0 {
		t = discordgo.ChatApplicationCommand
	}
	return fmt.Sprintf("%d:%s", t, name)
}

// Discord 每条指令最多 100 条权限设置。
const maxEntries = 100

// Plan 是一个服务器里每条指令该设成什么样。Public 的指令清空设置（全员可见）。
type Plan struct {
	CommandID string
	Name      string
	Public    bool
	Perms     []*discordgo.ApplicationCommandPermissions
	Note      string // 给日志看的说明
}

// Build 算出一个服务器里每条指令的可见范围。guildRoles 是这个服务器现有的身份组 ID，
// 用来去掉别的服务器的身份组。
func Build(cfg *config.Config, guildID string, guildRoles map[string]bool, cmds []*discordgo.ApplicationCommand) []Plan {
	var out []Plan
	for _, c := range cmds {
		actions, ok := commandActions[key(c.Type, c.Name)]
		if !ok {
			out = append(out, Plan{CommandID: c.ID, Name: c.Name, Public: true, Note: "不在列表里，全员可见"})
			continue
		}
		roles, users, everyone := audience(cfg, actions, guildID, guildRoles)
		if everyone {
			out = append(out, Plan{CommandID: c.ID, Name: c.Name, Public: true, Note: "能力表给了所有人"})
			continue
		}
		perms := []*discordgo.ApplicationCommandPermissions{
			{ID: guildID, Type: discordgo.ApplicationCommandPermissionTypeRole, Permission: false}, // @everyone 看不到
		}
		for _, r := range roles {
			perms = append(perms, &discordgo.ApplicationCommandPermissions{ID: r, Type: discordgo.ApplicationCommandPermissionTypeRole, Permission: true})
		}
		for _, u := range users {
			perms = append(perms, &discordgo.ApplicationCommandPermissions{ID: u, Type: discordgo.ApplicationCommandPermissionTypeUser, Permission: true})
		}
		if len(perms) > maxEntries {
			out = append(out, Plan{CommandID: c.ID, Name: c.Name, Public: true,
				Note: fmt.Sprintf("能用的身份组和人超过 %d 个，Discord 放不下，保持全员可见", maxEntries-1)})
			continue
		}
		out = append(out, Plan{CommandID: c.ID, Name: c.Name, Perms: perms,
			Note: fmt.Sprintf("%d 个身份组、%d 个人可见", len(roles), len(users))})
	}
	return out
}

// audience 能用这些动作中任意一个的身份组和用户（加上超管）。
func audience(cfg *config.Config, actions []string, guildID string, guildRoles map[string]bool) (roles, users []string, everyone bool) {
	add := func(list []string, v string) []string {
		if !slices.Contains(list, v) {
			list = append(list, v)
		}
		return list
	}
	for _, g := range cfg.Grants {
		has := false
		for _, a := range actions {
			if _, ok := g.Actions[a]; ok {
				has = true
				break
			}
		}
		if !has {
			continue
		}
		for _, r := range g.Roles {
			if r == guildID {
				return nil, nil, true
			}
			if guildRoles[r] {
				roles = add(roles, r)
			}
		}
		for _, u := range g.Users {
			users = add(users, u)
		}
	}
	for _, u := range cfg.SuperUsers {
		users = add(users, u)
	}
	sort.Strings(roles)
	sort.Strings(users)
	return roles, users, false
}

// Hash 用来判断和上次同步的是否一样，一样就不用再调 Discord。
func Hash(plans []Plan) string {
	b, _ := json.Marshal(plans)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
