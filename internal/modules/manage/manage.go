// Package manage 是 /管理 指令下的几个管理功能。
//
//	/管理 关门 [恢复时间]、/管理 开门        暂停、恢复服务器邀请（door.go）
//	/管理 锁帖 帖子id 原因、/管理 解锁 帖子id  按帖子 ID 锁帖并公示（执行在 threads 模块）
//	/管理 身份组 批量操作、/管理 身份组 任务   批量加减身份组（bulk.go）
//	/管理 身份组 荣誉名单                       查看、修改荣誉身份组名单（只有 admin，honor.go）
//	/管理 频道授权 用户id列表 [频道] [操作]       一次给多人在频道加/收回 看频道、发消息、附加文件、读历史（chanperm.go）
//	/管理 论坛换标签 旧标签 新标签 [论坛]         把论坛里所有带旧标签的帖子换成新标签，已归档的也换（retag.go）
//
// 权限全部走能力表：invites_pause / invites_resume / thread_lock / thread_unlock / role_bulk / channel_grant / forum_retag。
package manage

import (
	"context"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/punish"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/threads"
)

const cmdManage = "管理"

type Module struct{ core.Base }

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "manage" }

func strOpt(name, desc string, required bool, maxLen int) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: name, Description: desc,
		Required: required, MaxLength: maxLen}
}

func sub(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
}

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	one := 1
	minID := 1.0
	reason := strOpt("原因", "锁帖原因，1～300 字", true, threads.ModLockReasonMax)
	reason.MinLength = &one
	return []*discordgo.ApplicationCommand{{
		Name:        cmdManage,
		Description: "管理：处罚、关门开门、锁帖、批量身份组、频道授权、论坛换标签",
		Options: []*discordgo.ApplicationCommandOption{
			sub("处罚", "打开处罚面板：禁言、警告期、封禁（违规类型可选）；查记录、撤销、解除用 /查记录",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: "用户", Description: "可选：预先选好处罚对象"}),
			sub("改理由", "改一条处罚的理由（公示里换成新理由，修改记录发 bot 监控频道）",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: "编号", Description: "处罚编号（公示和查记录里有）", Required: true, MinValue: &minID}),
			sub("改时长", "改禁言、警告的时长（马上生效）",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: "编号", Description: "处罚编号（公示和查记录里有）", Required: true, MinValue: &minID}),
			sub("批量永封", "一次永久封禁多个人（最多 200 个）：贴用户 ID 名单，公示频道发汇总、子区里每人一条"),
			sub("关门", "暂停服务器邀请并交由 Bot 自动续期托管",
				strOpt("恢复时间", "可选，北京时间 YYYY-MM-DD HH:mm；不填则仅 /管理 开门 才恢复", false, 0)),
			sub("开门", "停止邀请暂停托管并恢复服务器邀请"),
			sub("锁帖", "公示原因并锁定、归档白名单内的帖子",
				strOpt("帖子id", "论坛帖子或文字频道子区的 ID", true, 0), reason),
			sub("解锁", "解锁白名单内的已锁定帖子并公示",
				strOpt("帖子id", "论坛帖子或文字频道子区的 ID", true, 0)),
			chanGrantSub(),
			forumRetagSub(),
			{
				Type: discordgo.ApplicationCommandOptionSubCommandGroup, Name: "身份组", Description: "批量加减、荣誉名单、禁止领取",
				Options: []*discordgo.ApplicationCommandOption{
					sub("批量操作", "预览并确认批量添加或移除身份组",
						&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "操作", Description: "添加或移除指定身份组", Required: true,
							Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "添加", Value: opAdd}, {Name: "移除", Value: opRemove}}},
						&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: "身份组", Description: "需要添加或移除的身份组", Required: true},
						strOpt("用户id列表", "用户 ID，以英文逗号分隔；最多 200 个去重 ID", true, maxInputLen),
						&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "荣誉资格", Description: "只在移除荣誉身份组时有用：默认保留（本人之后能找回）",
							Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "保留", Value: honorKeep}, {Name: "撤销", Value: honorRevoke}}}),
					sub("任务", "私密查询、取消任务或预览重试失败项",
						strOpt("任务id", "确认后生成的任务 ID；不填查询您最近的任务", false, 36),
						&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "操作", Description: "默认查询",
							Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "状态", Value: "status"}, {Name: "取消", Value: "cancel"}, {Name: "重试失败", Value: "retry"}}}),
					honorSub(),
					claimBanSub(),
				},
			},
		},
	}}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type == discordgo.InteractionApplicationCommandAutocomplete && i.ApplicationCommandData().Name == cmdManage {
		// 只有「论坛换标签」的两个标签选项带自动补全
		if name, _ := core.Options(i); name == subRetag {
			retagAutocomplete(ctx, rt, i)
		}
		return true
	}
	if i.Type != discordgo.InteractionApplicationCommand || i.ApplicationCommandData().Name != cmdManage {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "❌ 此命令只能在服务器中使用。")
		return true
	}
	name, o := core.Options(i)
	switch name {
	case "处罚":
		punish.OpenPunishPanel(ctx, rt, i, punish.OptionUser(i, o.ID("用户")))
	case "改理由":
		punish.OpenReasonEdit(ctx, rt, i, o.Int("编号"))
	case "改时长":
		punish.OpenDurationEdit(ctx, rt, i, o.Int("编号"))
	case "批量永封":
		punish.OpenBatchBan(ctx, rt, i)
	case "关门":
		onCloseDoor(ctx, rt, i, o.String("恢复时间"))
	case "开门":
		rt.Propose(ctx, i, &core.Action{Kind: kindResume})
	case "锁帖":
		threads.ProposeModLock(ctx, rt, i, o.String("帖子id"), o.String("原因"), false)
	case "解锁":
		threads.ProposeModLock(ctx, rt, i, o.String("帖子id"), "", true)
	case "频道授权":
		onChanGrant(ctx, rt, i, o.String("用户id列表"), o.ID("频道"), o.String("操作"))
	case subRetag:
		onForumRetag(ctx, rt, i, o.String(optRetagFrom), o.String(optRetagTo), o.ID(optRetagForum))
	case "身份组 批量操作":
		onBulkStart(ctx, rt, i, o.String("操作"), o.ID("身份组"), o.String("用户id列表"), "", o.String("荣誉资格"))
	case "身份组 任务":
		onBulkJob(ctx, rt, i, o.String("任务id"), o.String("操作"))
	case "身份组 荣誉名单":
		onHonor(ctx, rt, i, o.String("操作"), o.ID("身份组"), o.ID("用户"))
	case "身份组 禁止领取":
		onClaimBan(ctx, rt, i, o.String("操作"), o.ID("身份组"), o.ID("用户"), o.String("原因"))
	default:
		rt.ReplyEphemeral(i, "❌ 未知的管理指令。")
	}
	return true
}

// Start 启动关门续期、到期开门的定时检查，和批量身份组的后台任务。
func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if err := ensureSchema(ctx, rt.Store.DB()); err != nil {
		rt.Log.Error("manage 建表失败", "err", err)
		return
	}
	go doorLoop(ctx, rt)
	bulkLoop(ctx, rt)
}
