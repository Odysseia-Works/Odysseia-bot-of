package contest

// 回应交互的小工具。赛事的按钮大多在公开消息上（投稿入口、作品展示），表单提交后不能用 rt.Defer
// （它对「从消息上弹出的表单」会改那条消息），所以这里自己回应。

import (
	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

var noMentions = &discordgo.MessageAllowedMentions{}

// deferEph 先回一个只有本人看得到的「处理中」，之后用 edit 改。
func deferEph(rt *core.Runtime, i *discordgo.InteractionCreate) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral},
	}); err != nil {
		rt.Log.Warn("赛事：回应处理中失败", "err", err)
	}
}

// deferUpdate 按钮所在的消息原地更新（之后 edit 改的就是那条消息）。
func deferUpdate(rt *core.Runtime, i *discordgo.InteractionCreate) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate}); err != nil {
		rt.Log.Warn("赛事：回应更新失败", "err", err)
	}
}

// reply 直接回一条只有本人看得到的消息。
func reply(rt *core.Runtime, i *discordgo.InteractionCreate, text string) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Content: text, Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: noMentions},
	}); err != nil {
		rt.Log.Warn("赛事：回复失败", "err", err)
	}
}

// replyEmbeds 直接回 embed（只有本人看得到）。
func replyEmbeds(rt *core.Runtime, i *discordgo.InteractionCreate, embeds []*discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Embeds: embeds, Components: comps, Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: noMentions},
	}); err != nil {
		rt.Log.Warn("赛事：回复失败", "err", err)
	}
}

// edit 改「处理中」那条（或 deferUpdate 后按钮所在的消息）。embeds、comps 为 nil 表示不动。
func edit(rt *core.Runtime, i *discordgo.InteractionCreate, text string, embeds []*discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	e := &discordgo.WebhookEdit{Content: &text, AllowedMentions: noMentions}
	if embeds != nil {
		e.Embeds = &embeds
	}
	if comps != nil {
		e.Components = &comps
	}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, e); err != nil {
		rt.Log.Warn("赛事：修改回复失败", "err", err)
	}
}

// editText 只改文字，清掉 embed 和按钮。
func editText(rt *core.Runtime, i *discordgo.InteractionCreate, text string) {
	edit(rt, i, text, []*discordgo.MessageEmbed{}, []discordgo.MessageComponent{})
}

// followup 再发一条只有本人看得到的消息。
func followup(rt *core.Runtime, i *discordgo.InteractionCreate, text string, embeds []*discordgo.MessageEmbed, comps []discordgo.MessageComponent, ephemeral bool) {
	p := &discordgo.WebhookParams{Content: text, Embeds: embeds, Components: comps, AllowedMentions: noMentions}
	if ephemeral {
		p.Flags = discordgo.MessageFlagsEphemeral
	}
	if _, err := rt.S.FollowupMessageCreate(i.Interaction, true, p); err != nil {
		rt.Log.Warn("赛事：补充消息失败", "err", err)
	}
}

// updateMsg 直接把按钮所在的消息换成 text（清掉 embed 和按钮）。
func updateMsg(rt *core.Runtime, i *discordgo.InteractionCreate, text string, embeds []*discordgo.MessageEmbed) {
	if embeds == nil {
		embeds = []*discordgo.MessageEmbed{}
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: text, Embeds: embeds, Components: []discordgo.MessageComponent{}, AllowedMentions: noMentions},
	}); err != nil {
		rt.Log.Warn("赛事：更新消息失败", "err", err)
	}
}

func showModal(rt *core.Runtime, i *discordgo.InteractionCreate, id, title string, inputs ...discordgo.TextInput) {
	rows := make([]discordgo.MessageComponent, 0, len(inputs))
	for k := range inputs {
		in := inputs[k]
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{&in}})
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{CustomID: id, Title: title, Components: rows},
	}); err != nil {
		rt.Log.Warn("赛事：弹出表单失败", "err", err)
	}
}

// modalValues 表单里各输入框的值。
func modalValues(i *discordgo.InteractionCreate) map[string]string {
	out := map[string]string{}
	for _, row := range i.ModalSubmitData().Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if t, ok := c.(*discordgo.TextInput); ok {
				out[t.CustomID] = t.Value
			}
		}
	}
	return out
}

func button(id, label string, style discordgo.ButtonStyle, disabled bool) discordgo.Button {
	return discordgo.Button{CustomID: id, Label: label, Style: style, Disabled: disabled}
}

func row(cs ...discordgo.MessageComponent) discordgo.ActionsRow {
	return discordgo.ActionsRow{Components: cs}
}

func userID(i *discordgo.InteractionCreate) string {
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User.ID
	}
	if i.User != nil {
		return i.User.ID
	}
	return ""
}

func ts(t int64) string { return "<t:" + itoa(t) + ":f>" }
