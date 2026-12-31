// Package fourword 是「四字处罚」（TPB 的 /四字 指令）。
//
// 用在服务器标签（四个字的那个）违规的成员身上。入口在 /处罚 面板的「种类」下拉里
// （只有有 fourword_punish / fourword_restore 能力的人看得到）：
//
//	四字处罚 成员 [原因]  摘掉正常身份组、换上处罚身份组，按固定时长禁言并警告，再到公示频道 @ 他发一段固定话术
//	四字恢复 成员        他改好之后，摘掉处罚身份组、加回正常身份组
//
// 禁言和警告都到期或撤销以后，bot 在办公厅发一张提醒卡，管理看过标签改了再点「恢复」（auto.go），不自动放人。
//
// 身份组、时长、话术、公示频道写在配置文件的 four_word 里（TPB 是用 /四字配置 存在数据库里）。
// 谁能用看能力表的 fourword_punish / fourword_restore。禁言和警告直接复用处罚模块的实现，
// 所以处罚记录、公示、私信通知都和 /处罚 一样。
package fourword

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	KindPunish  = "fourword_punish"
	KindRestore = "fourword_restore"
	// 处罚模块里「禁言时附加警告」的参数名（internal/modules/punish/warn.go 的 extraWarn）
	extraWarnSeconds = "warn_seconds"
)

type Module struct{ core.Base }

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "fourword" }

func init() {
	core.Register(KindPunish, handler{punish: true})
	core.Register(KindRestore, handler{})
}

// Action 组一个四字处罚（punish=true）或四字恢复的操作，交给 rt.Propose。
// 入口是 /处罚 面板「种类」里的「四字处罚」「四字恢复」（原 /四字 处罚、/四字 恢复）。
func Action(punish bool, userID, reason string) *core.Action {
	if punish {
		return &core.Action{Kind: KindPunish, Targets: []string{userID}, Reason: strings.TrimSpace(reason)}
	}
	return &core.Action{Kind: KindRestore, Targets: []string{userID}}
}

// precheck 按对象现在的状态判断能不能做。roles 是他现在的身份组；timedOut 他现在是否在禁言中；
// warned 他现在是否有警告（有被警告者身份组，或库里有没到期的警告）。
func precheck(f config.FourWord, punish bool, roles []string, timedOut, warned bool) string {
	hasNormal, hasPenalty := slices.Contains(roles, f.NormalRole), slices.Contains(roles, f.PenaltyRole)
	if !punish {
		if !hasPenalty {
			return "目标成员当前没有处罚身份组，无法执行四字恢复。"
		}
		return ""
	}
	switch {
	case !hasNormal:
		return "目标成员当前没有正常身份组，无法执行四字处罚。"
	case hasPenalty:
		return "目标成员当前已有处罚身份组，无法重复处罚。"
	case timedOut:
		return "目标成员当前已经处于禁言状态，请先处理现有禁言后再执行四字处罚。"
	case warned:
		return "目标成员当前已有警告处罚，请先处理现有警告后再执行四字处罚。"
	}
	return ""
}

type handler struct{ punish bool }

func (h handler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	f := rt.Cfg.FourWord
	if !f.Enabled() {
		return policy.Request{}, errors.New("请先配置正常身份组和处罚身份组。")
	}
	if g := rt.Cfg.PrimaryGuild(); g == nil || g.ID != a.GuildID {
		return policy.Request{}, errors.New("四字功能只在主服务器用。")
	}
	if len(a.Targets) != 1 || a.Targets[0] == "" {
		return policy.Request{}, errors.New("要选一个成员")
	}
	// 实时查对象现在的身份组和禁言状态
	m, err := rt.Member(ctx, a.GuildID, a.Targets[0])
	if err != nil {
		return policy.Request{}, fmt.Errorf("查成员失败：%s", core.ExplainError(err))
	}
	if m == nil {
		return policy.Request{}, errors.New("目标成员不存在或已离开服务器。")
	}
	timedOut := m.CommunicationDisabledUntil != nil && m.CommunicationDisabledUntil.After(time.Now())
	warned := false
	if h.punish {
		if g := rt.Cfg.Guild(a.GuildID); g != nil && g.Roles["warned"] != "" {
			warned = slices.Contains(m.Roles, g.Roles["warned"])
		} else {
			return policy.Request{}, errors.New("请先在配置文件里设置被警告者身份组（guilds.roles.warned）。")
		}
		if !warned {
			if warned, err = rt.Store.ActiveWarning(ctx, a.GuildID, a.Targets[0], 0, time.Now()); err != nil {
				return policy.Request{}, err
			}
		}
	}
	if why := precheck(f, h.punish, m.Roles, timedOut, warned); why != "" {
		return policy.Request{}, errors.New(why)
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Targets: []policy.Subject{core.SubjectOf(m)}, Channels: chain, Reason: a.Reason, Duration: f.Mute.D()}, nil
}

func (h handler) Describe(rt *core.Runtime, a *core.Action) []string {
	f := rt.Cfg.FourWord
	target := ""
	if len(a.Targets) > 0 {
		target = a.Targets[0]
	}
	if !h.punish {
		return []string{fmt.Sprintf("对象：<@%s>", target),
			fmt.Sprintf("操作：四字恢复（摘掉 <@&%s>，加回 <@&%s>）", f.PenaltyRole, f.NormalRole)}
	}
	lines := []string{fmt.Sprintf("对象：<@%s>", target),
		fmt.Sprintf("操作：四字处罚（摘掉 <@&%s>，换上 <@&%s>）", f.NormalRole, f.PenaltyRole),
		fmt.Sprintf("同时：禁言 %s、警告 %s，并在 <#%s> 发固定话术", config.HumanDuration(f.Mute.D()), config.HumanDuration(f.Warn.D()), f.PublicChannel)}
	if a.Reason != "" {
		lines = append(lines, "原因："+a.Reason)
	}
	return lines
}

// running 同一个成员同一时间只处理一个四字操作。
var running sync.Map

func (h handler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	f := rt.Cfg.FourWord
	uid := a.Targets[0]
	key := a.GuildID + ":" + uid
	if _, busy := running.LoadOrStore(key, true); busy {
		return "", errors.New("该成员的四字操作正在处理中，请稍后重试。")
	}
	defer running.Delete(key)

	from, to, label := f.PenaltyRole, f.NormalRole, "四字恢复"
	if h.punish {
		from, to, label = f.NormalRole, f.PenaltyRole, "四字处罚"
	}
	undo, err := swapRoles(ctx, rt, a.GuildID, uid, from, to, label, a.ID, a.ActorID)
	if err != nil {
		return "", err
	}
	if !h.punish {
		return "四字身份组已恢复。", nil
	}

	// 禁言 + 附加警告：交给处罚模块（加警告身份组、写处罚记录、公示、通知本人都在那边做）
	th, ok := core.HandlerFor("timeout")
	if !ok {
		return "", errors.New("操作失败：处罚模块没有加载" + undo())
	}
	ta := &core.Action{ID: a.ID, Kind: "timeout", GuildID: a.GuildID, ChannelID: a.ChannelID, ActorID: a.ActorID,
		Targets: []string{uid}, Duration: f.Mute.D(), Reason: reasonOrDefault(a.Reason),
		Extra: map[string]string{extraWarnSeconds: strconv.FormatInt(int64(f.Warn.D()/time.Second), 10), "fourword": "1"}}
	for _, k := range []string{"detail", "approver", core.ExtraNoNotice} {
		if v := a.Extra[k]; v != "" {
			ta.Extra[k] = v
		}
	}
	res, err := th.Execute(ctx, rt, ta)
	if err != nil {
		return "", errors.New("操作失败：" + core.ExplainError(err) + undo())
	}
	out := "四字处罚完成：" + res
	// 固定话术：只 @ 被处罚的人
	if _, err := rt.S.ChannelMessageSendComplex(f.PublicChannel, &discordgo.MessageSend{
		Content:         fmt.Sprintf("<@%s> %s", uid, f.Message),
		AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{uid}},
	}, discordgo.WithContext(ctx)); err != nil {
		out += "\n处罚已成功，但固定话术发送失败。"
	}
	return out, nil
}

// swapRoles 摘掉 from、加上 to；加不上就把 from 加回去。返回的 undo 用来在后面的步骤失败时整个换回去。
func swapRoles(ctx context.Context, rt *core.Runtime, guildID, uid, from, to, label, actionID, actorID string) (undo func() string, err error) {
	reason := core.AuditReason(fmt.Sprintf("%s 操作编号 %s 发起人 %s", label, actionID, actorID))
	c := discordgo.WithContext(ctx)
	if err := rt.S.GuildMemberRoleRemove(guildID, uid, from, c, reason); err != nil {
		return nil, errors.New("操作失败：" + core.ExplainError(err) + "\n没有改动任何身份组。")
	}
	// 出错时把身份组换回去
	back := func(added bool) string {
		why := core.AuditReason(label + "失败回滚 操作编号 " + actionID)
		bg, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		ok := true
		if added {
			ok = rt.S.GuildMemberRoleRemove(guildID, uid, to, discordgo.WithContext(bg), why) == nil
		}
		if rt.S.GuildMemberRoleAdd(guildID, uid, from, discordgo.WithContext(bg), why) != nil {
			ok = false
		}
		if ok {
			return "\n已回滚本次操作。"
		}
		return "\n部分回滚失败，需要人工检查。"
	}
	if err := rt.S.GuildMemberRoleAdd(guildID, uid, to, c, reason); err != nil {
		return nil, errors.New("操作失败：" + core.ExplainError(err) + back(false))
	}
	return func() string { return back(true) }, nil
}

// reasonOrDefault 没写原因时处罚记录里记「四字」，免得公示上是空的。
func reasonOrDefault(s string) string {
	if strings.TrimSpace(s) == "" {
		return "四字"
	}
	return s
}
