// Package modules 汇总所有功能模块。新模块在这里加一行。
package modules

import (
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/archive"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/autodelete"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/backtop"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/botmsg"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/contest"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/creator"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/election"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/forumtitle"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/invite"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/invitelog"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/issuesync"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/manage"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/midtier"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/proposalgate"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/punish"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/roles"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/rolesync"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/rotation"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/selfmod"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/stats"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/summary"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/system"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/threadclean"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/threads"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/ticket"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/verify"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/voting"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/wishboard"
)

// extra 是另外的文件（不在本仓库公开版里的模块）登记进来的模块，排在 All 的最后。
var extra []func(*config.Config) core.Module

func All(cfg *config.Config) []core.Module {
	ms := []core.Module{
		system.New(),
		punish.New(),
		roles.New(),
		threads.New(),
		archive.New(),
		backtop.New().WithConfig(cfg),
		manage.New(),
		fourword.New(),
		creator.New(),
		voting.New(),
		botmsg.New(),
		stats.New(),
		verify.New(),
		invite.New(),
		invitelog.New(), // 进服、退服播报（谁邀请的、用的哪个链接）
		summary.New(),   // /总结：频道 AI 总结
		autodelete.New(),
		selfmod.New(),
		midtier.New(),
		threadclean.New(),
		contest.New(),
		forumtitle.New(),
		rotation.New(),
		election.New().WithConfig(cfg),
		titleguard.New(cfg),
		proposalgate.New(cfg), // 提案入口通行：凭工单里发的许可进提案提交频道；配置里 proposal_gate.enabled 为 true 才工作
		wishboard.New(cfg),    // 许愿区：bot 代发愿望帖、认领、结愿；配置里 wish_board.enabled 为 true 才工作
		ticket.New(cfg),       // 工单（行为参考 OdysseiaTicketBot 的投诉模块）；配置里 ticket.enabled 为 true 才注册指令、开始工作
		rolesync.New(cfg),     // 主服和分服身份组同步监控、修复；配置里 role_sync.enabled 为 true 才工作
		issuesync.New(),       // 论坛 bug 反馈帖同步成 GitHub issue；配置里写了 issue_sync 才工作
	}
	for _, f := range extra {
		ms = append(ms, f(cfg))
	}
	return ms
}
