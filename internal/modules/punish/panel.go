package punish

// 处罚面板：右键一个人（或一条消息）→「处罚」、/管理 处罚、/中层 处罚，打开的是同一个面板。
// 选好人就直接弹表单（见 form.go），交了表单出确认卡（确认 / 改 / 取消），之后走统一流程
// （查权限 → 确认 → 批准 → 执行 → 公示）。没预先选人时先出一个选人小面板。
//
// 面板里只放真正的处罚——禁言（可带警告期）、单纯警告期、封禁；
// 能力表给了 kick 的人还有踢出、踢出并删最近 1 天 / 7 天消息（处理被盗的号：清掉刷的广告，本人找回账号后还能回来）。
// 表单最上面是「违规类型」（配置 punish.presets，默认空白，aff、四字也是违规类型），见 form.go。
// 别的操作都挪出了面板：
//   - 撤销、改理由、提前解除、解封：处罚留痕区每条记录下面的按钮，/查记录 里也有（见 reason.go、records.go）；
//   - 查记录、四字恢复、aff 补录：/查记录（四字恢复、aff 补录是查人时的按钮）；
//   - 帖内禁言：threads 模块的 thread_mute；
//   - 申请封禁：现在没人有权限，面板不列，代码留着（能力表给了也只能走别的入口，目前没有）。
//
// 中层（中层可用名单里的组）和管理组用同一个面板：没有普通 timeout / warn 的人，提交时换成 mid_*，
// 时长受中层上限约束（见 mid.go）。旧的 /中层 面板消息（custom_id 前缀 mp:）也交给这里处理。
//
// 选人小面板的状态编码在组件的 custom_id 里：pn:<op>:<对象ID>:<消息ID或->:<种类或->:<时长序号>:<理由序号>
// （后三段现在不用，留着兼容格式）。撤销按钮和表单：pr:b:<处罚编号>、pr:m:<处罚编号>；按编号撤销：pr:n、pr:mn；
// 提前解除 / 解封：pr:l:<处罚编号>、pr:ml:<处罚编号>。

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	cmdPunish   = "处罚"
	menuUser    = "处罚"
	menuMessage = "处罚这条消息的作者"

	pnPrefix = "pn:"
	prPrefix = "pr:" // 撤销按钮和表单

	kindHistory = "history"
	// kindBanQuiet 表单里的「封禁（不公示）」：执行时就是封禁，只是不发公示。
	kindBanQuiet     = "ban_quiet"
	kindRevoke       = "revoke"
	kindThreadMute   = "thread_mute"
	kindThreadUnmute = "thread_unmute" // 面板里的种类，对应 thread_mute 的解除

)

// 面板里能选的处罚（按能力表；中层看 mid_*）。踢出、封禁在表单里再分成几种（见 formKinds）。
var panelKinds = []string{"timeout", "warn", "kick", "ban"}

// 表单「处罚种类」里封禁的几种：执行时都是 ban，只是公示、删消息不同。
const (
	kindBanDel1 = "ban_del1" // 封禁并删最近 1 天消息（要不要别的管理同意看 approval.escalate 的 ban_delete_messages）
	kindBanDel7 = "ban_del7" // 封禁并删最近 7 天消息
	// 踢出并删最近 1 天 / 7 天消息（和封禁的两档一样；要不要别的管理同意看 approval.escalate 的 kick_delete_messages）：
	// Discord 的踢出不能删消息，做法是封禁（带删消息）后马上解封，人被移出、消息清掉、没有留下封禁（见 applyOne）。
	kindKickDel1 = "kick_del1"
	kindKickDel7 = "kick_del7"
)

// punishKinds 理由必填的种类。
var punishKinds = map[string]bool{"timeout": true, "warn": true, "untimeout": true, "kick": true, "ban_request": true, "ban": true, "unban": true,
	kindBanQuiet: true, kindBanDel1: true, kindBanDel7: true, kindKickDel1: true, kindKickDel7: true}

// panelKindLabel 记录、公示里种类的叫法（没写的用 config.ActionLabel）。
var panelKindLabel = map[string]string{
	kindHistory:          "查记录",
	kindBanQuiet:         "封禁（不公示）",
	fourword.KindPunish:  "四字处罚",
	fourword.KindRestore: "四字恢复",
	kindThreadMute:       "帖内禁言",
	kindThreadUnmute:     "解除帖内禁言",
}

// formKindLabel 表单「处罚种类」下拉里的叫法。
var formKindLabel = map[string]string{
	"timeout":    "禁言 + 警告期",
	"warn":       "单纯警告期",
	"kick":       "踢出",
	kindKickDel1: "踢出并删最近 1 天消息",
	kindKickDel7: "踢出并删最近 7 天消息",
	"ban":        "封禁",
	kindBanQuiet: "封禁（不公示）",
	kindBanDel1:  "封禁并删最近 1 天消息",
	kindBanDel7:  "封禁并删最近 7 天消息",
}

var panelKindHint = map[string]string{
	"timeout":    "填禁言时长；警告期留空就只禁言",
	"warn":       "只记警告，不禁言；填警告期",
	"kick":       "移出服务器，不封禁，对方可以重新加入",
	kindKickDel1: "移出服务器并删最近 1 天消息，不封禁",
	kindKickDel7: "移出服务器并删最近 7 天消息，不封禁",
	"ban":        "永久封禁",
	kindBanQuiet: "永久封禁，不发公示；处罚留痕区和记录照常留",
	kindBanDel1:  "永久封禁并删最近 1 天消息",
	kindBanDel7:  "永久封禁并删最近 7 天消息",
}

// deleteHints 带删消息的几种，配置里要别的管理同意时在说明后面写上人数。
func deleteHints(ap *config.Approval) map[string]string {
	out := map[string]string{}
	for k, key := range map[string]string{
		kindBanDel1: "ban_delete_messages", kindBanDel7: "ban_delete_messages",
		kindKickDel1: "kick_delete_messages", kindKickDel7: "kick_delete_messages",
	} {
		if n, _ := ap.EscalateNeed(key); n > 0 {
			out[k] = fmt.Sprintf("%s（要 %d 位别的管理同意）", panelKindHint[k], n)
		}
	}
	return out
}

func kindLabel(k string) string {
	if l, ok := panelKindLabel[k]; ok {
		return l
	}
	return config.ActionLabel(k)
}

func formLabel(k string) string {
	if l, ok := formKindLabel[k]; ok {
		return l
	}
	return kindLabel(k)
}

// kindAction 面板种类对应能力表里的哪个动作。
func kindAction(k string) string {
	switch k {
	case kindThreadUnmute:
		return kindThreadMute
	case kindBanQuiet, kindBanDel1, kindBanDel7:
		return "ban"
	case kindKickDel1, kindKickDel7:
		return "kick"
	}
	return k
}

// banKind 是不是封禁的几种之一。
func banKind(k string) bool { return kindAction(k) == "ban" }

// panelState 是面板当前的选择。
type panelState struct {
	Target string
	Msg    string // 从消息右键打开时是那条消息的 ID
	Kind   string
	Dur    int // panelDurations 的序号，-1 = 没选
	Reason int // 理由选项的序号，-1 = 没选
}

func (s panelState) id(op string) string { return s.idWith(pnPrefix, op) }

// idWith 和 id 一样，前缀不同（中层面板用 mp:）。
func (s panelState) idWith(prefix, op string) string {
	msg, kind, target := s.Msg, s.Kind, s.Target
	if target == "" {
		target = "-"
	}
	if msg == "" {
		msg = "-"
	}
	if kind == "" {
		kind = "-"
	}
	return fmt.Sprintf("%s%s:%s:%s:%s:%d:%d", prefix, op, target, msg, kind, s.Dur, s.Reason)
}

func parseState(customID string) (op string, s panelState, ok bool) {
	return parseStateWith(pnPrefix, customID)
}

func parseStateWith(prefix, customID string) (op string, s panelState, ok bool) {
	if !strings.HasPrefix(customID, prefix) {
		return "", s, false
	}
	parts := strings.Split(strings.TrimPrefix(customID, prefix), ":")
	if len(parts) != 6 {
		return "", s, false
	}
	op = parts[0]
	s.Target, s.Msg, s.Kind = parts[1], parts[2], parts[3]
	if s.Target == "-" {
		s.Target = ""
	}
	if s.Msg == "-" {
		s.Msg = ""
	}
	if s.Kind == "-" {
		s.Kind = ""
	}
	var err1, err2 error
	s.Dur, err1 = strconv.Atoi(parts[4])
	s.Reason, err2 = strconv.Atoi(parts[5])
	return op, s, err1 == nil && err2 == nil
}

// ---- 入口：/处罚 和两个右键菜单 ----

func panelCommands() []*discordgo.ApplicationCommand {
	return []*discordgo.ApplicationCommand{
		{Name: menuUser, Type: discordgo.UserApplicationCommand},
		{Name: menuMessage, Type: discordgo.MessageApplicationCommand},
	}
}

// handlePanelCommand 处理两个右键菜单。不是的返回 false。
func handlePanelCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	data := i.ApplicationCommandData()
	var target *discordgo.User
	msgID := ""
	switch {
	case data.CommandType == discordgo.UserApplicationCommand && data.Name == menuUser:
		if data.Resolved != nil && data.Resolved.Users != nil {
			target = data.Resolved.Users[data.TargetID]
		}
	case data.CommandType == discordgo.MessageApplicationCommand && data.Name == menuMessage:
		if data.Resolved != nil && data.Resolved.Messages != nil {
			if m := data.Resolved.Messages[data.TargetID]; m != nil {
				target, msgID = m.Author, m.ID
			}
		}
	default:
		return false
	}
	if target == nil {
		rt.ReplyEphemeral(i, "找不到这个人。")
		return true
	}
	openPanel(ctx, rt, i, target, msgID)
	return true
}

// targetProblem 这个人能不能作为处罚对象（不能是自己、不能是 bot）。
func targetProblem(actorID string, target *discordgo.User) string {
	switch {
	case target == nil:
		return ""
	case target.ID == actorID:
		return "不能处罚自己。"
	case target.Bot:
		return "不能处罚 bot。"
	}
	return ""
}

// panelChain 面板所在频道和它的上级；查不到就返回空（不按范围过滤，执行前还会再查）。
func panelChain(ctx context.Context, rt *core.Runtime, channelID string) []string {
	chain, _, err := rt.ChannelChain(ctx, channelID)
	if err != nil {
		return nil
	}
	return chain
}

// durCap 面板时长上限：能力表的上限和 禁言的硬上限（365 天）取小，0 表示不限。
func durCap(rule, hard time.Duration) time.Duration {
	switch {
	case rule == 0:
		return hard
	case hard == 0 || rule < hard:
		return rule
	}
	return hard
}

// ---- 两个入口（/处罚、/中层）共用面板，区别都在 panelSpec 里 ----
//
// 中层（中层可用名单里的组，如风纪委员、反商业化委员会、答疑协管）和管理组用同一套面板、
// 同一套种类。禁言、警告、解除禁言：能力表里有普通动作（timeout 等，管理组）就照普通动作走；
// 没有、但能用中层的（能力表有 mid_* 且在中层可用名单里），提交时换成 mid_*，时长受中层上限约束。
// 别的种类（aff、四字、帖内禁言、踢出、封禁……）照能力表原样列出，不变。

// panelSpec 是一种处罚面板的入口：/处罚、右键「处罚」用 punishSpec，/中层 用 midEntrySpec（只是没权限时的提示不同）。
type panelSpec struct {
	prefix string // custom_id 前缀
	title  string // 面板标题
	// gate 能不能打开面板、能不能操作面板；不能时返回给发起人看的话。
	gate func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) string
	// view 算出面板上能选的种类、能不能撤销、时长上限等。
	view func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) panelView
	// notMember 对象不在服务器里时面板上的说明。
	notMember string
	// note 面板顶部额外的一行（可空）。
	note func(v panelView) string
}

func (sp *panelSpec) id(s panelState, op string) string { return s.idWith(sp.prefix, op) }

// punishSpec 是 /处罚、两个右键「处罚」、/中层 处罚 打开的面板：种类按能力表（和中层可用名单）列出。
var punishSpec = &panelSpec{
	prefix:    pnPrefix,
	title:     "处罚面板",
	gate:      panelGate("你没有处罚的权限。"),
	view:      unifiedView,
	notMember: "现在不在服务器里（禁言、警告、踢出只能对还在服务器里的人）",
	note:      midNote,
}

// midEntrySpec /中层 处罚：和 punishSpec 是同一个面板（同一个前缀，之后的操作都由 punishSpec 处理），
// 只是没权限时提示怎么加进中层可用名单。
var midEntrySpec = func() *panelSpec {
	sp := *punishSpec
	sp.gate = panelGate(MidDenied)
	return &sp
}()

// panelGate 面板里一项都没有（也不能撤销）就不让打开。
func panelGate(denied string) func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) string {
	return func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) string {
		v := unifiedView(ctx, rt, i, actor)
		if len(formKinds(v)) == 0 && len(v.presets) == 0 {
			return denied
		}
		return ""
	}
}

// unifiedView 面板上的种类和上限：先按能力表列普通种类，禁言、警告没有普通动作时看能不能走中层。
// 违规类型按配置里的 roles 过滤，aff、四字还要有对应能力。
func unifiedView(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) panelView {
	chain := panelChain(ctx, rt, i.ChannelID)
	var set *store.MidTier
	midOK := func() bool { // 读一次数据库里的中层设置
		if set == nil {
			m := MidSettings(ctx, rt, i.GuildID)
			set = &m
		}
		return canAnyMid(rt, actor) && midAllowed(rt, actor, *set)
	}
	v := buildView(
		func(a string) (bool, time.Duration) { return rt.Policy.Limit(actor, a, chain) },
		midOK,
		func() store.MidTier {
			if set == nil {
				midOK()
			}
			return *set
		})
	maps.Copy(v.hint, deleteHints(&rt.Cfg.Approval))
	v.presets = visiblePresets(rt.Cfg, actor, func(a string) bool { ok, _ := rt.Policy.Limit(actor, a, chain); return ok },
		rt.Cfg.FourWord.Enabled())
	return v
}

// buildView 算种类和上限（不碰 Discord，方便测试）。limit 查能力表，midOK 能不能用中层，mid 中层设置。
func buildView(limit func(action string) (bool, time.Duration), midOK func() bool, mid func() store.MidTier) panelView {
	v := panelView{maxDur: map[string]time.Duration{}, hint: map[string]string{}, mid: map[string]bool{}}
	for _, k := range panelKinds {
		if ok, max := limit(kindAction(k)); ok {
			v.kinds = append(v.kinds, k)
			switch k {
			case "timeout":
				v.maxDur[k] = durCap(max, maxMute)
			case "warn":
				v.maxDur[k] = max
			}
			continue
		}
		mk := midKinds[k]
		if mk == "" {
			continue
		}
		ok, g := limit(mk)
		if !ok || !midOK() {
			continue
		}
		v.kinds = append(v.kinds, k)
		v.mid[k] = true
		m := mid()
		lim := time.Duration(0)
		switch k {
		case "timeout":
			lim = min(m.MaxTimeout(), maxMute)
		case "warn":
			lim = m.MaxWarn()
		}
		if g > 0 && (lim == 0 || g < lim) {
			lim = g // 能力表单独给某个组设了更短的上限（比如答疑协管禁言最长 1 天）
		}
		if lim > 0 {
			v.maxDur[k] = lim
		}
		switch k {
		case "timeout":
			v.hint[k] = "填禁言时长，你最长 " + config.HumanDuration(lim) + "；警告期留空就只禁言"
		case "warn":
			v.hint[k] = "只记警告，不禁言；警告期你最长 " + config.HumanDuration(lim)
		}
	}
	return v
}

// midNote 走中层的人面板顶部写上限。
func midNote(v panelView) string {
	if !v.mid["timeout"] && !v.mid["warn"] {
		return ""
	}
	var parts []string
	if v.mid["timeout"] {
		parts = append(parts, "禁言最长 "+config.HumanDuration(v.maxDur["timeout"]))
	}
	if v.mid["warn"] {
		parts = append(parts, "警告最长 "+config.HumanDuration(v.maxDur["warn"]))
	}
	return "中层上限：" + strings.Join(parts, "，") + "（管理组在 /管理 中层配置 里设）。"
}

// checkDuration 提交前再查一次时长：中层的看中层上限，普通禁言不超过 365 天。
func checkDuration(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, v panelView, kind string, d, warn time.Duration) string {
	if v.mid[kind] {
		if why := midLimitProblem(kind, d, warn, MidSettings(ctx, rt, i.GuildID)); why != "" {
			return why
		}
		if lim := v.maxDur[kind]; lim > 0 && d > lim {
			return "时长超出上限：你最长 " + config.HumanDuration(lim)
		}
		return ""
	}
	if kind == "timeout" && d > maxMute {
		return muteTooLong
	}
	return ""
}

// muteTooLong 禁言超过 365 天时的提示。
const muteTooLong = "禁言最长 365 天，更长的请用封禁。"

// openPanel 回一个只有发起人看得到的处罚面板。target 可以是 nil：先开面板，再在面板里选人。
func openPanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, target *discordgo.User, msgID string) {
	openPanelWith(ctx, rt, punishSpec, i, target, msgID)
}

func openPanelWith(ctx context.Context, rt *core.Runtime, sp *panelSpec, i *discordgo.InteractionCreate, target *discordgo.User, msgID string) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	if target != nil {
		// 选好了人：直接弹表单（表单必须是第一个回应，不能先回「处理中」）
		openForm(ctx, rt, sp, i, target, msgID, "", formDraft{})
		return
	}
	actor := core.SubjectOf(i.Member)
	rt.Defer(i) // 中层面板要读数据库里的名单
	if why := sp.gate(ctx, rt, i, actor); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	text, comps := pickerMessage(sp, panelState{Dur: -1, Reason: -1}, nil, "")
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("发选人面板失败", "err", err)
	}
}

// panelView 面板上除了 custom_id 里的状态以外，画组件还要知道的东西。
type panelView struct {
	kinds   []string                 // 处罚种类（timeout / warn / ban），表单里封禁再分几种（formKinds）
	maxDur  map[string]time.Duration // 时长上限（按种类），没有就是不限
	hint    map[string]string        // 种类说明的替换（走中层的写上限，删消息的写要几位同意）
	mid     map[string]bool          // 这些种类走中层（提交时换成 mid_*）
	presets []config.PunishPreset    // 违规类型下拉里列哪些
}

func messageLink(guildID, channelID, msgID string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", guildID, channelID, msgID)
}

// ---- 撤销 ----

const (
	revokeNumberID      = prPrefix + "n"  // 按编号撤销按钮
	revokeNumberModalID = prPrefix + "mn" // 按编号撤销的表单
)

// revokeID 某条记录的撤销按钮（op=b）或表单（op=m）；一起撤销同一次的禁言和警告是 g / mg。
func revokeID(op string, pid int64) string { return fmt.Sprintf("%s%s:%d", prPrefix, op, pid) }

// parseRevokeID 拆撤销按钮、表单（还有提前解除 / 解封的 l、ml，见 lift.go）的 custom_id。按编号撤销的 pid 为 0。
func parseRevokeID(id string) (op string, pid int64, ok bool) {
	if !strings.HasPrefix(id, prPrefix) {
		return "", 0, false
	}
	parts := strings.Split(strings.TrimPrefix(id, prPrefix), ":")
	switch {
	case len(parts) == 1 && (parts[0] == "n" || parts[0] == "mn"):
		return parts[0], 0, true
	case len(parts) == 2 && (parts[0] == "b" || parts[0] == "m" || parts[0] == "g" || parts[0] == "mg" || parts[0] == "l" || parts[0] == "ml"):
		n, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || n <= 0 {
			return "", 0, false
		}
		return parts[0], n, true
	}
	return "", 0, false
}

// handleRevokeComponent 撤销按钮和表单：表单填撤销理由（按编号撤销还要填编号），
// 然后和原来的 /处罚 撤销 一样交给统一流程（能力表 revoke：原处罚人或职务更高的人）。
func handleRevokeComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, customID string) {
	op, pid, ok := parseRevokeID(customID)
	if !ok || i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新打开。")
		return
	}
	if op == "l" || op == "ml" {
		handleLift(ctx, rt, i, op, pid)
		return
	}
	reasonRow := discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
		CustomID: fReason, Label: "撤销理由", Style: discordgo.TextInputShort, Required: true, MaxLength: 300,
		Placeholder: "会写进公示",
	}}}
	switch op {
	case "b", "n":
		if !rt.Policy.Can(core.SubjectOf(i.Member), kindRevoke) {
			rt.ReplyEphemeral(i, "❌ 你不能撤销处罚，需要撤销请找管理组。")
			return
		}
		data := &discordgo.InteractionResponseData{CustomID: revokeID("m", pid), Title: fmt.Sprintf("撤销处罚 %d", pid),
			Components: []discordgo.MessageComponent{reasonRow}}
		if op == "n" {
			data.CustomID, data.Title = revokeNumberModalID, "按编号撤销处罚"
			data.Components = []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
					CustomID: fPunishment, Label: "处罚编号", Style: discordgo.TextInputShort, Required: true, MaxLength: 20,
					Placeholder: "处罚公示和查记录里有",
				}}},
				reasonRow,
			}
		}
		if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: data}); err != nil {
			rt.Log.Warn("弹出撤销表单失败", "err", err)
		}
	case "g":
		// 一起撤销同一次处罚的禁言和附加警告：一个表单、一张确认卡、一条公示。权限在提交后按两条记录分别查。
		if !rt.Policy.Can(core.SubjectOf(i.Member), kindRevoke) {
			rt.ReplyEphemeral(i, "❌ 你不能撤销处罚，需要撤销请找管理组。")
			return
		}
		p, err := rt.Store.GetPunishment(ctx, pid)
		if err != nil || p == nil {
			rt.ReplyEphemeral(i, fmt.Sprintf("❌ 找不到处罚编号 %d。", pid))
			return
		}
		pair := revokePair(ctx, rt, p)
		if len(pair) == 0 {
			rt.ReplyEphemeral(i, fmt.Sprintf("处罚 %d 同一次的禁言和警告已经有一条撤销了（或这条已撤销），剩下的请用「撤销」单独撤。", pid))
			return
		}
		title := fmt.Sprintf("一起撤销处罚 %d 和 %d", p.ID, pair[0].ID)
		data := &discordgo.InteractionResponseData{CustomID: revokeID("mg", pid), Title: truncate(title, 45),
			Components: []discordgo.MessageComponent{reasonRow}}
		if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: data}); err != nil {
			rt.Log.Warn("弹出撤销表单失败", "err", err)
		}
	case "mg":
		f := modalValues(i.ModalSubmitData())
		rt.DeferEphemeral(i)
		a := revokeAction{}.newAction(pid, f[fReason])
		a.Extra[extraTogether] = "1"
		rt.Propose(ctx, i, a)
	case "m", "mn":
		f := modalValues(i.ModalSubmitData())
		if op == "mn" {
			n, err := strconv.ParseInt(f[fPunishment], 10, 64)
			if err != nil || n <= 0 {
				rt.ReplyEphemeral(i, "❌ 处罚编号要填数字。")
				return
			}
			pid = n
		}
		rt.DeferEphemeral(i) // 可能是从留痕区的公开消息弹出来的，确认卡另回一条，不改那条消息
		rt.Propose(ctx, i, revokeAction{}.newAction(pid, f[fReason]))
	}
}

// newAction 组一个撤销操作（和原来的 /处罚 撤销 编号 理由 一样）。
func (revokeAction) newAction(pid int64, reason string) *core.Action {
	return &core.Action{Kind: kindRevoke, Reason: strings.TrimSpace(reason), Extra: map[string]string{"punishment": strconv.FormatInt(pid, 10)}}
}

// ---- 面板上的操作 ----

// componentID 按钮、下拉框或表单的 custom_id。
func componentID(i *discordgo.InteractionCreate) string {
	switch i.Type {
	case discordgo.InteractionModalSubmit:
		return i.ModalSubmitData().CustomID
	case discordgo.InteractionMessageComponent:
		return i.MessageComponentData().CustomID
	}
	return ""
}

// handlePanelComponent 处理面板的下拉框、按钮和表单。不是面板的返回 false。
func handlePanelComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	customID := componentID(i)
	if strings.HasPrefix(customID, prPrefix) {
		handleRevokeComponent(ctx, rt, i, customID)
		return true
	}
	if strings.HasPrefix(customID, pePrefix) {
		return handleReasonComponent(ctx, rt, i, customID)
	}
	if !strings.HasPrefix(customID, pnPrefix) {
		return false
	}
	return handleSpecComponent(ctx, rt, punishSpec, i, customID)
}

// handleSpecComponent 处理某种面板（/处罚 或 /中层）上的操作：表单、「改」、选人小面板。
func handleSpecComponent(ctx context.Context, rt *core.Runtime, sp *panelSpec, i *discordgo.InteractionCreate, customID string) bool {
	if handleFormComponent(ctx, rt, sp, i, customID) {
		return true
	}
	op, s, ok := parseStateWith(sp.prefix, customID)
	if !ok || i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新打开。")
		return true
	}
	actor := core.SubjectOf(i.Member)
	switch op {
	case "u":
		data := i.MessageComponentData()
		if len(data.Values) == 0 {
			return true
		}
		u := &discordgo.User{ID: data.Values[0]}
		if data.Resolved.Users != nil && data.Resolved.Users[u.ID] != nil {
			u = data.Resolved.Users[u.ID]
		}
		openForm(ctx, rt, sp, i, u, "", "", formDraft{})
	case "go":
		if s.Target == "" {
			rt.ReplyEphemeral(i, "请先选处罚对象。")
			return true
		}
		openForm(ctx, rt, sp, i, lookupUser(ctx, rt, s.Target), "", "", formDraft{})
	case "id":
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseModal,
			Data: &discordgo.InteractionResponseData{
				CustomID: sp.id(s, "im"), Title: "输入用户 ID",
				Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
					CustomID: "uid", Label: "用户 ID（一串数字）", Style: discordgo.TextInputShort, Required: true, MinLength: 15, MaxLength: 30,
					Placeholder: "开发者模式下右键这个人 → 复制用户 ID；也可以直接粘贴 <@...>",
				}}}},
			},
		})
	case "im":
		uid := parseUserID(modalValues(i.ModalSubmitData())["uid"])
		if uid == "" {
			rt.ReplyEphemeral(i, "❌ 这不是用户 ID。用户 ID 是一串 17 到 20 位的数字。")
			return true
		}
		u, err := rt.S.User(uid, discordgo.WithContext(ctx))
		if err != nil || u == nil {
			rt.ReplyEphemeral(i, "❌ 找不到这个用户，请检查 ID。")
			return true
		}
		if why := targetProblem(actor.UserID, u); why != "" {
			rt.ReplyEphemeral(i, why)
			return true
		}
		// 表单提交不能再弹表单：小面板换成「对象：某某 [填写处罚]」
		s.Target = u.ID
		text, comps := pickerMessage(sp, s, u, "")
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Content: text, Components: comps, Embeds: []*discordgo.MessageEmbed{},
				AllowedMentions: &discordgo.MessageAllowedMentions{}},
		})
	case "x":
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Content: "已关闭。", Embeds: []*discordgo.MessageEmbed{}, Components: []discordgo.MessageComponent{}},
		})
	default:
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新打开。")
	}
	return true
}

// parseUserID 从「123456」「<@123456>」「<@!123456>」里取出用户 ID，不像 ID 就返回空。
func parseUserID(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(raw, "<@"), "!"), ">")
	if len(raw) < 15 || len(raw) > 20 {
		return ""
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return raw
}

const (
	fDuration   = "duration"
	fReason     = "reason"
	fRef        = "ref"
	fDetail     = "detail"
	fDelete     = "delete_days"
	fWarn       = "warn"
	fPunishment = "punishment"
)

// modalValues 读出表单里每个输入框的值（去掉首尾空白）。
func modalValues(data discordgo.ModalSubmitInteractionData) map[string]string {
	fields := map[string]string{}
	for _, row := range data.Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if ti, ok := c.(*discordgo.TextInput); ok {
				fields[ti.CustomID] = strings.TrimSpace(ti.Value)
			}
		}
	}
	return fields
}

func textRow(id, label string, style discordgo.TextInputStyle, value, placeholder string, required bool, maxLen int) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
		CustomID: id, Label: label, Style: style, Value: value, Placeholder: placeholder, Required: required, MaxLength: maxLen,
	}}}
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}
