package summary

// /总结 预设 …、/总结 讨论预设 … 和「使用预设」确认卡上的三个按钮、修改参数的表单。

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// custom_id：summary:<动作>:<p 个人预设|d 讨论预设>:<会话 ID>。会话存在数据库里，重启后照样能点。
const (
	idPrefix  = "summary:"
	actOK     = "ok"
	actEdit   = "ed"
	actCancel = "no"
	actModal  = "md"

	fStart = "startTime"
	fEnd   = "endTime"
	fModel = "model"
	fExtra = "extraPrompt"
)

func customID(act, kind, id string) string {
	k := "p"
	if kind == flowDiscussion {
		k = "d"
	}
	return idPrefix + act + ":" + k + ":" + id
}

// parseCustomID 拆 custom_id，返回动作、会话种类、会话 ID。
func parseCustomID(s string) (act, kind, id string, ok bool) {
	parts := strings.Split(strings.TrimPrefix(s, idPrefix), ":")
	if !strings.HasPrefix(s, idPrefix) || len(parts) != 3 || parts[2] == "" {
		return "", "", "", false
	}
	switch parts[1] {
	case "p":
		kind = flowPreset
	case "d":
		kind = flowDiscussion
	default:
		return "", "", "", false
	}
	switch parts[0] {
	case actOK, actEdit, actCancel, actModal:
	default:
		return "", "", "", false
	}
	return parts[0], kind, parts[2], true
}

func expiredText(kind string) string {
	if kind == flowDiscussion {
		return "❌ 该讨论专用预设会话已过期，请重新使用 `/总结 讨论预设 使用`。"
	}
	return "❌ 该预设会话已过期，请重新使用 `/总结 预设 使用`。"
}

// ---- 卡片 ----

type presetView struct {
	Name, Start, End, Model, Extra string
	ViewerID, OwnerID              string
	IsPublic                       bool
}

// presetEmbed 「使用预设」的确认卡：列出这次要用的参数。不显示接口地址和密钥。
func presetEmbed(v presetView, now time.Time) *discordgo.MessageEmbed {
	isOwner := v.OwnerID == "" || v.ViewerID == v.OwnerID
	title := "📋 预设「" + v.Name + "」参数确认"
	if v.IsPublic && !isOwner {
		title += " 🌍（公开预设）"
	}
	or := func(s, def string) string {
		if s == "" {
			return def
		}
		return truncField(s)
	}
	fields := []*discordgo.MessageEmbedField{
		{Name: "开始时间", Value: or(v.Start, "（未设置）"), Inline: true},
		{Name: "结束时间", Value: or(v.End, "（未设置）"), Inline: true},
		{Name: "模型", Value: or(v.Model, "（使用默认模型）"), Inline: true},
		{Name: "额外提示词", Value: or(v.Extra, "（无）")},
	}
	if v.IsPublic && !isOwner && v.OwnerID != "" {
		fields = append(fields, &discordgo.MessageEmbedField{Name: "创建者", Value: "<@" + v.OwnerID + ">", Inline: true})
	}
	color := 0x3498db
	if v.IsPublic {
		color = 0x2ecc71
	}
	return &discordgo.MessageEmbed{Color: color, Title: truncRunes(title, 256), Fields: fields,
		Footer: &discordgo.MessageEmbedFooter{Text: "请确认参数后点击下方按钮操作"}, Timestamp: now.Format(time.RFC3339)}
}

func flowView(f *flow, viewer string) presetView {
	v := presetView{Name: f.PresetName, Start: f.StartTime, End: f.EndTime, Model: f.Model, Extra: f.Extra, ViewerID: viewer}
	if f.Kind == flowPreset {
		v.OwnerID, v.IsPublic = f.OwnerID, f.IsPublic
	}
	return v
}

func flowButtons(kind, id string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "确认执行", Style: discordgo.SuccessButton, CustomID: customID(actOK, kind, id)},
		discordgo.Button{Label: "修改参数", Style: discordgo.PrimaryButton, CustomID: customID(actEdit, kind, id)},
		discordgo.Button{Label: "取消", Style: discordgo.SecondaryButton, CustomID: customID(actCancel, kind, id)},
	}}}
}

func textInput(id, label, value string, style discordgo.TextInputStyle, required bool, maxLen int) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
		CustomID: id, Label: label, Style: style, Value: truncRunes(value, maxLen), Required: required, MaxLength: maxLen,
	}}}
}

// editModal 「改参数」的表单。讨论预设的四项都可以留空（留空用默认时间）。
func editModal(f *flow) *discordgo.InteractionResponseData {
	req := f.Kind == flowPreset
	return &discordgo.InteractionResponseData{
		CustomID: customID(actModal, f.Kind, f.ID),
		Title:    "修改预设参数",
		Components: []discordgo.MessageComponent{
			textInput(fStart, "开始时间 (YYYY-MM-DD HH:mm)", f.StartTime, discordgo.TextInputShort, req, 100),
			textInput(fEnd, "结束时间 (YYYY-MM-DD HH:mm)", f.EndTime, discordgo.TextInputShort, req, 100),
			textInput(fModel, "模型 (留空使用默认)", f.Model, discordgo.TextInputShort, false, 200),
			textInput(fExtra, "额外提示词 (可选)", f.Extra, discordgo.TextInputParagraph, false, 4000),
		},
	}
}

func modalValues(data discordgo.ModalSubmitInteractionData) map[string]string {
	out := map[string]string{}
	for _, row := range data.Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if ti, ok := c.(*discordgo.TextInput); ok {
				out[ti.CustomID] = ti.Value
			}
		}
	}
	return out
}

// ---- /总结 预设 ----

func (m *Module) presetSave(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	deferEphemeral(rt, i)
	if lvl, why := m.level(ctx, rt, i, false); lvl == "normal" {
		edit(rt, i, why, nil, nil)
		return
	}
	cfg := rt.Cfg.Summary
	name := strings.TrimSpace(o.String(optName))
	if name == "" {
		edit(rt, i, "❌ 预设名称不能为空。", nil, nil)
		return
	}
	p := preset{GuildID: i.GuildID, OwnerID: i.Member.User.ID, Name: name, StartTime: strings.TrimSpace(o.String(optStart)),
		EndTime: strings.TrimSpace(o.String(optEnd)), Model: strings.TrimSpace(o.String(optModel)), ExtraPrompt: o.String(optExtra),
		IsPublic: o.Bool(optPublic)}
	if why := m.modelCheck(ctx, rt, i.GuildID, p.OwnerID, p.Model); why != "" {
		edit(rt, i, why, nil, nil)
		return
	}
	st := storeFor(rt.Store.DB())
	own, err := st.own(ctx, i.GuildID, p.OwnerID)
	if err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	var existing *preset
	for k := range own {
		if own[k].Name == name {
			existing = &own[k]
		}
	}
	// 覆盖自己已有的同名预设不算新增，不占名额
	if p.IsPublic && (existing == nil || !existing.IsPublic) {
		n, err := st.count(ctx, `guild_id=? AND is_public=1`, i.GuildID)
		if err == nil && n >= cfg.MaxPublicOr() {
			edit(rt, i, fmt.Sprintf("❌ 全服公用预设已达上限（%d 条）。", cfg.MaxPublicOr()), nil, nil)
			return
		}
	} else if !p.IsPublic && existing == nil && len(own) >= cfg.MaxPrivateOr() {
		edit(rt, i, fmt.Sprintf("❌ 你的私有预设已达上限（%d 条）。", cfg.MaxPrivateOr()), nil, nil)
		return
	}
	isNew, err := st.save(ctx, p, m.now())
	if err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	_ = rt.Store.Log(ctx, "", p.OwnerID, "summary_preset_save", map[string]any{"guild": i.GuildID, "name": name, "public": p.IsPublic})
	vis := "🔒 私有"
	if p.IsPublic {
		vis = "🌍 公开"
	}
	verb := "更新"
	if isNew {
		verb = "保存"
	}
	edit(rt, i, fmt.Sprintf("✅ 预设「%s」已%s（%s）。", name, verb, vis), nil, nil)
}

// presetListEmbed /总结 预设 列表 的卡片：自己的和别人公开的。
func presetListEmbed(list []preset, userID string, maxPrivate int) *discordgo.MessageEmbed {
	lines := make([]string, 0, len(list))
	own := 0
	for _, p := range list {
		icon := "🔒"
		if p.IsPublic {
			icon = "🌍"
		}
		hint := ""
		if p.OwnerID == userID {
			own++
		} else {
			hint = " (by <@" + p.OwnerID + ">)"
		}
		lines = append(lines, fmt.Sprintf("• %s **%s**%s", icon, p.Name, hint))
	}
	desc := strings.Join(lines, "\n")
	if len([]rune(desc)) > 4000 {
		desc = string([]rune(desc)[:4000]) + "…"
	}
	return &discordgo.MessageEmbed{Color: 0x3498db, Title: "📋 可用频道总结预设", Description: desc,
		Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("私有 %d/%d | 可用公开 %d 个", own, maxPrivate, len(list)-own)}}
}

func (m *Module) presetList(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	deferEphemeral(rt, i)
	if lvl, why := m.level(ctx, rt, i, true); lvl == "normal" {
		edit(rt, i, why, nil, nil)
		return
	}
	list, err := storeFor(rt.Store.DB()).visible(ctx, i.GuildID, i.Member.User.ID)
	if err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	if len(list) == 0 {
		edit(rt, i, "📭 你还没有保存任何预设，且当前没有可用的公开预设。", nil, nil)
		return
	}
	edit(rt, i, "", []*discordgo.MessageEmbed{presetListEmbed(list, i.Member.User.ID, rt.Cfg.Summary.MaxPrivateOr())}, nil)
}

func (m *Module) presetDelete(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, name string) {
	deferEphemeral(rt, i)
	lvl, why := m.level(ctx, rt, i, false)
	if lvl == "normal" {
		edit(rt, i, why, nil, nil)
		return
	}
	st := storeFor(rt.Store.DB())
	uid := i.Member.User.ID
	own, err := st.own(ctx, i.GuildID, uid)
	if err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	var mine *preset
	for k := range own {
		if own[k].Name == name {
			mine = &own[k]
		}
	}
	var deleted bool
	switch {
	case lvl == "admin" && mine != nil:
		deleted, err = st.remove(ctx, i.GuildID, uid, name)
	case lvl == "admin":
		// 管理：删别人的，服务器里同名的都删
		deleted, err = st.remove(ctx, i.GuildID, "", name)
		if err == nil && !deleted {
			edit(rt, i, fmt.Sprintf("❌ 未找到预设「%s」。", name), nil, nil)
			return
		}
	case mine == nil || mine.IsPublic:
		// 普通授权用户只能删自己的私有预设；自己的公开预设要找管理删
		edit(rt, i, fmt.Sprintf("❌ 未找到预设「%s」。", name), nil, nil)
		return
	default:
		deleted, err = st.remove(ctx, i.GuildID, uid, name)
	}
	if err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	if !deleted {
		edit(rt, i, "❌ 删除失败。", nil, nil)
		return
	}
	_ = rt.Store.Log(ctx, "", uid, "summary_preset_delete", map[string]any{"guild": i.GuildID, "name": name, "admin": lvl == "admin" && mine == nil})
	edit(rt, i, fmt.Sprintf("✅ 预设「%s」已删除。", name), nil, nil)
}

func (m *Module) presetUse(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, name string) {
	deferEphemeral(rt, i)
	if lvl, why := m.level(ctx, rt, i, false); lvl == "normal" {
		edit(rt, i, why, nil, nil)
		return
	}
	uid := i.Member.User.ID
	st := storeFor(rt.Store.DB())
	p, err := st.get(ctx, i.GuildID, uid, name)
	if err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	if p == nil {
		edit(rt, i, fmt.Sprintf("❌ 未找到预设「%s」。", name), nil, nil)
		return
	}
	if !p.IsPublic && p.OwnerID != uid {
		edit(rt, i, permDenied, nil, nil)
		return
	}
	f := flow{ID: core.NewID(), Kind: flowPreset, GuildID: i.GuildID, ChannelID: i.ChannelID, UserID: uid, PresetName: name,
		OwnerID: p.OwnerID, IsPublic: p.IsPublic, StartTime: p.StartTime, EndTime: p.EndTime, Model: p.Model, Extra: p.ExtraPrompt, CreatedAt: m.now()}
	m.showFlow(ctx, rt, i, f)
}

func (m *Module) showFlow(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, f flow) {
	if err := storeFor(rt.Store.DB()).createFlow(ctx, f); err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	edit(rt, i, "", []*discordgo.MessageEmbed{presetEmbed(flowView(&f, f.UserID), m.now())}, flowButtons(f.Kind, f.ID))
}

// ---- /总结 讨论预设 ----

func (m *Module) discussSave(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	deferEphemeral(rt, i)
	if d := m.decide(ctx, rt, i, kindDiscuss, false); !d.Allowed {
		edit(rt, i, d.Reason, nil, nil)
		return
	}
	name := strings.TrimSpace(o.String(optName))
	if name == "" {
		edit(rt, i, "❌ 预设名称不能为空。", nil, nil)
		return
	}
	p := preset{GuildID: i.GuildID, Name: name, StartTime: o.String(optStart), EndTime: o.String(optEnd),
		Model: strings.TrimSpace(o.String(optModel)), ExtraPrompt: o.String(optExtra)}
	if why := m.modelCheck(ctx, rt, i.GuildID, "", p.Model); why != "" {
		edit(rt, i, why, nil, nil)
		return
	}
	isNew, err := storeFor(rt.Store.DB()).saveDiscussion(ctx, p, i.Member.User.ID, m.now())
	if err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	_ = rt.Store.Log(ctx, "", i.Member.User.ID, "summary_discussion_save", map[string]any{"guild": i.GuildID, "name": name})
	verb := "更新"
	if isNew {
		verb = "保存"
	}
	edit(rt, i, fmt.Sprintf("✅ 讨论专用预设「%s」已%s。", name, verb), nil, nil)
}

func (m *Module) discussDelete(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, name string) {
	deferEphemeral(rt, i)
	if d := m.decide(ctx, rt, i, kindDiscuss, false); !d.Allowed {
		edit(rt, i, d.Reason, nil, nil)
		return
	}
	ok, err := storeFor(rt.Store.DB()).removeDiscussion(ctx, i.GuildID, name)
	switch {
	case err != nil:
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
	case ok:
		_ = rt.Store.Log(ctx, "", i.Member.User.ID, "summary_discussion_delete", map[string]any{"guild": i.GuildID, "name": name})
		edit(rt, i, fmt.Sprintf("✅ 讨论专用预设「%s」已删除。", name), nil, nil)
	default:
		edit(rt, i, fmt.Sprintf("❌ 未找到讨论专用预设「%s」。", name), nil, nil)
	}
}

func (m *Module) discussUse(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, name string) {
	deferEphemeral(rt, i)
	if d := m.decide(ctx, rt, i, kindRun, false); !d.Allowed {
		edit(rt, i, d.Reason, nil, nil)
		return
	}
	p, err := storeFor(rt.Store.DB()).discussion(ctx, i.GuildID, name)
	if err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	if p == nil {
		edit(rt, i, fmt.Sprintf("❌ 未找到讨论专用预设「%s」。", name), nil, nil)
		return
	}
	m.showFlow(ctx, rt, i, flow{ID: core.NewID(), Kind: flowDiscussion, GuildID: i.GuildID, ChannelID: i.ChannelID, UserID: i.Member.User.ID,
		PresetName: name, StartTime: p.StartTime, EndTime: p.EndTime, Model: p.Model, Extra: p.ExtraPrompt, CreatedAt: m.now()})
}

// ---- 按钮和表单 ----

// tpbLegacy 旧 bot（TPB）留下的确认卡、授权面板的 custom_id，点了只提示失效。
func tpbLegacy(id string) bool {
	return strings.HasPrefix(id, "preset_") || strings.HasPrefix(id, "discussion_preset_")
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	var id string
	if i.Type == discordgo.InteractionModalSubmit {
		id = i.ModalSubmitData().CustomID
	} else {
		id = i.MessageComponentData().CustomID
	}
	if tpbLegacy(id) {
		rt.ReplyEphemeral(i, "❌ 这张卡是旧 bot 发的，已经失效。请重新使用 `/总结`。")
		return true
	}
	if id == myAPIModalID {
		if i.Type == discordgo.InteractionModalSubmit && i.Member != nil && i.Member.User != nil {
			m.myAPISubmit(ctx, rt, i)
		}
		return true
	}
	if id == apiModalID {
		if i.Type == discordgo.InteractionModalSubmit && i.Member != nil && i.Member.User != nil {
			m.apiSubmit(ctx, rt, i)
		}
		return true
	}
	act, kind, fid, ok := parseCustomID(id)
	if !ok {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		return true
	}
	st := storeFor(rt.Store.DB())
	f, err := st.getFlow(ctx, fid, m.now())
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 出错了："+err.Error())
		return true
	}
	// 讨论预设还要求在同一个频道里点（防止参数串到别的频道）
	if f == nil || f.Kind != kind || f.GuildID != i.GuildID || (kind == flowDiscussion && f.ChannelID != i.ChannelID) {
		rt.ReplyEphemeral(i, expiredText(kind))
		return true
	}
	if f.UserID != i.Member.User.ID {
		rt.ReplyEphemeral(i, "这张卡不是你的。")
		return true
	}
	switch act {
	case actEdit:
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: editModal(f)})
	case actModal:
		v := modalValues(i.ModalSubmitData())
		f.StartTime, f.EndTime, f.Model, f.Extra = strings.TrimSpace(v[fStart]), strings.TrimSpace(v[fEnd]), strings.TrimSpace(v[fModel]), v[fExtra]
		if err := st.updateFlow(ctx, *f); err != nil {
			rt.ReplyEphemeral(i, "❌ 出错了："+err.Error())
			return true
		}
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{presetEmbed(flowView(f, i.Member.User.ID), m.now())},
				Components: flowButtons(f.Kind, f.ID)}})
	case actCancel:
		_, _ = st.takeFlow(ctx, f.ID)
		text := "❌ 已取消预设操作。"
		if kind == flowDiscussion {
			text = "❌ 已取消讨论专用预设操作。"
		}
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Content: text, Embeds: []*discordgo.MessageEmbed{}, Components: []discordgo.MessageComponent{}}})
	case actOK:
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
		if d := m.decide(ctx, rt, i, kindRun, false); !d.Allowed {
			edit(rt, i, d.Reason, nil, nil)
			return true
		}
		if took, err := st.takeFlow(ctx, f.ID); err != nil || !took {
			edit(rt, i, expiredText(kind), nil, nil)
			return true
		}
		m.run(ctx, rt, i, runParams{Start: f.StartTime, End: f.EndTime, Model: f.Model, Extra: f.Extra, FromPreset: true, PresetName: f.PresetName})
	}
	return true
}
