package punish

// 处罚面板：右键一个人（或一条消息）→「处罚」、/管理 处罚、/中层 处罚。
// 11-29 改版：选好人就直接弹表单（见 form.go），交了表单出确认卡（确认 / 改 / 取消），之后走统一流程
// （查权限 → 确认 → 批准 → 执行 → 公示）。没预先选人时先出一个选人小面板。
// 处罚留痕区的每条记录带「改理由」「撤销」（见 reason.go）。
//
// 「种类」下拉只列出发起人有能力的项，除了禁言、警告、封禁这些，还有：
//   - 查记录（history）：列出这个人的处罚记录（只有自己看得到），带「改理由」「撤销」；
//   - 四字处罚、四字恢复（fourword_punish / fourword_restore，原 /四字）；
//   - 帖内禁言、解除帖内禁言（thread_mute，原 /帖子 禁言、解除禁言），只能在帖子里用。
//
// 选人小面板的状态编码在组件的 custom_id 里：pn:<op>:<对象ID>:<消息ID或->:<种类或->:<时长序号>:<理由序号>
// （后三段现在不用，留着兼容格式）。撤销按钮和表单：pr:b:<处罚编号>、pr:m:<处罚编号>；按编号撤销：pr:n、pr:mn。
//
// 中层处罚面板（/中层，见 mid.go）和这里是同一套代码：区别都在 panelSpec 里
// （custom_id 前缀 mp:、能选的种类、时长上限、提交时换成 mid_*）。

import (
	"context"
	"fmt"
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

	// 查记录时最多给几条记录配「撤销」按钮（两行，每行 5 个）；更早的用「按编号撤销」。
	maxRevokeButtons = 10
)

// 面板里能选的种类，按这个顺序列出（下拉最多 25 项）。
var panelKinds = []string{
	"timeout", "warn", "untimeout", "kick", "ban_request", "ban", "unban",
	KindAffPunish, KindAffBackfill,
	fourword.KindPunish, fourword.KindRestore, kindThreadMute, kindThreadUnmute,
}

// punishKinds 原来就在面板里的七种处罚：用常用理由、填依据，表单和斜杠命令时代一样。
var punishKinds = map[string]bool{"timeout": true, "warn": true, "untimeout": true, "kick": true, "ban_request": true, "ban": true, "unban": true}

var panelKindLabel = map[string]string{
	kindHistory:          "查记录",
	kindBanQuiet:         "封禁（不公示）",
	fourword.KindPunish:  "四字处罚",
	fourword.KindRestore: "四字恢复",
	kindThreadMute:       "帖内禁言",
	kindThreadUnmute:     "解除帖内禁言",
}

var panelKindHint = map[string]string{
	"timeout":            "超时禁言，最长 28 天，可以同时警告",
	"warn":               "记一次警告，到期自动消",
	"untimeout":          "提前解除禁言",
	"kick":               "踢出服务器，可以再进",
	"ban_request":        "封禁（反商业化委员会用，只能选限定理由）",
	"ban":                "永久封禁",
	kindBanQuiet:         "永久封禁，不发公示、不在频道提示；处罚留痕区和记录照常留，管理可查",
	"unban":              "解除封禁",
	kindHistory:          "列出这个人的处罚记录（只有你看得到），可以撤销",
	KindAffPunish:        "发推广、返利链接：按他以前的 aff 次数自动定处罚",
	KindAffBackfill:      "只给他记 1 次 aff（以前漏记的），不禁言、不警告、不公示",
	fourword.KindPunish:  "服务器标签违规：换上处罚身份组，禁言并警告",
	fourword.KindRestore: "改好之后：摘掉处罚身份组，加回正常身份组",
	kindThreadMute:       "在这个帖子里禁言（他在本帖的发言会被删除）",
	kindThreadUnmute:     "解除他在这个帖子里的禁言",
}

func kindLabel(k string) string {
	if l, ok := panelKindLabel[k]; ok {
		return l
	}
	return config.ActionLabel(k)
}

// kindAction 面板种类对应能力表里的哪个动作。
func kindAction(k string) string {
	if k == kindThreadUnmute {
		return kindThreadMute
	}
	return k
}

// threadOnlyKind 只在帖子里打开面板时才有的种类。
func threadOnlyKind(k string) bool { return k == kindThreadMute || k == kindThreadUnmute }

// availableKinds 按能力过滤面板种类：can 判断发起人有没有某个动作，inThread 面板是不是在帖子里打开的。
func availableKinds(can func(action string) bool, inThread bool) []string {
	var out []string
	for _, k := range panelKinds {
		if threadOnlyKind(k) && !inThread {
			continue
		}
		if can(kindAction(k)) {
			out = append(out, k)
		}
	}
	return out
}

func needsDuration(kind string) bool {
	return kind == "timeout" || kind == "warn" || kind == kindThreadMute
}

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

// inThread 面板所在的频道是不是帖子（子区）。查不到当不是。
func inThread(ctx context.Context, rt *core.Runtime, channelID string) bool {
	ch, err := rt.Channel(ctx, channelID)
	return err == nil && ch != nil && ch.IsThread()
}

// allowedKinds 面板里列哪些种类：按能力表，并且只列在当前频道（含上级）能用的（比如答疑协管只在答疑区有「禁言」）。
func allowedKinds(rt *core.Runtime, actor policy.Subject, thread bool, chain []string) []string {
	return availableKinds(func(a string) bool { ok, _ := rt.Policy.Limit(actor, a, chain); return ok }, thread)
}

// panelChain 面板所在频道和它的上级；查不到就返回空（不按范围过滤，执行前还会再查）。
func panelChain(ctx context.Context, rt *core.Runtime, channelID string) []string {
	chain, _, err := rt.ChannelChain(ctx, channelID)
	if err != nil {
		return nil
	}
	return chain
}

// durCap 面板时长上限：能力表的上限和 Discord 的硬上限取小，0 表示不限。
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

// panelSpec 是一种处罚面板：/处罚（punishSpec）或 /中层（midSpec，见 mid.go）。
type panelSpec struct {
	prefix string // custom_id 前缀
	title  string // 面板标题
	// gate 能不能打开面板、能不能操作面板；不能时返回给发起人看的话。
	gate func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) string
	// view 算出面板上能选的种类、能不能撤销、时长上限等。
	view func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) panelView
	// history 查记录（含查权限、记日志）。
	history func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject, uid string) historyView
	// reasons 某个种类的常用理由，第二个返回值为 true 表示只能从这些里选。
	reasons func(rt *core.Runtime, actor policy.Subject, kind string) ([]string, bool)
	// notMember 对象不在服务器里时面板上的说明。
	notMember string
	// note 面板顶部额外的一行（可空）。
	note func(v panelView) string
	// check 提交前再查一次时长（可空），不行返回原因。
	check func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, kind string, d, warn time.Duration) string
	// propose 把面板组好的操作交给统一流程。
	propose func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, a *core.Action)
}

func (sp *panelSpec) id(s panelState, op string) string { return s.idWith(sp.prefix, op) }

// punishSpec 是 /处罚 和两个右键「处罚」打开的面板：种类按能力表列出。
var punishSpec = &panelSpec{
	prefix: pnPrefix,
	title:  "处罚面板",
	gate: func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) string {
		if len(allowedKinds(rt, actor, inThread(ctx, rt, i.ChannelID), panelChain(ctx, rt, i.ChannelID))) == 0 && !rt.Policy.Can(actor, kindRevoke) && !rt.Policy.Can(actor, kindHistory) {
			return "你没有处罚的权限。"
		}
		return ""
	},
	view: func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject) panelView {
		thread := inThread(ctx, rt, i.ChannelID)
		chain := panelChain(ctx, rt, i.ChannelID)
		_, tmax := rt.Policy.Limit(actor, "timeout", chain)
		_, wmax := rt.Policy.Limit(actor, "warn", chain)
		return panelView{inThread: thread, kinds: allowedKinds(rt, actor, thread, chain),
			canRevoke: rt.Policy.Can(actor, kindRevoke), canPeek: rt.Policy.Can(actor, kindHistory),
			maxDur: map[string]time.Duration{"timeout": durCap(tmax, maxTimeout), "warn": wmax}}
	},
	history:   loadHistory,
	reasons:   panelReasons,
	notMember: "现在不在服务器里（只能封禁、申请封禁或解封）",
	check: func(_ context.Context, _ *core.Runtime, _ *discordgo.InteractionCreate, kind string, d, _ time.Duration) string {
		if kind == "timeout" && d > maxTimeout {
			return "❌ Discord 的禁言最长 28 天，更长的请用封禁。"
		}
		return ""
	},
	propose: func(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, a *core.Action) {
		rt.Propose(ctx, i, a)
	},
}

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
	inThread  bool
	kinds     []string // 种类下拉里列哪些
	canRevoke bool
	canPeek   bool                     // 面板顶部显示最近 5 条记录
	maxDur    map[string]time.Duration // 时长上限（按种类），没有就是不限
	hint      map[string]string        // 种类说明的替换（中层面板写上限）
	revocable []int64                  // 查记录时，配「撤销」按钮的记录编号
}

// historyView 查记录模式下面板顶部要显示的东西。
type historyView struct {
	on     bool
	denied string // 不能查时的原因
	list   []*store.Punishment
}

// loadHistory 查记录：和原来的 /处罚 记录一样按能力表 history 查权限，查了记一笔日志。
func loadHistory(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject, uid string) historyView {
	hv := historyView{on: true}
	a := &core.Action{Kind: kindHistory, GuildID: i.GuildID, ChannelID: i.ChannelID, ActorID: actor.UserID, Targets: []string{uid}}
	req, err := historyAction{}.Request(ctx, rt, a, actor)
	if err != nil {
		hv.denied = "出错了：" + err.Error()
		return hv
	}
	req.Action, req.Actor = kindHistory, actor
	if d := rt.Policy.Check(req); !d.Allowed {
		hv.denied = d.Reason
		return hv
	}
	_ = rt.Store.Log(ctx, a.ID, a.ActorID, "query", a)
	list, err := rt.Store.ListPunishments(ctx, uid, 20)
	if err != nil {
		hv.denied = "查询出错：" + err.Error()
		return hv
	}
	hv.list = list
	return hv
}

// revocableIDs 记录里还没撤销的（从新到旧），最多 n 条。
func revocableIDs(list []*store.Punishment, n int) []int64 {
	var out []int64
	for _, p := range list {
		if p.RevokedAt.IsZero() && len(out) < n {
			out = append(out, p.ID)
		}
	}
	return out
}

// panelEmbed 面板顶部：对象是谁、现在的状态、最近的处罚记录（有查记录权限才显示）。
// 查记录模式下列出最近 20 条。
func panelEmbed(ctx context.Context, rt *core.Runtime, sp *panelSpec, guildID string, v panelView, target *discordgo.User, msgID, channelID string, hv historyView) *discordgo.MessageEmbed {
	note := ""
	if sp.note != nil {
		if n := sp.note(v); n != "" {
			note = "\n\n" + n
		}
	}
	if target == nil {
		return &discordgo.MessageEmbed{
			Title:       sp.title,
			Description: "先在下面选人（已经不在服务器的点「输入用户 ID」），再选处罚种类。查记录、撤销用 /查记录。" + note,
			Color:       0xE04040,
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "对象：<@%s>（`%s`）\n", target.ID, target.ID)
	mem, err := rt.Member(ctx, guildID, target.ID)
	switch {
	case err != nil:
		fmt.Fprintf(&b, "查成员失败：%s\n", err)
	case mem == nil:
		b.WriteString(sp.notMember + "\n")
	default:
		if mem.CommunicationDisabledUntil != nil && mem.CommunicationDisabledUntil.After(time.Now()) {
			fmt.Fprintf(&b, "正在禁言中，到 <t:%d:f>\n", mem.CommunicationDisabledUntil.Unix())
		}
		if !mem.JoinedAt.IsZero() {
			fmt.Fprintf(&b, "加入时间：<t:%d:D>\n", mem.JoinedAt.Unix())
		}
	}
	if msgID != "" {
		fmt.Fprintf(&b, "来自消息：%s\n", messageLink(guildID, channelID, msgID))
	}
	title := sp.title
	switch {
	case hv.on:
		title = "处罚记录"
		b.WriteString("\n")
		if hv.denied != "" {
			b.WriteString("❌ " + hv.denied)
		} else {
			b.WriteString(FormatHistory(target.ID, hv.list, time.Now()))
			b.WriteString("\n下面是最近 5 条的「改理由」「撤销」按钮。更早的用 /管理 改理由 编号（中层用 /中层 改理由）。")
		}
	default:
		if v.canPeek {
			list, err := rt.Store.ListPunishments(ctx, target.ID, 5)
			if err == nil {
				b.WriteString("\n")
				b.WriteString(FormatHistory(target.ID, list, time.Now()))
			}
		}
		b.WriteString(note)
	}
	return &discordgo.MessageEmbed{
		Title:       title,
		Description: truncate(b.String(), 4000),
		Color:       0xE04040,
		Thumbnail:   &discordgo.MessageEmbedThumbnail{URL: target.AvatarURL("64")},
	}
}

func messageLink(guildID, channelID, msgID string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", guildID, channelID, msgID)
}

// panelReasons 面板里列的常用理由：选了种类就按那个种类，没选就用全局常用理由。
func panelReasons(rt *core.Runtime, actor policy.Subject, kind string) (list []string, only bool) {
	if kind == "" {
		return rt.Cfg.Reasons, false
	}
	return rt.Policy.ReasonPresets(actor, kind)
}

// ---- 撤销 ----

const (
	revokeNumberID      = prPrefix + "n"  // 按编号撤销按钮
	revokeNumberModalID = prPrefix + "mn" // 按编号撤销的表单
)

// revokeID 某条记录的撤销按钮（op=b）或表单（op=m）。
func revokeID(op string, pid int64) string { return fmt.Sprintf("%s%s:%d", prPrefix, op, pid) }

// parseRevokeID 拆撤销按钮、表单的 custom_id。按编号撤销的 pid 为 0。
func parseRevokeID(id string) (op string, pid int64, ok bool) {
	if !strings.HasPrefix(id, prPrefix) {
		return "", 0, false
	}
	parts := strings.Split(strings.TrimPrefix(id, prPrefix), ":")
	switch {
	case len(parts) == 1 && (parts[0] == "n" || parts[0] == "mn"):
		return parts[0], 0, true
	case len(parts) == 2 && (parts[0] == "b" || parts[0] == "m"):
		n, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || n <= 0 {
			return "", 0, false
		}
		return parts[0], n, true
	}
	return "", 0, false
}

func revokeRows(ids []int64) []discordgo.MessageComponent {
	var rows []discordgo.MessageComponent
	for start := 0; start < len(ids); start += 5 {
		var btns []discordgo.MessageComponent
		for _, id := range ids[start:min(start+5, len(ids))] {
			btns = append(btns, discordgo.Button{Label: fmt.Sprintf("撤销 %d", id), Style: discordgo.SecondaryButton, CustomID: revokeID("b", id)})
		}
		rows = append(rows, discordgo.ActionsRow{Components: btns})
	}
	return rows
}

// handleRevokeComponent 撤销按钮和表单：表单填撤销理由（按编号撤销还要填编号），
// 然后和原来的 /处罚 撤销 一样交给统一流程（能力表 revoke：原处罚人或职务更高的人）。
func handleRevokeComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, customID string) {
	op, pid, ok := parseRevokeID(customID)
	if !ok || i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新打开。")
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
