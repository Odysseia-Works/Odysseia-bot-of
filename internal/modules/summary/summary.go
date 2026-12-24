// Package summary 是频道总结：
// 拉取当前频道一段时间内的消息，交给 AI（OpenAI 兼容接口）总结，总结以公开消息发在频道里，
// 原始消息导出成 JSON 只发给发起人。
//
//	/总结 频道内容                  总结当前频道（或帖子）一段时间内的消息
//	/总结 预设 保存|列表|删除|使用   个人预设（可以设成全服公开）
//	/总结 讨论预设 保存|使用|删除   本服务器共享的讨论预设
//	/总结 接口 设置|查看|清除       本服务器共用的 AI 接口（summary_api）
//	/总结 我的接口 设置|查看|清除   只给自己用的 AI 接口，按 DC 用户 ID 记（能用 /总结 的人都能设）
//
// 几点说明：
//   - AI 接口地址、默认模型写在配置 summary 里，密钥只从环境变量 SUMMARY_API_KEY 读，
//     或者用 /总结 接口、/总结 我的接口 在 DC 里填（密钥加密存库）。指令和预设里不能填 url、api。
//   - 谁能用看能力表：summary_run（总结、自己的预设、使用讨论预设）、summary_admin（删任何人的预设）、
//     summary_discussion（保存、删除讨论预设）。bot 暂停时不能用。
//   - 「使用预设」的确认卡存在数据库里，bot 重启后按钮照样能点（30 分钟内）。
//   - 没有可用的密钥时直接提示，不去拉消息。
package summary

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	cmdName = "总结"

	subRun       = "频道内容"
	grpPreset    = "预设"
	grpDiscuss   = "讨论预设"
	subSave      = "保存"
	subList      = "列表"
	subDelete    = "删除"
	subUse       = "使用"
	kindRun      = "summary_run"
	kindAdmin    = "summary_admin"
	kindDiscuss  = "summary_discussion"
	optStart     = "开始时间"
	optEnd       = "结束时间"
	optModel     = "模型"
	optExtra     = "额外提示词"
	optName      = "名称"
	optPublic    = "公开"
	permDenied   = "❌ 你没有用这个功能的权限。"
	pausedReason = "bot 已被暂停，现在不能做写操作"
)

type Module struct {
	core.Base
	key    string
	secret []byte   // 加密 DC 里填的接口密钥用（SUMMARY_SECRET_KEY），没有就不能在 DC 里设置接口
	busy   sync.Map // 正在总结的频道
	now    func() time.Time
}

// New 读走环境变量里的 AI 密钥（读完就从环境里去掉，子进程拿不到）。
func New() *Module {
	k := strings.TrimSpace(os.Getenv(EnvKey))
	os.Unsetenv(EnvKey)
	return &Module{key: k, secret: readSecret(), now: time.Now}
}

func (m *Module) Name() string { return "summary" }

func strOpt(name, desc string, required, auto bool, maxLen int) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: name, Description: desc,
		Required: required, Autocomplete: auto, MaxLength: maxLen}
}

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	nameOpt := func(desc string, auto bool) *discordgo.ApplicationCommandOption {
		return strOpt(optName, desc, true, auto, 100)
	}
	saveOpts := func() []*discordgo.ApplicationCommandOption {
		return []*discordgo.ApplicationCommandOption{
			strOpt(optStart, "开始时间，如 2026-11-24 13:05；不填就用当时的默认", false, false, 100),
			strOpt(optEnd, "结束时间，如 2026-11-24 18:00；不填就到当时为止", false, false, 100),
			strOpt(optModel, "用哪个模型；不填用默认的", false, true, 200),
			strOpt(optExtra, "给 AI 的附加要求，比如「只列结论」", false, false, 4000),
		}
	}
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	group := func(name, desc string, subs ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommandGroup, Name: name, Description: desc, Options: subs}
	}
	presetSave := append([]*discordgo.ApplicationCommandOption{nameOpt("预设叫什么（同名会覆盖）", false)}, saveOpts()...)
	presetSave = append(presetSave, &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean,
		Name: optPublic, Description: "让全服都能用这个预设（不选就只有你能用）"})
	return []*discordgo.ApplicationCommand{{
		Name:        cmdName,
		Description: "用 AI 总结频道里的讨论，以及管理预设和 AI 接口",
		// 不设 DefaultMemberPermissions：提案执行监理等四个组都没有「管理消息」，设了他们就看不到。
		// 真正能不能用由能力表决定；指令可见范围授权后按能力表显示，没授权前大家都看得到、点了会提示权限不足。
		Options: []*discordgo.ApplicationCommandOption{
			sub(subRun, "用 AI 总结这个频道一段时间内的消息",
				strOpt(optStart, "从什么时候开始，如 2026-11-24 13:05；不填就从 30 天前", false, false, 100),
				strOpt(optEnd, "到什么时候为止，如 2026-11-24 18:00；不填就到现在", false, false, 100),
				strOpt(optModel, "用哪个模型；不填用默认的", false, true, 200),
				strOpt(optExtra, "给 AI 的附加要求，比如「只列结论」", false, false, 4000),
			),
			group(grpPreset, "把常用的总结参数存成预设",
				sub(subSave, "存一个预设（同名就覆盖）", presetSave...),
				sub(subList, "看看你能用哪些预设"),
				sub(subDelete, "删掉一个预设", nameOpt("要删的预设", true)),
				sub(subUse, "用预设总结这个频道（先给你看参数再开始）", nameOpt("要用的预设", true)),
			),
			group(grpAPI, "设置总结用的 AI 接口（地址、密钥、模型）",
				sub(subSet, "弹窗填写或修改 AI 接口（密钥加密保存，填了以后谁也看不到原文）"),
				sub(subView, "查看现在用的 AI 接口（密钥只显示末 4 位）"),
				sub(subClear, "清除在 DC 里设置的 AI 接口，密钥一起删掉"),
			),
			group(grpMyAPI, "设置只给你自己用的 AI 接口（按你的 DC 账号记，你用 /总结 时自动用它）",
				sub(subSet, "弹窗填写或修改你自己的 AI 接口（密钥加密保存，填了以后谁也看不到原文）"),
				sub(subView, "查看你自己的 AI 接口（密钥只显示末 4 位）"),
				sub(subClear, "清除你自己的 AI 接口，密钥一起删掉，之后用本服务器共用的"),
			),
			group(grpDiscuss, "本服务器大家共用的讨论预设",
				sub(subSave, "存一个讨论预设（同名就覆盖）", append([]*discordgo.ApplicationCommandOption{nameOpt("预设叫什么", false)}, saveOpts()...)...),
				sub(subUse, "用讨论预设总结这个频道", nameOpt("要用的预设", true)),
				sub(subDelete, "删掉一个讨论预设", nameOpt("要删的预设", true)),
			),
		},
	}}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand && i.Type != discordgo.InteractionApplicationCommandAutocomplete {
		return false
	}
	if i.ApplicationCommandData().Name != cmdName {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		return true
	}
	if i.Type == discordgo.InteractionApplicationCommandAutocomplete {
		m.autocomplete(ctx, rt, i)
		return true
	}
	sub, opts := core.Options(i)
	switch sub {
	case subRun:
		m.cmdRun(ctx, rt, i, opts)
	case grpPreset + " " + subSave:
		m.presetSave(ctx, rt, i, opts)
	case grpPreset + " " + subList:
		m.presetList(ctx, rt, i)
	case grpPreset + " " + subDelete:
		m.presetDelete(ctx, rt, i, opts.String(optName))
	case grpPreset + " " + subUse:
		m.presetUse(ctx, rt, i, opts.String(optName))
	case grpDiscuss + " " + subSave:
		m.discussSave(ctx, rt, i, opts)
	case grpDiscuss + " " + subUse:
		m.discussUse(ctx, rt, i, opts.String(optName))
	case grpDiscuss + " " + subDelete:
		m.discussDelete(ctx, rt, i, opts.String(optName))
	case grpMyAPI + " " + subSet:
		m.myAPISet(ctx, rt, i)
	case grpMyAPI + " " + subView:
		m.myAPIView(ctx, rt, i)
	case grpMyAPI + " " + subClear:
		m.myAPIClear(ctx, rt, i)
	case grpAPI + " " + subSet:
		m.apiSet(ctx, rt, i)
	case grpAPI + " " + subView:
		m.apiView(ctx, rt, i)
	case grpAPI + " " + subClear:
		m.apiClear(ctx, rt, i)
	default:
		rt.ReplyEphemeral(i, "❌ 没有这个子指令。")
	}
	return true
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	st := storeFor(rt.Store.DB())
	if err := st.init(); err != nil {
		rt.Log.Error("频道总结建表失败", "err", err)
		return
	}
	if m.secret == nil {
		rt.Log.Info("频道总结：没有设置 " + EnvSecret + "（或格式不对），不能在 DC 里用 /总结 接口 设置")
	}
	if rt.Cfg.Summary.Enabled() && m.key == "" {
		rt.Log.Warn("频道总结：没有设置 " + EnvKey + "，/总结 会提示还没配置密钥")
	}
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		_ = st.purgeFlows(ctx, m.now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ---- 权限 ----

// decide 照 core 的权限检查：发起人现在的身份组、所在频道（含上级，scope 用）、每小时次数、暂停开关。
// readOnly 的（列表）不受暂停影响。不走确认卡：总结类动作的 approval 不起作用。
func (m *Module) decide(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, kind string, readOnly bool) policy.Decision {
	actor := core.SubjectOf(i.Member)
	if !rt.Policy.Can(actor, kind) {
		return policy.Decision{Reason: permDenied}
	}
	if !readOnly && rt.Paused(ctx) && !rt.Cfg.IsSuper(actor.UserID) {
		return policy.Decision{Reason: "❌ " + pausedReason}
	}
	chain, _, _ := rt.ChannelChain(ctx, i.ChannelID)
	if len(chain) == 0 {
		chain = []string{i.ChannelID}
	}
	n, err := rt.Store.CountRecent(ctx, actor.UserID, kind, m.now().Add(-time.Hour))
	if err != nil {
		return policy.Decision{Reason: "❌ 出错了：" + err.Error()}
	}
	d := rt.Policy.Check(policy.Request{Action: kind, Actor: actor, Channels: chain, RecentCount: n})
	if !d.Allowed {
		d.Reason = "❌ " + d.Reason
	}
	return d
}

// level 预设功能的权限等级：admin（summary_admin）、authorized（summary_run）、normal。
func (m *Module) level(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, readOnly bool) (string, string) {
	if d := m.decide(ctx, rt, i, kindAdmin, readOnly); d.Allowed {
		return "admin", ""
	}
	d := m.decide(ctx, rt, i, kindRun, readOnly)
	if d.Allowed {
		return "authorized", ""
	}
	return "normal", d.Reason
}

// quickLevel 自动补全用的粗查（要在 3 秒内回，不查频道和次数）。
func quickLevel(rt *core.Runtime, i *discordgo.InteractionCreate) string {
	actor := core.SubjectOf(i.Member)
	switch {
	case rt.Policy.Can(actor, kindAdmin):
		return "admin"
	case rt.Policy.Can(actor, kindRun):
		return "authorized"
	}
	return "normal"
}

// ---- 回应的小工具 ----

func deferEphemeral(rt *core.Runtime, i *discordgo.InteractionCreate) {
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral},
	})
}

// edit 改交互的那条（私密）回复。embeds、comps 为 nil 时清空。
func edit(rt *core.Runtime, i *discordgo.InteractionCreate, text string, embeds []*discordgo.MessageEmbed, comps []discordgo.MessageComponent, files ...*discordgo.File) {
	if embeds == nil {
		embeds = []*discordgo.MessageEmbed{}
	}
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Embeds: &embeds, Components: &comps,
		Files: files, AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("频道总结：改回复失败", "err", err)
	}
}

func followup(rt *core.Runtime, i *discordgo.InteractionCreate, text string) {
	_, _ = rt.S.FollowupMessageCreate(i.Interaction, false, &discordgo.WebhookParams{Content: text, Flags: discordgo.MessageFlagsEphemeral,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
}

// ---- 自动补全 ----

func focused(opts []*discordgo.ApplicationCommandInteractionDataOption) *discordgo.ApplicationCommandInteractionDataOption {
	for _, o := range opts {
		if o.Focused {
			return o
		}
		if f := focused(o.Options); f != nil {
			return f
		}
	}
	return nil
}

func (m *Module) autocomplete(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	sub, _ := core.Options(i)
	f := focused(i.ApplicationCommandData().Options)
	var names []string
	if f != nil {
		typed, _ := f.Value.(string)
		st := storeFor(rt.Store.DB())
		lvl := quickLevel(rt, i)
		uid := i.Member.User.ID
		switch {
		case f.Name == optModel:
			def, models := rt.Cfg.Summary.Model, rt.Cfg.Summary.Models
			if ur, _ := st.getUserEndpoint(ctx, uid); ur != nil {
				def, models = ur.Model, ur.Models
			} else if row, _ := st.getEndpoint(ctx, i.GuildID); row != nil {
				def, models = row.Model, row.Models
			}
			names = modelChoices(def, models, typed)
		case f.Name != optName:
		case sub == grpPreset+" "+subDelete && lvl == "admin":
			list, _ := st.all(ctx, i.GuildID)
			names = filterNames(presetNames(list, func(preset) bool { return true }), typed)
		case sub == grpPreset+" "+subDelete && lvl == "authorized":
			list, _ := st.own(ctx, i.GuildID, uid)
			names = filterNames(presetNames(list, func(p preset) bool { return !p.IsPublic }), typed)
		case sub == grpPreset+" "+subUse && lvl != "normal":
			list, _ := st.visible(ctx, i.GuildID, uid)
			names = filterNames(presetNames(list, func(preset) bool { return true }), typed)
		case strings.HasPrefix(sub, grpDiscuss+" "):
			actor := core.SubjectOf(i.Member)
			if rt.Policy.Can(actor, kindRun) || rt.Policy.Can(actor, kindDiscuss) {
				list, _ := st.discussionNames(ctx, i.GuildID)
				names = filterNames(list, typed)
			}
		}
	}
	choices := make([]*discordgo.ApplicationCommandOptionChoice, 0, len(names))
	for _, n := range names {
		choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: truncRunes(n, 100), Value: n})
	}
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices},
	})
}

func presetNames(list []preset, keep func(preset) bool) []string {
	var out []string
	for _, p := range list {
		if keep(p) {
			out = append(out, p.Name)
		}
	}
	return out
}

// modelChoices 「模型」的候选：配置了 models 就从里面挑；没配置就把默认模型和正在输入的给出来。
func modelChoices(def string, models []string, typed string) []string {
	if len(models) == 0 {
		var out []string
		if typed != "" {
			out = append(out, typed)
		}
		if def != "" && def != typed {
			out = append(out, def)
		}
		return out
	}
	return filterNames(models, typed)
}

// modelProblem 成员填的模型不在允许的列表里时的提示。
func modelProblem(ep endpoint, model string) string {
	if ep.modelAllowed(model) {
		return ""
	}
	return fmt.Sprintf("❌ 模型「%s」不在可用列表里。可用的模型：%s", model, strings.Join(ep.Models, "、"))
}

// displayName 发起人的名字：全局显示名，没有就用户名。
func displayName(u *discordgo.User) string {
	if u == nil {
		return ""
	}
	return u.DisplayName()
}
