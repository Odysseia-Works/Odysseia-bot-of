package punish

// 改处罚理由：
//   - 入口：处罚留痕区每条记录下面的「改理由」按钮（一直能点）、查记录里的「改理由」、
//     /管理 改理由 编号、/中层 改理由 编号。都弹同一个小表单（新理由、为什么改），旧理由预填。
//   - 谁能改：原处罚人自己（还有处罚权限就行，中层改自己发的），或者有撤销权限、职务比原处罚人高的人（管理组）。
//     超管都能改。导入的历史记录、已撤销的不能改。
//   - 改了直接生效，不用再批准；旧理由留在修改历史里。公示和留痕区的那几条消息原地换成新理由，
//     不写「已更正」；修改记录（原理由、新理由、为什么改、谁改的）只发到 BOT监控室留档。
//   - 同一次操作写下的几条记录（禁言和附加警告、aff 的几条）理由一样的话一起改。
//
// custom_id：pe:b:<编号> 改理由按钮，pe:m:<编号> 改理由表单。

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	pePrefix = "pe:"
	fWhy     = "why"
)

func reasonID(op string, pid int64) string { return fmt.Sprintf("%s%s:%d", pePrefix, op, pid) }

func parseReasonID(id string) (op string, pid int64, ok bool) {
	rest, found := strings.CutPrefix(id, pePrefix)
	if !found {
		return "", 0, false
	}
	parts := strings.Split(rest, ":")
	if len(parts) != 2 || (parts[0] != "b" && parts[0] != "m") {
		return "", 0, false
	}
	n, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return parts[0], n, true
}

// recordButtons 留痕区一条处罚记录下面的「改理由」「撤销」。撤销按钮对谁都显示，没权限的人点了只回一句话。
func recordButtons(pid int64) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "改理由", Style: discordgo.PrimaryButton, CustomID: reasonID("b", pid)},
		discordgo.Button{Label: "撤销", Style: discordgo.SecondaryButton, CustomID: revokeID("b", pid)},
	}}}
}

// recordRows 查记录下面的按钮：最近 5 条能改的记录各一个「改理由」，没撤销的各一个「撤销」。
func recordRows(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject, list []*store.Punishment) []discordgo.MessageComponent {
	var edit, revoke []discordgo.MessageComponent
	for _, p := range list {
		if !p.RevokedAt.IsZero() || store.IsHistorySource(p.Source) {
			continue
		}
		if len(edit) < 5 {
			edit = append(edit, discordgo.Button{Label: fmt.Sprintf("改理由 %d", p.ID), Style: discordgo.PrimaryButton, CustomID: reasonID("b", p.ID)})
		}
		if len(revoke) < 5 {
			revoke = append(revoke, discordgo.Button{Label: fmt.Sprintf("撤销 %d", p.ID), Style: discordgo.SecondaryButton, CustomID: revokeID("b", p.ID)})
		}
	}
	var rows []discordgo.MessageComponent
	if len(edit) > 0 {
		rows = append(rows, discordgo.ActionsRow{Components: edit})
	}
	if len(revoke) > 0 {
		rows = append(rows, discordgo.ActionsRow{Components: revoke})
	}
	return rows
}

// punishActions 有这些动作之一就算「还有处罚权限」（原处罚人改自己的记录时看）。
var punishActions = []string{"timeout", "warn", "untimeout", "ban", "ban_request", "kick", "unban",
	KindMidTimeout, KindMidWarn, KindMidUntimeout, KindAffPunish, "fourword_punish", kindThreadMute}

// higherRank a 的职务是否严格高于 b（排位 0 最高，-1 没有排位最低）。
func higherRank(a, b int) bool {
	switch {
	case a < 0:
		return false
	case b < 0:
		return true
	}
	return a < b
}

// reasonEditProblem 这个人能不能改这条处罚的理由，不能返回原因。
func reasonEditProblem(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject, p *store.Punishment) string {
	switch {
	case p == nil:
		return "找不到这条处罚。"
	case store.IsHistorySource(p.Source):
		return "从别的 bot 导入的历史记录不能改理由。"
	case !p.RevokedAt.IsZero():
		return "这条处罚已经撤销了，不能改理由。"
	case p.GuildID != guildID && rt.Cfg.Guild(p.GuildID) == nil:
		return "这条处罚不是这个服务器的。"
	}
	if rt.Cfg.IsSuper(actor.UserID) {
		return ""
	}
	if p.ActorID == actor.UserID {
		for _, k := range punishActions {
			if rt.Policy.Can(actor, k) {
				return ""
			}
		}
		return "你现在已经没有处罚权限，不能改理由，请找管理组。"
	}
	if !rt.Policy.Can(actor, kindRevoke) {
		return "你只能改自己发的处罚的理由。别人发的请找管理组。"
	}
	if p.ActorID == "" {
		return ""
	}
	orig, err := rt.Subject(ctx, guildID, p.ActorID)
	if err != nil {
		return "查原处罚人失败：" + core.ExplainError(err)
	}
	if !higherRank(rt.Policy.Rank(actor), rt.Policy.Rank(orig)) {
		return fmt.Sprintf("这条是 <@%s> 发的，你的职务不比他高，不能改。", p.ActorID)
	}
	return ""
}

// OpenReasonEdit 弹出改理由的表单（/管理 改理由、/中层 改理由 用；必须是交互的第一个回应）。
func OpenReasonEdit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, pid int64) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	p, err := rt.Store.GetPunishment(ctx, pid)
	if err != nil {
		p = nil
	}
	if why := reasonEditProblem(ctx, rt, i.GuildID, core.SubjectOf(i.Member), p); why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return
	}
	data := &discordgo.InteractionResponseData{
		CustomID: reasonID("m", pid), Title: fmt.Sprintf("改理由：处罚 %d", pid),
		Components: []discordgo.MessageComponent{
			core.ModalLabel{Label: "新理由（公开）", Description: "会替换公示里的理由",
				Component: core.ModalText{CustomID: fReason, Style: discordgo.TextInputShort, Value: truncate(p.Reason, 300), Required: true, MaxLength: 300}},
			core.ModalLabel{Label: "为什么改（只进留档）", Description: "可不填；只发到 bot 监控频道",
				Component: core.ModalText{CustomID: fWhy, Style: discordgo.TextInputShort, Placeholder: "比如：原理由写得不清楚", MaxLength: 300}},
		},
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: data}); err != nil {
		rt.Log.Warn("弹出改理由表单失败", "err", err)
	}
}

// handleReasonComponent 改理由按钮和表单。不是的返回 false。
func handleReasonComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, customID string) bool {
	op, pid, ok := parseReasonID(customID)
	if !ok {
		return false
	}
	switch op {
	case "b":
		OpenReasonEdit(ctx, rt, i, pid)
	case "m":
		f := modalValues(i.ModalSubmitData())
		rt.DeferEphemeral(i) // 可能是从留痕区的公开消息弹出来的，不能改那条消息
		res, err := editReason(ctx, rt, i.GuildID, core.SubjectOf(i.Member), pid, f[fReason], f[fWhy])
		if err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return true
		}
		rt.ReplyEphemeral(i, "✅ "+res)
	}
	return true
}

// editReason 改理由：查权限 → 改记录（同一次操作理由相同的几条一起）→ 原地改公示和留痕 → BOT监控室留档。
func editReason(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject, pid int64, newReason, why string) (string, error) {
	newReason, why = strings.TrimSpace(newReason), strings.TrimSpace(why)
	if newReason == "" {
		return "", errors.New("新理由不能空着。")
	}
	p, err := rt.Store.GetPunishment(ctx, pid)
	if err != nil {
		p = nil
	}
	if problem := reasonEditProblem(ctx, rt, guildID, actor, p); problem != "" {
		return "", errors.New(problem)
	}
	if p.Reason == newReason {
		return "", errors.New("新理由和原来一样，没有改。")
	}
	old := p.Reason
	ids := []int64{p.ID}
	if group, err := rt.Store.PunishmentsByAction(ctx, p.ActionID); err == nil {
		for _, q := range group {
			if q.ID != p.ID && q.Reason == old && q.RevokedAt.IsZero() {
				ids = append(ids, q.ID)
			}
		}
	}
	seen := map[string]bool{}
	var edited int
	for _, id := range ids {
		if _, err := rt.Store.EditPunishmentReason(ctx, id, newReason, why, actor.UserID); err != nil {
			return "", fmt.Errorf("改记录失败：%w", err)
		}
		msgs, _ := rt.Store.PunishmentMessages(ctx, id)
		for _, m := range msgs {
			if seen[m.MessageID] {
				continue
			}
			seen[m.MessageID] = true
			if replaceReasonField(rt, m.ChannelID, m.MessageID, newReason) {
				edited++
			}
		}
	}
	_ = rt.Store.Log(ctx, p.ActionID, actor.UserID, "reason_edited", map[string]any{"punishments": ids, "old": old, "new": newReason, "why": why})

	by := fmt.Sprintf("<@%s>", actor.UserID)
	if p.Source == midSource && p.ActorID == actor.UserID {
		by += "（中层）"
	}
	idText := joinIDs(ids)
	lines := []string{
		fmt.Sprintf("✏️ **处罚理由修改** · 编号 %s", idText),
		fmt.Sprintf("对象 <@%s>（%s %s），原处罚人 %s", p.UserID, verb(p.Kind), p.CreatedAt.In(jst).Format("2006-01-02 15:04"), mentionOr(p.ActorID)),
		"原理由：" + truncate(old, 500),
		"新理由：" + truncate(newReason, 500),
	}
	if why != "" {
		lines = append(lines, "为什么改："+truncate(why, 500))
	}
	lines = append(lines, "修改人："+by)
	rt.AuditIn(p.GuildID, core.MonitorKey, strings.Join(lines, "\n"))

	res := fmt.Sprintf("处罚 %s 的理由已改成：%s", idText, truncate(newReason, 200))
	switch {
	case edited > 0:
		res += fmt.Sprintf("。公示和留痕频道的 %d 条消息已经换成新理由", edited)
	case len(seen) == 0:
		res += "。这条处罚是改版前发的，bot 没记下公示消息，公示里还是原理由；修改记录已发到 bot 监控频道"
	}
	return res, nil
}

func joinIDs(ids []int64) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(s, "、")
}

func mentionOr(uid string) string {
	if uid == "" {
		return "不明"
	}
	return "<@" + uid + ">"
}

// replaceReasonField 把一条公示或留痕消息里「原因」那一栏换成新理由，按钮照旧。成功返回 true。
func replaceReasonField(rt *core.Runtime, channelID, messageID, reason string) bool {
	m, err := rt.S.ChannelMessage(channelID, messageID)
	if err != nil || m == nil || len(m.Embeds) == 0 {
		return false
	}
	embeds := m.Embeds
	changed := false
	for _, e := range embeds {
		for _, f := range e.Fields {
			if f.Name == "原因" {
				f.Value = clampText(reason, 1024)
				changed = true
			}
		}
	}
	if !changed {
		return false
	}
	_, err = rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{ID: messageID, Channel: channelID, Embeds: &embeds,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
	if err != nil {
		rt.Log.Warn("改公示里的理由失败", "channel", channelID, "message", messageID, "err", err)
		return false
	}
	return true
}
