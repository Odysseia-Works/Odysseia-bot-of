package punish

// 改处罚理由：
//   - 入口：处罚留痕区每条记录下面的「改理由」按钮（一直能点）、查记录里的「改理由」、
//     /管理 改理由 编号、/中层 改理由 编号。都弹同一个小表单（新理由、为什么改），旧理由预填。
//   - 谁能改：原处罚人自己（还有处罚权限就行，中层改自己发的），或者有撤销权限、职务比原处罚人高的人（管理组）。
//     超管都能改。导入的历史记录、已撤销的不能改。
//   - 改了直接生效，不用再批准；旧理由留在修改历史里。公示和留痕区的那几条消息原地换成新理由，
//     不写「已更正」；修改记录（原理由、新理由、为什么改、谁改的）只发到 日志频道留档。
//   - 同一次操作写下的几条记录（禁言和附加警告、aff 的几条）理由一样的话一起改。
//
// custom_id：pe:b:<编号> 改理由按钮，pe:m:<编号> 改理由表单；pe:d:<编号> 改时长按钮，pe:dm:<编号> 改时长表单（见 duration.go）。

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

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
	if len(parts) != 2 || (parts[0] != "b" && parts[0] != "m" && parts[0] != "d" && parts[0] != "dm") {
		return "", 0, false
	}
	n, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return parts[0], n, true
}

// recordButtons 留痕区一条处罚记录下面的「改理由」「撤销」，禁言、封禁记录再加「提前解除」「解封」（lift 为 true 时，见 lift.go）。
// dur 为 true（还在生效的禁言、警告，见 durationEditable）时在「改理由」后面加「改时长」。
// pair 为 true（同一次处罚还有没撤的禁言 / 附加警告，见 revokePair）时再加「一起撤销禁言和警告」。
// 按钮对谁都显示，没权限的人点了只回一句话。
func recordButtons(pid int64, kind string, lift, dur, pair bool) []discordgo.MessageComponent {
	btns := []discordgo.MessageComponent{
		discordgo.Button{Label: "改理由", Style: discordgo.PrimaryButton, CustomID: reasonID("b", pid)},
	}
	if dur && durationKind(kind) {
		btns = append(btns, discordgo.Button{Label: "改时长", Style: discordgo.PrimaryButton, CustomID: reasonID("d", pid)})
	}
	revokeAt := len(btns)
	btns = append(btns, discordgo.Button{Label: "撤销", Style: discordgo.SecondaryButton, CustomID: revokeID("b", pid)})
	if pair {
		label := "撤销"
		if kind == "timeout" {
			label = "只撤禁言"
		} else if kind == "warn" {
			label = "只撤警告"
		}
		btns[revokeAt] = discordgo.Button{Label: label, Style: discordgo.SecondaryButton, CustomID: revokeID("b", pid)}
		btns = append(btns, discordgo.Button{Label: "一起撤销禁言和警告", Style: discordgo.DangerButton, CustomID: revokeID("g", pid)})
	}
	if lift && liftKind(kind) != "" {
		btns = append(btns, discordgo.Button{Label: liftLabel(kind), Style: discordgo.SecondaryButton, CustomID: revokeID("l", pid)})
	}
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: btns}}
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
	return editProblem(ctx, rt, guildID, actor, p, "理由")
}

// editProblem 这个人能不能改这条处罚的理由或时长（what 是「理由」「时长」），不能返回原因。
// 改理由和改时长是同一套规则：原处罚人自己（还有处罚权限），或者有撤销权限、职务比原处罚人高；超管都能改。
func editProblem(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject, p *store.Punishment, what string) string {
	switch {
	case p == nil:
		return "找不到这条处罚。"
	case store.IsHistorySource(p.Source):
		return "从别的 bot 导入的历史记录不能改" + what + "。"
	case !p.RevokedAt.IsZero():
		return "这条处罚已经撤销了，不能改" + what + "。"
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
		return "你现在已经没有处罚权限，不能改" + what + "，请找管理组。"
	}
	if !rt.Policy.Can(actor, kindRevoke) {
		return "你只能改自己发的处罚的" + what + "。别人发的请找管理组。"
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
	case "d":
		OpenDurationEdit(ctx, rt, i, pid)
	case "dm":
		f := modalValues(i.ModalSubmitData())
		rt.DeferEphemeral(i)
		res, err := editDuration(ctx, rt, i, core.SubjectOf(i.Member), pid, f[fDuration], f[fWhy], time.Now())
		if err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return true
		}
		rt.ReplyEphemeral(i, "✅ "+res)
	}
	return true
}

// editReason 改理由：查权限 → 改记录（同一次操作理由相同的几条一起）→ 原地改公示和留痕 → 日志频道留档。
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
	old := p.Reason
	ids := []int64{p.ID}
	if group, err := rt.Store.PunishmentsByAction(ctx, p.ActionID); err == nil {
		for _, q := range group {
			if q.ID != p.ID && q.Reason == old && q.RevokedAt.IsZero() {
				ids = append(ids, q.ID)
			}
		}
	}
	if old == newReason {
		// 理由本来就是这个：只把还没换过来的公示补换一次（比如改版前漏记的消息后来补记上了）
		if n, _ := syncReasonMessages(ctx, rt, ids, newReason); n > 0 {
			return fmt.Sprintf("处罚 %s 的理由本来就是「%s」；公示里还没换过来的 %d 条消息已经换成这个理由", joinIDs(ids), truncate(newReason, 200), n), nil
		}
		return "", errors.New("新理由和原来一样，没有改。")
	}
	for _, id := range ids {
		if _, err := rt.Store.EditPunishmentReason(ctx, id, newReason, why, actor.UserID); err != nil {
			return "", fmt.Errorf("改记录失败：%w", err)
		}
	}
	edited, found := syncReasonMessages(ctx, rt, ids, newReason)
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
	case found == 0:
		res += "。这条处罚是改版前发的，bot 没记下公示消息，公示里还是原理由；修改记录已发到 bot 监控频道"
	}
	return res, nil
}

// ResyncReason 命令行用（-resync-reason）：不改记录，只把这条处罚和同一次操作里理由相同、没撤销的几条
// 记下的公示、留痕消息换成记录里现在的理由。补记了漏记的消息之后用。
func ResyncReason(ctx context.Context, rt *core.Runtime, pid int64) (string, error) {
	p, err := rt.Store.GetPunishment(ctx, pid)
	if err != nil {
		return "", fmt.Errorf("找不到处罚 %d：%w", pid, err)
	}
	ids := []int64{p.ID}
	if group, err := rt.Store.PunishmentsByAction(ctx, p.ActionID); err == nil {
		for _, q := range group {
			if q.ID != p.ID && q.Reason == p.Reason && q.RevokedAt.IsZero() {
				ids = append(ids, q.ID)
			}
		}
	}
	edited, found := syncReasonMessages(ctx, rt, ids, p.Reason)
	return fmt.Sprintf("处罚 %s：理由「%s」，记下的消息 %d 条，这次换了 %d 条", joinIDs(ids), p.Reason, found, edited), nil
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

// syncReasonMessages 把这几条处罚记下的公示、留痕消息原地换成新理由。
// 一条消息可能对应好几条处罚（批量永封一条消息最多 10 张卡、汇总公示对应整批），按消息合并后每条只改一次。
// 返回改成功的消息数和记下的消息数。
func syncReasonMessages(ctx context.Context, rt *core.Runtime, ids []int64, reason string) (edited, found int) {
	type target struct {
		channelID, kind string
		pids            map[int64]bool
	}
	var order []string
	targets := map[string]*target{}
	for _, id := range ids {
		msgs, _ := rt.Store.PunishmentMessages(ctx, id)
		for _, m := range msgs {
			t := targets[m.MessageID]
			if t == nil {
				t = &target{channelID: m.ChannelID, kind: m.Kind, pids: map[int64]bool{}}
				targets[m.MessageID] = t
				order = append(order, m.MessageID)
			}
			t.pids[id] = true
		}
	}
	for _, mid := range order {
		t := targets[mid]
		ok := false
		if t.kind == kindBatchHead {
			// 汇总公示写的是整批的理由：这批里每一条都在这次一起改的时候才改
			all, err := rt.Store.PunishmentIDsForMessage(ctx, mid)
			if err != nil {
				continue
			}
			whole := true
			for _, id := range all {
				if !t.pids[id] {
					whole = false
					break
				}
			}
			if !whole {
				continue
			}
			ok = replaceBatchHeadReason(rt, t.channelID, mid, reason)
		} else {
			ok = replaceReasonField(rt, t.channelID, mid, t.pids, reason)
		}
		if ok {
			edited++
		}
	}
	return edited, len(order)
}

// kindBatchHead 批量永封的汇总公示（消息 ID 也是下面子区的 ID）。
const kindBatchHead = "batch_head"

// replaceReasonField 把一条公示或留痕消息里「原因」那一栏换成新理由，按钮照旧。成功返回 true。
// 一条消息有好几张卡（批量永封的子区）时，只换「处罚编号」是 pids 里的那几张。
func replaceReasonField(rt *core.Runtime, channelID, messageID string, pids map[int64]bool, reason string) bool {
	m, err := rt.S.ChannelMessage(channelID, messageID)
	if err != nil || m == nil || len(m.Embeds) == 0 {
		return false
	}
	embeds := m.Embeds
	keepAttachedImages(m)
	changed := false
	for _, e := range embeds {
		if len(embeds) > 1 && !pids[embedPunishmentID(e)] {
			continue
		}
		for _, f := range e.Fields {
			if f.Name == "原因" && f.Value != clampText(reason, 1024) {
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

// embedPunishmentID 公示卡「处罚编号」一栏开头的编号（「7465」「7465（附加警告 7466）」都取 7465）；没有返回 0。
func embedPunishmentID(e *discordgo.MessageEmbed) int64 {
	for _, f := range e.Fields {
		if f.Name != "处罚编号" {
			continue
		}
		v := strings.TrimSpace(f.Value)
		end := 0
		for end < len(v) && v[end] >= '0' && v[end] <= '9' {
			end++
		}
		n, _ := strconv.ParseInt(v[:end], 10, 64)
		return n
	}
	return 0
}

// replaceBatchHeadReason 批量永封的汇总公示：换掉说明里「原因：」那一行，子区名「批量永封 N 人 · 理由」也跟着换。
func replaceBatchHeadReason(rt *core.Runtime, channelID, messageID, reason string) bool {
	m, err := rt.S.ChannelMessage(channelID, messageID)
	if err != nil || m == nil || len(m.Embeds) == 0 {
		return false
	}
	embeds := m.Embeds
	changed := false
	for _, e := range embeds {
		lines := strings.Split(e.Description, "\n")
		for k, l := range lines {
			if strings.HasPrefix(l, "**原因：**") {
				nl := "**原因：** " + clampText(reason, 1000)
				if l != nl {
					lines[k] = nl
					changed = true
				}
			}
		}
		e.Description = strings.Join(lines, "\n")
	}
	if changed {
		if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{ID: messageID, Channel: channelID, Embeds: &embeds,
			AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
			rt.Log.Warn("改批量永封汇总公示里的理由失败", "channel", channelID, "message", messageID, "err", err)
			return false
		}
	}
	// 子区 ID 就是汇总消息的 ID
	if th, err := rt.S.Channel(messageID); err == nil && th != nil {
		prefix, _, found := strings.Cut(th.Name, " · ")
		if found {
			name := truncate(prefix+" · "+reason, 90)
			if name != th.Name {
				if _, err := rt.S.ChannelEdit(messageID, &discordgo.ChannelEdit{Name: name}); err != nil {
					rt.Log.Warn("改批量永封子区名失败", "thread", messageID, "err", err)
				} else {
					changed = true
				}
			}
		}
	}
	return changed
}
