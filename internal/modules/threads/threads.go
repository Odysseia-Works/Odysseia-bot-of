// Package threads 是消息和帖子管理：删消息、冲水、标注、帖子锁定/归档/置顶/删除/慢速/改名/移出/帖内禁言、改频道名，
// 以及帖主自助管理（/自助管理 菜单、右键「子区禁言/解除」）、冲水面板和 /嵌入恢复。
// 帖内禁言的入口是右键「子区禁言/解除」和 /处罚 面板里的「帖内禁言」「解除帖内禁言」（那边直接提出 thread_mute 动作）。
//
// 所有写操作都通过 rt.Propose 走统一流程，权限全部由能力表（policy）判断；
// 模块里只做参数整理、实时查对象，以及真正调用 Discord。
package threads

import (
	"context"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 命令名
const (
	// 右键菜单的名字和 Odysseia-Main 一致
	cmdDeleteMessage = "删除消息"
	cmdMessagePin    = "标注/取消标注"
	cmdPurge         = "冲水"
	cmdThread        = "帖子"
	cmdChannelRename = "改频道名"
)

type Module struct{ core.Base }

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "threads" }

func reasonOpt() *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{
		Type: discordgo.ApplicationCommandOptionString, Name: "理由", Description: "可选，会写进日志", MaxLength: 200,
	}
}

func memberOpt(desc string) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{
		Type: discordgo.ApplicationCommandOptionUser, Name: "成员", Description: desc, Required: true,
	}
}

func sub(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{
		Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc,
		Options: append(opts, reasonOpt()),
	}
}

// subNoticeReason 和 sub 一样，但「理由」会公示在帖子里（锁定用）。
func subNoticeReason(name, desc string) *discordgo.ApplicationCommandOption {
	r := reasonOpt()
	r.Description = "建议填写，会公示在帖子里并写进日志"
	return &discordgo.ApplicationCommandOption{
		Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc,
		Options: []*discordgo.ApplicationCommandOption{r},
	}
}

func floatp(f float64) *float64 { return &f }

// Commands 注意：管理类命令都不设 DefaultMemberPermissions——帖主是普通成员也要能用，
// 真正的权限由能力表决定。
func (m *Module) Commands() []*discordgo.ApplicationCommand {
	return []*discordgo.ApplicationCommand{
		{Type: discordgo.MessageApplicationCommand, Name: cmdDeleteMessage},
		{Type: discordgo.MessageApplicationCommand, Name: cmdMessagePin},
		{Type: discordgo.UserApplicationCommand, Name: cmdThreadMute},
		selfManageCommand(),
		embedRestoreCommand(),
		{
			Name:        cmdPurge,
			Description: "打开冲水面板（选成员、频道、时间）；填了条数就直接删本频道最近 N 条",
			Options: []*discordgo.ApplicationCommandOption{
				{Type: discordgo.ApplicationCommandOptionInteger, Name: "条数", Description: "快捷用法：删本频道最近几条（1～100），不填就打开面板",
					MinValue: floatp(1), MaxValue: 100},
				{Type: discordgo.ApplicationCommandOptionUser, Name: "成员", Description: "可选，只删这个人的消息（打开面板时预先选好）"},
				reasonOpt(),
			},
		},
		{
			Name:        cmdThread,
			Description: "管理当前帖子（只能在帖子里用）",
			Options: []*discordgo.ApplicationCommandOption{
				subNoticeReason("锁定", "锁定这个帖子并在帖子里公示原因，之后只有管理能发言"),
				sub("解锁", "解锁这个帖子（帖子里会发解锁公示）"),
				sub("归档", "归档这个帖子"),
				sub("置顶", "在论坛里置顶或取消置顶这个帖子"),
				sub("删除", "删除整个帖子（不能恢复）"),
				sub("慢速", "设置慢速模式",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: "秒数",
						Description: "每人每隔多少秒才能发一条，0 表示关闭", Required: true, MinValue: floatp(0), MaxValue: maxSlowmode}),
				sub("改名", "修改帖子标题",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "名称",
						Description: "新的帖子标题", Required: true, MaxLength: 100}),
				sub("移出", "把某人移出这个帖子", memberOpt("要移出的人")),
			},
		},
		{
			Name:        cmdChannelRename,
			Description: "修改当前频道的名字（在帖子里用则改帖子所在的频道）",
			Options: []*discordgo.ApplicationCommandOption{
				{Type: discordgo.ApplicationCommandOptionString, Name: "名称", Description: "新的频道名",
					Required: true, MaxLength: 100},
				reasonOpt(),
			},
		},
	}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	switch i.ApplicationCommandData().Name {
	case cmdDeleteMessage:
		m.onDeleteMessage(ctx, rt, i)
	case cmdMessagePin:
		m.onMessagePin(ctx, rt, i)
	case cmdPurge:
		m.onPurge(ctx, rt, i)
	case cmdThread:
		m.onThread(ctx, rt, i)
	case cmdChannelRename:
		m.onChannelRename(ctx, rt, i)
	case cmdSelfManage:
		m.onSelfManage(ctx, rt, i)
	case cmdThreadMute:
		m.onThreadMuteMenu(ctx, rt, i)
	case cmdEmbedRestore:
		m.onEmbedRestore(ctx, rt, i)
	default:
		return false
	}
	return true
}

// HandleComponent 自助菜单（sm:）、冲水面板（pf:）、冲水进度（pg:）。
func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	var id string
	switch i.Type {
	case discordgo.InteractionModalSubmit:
		id = i.ModalSubmitData().CustomID
	case discordgo.InteractionMessageComponent:
		id = i.MessageComponentData().CustomID
	default:
		return false
	}
	return handleSelfComponent(ctx, rt, i, id) || handlePurgePanel(ctx, rt, i, id) || handlePurgeControl(rt, i, id)
}

// Start 加载帖内禁言、监听消息，并定时清理到期的禁言。
func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	startMutes(ctx, rt)
}
