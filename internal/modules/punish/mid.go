package punish

// 中层处罚（/中层，原 /风纪）。/中层 处罚 和右键「处罚」打开的是同一个处罚面板
// （见 panel.go 的 unifiedView），处罚执行、记录、公示、撤销都和 /处罚 共用。中层能做：禁言（可同时警告）、
// 警告、解除禁言、查记录，时长受 /中层配置 的上限约束；不能封禁、踢出、申请封禁。
//
// 谁能用：能力表里有 mid_timeout / mid_warn / mid_untimeout（上限，也决定谁看得到 /中层），
// 并且身份组在数据库的中层可用名单里（开关，管理组在 /中层配置 里改；见 internal/modules/midtier）。
//
// 动作：面板里的禁言、警告、解除禁言（发起人没有普通的 timeout 等时）提交时换成 mid_timeout、mid_warn、
// mid_untimeout，走统一流程（确认方式看能力表，本人确认即执行）；
// 执行时换回 timeout、warn、untimeout 交给 /处罚 的执行代码，记录写进同一张处罚表（来源记成「中层」），
// 公示的「管理员」一栏写成「执行人（中层）」。

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	mpPrefix = "mp:" // 中层面板的 custom_id 前缀

	KindMidTimeout   = "mid_timeout"
	KindMidWarn      = "mid_warn"
	KindMidUntimeout = "mid_untimeout"

	midSource = "中层" // 处罚记录的来源
	extraMid  = "by_mid"

	// MidDenied 没有权限用 /中层 时的提示。
	MidDenied = "❌ **没有权限**\n\n你现在还不能用中层指令。\n\n需要的话，请管理组把你的身份组加进中层可用名单（`/管理 中层配置`）。"
)

// midKinds 面板种类 → 中层动作。
var midKinds = map[string]string{"timeout": KindMidTimeout, "warn": KindMidWarn, "untimeout": KindMidUntimeout}

// MidActions 中层的三个处罚动作（cmdperm、/中层配置 用）。
func MidActions() []string { return []string{KindMidTimeout, KindMidWarn, KindMidUntimeout} }

func init() {
	for _, k := range MidActions() {
		core.Register(k, midAction{})
	}
}

// innerKind 中层动作对应的 /处罚 种类。
func innerKind(midKind string) string {
	for k, v := range midKinds {
		if v == midKind {
			return k
		}
	}
	return ""
}

func byMid(a *core.Action) bool { return a.Extra[extraMid] == "1" }

// ---- 设置 ----

// MidFromConfig 配置文件里的初始值。
func MidFromConfig(cfg *config.Config) store.MidTier {
	return store.MidTier{
		AllowedRoles: slices.Clone(cfg.MidTier.AllowedRoles),
		MaxTimeoutS:  int64(cfg.MidTier.MidTimeout() / time.Second),
		MaxWarnS:     int64(cfg.MidTier.MidWarn() / time.Second),
		Source:       store.MidTierFromConfig,
	}
}

// MidSettings 一个服务器现在的中层设置：数据库里有就用数据库的，没有（还没启动过）用配置文件的初始值。
func MidSettings(ctx context.Context, rt *core.Runtime, guildID string) store.MidTier {
	if m, err := rt.Store.MidTier(ctx, guildID); err == nil && m != nil {
		return *m
	} else if err != nil {
		rt.Log.Warn("读中层配置失败，先用配置文件的初始值", "err", err)
	}
	return MidFromConfig(rt.Cfg)
}

// canAnyMid 能力表里有没有任何一个中层动作。
func canAnyMid(rt *core.Runtime, actor policy.Subject) bool {
	for _, k := range MidActions() {
		if rt.Policy.Can(actor, k) {
			return true
		}
	}
	return false
}

// inMidList 发起人有没有中层可用名单里的身份组。
func inMidList(actor policy.Subject, m store.MidTier) bool {
	for _, r := range actor.RoleIDs {
		if slices.Contains(m.AllowedRoles, r) {
			return true
		}
	}
	return false
}

// midBypass 管理组、总管理（能力表里有普通禁言 timeout 的人）用 /中层 不用进中层可用名单。
// 管理组带管理类权限，本来就不能设成中层可用组。
func midBypass(rt *core.Runtime, actor policy.Subject) bool { return rt.Policy.Can(actor, "timeout") }

// midAllowed 身份组在中层可用名单里，或者是管理组、总管理。
func midAllowed(rt *core.Runtime, actor policy.Subject, m store.MidTier) bool {
	return inMidList(actor, m) || midBypass(rt, actor)
}

// midUsable 能不能用中层的禁言、警告、解除禁言：能力表有中层动作，并且身份组在名单里（管理组、总管理不用）。
func midUsable(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject) bool {
	return canAnyMid(rt, actor) && midAllowed(rt, actor, MidSettings(ctx, rt, guildID))
}

// midLimitProblem 时长超没超中层上限。kind 是面板种类，warn 是禁言时附加的警告。
func midLimitProblem(kind string, d, warn time.Duration, m store.MidTier) string {
	switch kind {
	case "timeout":
		if d > m.MaxTimeout() {
			return "禁言时长超出上限：中层最多能禁言 " + config.HumanDuration(m.MaxTimeout())
		}
		if warn > m.MaxWarn() {
			return "警告时长超出上限：中层最多能警告 " + config.HumanDuration(m.MaxWarn())
		}
	case "warn":
		if d > m.MaxWarn() {
			return "警告时长超出上限：中层最多能警告 " + config.HumanDuration(m.MaxWarn())
		}
	}
	return ""
}

// OpenMidPanel /中层 处罚：打开处罚面板（和右键「处罚」同一个）。target 可以是 nil。
func OpenMidPanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, target *discordgo.User) {
	openPanelWith(ctx, rt, midEntrySpec, i, target, "")
}

// HandleMidComponent 处理旧版中层面板消息、确认卡上的「改」（mp: 开头）：换成 pn: 交给处罚面板。
// 不是的返回 false。
func HandleMidComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	id := componentID(i)
	rest, ok := strings.CutPrefix(id, mpPrefix)
	if !ok {
		return false
	}
	return handleSpecComponent(ctx, rt, punishSpec, i, pnPrefix+rest)
}

// ---- 动作 ----

type midAction struct{}

// inner 换回 /处罚 的种类交给 memberAction 执行（同一个操作编号）。
func (midAction) inner(a *core.Action) *core.Action {
	in := *a
	in.Kind = innerKind(a.Kind)
	in.Extra = map[string]string{}
	for k, v := range a.Extra {
		in.Extra[k] = v
	}
	in.Extra[extraMid] = "1"
	return &in
}

func (m midAction) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	in := m.inner(a)
	if in.Kind == "" || len(a.Targets) != 1 {
		return policy.Request{}, fmt.Errorf("不认识的中层操作")
	}
	set := MidSettings(ctx, rt, a.GuildID)
	if !midAllowed(rt, actor, set) {
		return policy.Request{}, fmt.Errorf("你的身份组不在中层可用名单里（请管理组在 /管理 中层配置 里加上）")
	}
	if why := midLimitProblem(in.Kind, a.Duration, attachedWarn(in), set); why != "" {
		return policy.Request{}, fmt.Errorf("%s", why)
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, err
	}
	req := policy.Request{Channels: chain, Duration: a.Duration, Reason: a.Reason, Ref: a.Ref}
	mem, err := rt.Member(ctx, a.GuildID, a.Targets[0])
	if err != nil {
		return req, err
	}
	if mem == nil {
		return req, fmt.Errorf("<@%s> 不在服务器里（中层只能处罚还在服务器里的人）", a.Targets[0])
	}
	req.Targets = []policy.Subject{core.SubjectOf(mem)}
	// 禁言时附加的警告：还要有 mid_warn，而且 mid_warn 的确认方式不能比 mid_timeout 严
	if err := checkAttachedWarnAs(ctx, rt, attachedWarn(in), actor, req, KindMidTimeout, KindMidWarn); err != nil {
		return req, err
	}
	return req, nil
}

func (m midAction) Describe(rt *core.Runtime, a *core.Action) []string {
	return append([]string{"执行人身份：中层（/中层 处罚）"}, memberAction{}.Describe(rt, m.inner(a))...)
}

func (m midAction) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	return memberAction{}.Execute(ctx, rt, m.inner(a))
}
