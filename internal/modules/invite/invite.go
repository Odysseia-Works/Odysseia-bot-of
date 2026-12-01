// Package invite 是分服受控邀请：成员在主服入口消息上点「申请邀请码」，
// 拿一个只能用一次、限时的分服邀请码；分服里有人加入时按「有没有申请记录 × 在不在主服」放行、踢出或封禁；
// 后台巡检发现邀请码被别人用掉时，二次确认后拉黑申请人。
//
// TPB 的四条指令（/分服受控邀请、/受控邀请参数、/受控邀请开关、/查看我的分服受控邀请状态）合成一条
// /分服受控邀请：「我的状态」所有人能用，其余是管理用的子指令，各走能力表：
//
//	invite_request    申请邀请码（入口按钮；TPB 的「资格身份组」）
//	invite_view       查看配置、活跃邀请码、黑名单列表
//	invite_toggle     开关
//	invite_entry      创建入口、刷新入口
//	invite_revoke     撤销邀请码
//	invite_blacklist  黑名单添加、移除
//
// 绑定、邀请码频道、日志频道、有效期、冷却、处罚策略写在配置文件的 controlled_invite 里，不再用指令改；
// 资格身份组写在 grants 的 invite_request 里。TPB 的运行时调优参数（并发上限、重试、指标告警）没有搬。
// 入口按钮的 custom_id（ci_request:<分服ID>）为了识别旧数据保留，旧入口消息不用重发。
package invite

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	cmdName = "分服受控邀请"

	subStatus    = "我的状态"
	subToggle    = "开关"
	subEntry     = "创建入口"
	subRefresh   = "刷新入口"
	subConfig    = "查看配置"
	subActive    = "活跃邀请码"
	subRevoke    = "撤销邀请码"
	subBlackAdd  = "黑名单添加"
	subBlackDel  = "黑名单移除"
	subBlackList = "黑名单列表"

	optSub     = "分服务器id"
	optOp      = "操作"
	optChannel = "频道"
	optUser    = "用户"
	optReason  = "原因"

	kindRequest   = "invite_request"
	kindView      = "invite_view"
	kindToggle    = "invite_toggle"
	kindEntry     = "invite_entry"
	kindRevoke    = "invite_revoke"
	kindBlacklist = "invite_blacklist"
)

type Module struct{ core.Base }

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "invite" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	subOpt := func(desc string) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optSub, Description: desc}
	}
	userOpt := func(desc string) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: optUser, Description: desc, Required: true}
	}
	sc := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	return []*discordgo.ApplicationCommand{{
		Name:        cmdName,
		Description: "分服受控邀请：查看自己的状态（所有人）；开关、入口、邀请码和黑名单管理（管理员）",
		Options: []*discordgo.ApplicationCommandOption{
			sc(subStatus, "查看你的受控邀请状态（冷却、黑名单、活跃邀请码）", subOpt("分服务器ID（不填则显示全部）")),
			sc(subToggle, "【管理】快速开关受控邀请系统（不影响配置数据）",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optOp, Description: "开启或关闭", Required: true,
					Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "🟢 开启", Value: "on"}, {Name: "🔴 关闭", Value: "off"}}},
				subOpt("指定分服（不填则操作所有分服）")),
			sc(subEntry, "【管理】在指定频道发送自动生成的邀请入口消息",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: optChannel, Description: "发送入口消息的频道", Required: true,
					ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews}}),
			sc(subRefresh, "【管理】手动刷新入口消息内容和按钮"),
			sc(subConfig, "【管理】查看当前受控邀请配置", subOpt("分服务器ID（不填则显示全部）")),
			sc(subActive, "【管理】查看当前所有未过期的邀请码", subOpt("分服务器ID（不填则显示全部）")),
			sc(subRevoke, "【管理】撤销指定用户的有效邀请码", userOpt("要撤销邀请码的用户"), subOpt("分服务器ID（不填则撤销所有）")),
			sc(subBlackAdd, "【管理】将用户加入黑名单", userOpt("要拉黑的用户"), subOpt("分服务器ID（不填则全局拉黑）"),
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optReason, Description: "拉黑原因", MaxLength: 200}),
			sc(subBlackDel, "【管理】将用户从黑名单移除", userOpt("要移除的用户"), subOpt("分服务器ID（不填则移除全部）")),
			sc(subBlackList, "【管理】查看黑名单", subOpt("分服务器ID（不填则显示全部）")),
		},
	}}
}

// settings 受控邀请设置；没配返回 nil。
func settings(rt *core.Runtime) *config.ControlledInvite {
	ci := &rt.Cfg.ControlledInvite
	if !ci.Enabled() {
		return nil
	}
	return ci
}

const msgNotSetup = "❌ 这个 bot 没有配置分服受控邀请（配置文件里没有 controlled_invite）。"

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand || i.ApplicationCommandData().Name != cmdName {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "❌ 此指令只能在服务器中使用。")
		return true
	}
	ci := settings(rt)
	if ci == nil {
		rt.ReplyEphemeral(i, msgNotSetup)
		return true
	}
	sub, o := core.Options(i)
	subID := strings.TrimSpace(o.String(optSub))
	if subID != "" && ci.Sub(subID) == nil {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 未找到分服 `%s` 的绑定配置", subID))
		return true
	}
	switch sub {
	case subStatus:
		rt.Defer(i)
		showStatus(ctx, rt, i, ci, subID)
	case subToggle:
		proposeToggle(ctx, rt, i, ci, o.String(optOp) == "on", subID)
	case subEntry:
		rt.Propose(ctx, i, &core.Action{Kind: kindEntry, Extra: map[string]string{"op": "create", "channel": o.ID(optChannel)}})
	case subRefresh:
		rt.Propose(ctx, i, &core.Action{Kind: kindEntry, Extra: map[string]string{"op": "refresh"}})
	case subConfig, subActive, subBlackList:
		if !rt.CheckOnly(ctx, i, &core.Action{ID: core.NewID(), Kind: kindView, Extra: map[string]string{"what": sub, "sub": subID}}) {
			return true
		}
		switch sub {
		case subConfig:
			showConfig(ctx, rt, i, ci, subID)
		case subActive:
			showActive(ctx, rt, i, ci, subID)
		default:
			showBlacklist(ctx, rt, i, ci, subID)
		}
	case subRevoke:
		proposeRevoke(ctx, rt, i, ci, o.ID(optUser), subID)
	case subBlackAdd:
		rt.Propose(ctx, i, &core.Action{Kind: kindBlacklist, Targets: []string{o.ID(optUser)}, Reason: strings.TrimSpace(o.String(optReason)),
			Extra: map[string]string{"op": "add", "sub": subID}})
	case subBlackDel:
		proposeUnblacklist(ctx, rt, i, ci, o.ID(optUser), subID)
	default:
		rt.ReplyEphemeral(i, "❌ 未知的子指令。")
	}
	return true
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionMessageComponent {
		return false
	}
	id := i.MessageComponentData().CustomID
	if !strings.HasPrefix(id, requestPrefix) {
		return false
	}
	handleRequest(ctx, rt, i, strings.TrimPrefix(id, requestPrefix))
	return true
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if settings(rt) == nil {
		return
	}
	remove := core.On(rt, "invite:成员加入", func(_ *discordgo.Session, ev *discordgo.GuildMemberAdd) {
		rt.Go("invite:成员加入", func() { onMemberAdd(ctx, rt, ev) })
	})
	go cleanupLoop(ctx, rt)
	go healthLoop(ctx, rt)
	<-ctx.Done()
	remove()
}

// ---- 运行时状态（开关、入口消息）放在 kv 表里 ----

func offKey(sub string) string { return "invite:off:" + sub }

const entryKey = "invite:entry"

// isOff 这个分服的受控邀请是不是被 /分服受控邀请 开关 关掉了。
func isOff(ctx context.Context, rt *core.Runtime, sub string) bool {
	v, _ := rt.Store.Get(ctx, offKey(sub))
	return v == "1"
}

func setOff(ctx context.Context, rt *core.Runtime, sub string, off bool) error {
	v := ""
	if off {
		v = "1"
	}
	return rt.Store.Set(ctx, offKey(sub), v)
}

// entryLocation 入口消息在哪（频道、消息 ID），没有返回空。
func entryLocation(ctx context.Context, rt *core.Runtime) (string, string) {
	v, _ := rt.Store.Get(ctx, entryKey)
	ch, msg, ok := strings.Cut(v, "/")
	if !ok {
		return "", ""
	}
	return ch, msg
}

// ---- 小工具 ----

var (
	st     = &inviteStore{}
	stOnce sync.Once
)

// storeOf 模块的数据表（和 bot 共用一个数据库）。
func storeOf(rt *core.Runtime) *inviteStore {
	stOnce.Do(func() { st.db = rt.Store.DB() })
	return st
}

// guildName 服务器名字，查不到返回「分服 <ID>」。
func guildName(rt *core.Runtime, id string) string {
	if rt.S.State != nil {
		if g, err := rt.S.State.Guild(id); err == nil && g != nil && g.Name != "" {
			return g.Name
		}
	}
	if g, err := rt.S.Guild(id); err == nil && g != nil {
		return g.Name
	}
	return "分服 " + id
}

// eligibleRoles 能申请邀请码的身份组（能力表里有 invite_request 的条目），用于提示。
func eligibleRoles(cfg *config.Config) []string {
	var out []string
	seen := map[string]bool{}
	for _, g := range cfg.Grants {
		if _, ok := g.Actions[kindRequest]; !ok {
			continue
		}
		for _, r := range g.Roles {
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	return out
}

// targetSubs 指定了分服就只要它，否则全部。
func targetSubs(ci *config.ControlledInvite, subID string) []config.InviteSub {
	if subID == "" {
		return ci.Subs
	}
	if s := ci.Sub(subID); s != nil {
		return []config.InviteSub{*s}
	}
	return nil
}

// sendLog 发受控邀请日志（embed，发不出去降级成纯文本），不等结果。
func sendLog(rt *core.Runtime, mainID string, sub *config.InviteSub, msg string) {
	if sub == nil || sub.LogChannel == "" {
		return
	}
	ch, subID := sub.LogChannel, sub.Guild
	go func() {
		none := &discordgo.MessageAllowedMentions{}
		if _, err := rt.S.ChannelMessageSendComplex(ch, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{logEmbed(msg, mainID, subID)}, AllowedMentions: none}); err != nil {
			rt.Log.Warn("发送受控邀请日志失败", "err", err)
			_, _ = rt.S.ChannelMessageSendComplex(ch, &discordgo.MessageSend{Content: truncate("【受控邀请日志发送失败，降级文本】\n"+msg, 1900), AllowedMentions: none})
		}
	}()
}

// editEmbeds 把「处理中」换成 embed。
func editEmbeds(rt *core.Runtime, i *discordgo.InteractionCreate, embeds []*discordgo.MessageEmbed) {
	empty := ""
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &empty, Embeds: &embeds,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("回复受控邀请结果失败", "err", err)
	}
}

func nowTS() string { return time.Now().Format(time.RFC3339) }
