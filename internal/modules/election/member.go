package election

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 成员自己用的按钮：自荐（按钮 → 自荐宣言表单）和投票（按钮 → 只有自己看得到的候选人下拉）。
// 资格按点按钮那一刻的身份组（交互里带的成员信息）和候选池判断，不走能力表。

const fieldStatement = "statement"

func memberOf(rt *core.Runtime, i *discordgo.InteractionCreate) *discordgo.Member {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return nil
	}
	return i.Member
}

// checkNominatable 能不能自荐；不能返回文案。
func checkNominatable(r *Round, guildID string, now time.Time) string {
	switch {
	case r == nil || r.GuildID != guildID:
		return "❌ 该募选不存在或已被移除。"
	case r.Status != StNominating:
		return "⏳ 该募选的自荐阶段已结束。"
	case now.After(r.NominateDeadline):
		return "⏳ 自荐已截止。"
	}
	return ""
}

func loadRound(ctx context.Context, rt *core.Runtime, id int64) *Round {
	r, err := storeOf(rt).round(ctx, id)
	if err != nil {
		return nil
	}
	return r
}

func onNominateButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id int64) {
	mem := memberOf(rt, i)
	if mem == nil {
		return
	}
	if rt.Paused(ctx) {
		rt.ReplyEphemeral(i, "❌ bot 已被暂停，现在不能自荐。")
		return
	}
	st := storeOf(rt)
	r := loadRound(ctx, rt, id)
	if why := checkNominatable(r, i.GuildID, time.Now()); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	in, err := st.inPool(ctx, i.GuildID, mem.User.ID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 查候选池失败，请稍后重试。")
		return
	}
	if !in {
		rt.ReplyEphemeral(i, "❌ 你当前不在候选池，暂时无法自荐。")
		return
	}
	existing, _ := st.nomination(ctx, id, mem.User.ID)
	// 被打回的人不能重新报名（恢复要管理用 /募选管理 恢复）
	if existing != nil && existing.Rejected {
		rt.ReplyEphemeral(i, "❌ 你本场的参选资格已被管理组打回，无法自荐。如有疑问请联系管理组。")
		return
	}
	title, value := "自荐", ""
	if existing != nil {
		title, value = "修改自荐宣言", existing.Statement
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{CustomID: nominateModalID(id), Title: title, Components: []discordgo.MessageComponent{
			row(discordgo.TextInput{CustomID: fieldStatement, Label: "自荐宣言（将展示给投票者）", Style: discordgo.TextInputParagraph,
				Placeholder: "说明你的意愿、经验、能负责的方向……", Value: value, Required: true, MaxLength: 1000}),
		}},
	}); err != nil {
		rt.Log.Warn("弹自荐表单失败", "err", err)
	}
}

func modalValue(i *discordgo.InteractionCreate, id string) string {
	for _, c := range i.ModalSubmitData().Components {
		r, ok := c.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, x := range r.Components {
			if ti, ok := x.(*discordgo.TextInput); ok && ti.CustomID == id {
				return ti.Value
			}
		}
	}
	return ""
}

func ephemeral(rt *core.Runtime, i *discordgo.InteractionCreate, text string) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Content: text, Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: none},
	}); err != nil {
		rt.ReplyEphemeral(i, text)
	}
}

func onNominateSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id int64) {
	mem := memberOf(rt, i)
	if mem == nil {
		return
	}
	if rt.Paused(ctx) {
		ephemeral(rt, i, "❌ bot 已被暂停，现在不能自荐，你的自荐未被记录。")
		return
	}
	st := storeOf(rt)
	r := loadRound(ctx, rt, id)
	if why := checkNominatable(r, i.GuildID, time.Now()); why != "" {
		ephemeral(rt, i, why)
		return
	}
	// 再查一次在池、没被打回（打开表单到提交之间可能变了）
	if in, err := st.inPool(ctx, i.GuildID, mem.User.ID); err != nil || !in {
		ephemeral(rt, i, "❌ 你已不在候选池，无法自荐。")
		return
	}
	if ex, _ := st.nomination(ctx, id, mem.User.ID); ex != nil && ex.Rejected {
		ephemeral(rt, i, "❌ 你本场的参选资格已被管理组打回，无法自荐。")
		return
	}
	statement := strings.TrimSpace(modalValue(i, fieldStatement))
	if statement == "" {
		ephemeral(rt, i, "❌ 自荐宣言不能为空。")
		return
	}
	first, err := st.upsertNomination(ctx, id, mem.User.ID, cut(statement, 1000))
	if err != nil {
		rt.Log.Warn("保存自荐失败", "round", id, "err", err)
		ephemeral(rt, i, "❌ 自荐失败，请稍后重试。")
		return
	}
	if first {
		ephemeral(rt, i, "✅ 自荐成功！截止后将进入投票。")
	} else {
		ephemeral(rt, i, "✅ 自荐宣言已更新。")
	}
	_ = rt.Store.Log(ctx, core.NewID(), mem.User.ID, "election_nominate", map[string]any{"round": id, "first": first})
	runnerOf(rt).editEntry(ctx, r, "")
}

// ---- 投票 ----

// eligibility 投票资格（大众看大众投票资格身份组，管理看管理投票资格身份组）。不能投返回文案。
func eligibility(s Settings, kind string, roles []string) string {
	need := s.ActiveRoleIDs
	if kind == KindAdmin {
		need = s.AdminVoteRoleIDs
	}
	if len(need) == 0 {
		return "⚠️ 本次投票暂未开放。"
	}
	for _, r := range roles {
		if slices.Contains(need, r) {
			return ""
		}
	}
	return fmt.Sprintf("❌ 你没有参与%s的资格，需要以下身份组之一：%s", kindLabel(kind), strings.ReplaceAll(roleList(need), " ", "、"))
}

func checkVotable(r *Round, guildID string, now time.Time) string {
	switch {
	case r == nil || r.GuildID != guildID:
		return "❌ 该募选不存在或已被移除。"
	case r.Status != StVoting:
		return "⏳ 该募选当前不在投票阶段。"
	case now.After(r.VoteDeadline):
		return "⏳ 投票已截止。"
	}
	return ""
}

// voteEnabled 这一类投票本场开没开（防止旧面板或伪造的按钮）。
func voteEnabled(r *Round, kind string) bool {
	if kind == KindAdmin {
		return r.EnableAdmin
	}
	return r.EnablePublic
}

func onVoteButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id int64, kind string) {
	mem := memberOf(rt, i)
	if mem == nil {
		return
	}
	st := storeOf(rt)
	r := loadRound(ctx, rt, id)
	if why := checkVotable(r, i.GuildID, time.Now()); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	if !voteEnabled(r, kind) {
		rt.ReplyEphemeral(i, "⚠️ 本场没有开启"+kindLabel(kind)+"。")
		return
	}
	s, _ := st.settings(ctx, i.GuildID)
	if why := eligibility(s, kind, mem.Roles); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	if rt.Paused(ctx) {
		rt.ReplyEphemeral(i, "❌ bot 已被暂停，现在不处理投票。")
		return
	}
	cands, _ := st.nominations(ctx, id, true)
	if len(cands) == 0 {
		rt.ReplyEphemeral(i, "⚠️ 本场没有候选人。")
		return
	}
	if len(cands) > maxOptions {
		cands = cands[:maxOptions]
	}
	// 解析昵称要联网，先占坑免得超过 3 秒
	rt.Defer(i)
	cur, _ := st.selections(ctx, id, kind, mem.User.ID)
	names := runnerOf(rt).names(ctx, i.GuildID, nomIDs(cands), maxOptions)
	var opts []discordgo.SelectMenuOption
	for _, c := range cands {
		lbl := names[c.UserID]
		if lbl == "" {
			lbl = "用户 " + c.UserID
		}
		o := discordgo.SelectMenuOption{Label: cut(lbl, 100), Value: c.UserID, Default: slices.Contains(cur, c.UserID)}
		if p := preview(c.Statement, 100); p != "" {
			o.Description = cut(p, 100)
		}
		opts = append(opts, o)
	}
	maxV := min(r.VacancyCount, len(cands))
	one := 1
	menu := discordgo.SelectMenu{CustomID: ballotID(id, kind), Placeholder: fmt.Sprintf("选择你支持的候选人（最多 %d 名）", maxV),
		MinValues: &one, MaxValues: maxV, Options: opts}
	text := fmt.Sprintf("请为 **%s｜%s** 选择候选人（最多 %d 名，提交即记录/覆盖你的投票）：", kindLabel(kind), r.Title, maxV)
	comps := []discordgo.MessageComponent{row(menu)}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Components: &comps, AllowedMentions: none}); err != nil {
		rt.Log.Warn("发投票下拉失败", "err", err)
	}
}

// validPicks 只收本场有效候选人（没被打回的），最多空位数个。
func validPicks(values []string, cands []Nomination, vacancy int) []string {
	valid := map[string]bool{}
	for _, c := range cands {
		valid[c.UserID] = true
	}
	var out []string
	for _, v := range values {
		if valid[v] && !slices.Contains(out, v) && len(out) < vacancy {
			out = append(out, v)
		}
	}
	return out
}

func updateText(rt *core.Runtime, i *discordgo.InteractionCreate, text string) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: text, Components: []discordgo.MessageComponent{}, AllowedMentions: none},
	}); err != nil {
		rt.Log.Warn("回应投票失败", "err", err)
	}
}

func onBallot(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id int64, kind string) {
	mem := memberOf(rt, i)
	if mem == nil {
		return
	}
	st := storeOf(rt)
	r := loadRound(ctx, rt, id)
	if why := checkVotable(r, i.GuildID, time.Now()); why != "" {
		updateText(rt, i, why)
		return
	}
	if !voteEnabled(r, kind) {
		updateText(rt, i, "⚠️ 本场没有开启"+kindLabel(kind)+"。")
		return
	}
	s, _ := st.settings(ctx, i.GuildID)
	if why := eligibility(s, kind, mem.Roles); why != "" {
		updateText(rt, i, why)
		return
	}
	if rt.Paused(ctx) {
		updateText(rt, i, "❌ bot 已被暂停，现在不处理投票，你的投票未被记录。")
		return
	}
	cands, _ := st.nominations(ctx, id, true)
	picks := validPicks(i.MessageComponentData().Values, cands, r.VacancyCount)
	if len(picks) == 0 {
		updateText(rt, i, "⚠️ 未选择有效候选人，投票未记录。")
		return
	}
	done, err := st.castIfVoting(ctx, id, kind, mem.User.ID, picks, time.Now())
	switch {
	case errors.Is(err, errNoRound):
		updateText(rt, i, "❌ 该募选不存在或已被移除。")
		return
	case err != nil:
		rt.Log.Warn("记募选票失败", "round", id, "err", err)
		updateText(rt, i, "❌ 投票失败，请稍后重试。")
		return
	case !done:
		updateText(rt, i, "⏳ 投票已截止。")
		return
	}
	names := ballotLabels(i)
	tags := make([]string, len(picks))
	for k, p := range picks {
		tags[k] = nameTag(names, p)
	}
	updateText(rt, i, fmt.Sprintf("✅ 已记录你的%s：%s\n（可重新点击面板按钮修改。）", kindLabel(kind), strings.Join(tags, "、")))
}

// ballotLabels 从下拉本身读出 候选人 ID → 显示名（发下拉时已经解析过昵称，不用再查一遍）。
func ballotLabels(i *discordgo.InteractionCreate) map[string]string {
	if i.Message == nil {
		return nil
	}
	out := map[string]string{}
	for _, c := range i.Message.Components {
		r, ok := c.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, x := range r.Components {
			if m, ok := x.(*discordgo.SelectMenu); ok {
				for _, o := range m.Options {
					if !strings.HasPrefix(o.Label, "用户 ") {
						out[o.Value] = o.Label
					}
				}
			}
		}
	}
	return out
}
