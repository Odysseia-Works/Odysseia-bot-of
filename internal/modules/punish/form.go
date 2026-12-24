package punish

// 处罚表单：右键「处罚」、/管理 处罚、/中层 处罚 点完直接弹表单（一步，没有先选违规类型的小面板）。
// 表单最多 5 项（Discord 上限），看发起人能做什么出现：
//   违规类型（下拉，默认空白，配置 punish.presets 里有能用的才出现）、处罚种类（下拉：禁言 + 警告期 /
//   单纯警告期 / 封禁 / 封禁（不公示）/ 封禁并删 1 天、7 天消息；中层只有前两种）、禁言时长、警告期、理由（手填，必填）。
// 违规类型空白＝全部手填。选了违规类型：留空的处罚种类、禁言时长、警告期、理由提交时按违规类型补上，
// 填了的以填的为准（Discord 弹窗里选了下拉不能当场改别的格子，所以在提交时补）。aff、四字是特殊的违规类型：
// 处罚由 bot 自动定，处罚种类、时长两格不看。
// 公示、私信、处罚记录里写的就是这里的理由（没有常用理由下拉了）。
// 交了表单出确认卡（确认 / 改 / 取消），「改」带着补好的内容重新弹表单，可以再手动改。
// 依据不用填：从消息右键打开时，那条消息的链接自动记成依据。
//
// 没有预先选人（/管理 处罚 不带用户）时先出一个只有自己看得到的选人小面板，选好人再弹表单。
//
// custom_id：
//   <前缀>F:<对象>:<消息或->:<旧操作或->   表单
//   <前缀>E:<操作编号>                      确认卡上的「改」（core 加在确认卡上）
//   <前缀>R:<对象>:<消息或->               表单填错后的「重新填写」（带着刚才填的）
// 前缀是 pn:；以前 /中层 面板用 mp:，现在换成 pn: 处理（见 mid.go HandleMidComponent）。
//
// 表单里的格子 custom_id 沿用以前的：duration＝禁言时长，warn＝警告期，preset＝违规类型（以前是常用理由），
// 以前开着没交的旧表单交上来也能读（单纯警告期只填了 duration 也认）。

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	fKind   = "kind"
	fPreset = "preset"

	extraForm = "form" // Action.Extra 里存表单原样（「改」的时候预填）
)

// formDraft 表单里填的东西（原样，没解析）。
type formDraft struct {
	Kind   string `json:"k,omitempty"`
	Dur    string `json:"d,omitempty"`
	Warn   string `json:"w,omitempty"`
	Preset string `json:"p,omitempty"` // 违规类型名称（以前是常用理由，旧卡上的值对不上任何违规类型时会提示重选）
	Reason string `json:"r,omitempty"`
}

// 表单填错时记下刚才填的，「重新填写」用。按人记，20 分钟后作废。
var drafts sync.Map // 用户 ID → savedDraft

type savedDraft struct {
	d  formDraft
	at time.Time
}

func saveDraft(uid string, d formDraft) { drafts.Store(uid, savedDraft{d, time.Now()}) }

func loadDraft(uid string) formDraft {
	if v, ok := drafts.Load(uid); ok {
		if s := v.(savedDraft); time.Since(s.at) < 20*time.Minute {
			return s.d
		}
	}
	return formDraft{}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func undash(s string) string {
	if s == "-" {
		return ""
	}
	return s
}

func formID(prefix, target, msg, old string) string {
	return prefix + "F:" + target + ":" + dash(msg) + ":" + dash(old)
}

func redoID(prefix, target, msg string) string { return prefix + "R:" + target + ":" + dash(msg) }

// parseFormID 拆 F: 和 R: 两种 custom_id。
func parseFormID(prefix, id string) (op, target, msg, old string, ok bool) {
	rest, found := strings.CutPrefix(id, prefix)
	if !found {
		return "", "", "", "", false
	}
	parts := strings.Split(rest, ":")
	switch {
	case len(parts) == 4 && parts[0] == "F" && parts[1] != "":
		return "F", parts[1], undash(parts[2]), undash(parts[3]), true
	case len(parts) == 3 && parts[0] == "R" && parts[1] != "":
		return "R", parts[1], undash(parts[2]), "", true
	}
	return "", "", "", "", false
}

// formKinds 表单「处罚种类」下拉里列哪些：禁言 + 警告期、单纯警告期；能踢出的再加踢出并删消息的两种，能封禁的再加封禁的四种。
func formKinds(v panelView) []string {
	var out []string
	for _, k := range v.kinds {
		out = append(out, k)
		switch k {
		case "kick":
			out = append(out, kindKickDel1, kindKickDel7)
		case "ban":
			out = append(out, kindBanQuiet, kindBanDel1, kindBanDel7)
		}
	}
	return out
}

// visiblePresets 发起人在面板里看得到的违规类型：配置里的 roles 过滤；aff、四字还要有对应能力（can），
// 四字还要配置了 four_word（fourWordOn）。
func visiblePresets(cfg *config.Config, actor policy.Subject, can func(action string) bool, fourWordOn bool) []config.PunishPreset {
	var out []config.PunishPreset
	for _, p := range cfg.Punish.Presets {
		if !p.VisibleTo(actor.RoleIDs) {
			continue
		}
		switch p.Kind() {
		case config.PresetAff:
			if !can(KindAffPunish) {
				continue
			}
		case config.PresetFourWord:
			if !fourWordOn || !can(fourword.KindPunish) {
				continue
			}
		}
		out = append(out, p)
	}
	return out
}

func findPreset(list []config.PunishPreset, name string) (config.PunishPreset, bool) {
	name = strings.TrimSpace(name)
	for _, p := range list {
		if strings.TrimSpace(p.Name) == name {
			return p, true
		}
	}
	return config.PunishPreset{}, false
}

// shortDur 把时长写成表单能读回来的样子，如 2d、1d12h、30m。
func shortDur(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	var b strings.Builder
	if n := d / (24 * time.Hour); n > 0 {
		fmt.Fprintf(&b, "%dd", n)
		d -= n * 24 * time.Hour
	}
	if n := d / time.Hour; n > 0 {
		fmt.Fprintf(&b, "%dh", n)
		d -= n * time.Hour
	}
	if n := d / time.Minute; n > 0 {
		fmt.Fprintf(&b, "%dm", n)
	}
	return b.String()
}

// applyPreset 选了违规类型：把表单里留空的处罚种类、禁言时长、警告期、理由按违规类型补上（填了的以填的为准）。
// 返回补好的表单和违规类型；违规类型不存在（或看不到）时返回原因。
// aff、四字的处罚由 bot 自动定，只补理由（aff 的理由留空，执行时用 aff 配置里的默认理由）。
func applyPreset(d formDraft, presets []config.PunishPreset) (formDraft, config.PunishPreset, string) {
	if strings.TrimSpace(d.Preset) == "" {
		d.Preset = ""
		return d, config.PunishPreset{}, ""
	}
	p, ok := findPreset(presets, d.Preset)
	if !ok {
		return d, p, "没有「" + d.Preset + "」这个违规类型（或你不能用），请重新选。"
	}
	d.Preset = strings.TrimSpace(p.Name)
	switch p.Kind() {
	case config.PresetAff:
		return d, p, ""
	case config.PresetFourWord:
	default:
		if d.Kind == "" {
			d.Kind = "warn"
			if p.Mute > 0 {
				d.Kind = "timeout"
			}
		}
		switch d.Kind {
		case "timeout":
			if d.Dur == "" {
				d.Dur = shortDur(p.Mute.D())
			}
			if d.Warn == "" {
				d.Warn = shortDur(p.Warn.D())
			}
		case "warn":
			if d.Warn == "" {
				d.Warn = shortDur(p.Warn.D())
			}
		}
	}
	if strings.TrimSpace(d.Reason) == "" {
		d.Reason = d.Preset
	}
	return d, p, ""
}

// formModal 组表单。最多 5 项（Discord 上限）：
// 违规类型（有能用的才出现）、处罚种类、禁言时长（能禁言才出现）、警告期（能警告才出现）、理由。
func formModal(v panelView, customID, title string, d formDraft) *discordgo.InteractionResponseData {
	kinds := formKinds(v)
	hasPresets := len(v.presets) > 0
	var comps []discordgo.MessageComponent
	if hasPresets {
		var opts []discordgo.SelectMenuOption
		for _, p := range v.presets {
			desc := p.Description
			if desc == "" {
				desc = p.Summary()
			}
			opts = append(opts, discordgo.SelectMenuOption{Label: truncate(p.Name, 100), Value: truncate(p.Name, 100),
				Description: truncate(desc, 100), Default: strings.TrimSpace(p.Name) == d.Preset})
		}
		comps = append(comps, core.ModalLabel{Label: "违规类型（可不选）", Description: "选了：下面留空的格子提交时按预设填入；填了的以填的为准",
			Component: core.ModalSelect{CustomID: fPreset, Placeholder: "不选", Options: opts}})
	}
	if len(kinds) > 0 {
		var kindOpts []discordgo.SelectMenuOption
		for _, k := range kinds {
			hint := panelKindHint[k]
			if h, ok := v.hint[k]; ok {
				hint = h
			}
			kindOpts = append(kindOpts, discordgo.SelectMenuOption{Label: formLabel(k), Value: k, Description: truncate(hint, 100), Default: k == d.Kind})
		}
		kindSel := core.ModalLabel{Label: "处罚种类", Component: core.ModalSelect{CustomID: fKind, Placeholder: "选择处罚种类", Options: kindOpts,
			Required: !hasPresets && len(kinds) > 1}}
		if hasPresets {
			kindSel.Description = "没选违规类型时必选；aff、四字不看这一格"
		}
		comps = append(comps, kindSel)
	}
	if slices.Contains(kinds, "timeout") {
		desc := "如 30m、1h、2d；只写数字按天算"
		if lim := v.maxDur["timeout"]; lim > 0 {
			desc += "；最长 " + config.HumanDuration(lim)
		}
		comps = append(comps, core.ModalLabel{Label: "禁言时长", Description: desc,
			Component: core.ModalText{CustomID: fDuration, Style: discordgo.TextInputShort, Value: d.Dur, Placeholder: "如 1h", MaxLength: 20}})
	}
	if slices.Contains(kinds, "warn") {
		desc := "禁言时留空＝不警告；单纯警告期必填；只写数字按天算"
		if lim := v.maxDur["warn"]; lim > 0 {
			desc += "；最长 " + config.HumanDuration(lim)
		}
		comps = append(comps, core.ModalLabel{Label: "警告期", Description: desc,
			Component: core.ModalText{CustomID: fWarn, Style: discordgo.TextInputShort, Value: d.Warn, Placeholder: "如 7d", MaxLength: 20}})
	}
	reasonDesc := "必填，会写进公示、私信和处罚记录"
	if hasPresets {
		reasonDesc = "必填；选了违规类型、这里留空就用类型名称。会写进公示、私信和处罚记录"
	}
	comps = append(comps, core.ModalLabel{Label: "理由（公开）", Description: truncate(reasonDesc, 100),
		Component: core.ModalText{CustomID: fReason, Style: discordgo.TextInputShort, Value: d.Reason, Required: !hasPresets, MaxLength: 300,
			Placeholder: "手动填写处罚理由"}})
	return &discordgo.InteractionResponseData{CustomID: customID, Title: truncate(title, 45), Components: comps}
}

// openForm 弹出处罚表单。必须是这个交互的第一个回应（不能先 Defer）。
func openForm(ctx context.Context, rt *core.Runtime, sp *panelSpec, i *discordgo.InteractionCreate, target *discordgo.User, msg, old string, d formDraft) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	actor := core.SubjectOf(i.Member)
	if why := targetProblem(actor.UserID, target); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	if why := sp.gate(ctx, rt, i, actor); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	v := sp.view(ctx, rt, i, actor)
	if len(formKinds(v)) == 0 && len(v.presets) == 0 {
		rt.ReplyEphemeral(i, "你没有处罚的权限。")
		return
	}
	name := target.GlobalName
	if name == "" {
		name = target.Username
	}
	if name == "" {
		name = target.ID
	}
	data := formModal(v, formID(sp.prefix, target.ID, msg, old), "处罚 "+name, d)
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: data}); err != nil {
		rt.Log.Warn("弹出处罚表单失败", "err", err)
	}
}

// lookupUser 按 ID 查用户资料（表单标题用），查不到就只有 ID。
func lookupUser(ctx context.Context, rt *core.Runtime, uid string) *discordgo.User {
	if u, err := rt.S.User(uid, discordgo.WithContext(ctx)); err == nil && u != nil {
		return u
	}
	return &discordgo.User{ID: uid}
}

// handleFormComponent 表单、「改」「重新填写」。不是的返回 false。
func handleFormComponent(ctx context.Context, rt *core.Runtime, sp *panelSpec, i *discordgo.InteractionCreate, customID string) bool {
	if i.Member == nil || i.Member.User == nil {
		return false
	}
	if aid, ok := strings.CutPrefix(customID, sp.prefix+"E:"); ok {
		a, err := rt.PendingAction(ctx, aid, i.Member.User.ID)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return true
		}
		var d formDraft
		_ = json.Unmarshal([]byte(a.Extra[extraForm]), &d)
		target := ""
		if len(a.Targets) > 0 {
			target = a.Targets[0]
		}
		if target == "" {
			rt.ReplyEphemeral(i, "❌ 这张卡不能改，请取消后重新发起。")
			return true
		}
		openForm(ctx, rt, sp, i, lookupUser(ctx, rt, target), a.Extra["form_msg"], aid, d)
		return true
	}
	op, target, msg, old, ok := parseFormID(sp.prefix, customID)
	if !ok {
		return false
	}
	switch op {
	case "R":
		openForm(ctx, rt, sp, i, lookupUser(ctx, rt, target), msg, "", loadDraft(i.Member.User.ID))
	case "F":
		submitForm(ctx, rt, sp, i, target, msg, old)
	}
	return true
}

// submitForm 表单提交：按违规类型补上留空的格子，检查、组装成操作，交给统一流程（出确认卡）。
// 填错了回一句话加「重新填写」。
func submitForm(ctx context.Context, rt *core.Runtime, sp *panelSpec, i *discordgo.InteractionCreate, target, msg, old string) {
	f := modalValues(i.ModalSubmitData())
	d := formDraft{Kind: f[fKind], Dur: f[fDuration], Warn: f[fWarn], Preset: f[fPreset], Reason: f[fReason]}
	actor := core.SubjectOf(i.Member)
	saveDraft(actor.UserID, d)
	fail := func(why string) {
		comps := []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "重新填写", Style: discordgo.PrimaryButton, CustomID: redoID(sp.prefix, target, msg)},
		}}}
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "❌ " + why + "\n点「重新填写」，刚才填的都还在。", Components: comps,
				Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: &discordgo.MessageAllowedMentions{}},
		})
	}
	if why := sp.gate(ctx, rt, i, actor); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	v := sp.view(ctx, rt, i, actor)
	d, preset, why := applyPreset(d, v.presets)
	saveDraft(actor.UserID, d) // 「重新填写」带着按违规类型补上的内容，方便改
	if why != "" {
		fail(why)
		return
	}
	a, why := buildFormAction(rt, actor, v, d, preset, target)
	if why != "" {
		fail(why)
		return
	}
	if a == nil {
		return
	}
	if msg != "" {
		a.Ref = messageLink(i.GuildID, i.ChannelID, msg)
	}
	if a.Duration > 0 || attachedWarn(a) > 0 {
		if why := checkDuration(ctx, rt, i, v, a.Kind, a.Duration, attachedWarn(a)); why != "" {
			fail(why)
			return
		}
	}
	if v.mid[a.Kind] {
		a.Kind = midKinds[a.Kind] // 中层：换成 mid_*，执行时再换回来（见 mid.go）
	}
	if b, err := json.Marshal(d); err == nil {
		a.Extra[extraForm] = string(b)
	}
	if msg != "" {
		a.Extra["form_msg"] = msg
	}
	if d.Preset != "" {
		a.Extra[extraPreset] = d.Preset // 确认卡上写「违规类型」，日志里也留着
	}
	a.Extra[core.ExtraEditPrefix] = sp.prefix + "E:"
	if old != "" {
		rt.CancelPending(ctx, old, "发起人改了内容重新提交")
	}
	rt.Propose(ctx, i, a)
}

// extraPreset Action.Extra 里记违规类型名称。
const extraPreset = "preset"

// buildFormAction 按表单（已补好违规类型）组装操作，不碰 Discord。填错了返回原因。
func buildFormAction(rt *core.Runtime, actor policy.Subject, v panelView, d formDraft, preset config.PunishPreset, target string) (*core.Action, string) {
	switch preset.Kind() {
	case config.PresetAff:
		if strings.TrimSpace(d.Preset) != "" {
			a := AffAction(false, target, d.Reason, "", "")
			return a, ""
		}
	case config.PresetFourWord:
		if strings.TrimSpace(d.Preset) != "" {
			a := fourword.Action(true, target, strings.TrimSpace(d.Reason))
			if a.Extra == nil {
				a.Extra = map[string]string{}
			}
			return a, ""
		}
	}
	kinds := formKinds(v)
	kind := d.Kind
	if kind == "" && len(kinds) == 1 {
		kind = kinds[0]
	}
	switch {
	case kind == "":
		return nil, "请选处罚种类（或选一个违规类型）。"
	case !slices.Contains(kinds, kind):
		return nil, "你不能用「" + formLabel(kind) + "」。"
	}
	reason, why := composeReason(func(k string) ([]string, bool) {
		act := kindAction(k)
		if v.mid[act] {
			act = midKinds[act]
		}
		return rt.Policy.ReasonPresets(actor, act)
	}, kind, d)
	if why != "" {
		return nil, why
	}
	a := &core.Action{Kind: kindAction(kind), Targets: []string{target}, Reason: reason, Extra: map[string]string{}}
	switch kind {
	case "timeout":
		dur, err := parseFormDuration(d.Dur)
		if err != nil {
			return nil, "禁言时长：" + err.Error()
		}
		a.Duration = dur
		w, err := parseWarnDuration(d.Warn)
		if err != nil {
			return nil, "警告期没看懂：" + err.Error() + "（可以写 7d、30天，留空不警告）"
		}
		if w > 0 && !slices.Contains(v.kinds, "warn") {
			return nil, "你没有警告的权限，警告期请留空。"
		}
		setAttachedWarn(a, w)
	case "warn":
		s := d.Warn
		if s == "" {
			s = d.Dur // 只填了上面那格（或旧版表单）也认
		}
		dur, err := parseFormDuration(s)
		if err != nil {
			return nil, "警告期：" + err.Error()
		}
		a.Duration = dur
	case "kick":
	case kindKickDel1:
		a.Extra["delete_days"] = "1"
	case kindKickDel7:
		a.Extra["delete_days"] = "7"
	default: // 封禁的几种
		days := map[string]string{kindBanDel1: "1", kindBanDel7: "7"}[kind]
		if days == "" {
			days = "0"
		}
		a.Extra["delete_days"] = days
		if kind == kindBanQuiet {
			a.Extra[ExtraQuiet] = "1"
		}
	}
	return a, ""
}

// parseFormDuration 必填的时长。
func parseFormDuration(s string) (time.Duration, error) {
	if strings.TrimSpace(s) == "" {
		return 0, fmt.Errorf("请填时长（如 30m、1h、1d、7天；只写数字按天算）。")
	}
	d, err := config.ParsePunishDuration(s)
	if err != nil {
		return 0, fmt.Errorf("时长没看懂：%s（可以写 30m、2h、1d、7天；只写数字按天算）", err)
	}
	return d, nil
}

// composeReason 理由就是表单里手填的（选了违规项、没填时已经换成违规项名称，见 applyPreset）。
// 返回理由和填错的原因。
//   - 能力表条目里限定了理由（restrict 第二个返回值为 true）：只能填限定的那几条。
//   - 原来那七种处罚理由必填；aff 不填用默认，四字、帖内禁言可以不填。
func composeReason(restrict func(kind string) ([]string, bool), kind string, d formDraft) (reason, why string) {
	reason = strings.TrimSpace(d.Reason)
	if list, only := restrict(kind); only && !slices.Contains(list, reason) {
		return "", fmt.Sprintf("「%s」的理由只能填：%s", kindLabel(kind), strings.Join(list, "、"))
	}
	if reason == "" && punishKinds[kind] {
		return "", "请填理由。"
	}
	return truncate(reason, 300), ""
}

// ---- 没预先选人：选人小面板 ----

// pickerMessage 选人小面板：选人后直接弹表单；不在服务器里的人点「输入用户 ID」。
func pickerMessage(sp *panelSpec, s panelState, chosen *discordgo.User, note string) (string, []discordgo.MessageComponent) {
	one := 1
	sel := discordgo.SelectMenu{MenuType: discordgo.UserSelectMenu, CustomID: sp.id(s, "u"),
		Placeholder: "选择处罚对象（选好就弹表单）", MinValues: &one, MaxValues: 1}
	btns := []discordgo.MessageComponent{
		discordgo.Button{Label: "输入用户 ID", Style: discordgo.SecondaryButton, CustomID: sp.id(s, "id")},
	}
	text := "**" + sp.title + "**\n选处罚对象，选好就弹出表单。已经不在服务器里的人点「输入用户 ID」。"
	if chosen != nil {
		btns = append([]discordgo.MessageComponent{discordgo.Button{Label: "填写处罚", Style: discordgo.DangerButton, CustomID: sp.id(s, "go")}}, btns...)
		text = fmt.Sprintf("**%s**\n对象：<@%s>（`%s`），点「填写处罚」。", sp.title, chosen.ID, chosen.ID)
	}
	text += "\n**撤销、解封、提前解除不在这里**：用 `/查记录`，查到人后选那条记录处理（离开了的人点「输入用户 ID」）。"
	if note != "" {
		text += "\n" + note
	}
	btns = append(btns, discordgo.Button{Label: "关闭", Style: discordgo.SecondaryButton, CustomID: sp.id(s, "x")})
	return text, []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{sel}},
		discordgo.ActionsRow{Components: btns},
	}
}

// ---- 查记录 ----
