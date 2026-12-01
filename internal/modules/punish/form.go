package punish

// 处罚表单：右键「处罚」、/管理 处罚、/中层 处罚 点完直接弹表单，
// 表单正好 5 项：种类（下拉）、时长（手填）、同时警告 / 删几天消息（手填）、常用理由（下拉，默认不选）、理由补充。
// 交了表单出确认卡（确认 / 改 / 取消），「改」带着原内容重新弹表单。依据和经过不再填：
// 从消息右键打开时，那条消息的链接自动记成依据。
//
// 没有预先选人（/管理 处罚 不带用户）时先出一个只有自己看得到的选人小面板，选好人再弹表单。
//
// custom_id：
//   <前缀>F:<对象>:<消息或->:<旧操作或->   表单
//   <前缀>E:<操作编号>                      确认卡上的「改」（core 加在确认卡上）
//   <前缀>R:<对象>:<消息或->               表单填错后的「重新填写」（带着刚才填的）
// 前缀是 pn:（/处罚）或 mp:（/中层）。

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/threads"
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
	Preset string `json:"p,omitempty"`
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

// formKinds 表单「种类」下拉里列哪些：能做的处罚，加上查记录。
func formKinds(v panelView) []string {
	out := slices.Clone(v.kinds)
	if i := slices.Index(out, "ban"); i >= 0 && !slices.Contains(out, kindBanQuiet) {
		out = slices.Insert(out, i+1, kindBanQuiet)
	}
	if v.canPeek && !slices.Contains(out, kindHistory) {
		out = append(out, kindHistory)
	}
	return out
}

// formPresets 常用理由下拉：表单弹出时还不知道选哪个种类，列出所有能选种类的常用理由（去重，最多 25 条）。
func formPresets(rt *core.Runtime, sp *panelSpec, actor policy.Subject, kinds []string) []string {
	var out []string
	for _, k := range kinds {
		if !punishKinds[k] {
			continue
		}
		list, _ := sp.reasons(rt, actor, k)
		for _, r := range list {
			if r != "其他" && r != "" && !slices.Contains(out, r) && len(out) < 25 {
				out = append(out, r)
			}
		}
	}
	return out
}

// formModal 组表单。
func formModal(rt *core.Runtime, sp *panelSpec, actor policy.Subject, v panelView, customID, title string, d formDraft) *discordgo.InteractionResponseData {
	kinds := formKinds(v)
	var kindOpts []discordgo.SelectMenuOption
	for _, k := range kinds {
		hint := panelKindHint[k]
		if h, ok := v.hint[k]; ok {
			hint = h
		}
		kindOpts = append(kindOpts, discordgo.SelectMenuOption{Label: kindLabel(k), Value: k, Description: truncate(hint, 100), Default: k == d.Kind})
	}
	comps := []discordgo.MessageComponent{
		core.ModalLabel{Label: "种类", Component: core.ModalSelect{CustomID: fKind, Placeholder: "选择处罚种类", Options: kindOpts, Required: true}},
	}

	durDesc := "禁言、警告、帖内禁言要填，如 30m、1h、1d、7天"
	var caps []string
	if lim := v.maxDur["timeout"]; lim > 0 && slices.Contains(kinds, "timeout") {
		caps = append(caps, "禁言最长 "+config.HumanDuration(lim))
	}
	if lim := v.maxDur["warn"]; lim > 0 && slices.Contains(kinds, "warn") {
		caps = append(caps, "警告最长 "+config.HumanDuration(lim))
	}
	if len(caps) > 0 {
		durDesc += "；" + strings.Join(caps, "，")
	}
	comps = append(comps, core.ModalLabel{Label: "时长", Description: truncate(durDesc, 100),
		Component: core.ModalText{CustomID: fDuration, Style: discordgo.TextInputShort, Value: d.Dur, Placeholder: "如 1h", MaxLength: 20}})

	canWarn := slices.Contains(kinds, "timeout") && slices.Contains(v.kinds, "warn")
	canBan := slices.Contains(kinds, "ban") // 「封禁（不公示）」跟着封禁一起出现
	switch {
	case canWarn && canBan:
		comps = append(comps, core.ModalLabel{Label: "同时警告 / 删几天消息", Description: "禁言时填警告时长，如 7d，留空不警告；封禁时填删几天的消息 0-7，留空不删",
			Component: core.ModalText{CustomID: fWarn, Style: discordgo.TextInputShort, Value: d.Warn, Placeholder: "留空 = 不警告 / 不删", MaxLength: 20}})
	case canWarn:
		comps = append(comps, core.ModalLabel{Label: "同时警告", Description: "只对禁言有效，填警告时长，如 7d；留空不警告",
			Component: core.ModalText{CustomID: fWarn, Style: discordgo.TextInputShort, Value: d.Warn, Placeholder: "留空 = 不警告", MaxLength: 20}})
	case canBan:
		comps = append(comps, core.ModalLabel{Label: "删几天消息", Description: "只对封禁有效，填 0-7；留空不删",
			Component: core.ModalText{CustomID: fWarn, Style: discordgo.TextInputShort, Value: d.Warn, Placeholder: "留空 = 不删", MaxLength: 2}})
	}

	if presets := formPresets(rt, sp, actor, kinds); len(presets) > 0 {
		var opts []discordgo.SelectMenuOption
		for _, r := range presets {
			opts = append(opts, discordgo.SelectMenuOption{Label: truncate(r, 100), Value: truncate(r, 100), Default: r == d.Preset})
		}
		comps = append(comps, core.ModalLabel{Label: "常用理由", Description: "默认不选；不选就用下面的理由补充",
			Component: core.ModalSelect{CustomID: fPreset, Placeholder: "无（不选就用理由补充）", Options: opts}})
	}
	comps = append(comps, core.ModalLabel{Label: "理由补充（公开）", Description: "没选常用理由时必填；会写进公示和私信（不公示的封禁只进留痕区和私信）",
		Component: core.ModalText{CustomID: fReason, Style: discordgo.TextInputShort, Value: d.Reason, MaxLength: 300}})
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
	if len(formKinds(v)) == 0 {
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
	data := formModal(rt, sp, actor, v, formID(sp.prefix, target.ID, msg, old), "处罚 "+name, d)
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

// submitForm 表单提交：检查、组装成操作，交给统一流程（出确认卡）。填错了回一句话加「重新填写」。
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
	kind := d.Kind
	switch {
	case kind == "":
		fail("请选处罚种类。")
		return
	case !slices.Contains(formKinds(v), kind):
		fail("你不能用「" + kindLabel(kind) + "」。")
		return
	case kind == kindHistory:
		showHistory(ctx, rt, sp, i, actor, target, v)
		return
	case threadOnlyKind(kind) && !v.inThread:
		fail("「" + kindLabel(kind) + "」只能在帖子里用。")
		return
	}

	quiet := false
	if kind == kindBanQuiet {
		kind, quiet = "ban", true
	}
	reason, detail, why := composeReason(rt, sp, actor, kind, d)
	if why != "" {
		fail(why)
		return
	}

	ref := ""
	if msg != "" {
		ref = messageLink(i.GuildID, i.ChannelID, msg)
	}
	var a *core.Action
	switch kind {
	case kindThreadMute, kindThreadUnmute:
		var dur time.Duration
		if kind == kindThreadMute {
			var err error
			if dur, err = parseFormDuration(d.Dur); err != nil {
				fail(err.Error())
				return
			}
			if dur < time.Minute {
				fail("时长至少 1 分钟。")
				return
			}
		}
		// 帖子就是打开表单的频道（threads 模块会再查一次它是不是帖子）
		a = threads.MuteAction(i.ChannelID, target, dur, reason, kind == kindThreadUnmute)
	case fourword.KindPunish, fourword.KindRestore:
		if !rt.Cfg.FourWord.Enabled() {
			rt.ReplyEphemeral(i, "❌ 请先配置正常身份组和处罚身份组。（配置文件的 four_word）")
			return
		}
		a = fourword.Action(kind == fourword.KindPunish, target, reason)
	case KindAffPunish, KindAffBackfill:
		a = AffAction(kind == KindAffBackfill, target, reason, ref, detail)
	default:
		a = &core.Action{Kind: kind, Targets: []string{target}, Reason: reason, Ref: ref, Extra: map[string]string{}}
		if detail != "" {
			a.Extra["detail"] = detail
		}
		if needsDuration(kind) {
			dur, err := parseFormDuration(d.Dur)
			if err != nil {
				fail(err.Error())
				return
			}
			a.Duration = dur
		}
		var w time.Duration
		switch kind {
		case "timeout":
			var err error
			if w, err = parseWarnDuration(d.Warn); err != nil {
				fail("同时警告的时长没看懂：" + err.Error() + "（可以写 7d、30天，留空不警告）")
				return
			}
			if w > 0 && !slices.Contains(v.kinds, "warn") {
				fail("你没有警告的权限，同时警告请留空。")
				return
			}
			setAttachedWarn(a, w)
		case "ban":
			n := 0
			if d.Warn != "" {
				var err error
				if n, err = strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(d.Warn, "天"), "d")); err != nil || n < 0 || n > 7 {
					fail("删几天消息要填 0 到 7。")
					return
				}
			}
			a.Extra["delete_days"] = strconv.Itoa(n)
			if quiet {
				a.Extra[ExtraQuiet] = "1"
			}
		}
		if sp.check != nil {
			if why := sp.check(ctx, rt, i, kind, a.Duration, w); why != "" {
				fail(strings.TrimPrefix(why, "❌ "))
				return
			}
		}
	}
	if a.Extra == nil {
		a.Extra = map[string]string{}
	}
	if b, err := json.Marshal(d); err == nil {
		a.Extra[extraForm] = string(b)
	}
	if msg != "" {
		a.Extra["form_msg"] = msg
	}
	a.Extra[core.ExtraEditPrefix] = sp.prefix + "E:"
	if old != "" {
		rt.CancelPending(ctx, old, "发起人改了内容重新提交")
	}
	sp.propose(ctx, rt, i, a)
}

// parseFormDuration 必填的时长。
func parseFormDuration(s string) (time.Duration, error) {
	if strings.TrimSpace(s) == "" {
		return 0, fmt.Errorf("请填时长（如 30m、1h、1d、7天）。")
	}
	d, err := config.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("时长没看懂：%s（可以写 30m、2h、1d、7天）", err)
	}
	return d, nil
}

// composeReason 按「常用理由 + 理由补充」得出公开理由。返回理由、额外说明（只进日志）和填错的原因。
//   - 选了常用理由：理由就是它；同时填了补充就接在后面（「刷屏；在作品区连发十条」）。
//   - 没选：用理由补充。
//   - 这个种类只能用限定理由（比如反商业化委员会申请封禁）：必须选限定的那几条，补充写进额外说明。
//   - 原来那七种处罚理由必填；aff 不填用默认，四字、帖内禁言可以不填。
func composeReason(rt *core.Runtime, sp *panelSpec, actor policy.Subject, kind string, d formDraft) (reason, detail, why string) {
	list, only := sp.reasons(rt, actor, kind)
	preset, extra := strings.TrimSpace(d.Preset), strings.TrimSpace(d.Reason)
	if only {
		if preset == "" || !slices.Contains(list, preset) {
			return "", "", fmt.Sprintf("「%s」只能选这些常用理由：%s", kindLabel(kind), strings.Join(list, "、"))
		}
		return preset, extra, ""
	}
	switch {
	case preset != "" && extra != "":
		reason = preset + "；" + extra
	case preset != "":
		reason = preset
	default:
		reason = extra
	}
	if reason == "" && punishKinds[kind] {
		return "", "", "请选一个常用理由，或者填理由补充。"
	}
	return truncate(reason, 300), "", ""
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

// showHistory 表单里选了「查记录」：回一条只有自己看得到的记录，每条带「改理由」「撤销」。
func showHistory(ctx context.Context, rt *core.Runtime, sp *panelSpec, i *discordgo.InteractionCreate, actor policy.Subject, target string, v panelView) {
	rt.Defer(i)
	u := lookupUser(ctx, rt, target)
	hv := sp.history(ctx, rt, i, actor, target)
	embed := panelEmbed(ctx, rt, sp, i.GuildID, v, u, "", i.ChannelID, hv)
	var comps []discordgo.MessageComponent
	if hv.denied == "" {
		comps = recordRows(ctx, rt, i.GuildID, actor, hv.list)
	}
	empty := ""
	embeds := []*discordgo.MessageEmbed{embed}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &empty, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("发处罚记录失败", "err", err)
	}
}
