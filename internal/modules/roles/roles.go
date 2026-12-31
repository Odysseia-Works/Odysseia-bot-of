// Package roles 是职务身份组和统一的「身份组领取」：/职务 加、/职务 减，/领取面板 发布、设置，
// 申请（条件清单、投票审核、作品条件）、到期和任期问询，以及前置身份组失效时的自动收回。
//
// 能动哪些组、谁能动，全部由能力表（grants 里的 role_add / role_remove / role_claim）
// 和任职规则（offices）决定，这里不做任何权限判断。
package roles

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	cmdOffice = "职务"
	cmdPanel  = "领取面板"
	// cmdActivity 指令名与 TPB 的同名指令一致（频道里的说明文字会引用这条指令）。
	cmdActivity = "自助身份组申请-查询我的活跃度"
	// optActivityChannel 查活跃度时只看这一个频道（TPB 原选项名）。
	optActivityChannel = "频道"

	subAdd    = "加"
	subRemove = "减"

	optMember = "成员"
	optRole   = "身份组"
	optReason = "理由"
)

type Module struct {
	core.Base
	busy *inflight
	// sweeping 前置组补扫正在跑（同一时间只跑一个）。
	sweeping atomic.Bool
}

func New() *Module { return &Module{busy: newInflight()} }

func (m *Module) Name() string { return "roles" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	memberRoleReason := []*discordgo.ApplicationCommandOption{
		{Type: discordgo.ApplicationCommandOptionUser, Name: optMember, Description: "要任免的成员", Required: true},
		{Type: discordgo.ApplicationCommandOptionRole, Name: optRole, Description: "职务身份组", Required: true},
		{Type: discordgo.ApplicationCommandOptionString, Name: optReason, Description: "理由（会写进公示和审计日志）", MaxLength: 300},
	}
	return []*discordgo.ApplicationCommand{
		{
			Name:        cmdOffice,
			Description: "任命或卸任职务身份组",
			// 只是让普通成员菜单里看不到；真正能不能用由能力表决定
			DefaultMemberPermissions: core.Perm(discordgo.PermissionModerateMembers),
			Options: []*discordgo.ApplicationCommandOption{
				{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subAdd, Description: "给成员加上职务身份组（任命）", Options: memberRoleReason},
				{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subRemove, Description: "摘掉成员的职务身份组（卸任）", Options: memberRoleReason},
			},
		},
		panelCommand(),
		{
			Name:        cmdActivity,
			Description: "查询您在特定频道的发言和被提及数",
			// 可以只查某一个频道
			// 用自动补全只列本服统计活跃度的频道（频道类型的选项会列出全部频道，这里只显示允许的）
			Options: []*discordgo.ApplicationCommandOption{{
				Type: discordgo.ApplicationCommandOptionString, Name: optActivityChannel, Description: "只查询特定频道的活跃度（可选）",
				Autocomplete: true,
			}},
		},
	}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type == discordgo.InteractionApplicationCommandAutocomplete {
		if i.ApplicationCommandData().Name != cmdActivity {
			return false
		}
		activityAutocomplete(rt, i)
		return true
	}
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	name := i.ApplicationCommandData().Name
	if name == cmdPanel {
		handlePanelCommand(ctx, rt, i)
		return true
	}
	if name == cmdActivity {
		if i.Member == nil || i.Member.User == nil {
			rt.ReplyEphemeral(i, "请在服务器里使用。")
			return true
		}
		showActivity(ctx, rt, i)
		return true
	}
	if name != cmdOffice {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return true
	}
	sub, o := core.Options(i)
	roleID := o.ID(optRole)
	if roleID == "" {
		rt.ReplyEphemeral(i, "请选择身份组。")
		return true
	}

	var a *core.Action
	switch {
	case sub == subAdd:
		a = &core.Action{Kind: kindAdd, Targets: []string{o.ID(optMember)}, RoleID: roleID, Reason: strings.TrimSpace(o.String(optReason))}
	case sub == subRemove:
		a = &core.Action{Kind: kindRemove, Targets: []string{o.ID(optMember)}, RoleID: roleID, Reason: strings.TrimSpace(o.String(optReason))}
	default:
		return false
	}
	if a.Targets[0] == "" {
		rt.ReplyEphemeral(i, "请选择成员。")
		return true
	}

	// 下面要实时查成员，先回「处理中」，免得超过 3 秒交互作废。
	rt.Defer(i)
	// 先看一眼现状，免得为一个不会有任何变化的操作弹确认卡。这不是权限检查，
	// 权限仍然全部在 Propose 里走能力表；执行时也会再查一次现状。
	if msg := precheck(ctx, rt, i.GuildID, a); msg != "" {
		rt.ReplyEphemeral(i, msg)
		return true
	}
	rt.Propose(ctx, i, a)
	return true
}

// precheck 返回空串表示可以继续；否则返回给发起人看的提示。
func precheck(ctx context.Context, rt *core.Runtime, guildID string, a *core.Action) string {
	mem, err := rt.Member(ctx, guildID, a.Targets[0])
	if err != nil {
		return "查成员失败：" + err.Error()
	}
	if mem == nil {
		return "这个人不在服务器里。"
	}
	has := slices.Contains(mem.Roles, a.RoleID)
	switch a.Kind {
	case kindAdd:
		if has {
			return "<@" + a.Targets[0] + "> 已经有 <@&" + a.RoleID + "> 了。"
		}
	case kindClaim:
		if has {
			return "你已经有 <@&" + a.RoleID + "> 了。"
		}
	case kindRemove:
		if !has {
			return "<@" + a.Targets[0] + "> 没有 <@&" + a.RoleID + ">。"
		}
	}
	return ""
}

// Start 注册成员更新、成员加入事件，用来自动收回前置组失效的身份组；载入领取规则；定时把过期的身份组申请标成过期、
// 处理到期和任期、刷新申请面板；开了 offices.prerequisite_sweep 时定时补扫全服。
func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	removeUpdate := core.On(rt, "roles:成员更新", func(_ *discordgo.Session, ev *discordgo.GuildMemberUpdate) {
		m.onMemberUpdate(ctx, rt, ev)
	})
	removeAdd := core.On(rt, "roles:成员加入", func(_ *discordgo.Session, ev *discordgo.GuildMemberAdd) {
		m.onMemberAdd(ctx, rt, ev)
	})
	removeLeave := core.On(rt, "roles:成员离开", func(_ *discordgo.Session, ev *discordgo.GuildMemberRemove) {
		if ev != nil && ev.Member != nil && ev.User != nil {
			m.onRolesLost(ctx, rt, ev.GuildID, ev.User.ID, nil)
		}
	})
	shownChannel = func(id string) bool {
		c, err := rt.S.State.Channel(id)
		return err == nil && c != nil && rt.Cfg.Guild(c.GuildID) != nil
	}
	// 领取规则：用配置初始化数据库，再读进内存。失败就先用配置文件里的（记日志）。
	if err := loadRules(ctx, rt); err != nil {
		rt.Log.Error("载入领取规则失败，先用配置文件里的 role_apply", "err", err)
	}
	go expireLoop(ctx, rt)
	go activity.run(ctx, rt)
	go lifecycleLoop(ctx, rt)
	go panelLoop(ctx, rt)
	go m.sweepLoop(ctx, rt)
	go m.honorScanLoop(ctx, rt)
	go honorAuditLoop(ctx, rt)
	<-ctx.Done()
	removeUpdate()
	removeAdd()
	removeLeave()
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	return handleApply(ctx, rt, i) || handleEditor(ctx, rt, i)
}
