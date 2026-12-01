package punish

// 中层处罚面板（/中层，TPB 的 /中层，原 /风纪）：和 /处罚 是同一个面板（panelSpec 不同），
// 处罚执行、记录、公示、撤销都和 /处罚 共用。TPB 里中层能做：禁言（可同时警告）、警告、解除禁言、查记录，
// 时长受 /中层配置 的上限约束；不能封禁、踢出、撤销。这里一样。
//
// 谁能用：能力表里有 mid_timeout / mid_warn / mid_untimeout（上限，也决定谁看得到 /中层），
// 并且身份组在数据库的中层可用名单里（开关，管理组在 /中层配置 里改；见 internal/modules/midtier）。
//
// 动作：面板里的禁言、警告、解除禁言提交时换成 mid_timeout、mid_warn、mid_untimeout，走统一流程
// （确认方式看能力表，主服配置里禁言、警告是 second：另一位管理在待批准频道点批准才执行）；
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
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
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

// midPanelKinds 中层面板「种类」下拉的顺序。
var midPanelKinds = []string{"timeout", "warn", "untimeout", "ban_request", KindAffPunish, KindAffBackfill, fourword.KindPunish, fourword.KindRestore}

// midPassKinds 中层面板里不换成 mid_* 的种类：照能力表里的原动作走（申请封禁、四字处罚/恢复，反商业化委员会用），
// 这样中层只用 /中层 就够，/管理 只给管理组和总管理看。
var midPassKinds = map[string]bool{"ban_request": true, KindAffPunish: true, KindAffBackfill: true, fourword.KindPunish: true, fourword.KindRestore: true}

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

// canAnyPass 能力表里有没有中层面板里「照原动作走」的种类（四字、aff 等，反商业化委员会专属）。
// 这些不受中层可用名单约束：只有它们的人（反商业化委员会）也能打开 /中层，但面板里只看到这几项。
func canAnyPass(rt *core.Runtime, actor policy.Subject) bool {
	for _, k := range midPanelKinds {
		if midPassKinds[k] && rt.Policy.Can(actor, k) {
			return true
		}
	}
	return false
}

// midUsable 能不能用中层的禁言、警告、解除禁言：能力表有中层动作，并且身份组在名单里（管理组、总管理不用）。
func midUsable(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject) bool {
	return canAnyMid(rt, actor) && midAllowed(rt, actor, MidSettings(ctx, rt, guildID))
}

// midGate 能不能用 /中层：能用中层处罚，或者有四字、aff 这类照原动作走的种类。能用返回空串。
func midGate(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject) string {
	if !midUsable(ctx, rt, guildID, actor) && !canAnyPass(rt, actor) {
		return MidDenied
	}
	return ""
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

// ---- 面板 ----

var midSpec = &panelSpec{
	prefix: mpPrefix,
	title:  "中层处罚面板",
	gate: func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) string {
		return midGate(ctx, rt, i.GuildID, actor)
	},
	view: func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) panelView {
		m := MidSettings(ctx, rt, i.GuildID)
		chain := panelChain(ctx, rt, i.ChannelID)
		usable := midUsable(ctx, rt, i.GuildID, actor)
		v := midView(m, func(a string) bool {
			if !usable && slices.Contains(MidActions(), a) {
				return false // 不在中层可用名单里：禁言、警告、解除禁言不列出来
			}
			if a == kindRevoke {
				return rt.Policy.Can(actor, a)
			}
			ok, _ := rt.Policy.Limit(actor, a, chain)
			return ok
		})
		// 能力表里单独给某个组设了更短的上限（比如答疑协管禁言最长 1 天），面板按更短的显示
		for kind, act := range map[string]string{"timeout": KindMidTimeout, "warn": KindMidWarn} {
			if _, g := rt.Policy.Limit(actor, act, chain); g > 0 && (v.maxDur[kind] == 0 || g < v.maxDur[kind]) {
				v.maxDur[kind] = g
				v.hint[kind] = strings.Replace(v.hint[kind], "中层最长 ", "你最长 ", 1)
				v.hint[kind] = strings.Split(v.hint[kind], "你最长 ")[0] + "你最长 " + config.HumanDuration(g) + map[string]string{"timeout": "，可以同时警告", "warn": ""}[kind]
			}
		}
		return v
	},
	history: midHistory,
	reasons: func(rt *core.Runtime, actor policy.Subject, kind string) ([]string, bool) {
		if midPassKinds[kind] {
			return panelReasons(rt, actor, kind)
		}
		if kind == "" || midKinds[kind] == "" {
			return rt.Cfg.Reasons, false
		}
		return rt.Policy.ReasonPresets(actor, midKinds[kind])
	},
	notMember: "现在不在服务器里（禁言、警告只能对还在服务器里的人）",
	note: func(v panelView) string {
		if !slices.Contains(v.kinds, "timeout") && !slices.Contains(v.kinds, "warn") {
			return "" // 只有四字、aff 的人（反商业化委员会）不显示中层上限
		}
		return fmt.Sprintf("中层上限：禁言最长 %s，警告最长 %s（管理组在 /管理 中层配置 里设）。",
			config.HumanDuration(v.maxDur["timeout"]), config.HumanDuration(v.maxDur["warn"]))
	},
	check: func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, kind string, d, warn time.Duration) string {
		if why := midLimitProblem(kind, d, warn, MidSettings(ctx, rt, i.GuildID)); why != "" {
			return "❌ " + why
		}
		return ""
	},
	propose: func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, a *core.Action) {
		if midPassKinds[a.Kind] {
			rt.Propose(ctx, i, a)
			return
		}
		k, ok := midKinds[a.Kind]
		if !ok {
			rt.ReplyEphemeral(i, "❌ 中层不能做「"+kindLabel(a.Kind)+"」。")
			return
		}
		a.Kind = k
		rt.Propose(ctx, i, a)
	},
}

// midView 中层面板的种类和上限。can 判断能力表里有没有某个动作。
func midView(m store.MidTier, can func(string) bool) panelView {
	v := panelView{canPeek: true, canRevoke: can(kindRevoke),
		maxDur: map[string]time.Duration{"timeout": min(m.MaxTimeout(), maxTimeout), "warn": m.MaxWarn()},
		hint: map[string]string{
			"timeout": "超时禁言，中层最长 " + config.HumanDuration(min(m.MaxTimeout(), maxTimeout)) + "，可以同时警告",
			"warn":    "记一次警告，到期自动消，中层最长 " + config.HumanDuration(m.MaxWarn()),
		}}
	for _, k := range midPanelKinds {
		if (midPassKinds[k] && can(k)) || can(midKinds[k]) {
			v.kinds = append(v.kinds, k)
		}
	}
	return v
}

// midHistory 中层查记录：能用 /中层 就能查（TPB 的 /中层 查询记录），和 /处罚 看的是同一张表。
func midHistory(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject, uid string) historyView {
	hv := historyView{on: true}
	if why := midGate(ctx, rt, i.GuildID, actor); why != "" {
		hv.denied = "你没有权限使用中层指令"
		return hv
	}
	a := &core.Action{ID: core.NewID(), Kind: kindHistory, GuildID: i.GuildID, ChannelID: i.ChannelID, ActorID: actor.UserID, Targets: []string{uid},
		Extra: map[string]string{extraMid: "1"}}
	_ = rt.Store.Log(ctx, a.ID, a.ActorID, "query", a)
	list, err := rt.Store.ListPunishments(ctx, uid, 20)
	if err != nil {
		hv.denied = "查询出错：" + err.Error()
		return hv
	}
	hv.list = list
	return hv
}

// OpenMidPanel /中层：打开中层处罚面板。target 可以是 nil。
func OpenMidPanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, target *discordgo.User) {
	openPanelWith(ctx, rt, midSpec, i, target, "")
}

// HandleMidComponent 处理中层面板上的操作（mp: 开头）。不是的返回 false。
// 查记录里的撤销按钮（pr:）还是 /处罚 那边处理。
func HandleMidComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	id := componentID(i)
	if len(id) < len(mpPrefix) || id[:len(mpPrefix)] != mpPrefix {
		return false
	}
	return handleSpecComponent(ctx, rt, midSpec, i, id)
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
