package roles

// 统一「身份组领取」（申请、社区投票审核，并把创作者审核、任期、到期并进来）：
//
//	成员点面板上的「申请身份组」→ 只有自己看得到的下拉（组多于 25 个时先选分类）→ 选一个组
//	  · 已经有的组：显示任期 / 到期情况，可以点「退出」（role_unclaim，走统一流程）
//	  · 没有领取规则的组（旧面板上一个组一个按钮的）：直接领取（role_claim，走统一流程）
//	  · 有领取规则的组：显示条件清单（逐条 ✅/❌ 和差距，见 conditions.go），全满足才给「提交申请」；
//	    要理由或作品链接就弹表单；提交时再实时查一遍全部条件，
//	    approval: direct 直接发（role_claim，审核本身就是条件检查，不再弹确认卡）；
//	    approval: vote 发到审核频道投票，够票自动发组，反对够了就拒绝，到期没结果就过期；结果都私信本人。
//	  · 发出去以后：expire_after 到期自动摘；term 每 ask_every 私信问留任、到 max 自动卸任（lifecycle.go）。
//
// TPB 旧面板上的按钮（sr2_apply_button / self_role_apply_button）、旧投票面板上的按钮、
// 创作者审核入口的「🔍 提交审核」（open_review_form / review_submission）切换后照样能点，见 tpbcompat.go。
//
// 申请和投票存在数据库里，按钮的 custom_id 只带面板消息 ID、身份组 ID 或申请编号，重启后照样能用。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/worksource"
)

const (
	applyOpen      = "rp:a"   // 面板上的「申请身份组」按钮
	applyActivity  = "rp:act" // 面板上的「查看我的活跃度」按钮
	applyCategory  = "rp:c:"  // 分类下拉：rp:c:<面板消息 ID>
	applySelect    = "rp:s:"  // 身份组下拉：rp:s:<面板消息 ID>
	applyGo        = "rp:go:" // 「提交申请」：rp:go:<身份组 ID>
	applyExit      = "rp:x:"  // 「退出」：rp:x:<身份组 ID>（先弹确认）
	applyExitDo    = "rp:xy:" // 确认退出：rp:xy:<身份组 ID>
	applyExitNo    = "rp:xn"  // 取消退出
	applyReason    = "rp:m:"  // 申请表单（理由、作品链接）：rp:m:<身份组 ID>
	applyWithdraw  = "rp:w:"  // 撤回申请：rp:w:<申请编号>
	applyRsnField  = "reason" // 表单里理由输入框的 ID
	applyLinkField = "link"   // 表单里作品链接输入框的 ID
)

// handleApply 处理申请面板、下拉、表单、撤回、投票和任期按钮。不是这里的返回 false。
func handleApply(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	var id string
	switch i.Type {
	case discordgo.InteractionMessageComponent:
		id = i.MessageComponentData().CustomID
	case discordgo.InteractionModalSubmit:
		id = i.ModalSubmitData().CustomID
	default:
		return false
	}
	if strings.HasPrefix(id, TermKeepPrefix) || strings.HasPrefix(id, TermQuitPrefix) {
		onTermButton(ctx, rt, i, id) // 私信里点的，没有 Member
		return true
	}
	if !strings.HasPrefix(id, "rp:") && !strings.HasPrefix(id, votePrefix) && !isTPBID(id) {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return true
	}
	if isTPBID(id) {
		handleTPB(ctx, rt, i, id)
		return true
	}
	switch {
	case id == applyOpen:
		openApply(ctx, rt, i, false)
	case id == applyActivity:
		showActivity(ctx, rt, i)
	case id == honorRestore:
		onHonorRestore(ctx, rt, i)
	case strings.HasPrefix(id, honorPastDo):
		onHonorPast(ctx, rt, i, strings.TrimPrefix(id, honorPastDo))
	case strings.HasPrefix(id, honorRestoreDo):
		onHonorRestoreDo(ctx, rt, i, strings.TrimPrefix(id, honorRestoreDo))
	case id == dutyQuit:
		onDutyQuit(ctx, rt, i)
	case id == dutyQuitSelect:
		if vals := i.MessageComponentData().Values; len(vals) > 0 {
			onExit(ctx, rt, i, vals[0])
		} else {
			respond(rt, i, "❌ 没有选岗位。", nil)
		}
	case strings.HasPrefix(id, togglePrefix): // 开关型面板：没有就领，有了就退
		onToggle(ctx, rt, i, strings.TrimPrefix(id, togglePrefix))
	case strings.HasPrefix(id, panelPrefix): // 旧面板：一个组一个按钮
		chooseRole(ctx, rt, i, strings.TrimPrefix(id, panelPrefix))
	case strings.HasPrefix(id, applyCategory):
		onCategory(ctx, rt, i, strings.TrimPrefix(id, applyCategory))
	case strings.HasPrefix(id, applySelect):
		onSelect(ctx, rt, i, strings.TrimPrefix(id, applySelect))
	case strings.HasPrefix(id, applyGo):
		onGo(ctx, rt, i, strings.TrimPrefix(id, applyGo))
	case strings.HasPrefix(id, applyExitDo):
		doExit(ctx, rt, i, strings.TrimPrefix(id, applyExitDo))
	case id == applyExitNo:
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Content: "已取消，身份组还在。", Components: []discordgo.MessageComponent{}}})
	case strings.HasPrefix(id, applyExit):
		onExit(ctx, rt, i, strings.TrimPrefix(id, applyExit))
	case strings.HasPrefix(id, applyReason) && i.Type == discordgo.InteractionModalSubmit:
		onForm(ctx, rt, i, strings.TrimPrefix(id, applyReason))
	case strings.HasPrefix(id, applyWithdraw):
		withdraw(ctx, rt, i, strings.TrimPrefix(id, applyWithdraw))
	case strings.HasPrefix(id, voteYes):
		vote(ctx, rt, i, strings.TrimPrefix(id, voteYes), store.VoteYes, "")
	case strings.HasPrefix(id, voteNo):
		vote(ctx, rt, i, strings.TrimPrefix(id, voteNo), store.VoteNo, "")
	case strings.HasPrefix(id, voteNoReason):
		showRejectForm(ctx, rt, i, strings.TrimPrefix(id, voteNoReason))
	case strings.HasPrefix(id, voteModal) && i.Type == discordgo.InteractionModalSubmit:
		vote(ctx, rt, i, strings.TrimPrefix(id, voteModal), store.VoteNo, modalValue(i, voteReasonFld))
	default:
		return false
	}
	return true
}

// respond 直接回一条只有点的人看得到的消息（可带组件）。只用于还没回应过、也不需要实时查 Discord 的交互。
func respond(rt *core.Runtime, i *discordgo.InteractionCreate, text string, comps []discordgo.MessageComponent) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Content: text, Components: comps, Flags: discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{}},
	}); err != nil {
		rt.Log.Warn("回应交互失败", "err", err)
	}
}

// fromEphemeral 这个交互是不是从只有本人看得到的消息上点的（下拉、按钮、那条消息弹出的表单）。
func fromEphemeral(i *discordgo.InteractionCreate) bool {
	return i.Message != nil && i.Message.Flags&discordgo.MessageFlagsEphemeral != 0
}

// ack 先回应「处理中」：从私密消息上点的，之后原地改那条消息；从公开消息（面板、创作者入口）上点的，
// 另起一条只有本人看得到的消息，不动公开消息。之后用 show 改内容。
func ack(rt *core.Runtime, i *discordgo.InteractionCreate) {
	resp := &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate}
	if !fromEphemeral(i) {
		resp = &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral}}
	}
	if err := rt.S.InteractionRespond(i.Interaction, resp); err != nil {
		rt.Log.Warn("回应「处理中」失败", "err", err)
	}
}

// show 在 ack 之后改那条私密消息。embeds、comps 为 nil 表示清空。
func show(rt *core.Runtime, i *discordgo.InteractionCreate, text string, embeds []*discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	if embeds == nil {
		embeds = []*discordgo.MessageEmbed{}
	}
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("更新回复失败", "err", err)
	}
}

func modalValue(i *discordgo.InteractionCreate, field string) string {
	for _, row := range i.ModalSubmitData().Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if ti, ok := c.(*discordgo.TextInput); ok && ti.CustomID == field {
				return strings.TrimSpace(ti.Value)
			}
		}
	}
	return ""
}

// cleanReason 去掉零宽字符、合并空白（免得破坏显示）。
func cleanReason(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\u200B', '\u200C', '\u200D', '\uFEFF':
			return -1
		}
		return r
	}, s)
	return truncate(strings.Join(strings.Fields(s), " "), 500)
}

func withdrawButton(appID string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "撤回申请", Style: discordgo.DangerButton, CustomID: applyWithdraw + appID},
	}}}
}

func pendingFor(ctx context.Context, rt *core.Runtime, guildID, userID string) map[string]*store.RoleApplication {
	out := map[string]*store.RoleApplication{}
	list, err := rt.Store.PendingApplications(ctx, guildID, userID)
	if err != nil {
		rt.Log.Warn("查进行中的申请失败", "err", err)
	}
	now := time.Now()
	for _, a := range list {
		if a.ExpiresAt.IsZero() || a.ExpiresAt.After(now) {
			out[a.RoleID] = a
		}
	}
	return out
}

// panelRoles 返回一个面板上能申请的身份组。面板登记的是 ["*"]（统一面板、TPB 旧面板没限定范围）就是
// 全部有领取规则的组。
func panelRoles(ctx context.Context, rt *core.Runtime, guildID, messageID string) ([]string, error) {
	roleIDs, err := rt.Store.RolePanel(ctx, messageID)
	if err != nil || len(roleIDs) == 0 {
		return nil, err
	}
	return expandPanelRoles(rt, guildID, roleIDs), nil
}

// allApplyRoles 全部有领取规则的身份组，按分类、显示名排序。
func allApplyRoles(rt *core.Runtime, guildID string) []string {
	order, by := categories(ruleIDs(rt), func(id string) *config.RoleApply { return ruleOf(rt, id) },
		func(id string) string { return applyLabel(rt, guildID, id, ruleOf(rt, id)) })
	var out []string
	for _, c := range order {
		out = append(out, by[c]...)
	}
	return out
}

// buildChoices 下拉里的各个组（不过滤满员、暂停的：选了以后条件清单会说清楚）。
func buildChoices(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleIDs []string, withCategory bool) []applyChoice {
	pending := pendingFor(ctx, rt, i.GuildID, i.Member.User.ID)
	var list []applyChoice
	for _, id := range roleIDs {
		rule := ruleOf(rt, id)
		c := applyChoice{RoleID: id, Name: applyLabel(rt, i.GuildID, id, rule), Has: slices.Contains(i.Member.Roles, id), Rule: rule, Vacancy: -1}
		if _, ok := pending[id]; ok && !c.Has {
			c.Pending = true
		}
		if withCategory && rule != nil {
			c.Category = rule.CategoryOf()
		}
		if rule != nil && rule.MaxMembers > 0 && !c.Has && !c.Pending {
			holders, waiting := capacity(ctx, rt, i.GuildID, id)
			c.Vacancy = vacancy(rule.MaxMembers, holders, waiting)
		}
		list = append(list, c)
	}
	return list
}

// openApply 成员点了「申请身份组」：给他一个只有自己看得到的下拉。组多于 25 个（Discord 下拉上限）时先选分类。
// anyPanel 为 true（TPB 旧面板）时，面板没登记过就当作能申请全部有领取规则的组。
func openApply(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, anyPanel bool) {
	if i.Message == nil {
		respond(rt, i, "⚠️ 该申请面板已被停用或已过期，请联系管理员重新创建。", nil)
		return
	}
	roleIDs, err := panelRoles(ctx, rt, i.GuildID, i.Message.ID)
	if err == nil && len(roleIDs) == 0 && anyPanel {
		roleIDs = allApplyRoles(rt, i.GuildID)
	}
	if err != nil || len(roleIDs) == 0 {
		respond(rt, i, "⚠️ 该申请面板已被停用或已过期，请联系管理员重新创建。", nil)
		return
	}
	text := "请从下面的菜单中选择您想申请的身份组，选好后会显示申请条件和您现在是否满足："
	if i.Type == discordgo.InteractionMessageComponent && i.MessageComponentData().CustomID == tpbApplyOld {
		text = legacyPanelNotice + text
	}
	pending := pendingFor(ctx, rt, i.GuildID, i.Member.User.ID)
	var waiting []string
	for _, id := range roleIDs {
		if a, ok := pending[id]; ok {
			waiting = append(waiting, fmt.Sprintf("• <@&%s>（<t:%d:R>过期）", id, a.ExpiresAt.Unix()))
		}
	}
	if len(waiting) > 0 {
		text += "\n\n📌 你的待审核申请：\n" + strings.Join(waiting, "\n") + "\n在菜单里再选它可以撤回。"
	}
	if len(roleIDs) > 25 {
		order, _ := categories(roleIDs, func(id string) *config.RoleApply { return ruleOf(rt, id) }, func(id string) string { return id })
		opts := make([]discordgo.SelectMenuOption, 0, len(order))
		for _, c := range order {
			if len(opts) == 25 {
				break
			}
			opts = append(opts, discordgo.SelectMenuOption{Label: truncate(c, 100), Value: truncate(c, 100)})
		}
		menu := discordgo.SelectMenu{CustomID: applyCategory + i.Message.ID, Placeholder: "先选一个分类...", Options: opts}
		respond(rt, i, text, []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{menu}}})
		return
	}
	menu := discordgo.SelectMenu{
		CustomID:    applySelect + i.Message.ID,
		Placeholder: "请选择要申请的身份组...",
		Options:     choiceOptions(buildChoices(ctx, rt, i, roleIDs, true)),
	}
	respond(rt, i, text, []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{menu}}})
}

// onCategory 选了分类：把下拉换成这个分类里的组（最多 25 个）。
func onCategory(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, panelID string) {
	vals := i.MessageComponentData().Values
	roleIDs, err := panelRoles(ctx, rt, i.GuildID, panelID)
	if err == nil && len(roleIDs) == 0 {
		roleIDs = allApplyRoles(rt, i.GuildID)
	}
	if err != nil || len(vals) == 0 {
		respond(rt, i, "⚠️ 该申请面板已被停用或已过期，请重新从最新面板发起申请。", nil)
		return
	}
	var in []string
	for _, id := range roleIDs {
		if ruleOf(rt, id).CategoryOf() == vals[0] {
			in = append(in, id)
		}
	}
	if len(in) == 0 {
		respond(rt, i, "这个分类下现在没有可申请的身份组。", nil)
		return
	}
	note := ""
	if len(in) > 25 {
		in, note = in[:25], "\n（这个分类超过 25 个组，只列出前 25 个，请联系管理员拆分分类。）"
	}
	menu := discordgo.SelectMenu{CustomID: applySelect + panelID, Placeholder: "请选择要申请的身份组...", Options: choiceOptions(buildChoices(ctx, rt, i, in, false))}
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: "分类：**" + vals[0] + "**" + note,
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{menu}}}},
	})
}

func onSelect(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, panelID string) {
	vals := i.MessageComponentData().Values
	if len(vals) == 0 {
		respond(rt, i, "❌ 未选择任何身份组，请重试。", nil)
		return
	}
	roleIDs, err := panelRoles(ctx, rt, i.GuildID, panelID)
	if err == nil && len(roleIDs) == 0 {
		// TPB 的旧面板可能没登记过：只认有领取规则的组
		roleIDs = allApplyRoles(rt, i.GuildID)
	}
	if err != nil || len(roleIDs) == 0 {
		respond(rt, i, "⚠️ 该申请面板已被停用或已过期，请重新从最新面板发起申请。", nil)
		return
	}
	if !slices.Contains(roleIDs, vals[0]) {
		respond(rt, i, "❌ 你选择的身份组不属于该面板允许申请的范围，请重新从该面板发起申请。", nil)
		return
	}
	chooseRole(ctx, rt, i, vals[0])
}

// chooseRole 成员选好了一个组：显示它的条件清单和本人现在是否满足。
func chooseRole(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string) {
	if roleID == "" {
		respond(rt, i, "❌ 无法解析申请身份组，请重新从申请面板发起。", nil)
		return
	}
	uid := i.Member.User.ID
	rule := ruleOf(rt, roleID)
	if rule == nil {
		// 没有领取规则的组（旧面板）：照旧直接领取或退出
		kind := kindClaim
		if slices.Contains(i.Member.Roles, roleID) {
			kind = kindUnclaim
		}
		rt.Propose(ctx, i, &core.Action{Kind: kind, Targets: []string{uid}, RoleID: roleID})
		return
	}
	ack(rt, i)
	label := applyLabel(rt, i.GuildID, roleID, rule)
	if slices.Contains(i.Member.Roles, roleID) {
		var btns []discordgo.MessageComponent
		if !rule.NoExit {
			btns = exitButton(roleID)
		}
		show(rt, i, "", []*discordgo.MessageEmbed{heldEmbed(ctx, rt, i.GuildID, uid, roleID, label, rule)}, btns)
		return
	}
	if a, ok := pendingFor(ctx, rt, i.GuildID, uid)[roleID]; ok {
		show(rt, i, pendingText(rt, a), nil, withdrawButton(a.ID))
		return
	}
	if why := claimBanned(ctx, rt, i.GuildID, uid, roleID); why != "" {
		show(rt, i, "❌ "+why, nil, nil)
		return
	}
	f, err := gatherFacts(ctx, rt, i.GuildID, i.Member, roleID, rule)
	if err != nil {
		show(rt, i, fmt.Sprintf("❌ **%s**: 处理失败，请联系管理员。", label), nil, nil)
		return
	}
	list := evaluate(roleID, rule, f, func(id string) string { return roleName(rt, i.GuildID, id) })
	show(rt, i, "", []*discordgo.MessageEmbed{roleCard(roleID, label, rule, list)}, submitButton(roleID, passed(list)))
}

// roleCard 选了一个组以后看到的卡片：说明、条件清单、申请方式、时间限制。
func roleCard(roleID, label string, rule *config.RoleApply, list []cond) *discordgo.MessageEmbed {
	var b strings.Builder
	if d := strings.TrimSpace(rule.Description); d != "" {
		b.WriteString(d + "\n\n")
	}
	b.WriteString("**申请条件**\n" + renderChecklist(list))
	color := 0x57F287
	if !passed(list) {
		color = 0xED4245
		b.WriteString("\n\n还有条件没满足，满足后再来申请。")
	}
	e := &discordgo.MessageEmbed{
		Title:       truncate("身份组："+label, 250),
		Description: truncate(b.String(), 4000),
		Color:       color,
		Fields: []*discordgo.MessageEmbedField{
			{Name: "分类", Value: rule.CategoryOf(), Inline: true},
			{Name: "申请方式", Value: approvalText(rule), Inline: true},
			{Name: "身份组", Value: "<@&" + roleID + ">", Inline: true},
		},
	}
	if s := timeLimitText(rule); s != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "时间限制", Value: s})
	}
	if len(rule.Bundle) > 0 {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "配套身份组", Value: truncate(mentionAll(rule.Bundle), 1024)})
	}
	return e
}

func approvalText(rule *config.RoleApply) string {
	s := "条件够了直接发"
	if rule.Approval == config.ApplyVote {
		s = fmt.Sprintf("投票审核（%d 支持通过 / %d 反对拒绝）", rule.ApproveVotes, rule.RejectVotes)
	}
	switch rule.ReasonMode() {
	case config.ReasonRequired:
		s += "，要填理由"
		if rule.ReasonMinLen > 2 {
			s += fmt.Sprintf("（至少 %d 字）", rule.ReasonMin())
		}
	case config.ReasonOptional:
		s += "，理由可选"
	}
	return s
}

func timeLimitText(rule *config.RoleApply) string {
	if rule.ExpireAfter > 0 {
		return "发放后 " + config.HumanDuration(rule.ExpireAfter.D()) + " 自动收回"
	}
	if t := rule.Term; t != nil && t.HandledBy != "" {
		return "留任由" + t.HandledBy + "询问"
	} else if t != nil && t.AskEvery > 0 {
		return "每 " + config.HumanDuration(t.AskEvery.D()) + " 私信问一次是否留任（不回复视为留任）"
	}
	return ""
}

func submitButton(roleID string, ok bool) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "提交申请", Style: discordgo.SuccessButton, CustomID: applyGo + roleID, Disabled: !ok},
	}}}
}

func exitButton(roleID string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "退出这个身份组", Style: discordgo.DangerButton, CustomID: applyExit + roleID},
	}}}
}

// heldEmbed 已经有这个组：说清楚任期、到期。
func heldEmbed(ctx context.Context, rt *core.Runtime, guildID, userID, roleID, label string, rule *config.RoleApply) *discordgo.MessageEmbed {
	desc := "你已拥有 <@&" + roleID + ">。"
	if g := userGrant(ctx, rt, guildID, userID, roleID); g != nil {
		desc += fmt.Sprintf("\n发放时间：<t:%d:f>", g.GrantedAt.Unix())
		if rule.ExpireAfter > 0 {
			desc += fmt.Sprintf("\n到期：<t:%d:R>（到期自动收回）", g.GrantedAt.Add(rule.ExpireAfter.D()).Unix())
		}
	}
	if rule.NoExit {
		desc += "\n\n这个身份组领取后不能自己退出，需要的话请联系管理。"
	} else {
		desc += "\n\n不想要了可以点下面的「退出这个身份组」。"
	}
	return &discordgo.MessageEmbed{Title: truncate("身份组："+label, 250), Description: desc, Color: 0x5865F2}
}

func userGrant(ctx context.Context, rt *core.Runtime, guildID, userID, roleID string) *store.RoleGrant {
	list, err := rt.Store.UserGrants(ctx, guildID, userID)
	if err != nil {
		return nil
	}
	for i := range list {
		if list[i].RoleID == roleID {
			return &list[i]
		}
	}
	return nil
}

func pendingText(rt *core.Runtime, a *store.RoleApplication) string {
	return fmt.Sprintf("⏳ <@&%s>：您的身份组申请正在人工审核阶段，请耐心等候（<t:%d:R>自动过期）。如需撤回，请点下面的「撤回申请」。",
		a.RoleID, a.ExpiresAt.Unix())
}

// onExit 点了「退出这个身份组」「卸任」或开关按钮：先让本人再确认一次（退出要二次确认）。
func onExit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string) {
	if !slices.Contains(i.Member.Roles, roleID) {
		respond(rt, i, "ℹ️ 你现在没有 <@&"+roleID+">。", nil)
		return
	}
	r := ruleOf(rt, roleID)
	if (r != nil && r.NoExit) || rt.IsHonor(ctx, roleID) {
		respond(rt, i, "ℹ️ <@&"+roleID+"> 领取后不能自己退出，需要的话请联系管理。", nil)
		return
	}
	respond(rt, i, exitConfirmText(roleID, r), exitConfirmButtons(roleID))
}

// exitConfirmText 退出前的确认说明。
func exitConfirmText(roleID string, r *config.RoleApply) string {
	t := "⚠️ 确定要退出 <@&" + roleID + "> 吗？\n退出后马上生效。想再要的话得重新申请"
	if r != nil && r.Approval != config.ApplyDirect {
		t += "，还要重新审核"
	}
	return t + "。"
}

func exitConfirmButtons(roleID string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "确定退出", Style: discordgo.DangerButton, CustomID: applyExitDo + roleID},
		discordgo.Button{Label: "取消", Style: discordgo.SecondaryButton, CustomID: applyExitNo},
	}}}
}

// doExit 确认以后真的退出：走统一流程（role_unclaim）。
func doExit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string) {
	if !slices.Contains(i.Member.Roles, roleID) {
		respond(rt, i, "ℹ️ 你现在没有 <@&"+roleID+">。", nil)
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindUnclaim, Targets: []string{i.Member.User.ID}, RoleID: roleID})
	pokePanels()
}

// onToggle 开关型面板的按钮：已经有这个组就走退出（本人确认），没有就直接提交领取（条件照常检查）。
func onToggle(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string) {
	if slices.Contains(i.Member.Roles, roleID) {
		if r := ruleOf(rt, roleID); r != nil && r.NoExit {
			respond(rt, i, "ℹ️ 你已拥有 <@&"+roleID+">。这个身份组领取后不能自己退出，需要的话请联系管理。", nil)
			return
		}
		onExit(ctx, rt, i, roleID)
		return
	}
	onGo(ctx, rt, i, roleID)
}

// onGo 点了「提交申请」：要理由或作品链接就弹表单，否则直接提交。
func onGo(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string) {
	rule := ruleOf(rt, roleID)
	if rule == nil {
		respond(rt, i, "❌ 找不到该身份组的领取规则，可能已被管理员停用。", nil)
		return
	}
	if rule.ReasonMode() != config.ReasonOff || rule.Creator != nil {
		openForm(rt, i, roleID, rule)
		return
	}
	submitApply(ctx, rt, i, roleID, rule, "", "")
}

// openForm 弹申请表单：理由（要的话）、作品链接（有作品条件的话）。
func openForm(rt *core.Runtime, i *discordgo.InteractionCreate, roleID string, rule *config.RoleApply) {
	var rows []discordgo.MessageComponent
	if rule.Creator != nil {
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
			CustomID: applyLinkField, Label: "作品链接", Style: discordgo.TextInputShort, Required: true, MaxLength: 300,
			Placeholder: "支持两种格式：帖子整体链接或帖子首条消息链接",
		}}})
	}
	if mode := rule.ReasonMode(); mode != config.ReasonOff {
		ph := "请说明申请该身份组的理由（可选）"
		if rule.Approval == config.ApplyVote {
			ph = "请详细说明申请该身份组的理由（示例：我在该频道的贡献、参与情况等）"
		}
		input := discordgo.TextInput{
			CustomID: applyRsnField, Label: "申请理由", Style: discordgo.TextInputParagraph,
			Placeholder: ph, Required: mode == config.ReasonRequired, MaxLength: 500,
		}
		if input.Required {
			input.MinLength = rule.ReasonMin()
			if input.MinLength > 2 {
				input.Placeholder = fmt.Sprintf("%s（至少 %d 字）", input.Placeholder, input.MinLength)
			}
		}
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{input}})
	}
	title := "申请理由: "
	if rule.Creator != nil {
		title = "提交作品审核: "
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{CustomID: applyReason + roleID, Title: truncate(title+applyLabel(rt, i.GuildID, roleID, rule), 45), Components: rows},
	}); err != nil {
		rt.Log.Warn("弹出申请表单失败", "err", err)
	}
}

// onForm 提交了申请表单。
func onForm(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string) {
	rule := ruleOf(rt, roleID)
	if rule == nil {
		rt.ReplyEphemeral(i, "❌ 找不到该身份组的配置，可能已被管理员移除。")
		return
	}
	reason := cleanReason(modalValue(i, applyRsnField))
	link := strings.TrimSpace(modalValue(i, applyLinkField))
	submitApply(ctx, rt, i, roleID, rule, reason, link)
}

// gatherFacts 实时查好判断条件要用的东西。m 是这次交互带来的成员（身份组是实时的）。
func gatherFacts(ctx context.Context, rt *core.Runtime, guildID string, m *discordgo.Member, roleID string, rule *config.RoleApply) (facts, error) {
	now := time.Now()
	f := facts{Now: now, UserID: m.User.ID, Roles: m.Roles, JoinedAt: m.JoinedAt}
	f.Exclusive, f.OfficePrereq = officeFacts(rt.Cfg.Offices, m.Roles, roleID)
	var err error
	if a := rule.Activity; a != nil {
		// 先把内存里还没落库的发言数写进去，免得刚达标还卡在 5 分钟的缓存里
		activity.flush(ctx, rt)
		if f.Activity, err = rt.Store.ActivitySum(ctx, guildID, f.UserID, a.Channels); err != nil {
			rt.Log.Warn("查活跃度失败", "err", err)
			return f, err
		}
		if a.ActiveDays > 0 {
			if f.ActiveDays, err = rt.Store.ActiveDaysSum(ctx, guildID, f.UserID, a.Channels, a.DailyMessages); err != nil {
				rt.Log.Warn("查活跃天数失败", "err", err)
				return f, err
			}
		}
	}
	if n := rule.NoPunishDays; n > 0 {
		if f.LastPunish, err = rt.Store.LastPunishment(ctx, f.UserID, now.Add(-days(n))); err != nil {
			rt.Log.Warn("查处罚记录失败", "err", err)
			return f, err
		}
	}
	if rule.MaxMembers > 0 {
		f.Holders, f.Pending = capacity(ctx, rt, guildID, roleID)
	}
	if rule.Approval == config.ApplyVote {
		if f.CooldownUntil, err = rt.Store.Cooldown(ctx, guildID, roleID, f.UserID, now); err != nil {
			rt.Log.Warn("查冷却期失败", "err", err)
		}
	}
	return f, nil
}

// officeFacts 任职规则（offices）里和这个组有关的：已有的、不能兼任的组；缺了的前置组。
func officeFacts(o config.Offices, roles []string, roleID string) (exclusive, missingPrereq []string) {
	if pre := o.Prerequisites[roleID]; len(pre) > 0 && !slices.ContainsFunc(pre, func(id string) bool { return slices.Contains(roles, id) }) {
		missingPrereq = pre
	}
	for _, grp := range o.Exclusive {
		if !slices.Contains(grp, roleID) {
			continue
		}
		for _, other := range grp {
			if other != roleID && slices.Contains(roles, other) && !slices.Contains(exclusive, other) {
				exclusive = append(exclusive, other)
			}
		}
	}
	return exclusive, missingPrereq
}

// claimBanned 被管理禁止领取这个组时给本人看的话；没有被禁止返回空串。查不到记录时不放行。
func claimBanned(ctx context.Context, rt *core.Runtime, guildID, userID, roleID string) string {
	ban, err := rt.Store.ClaimBanOf(ctx, guildID, userID, roleID)
	if err != nil {
		rt.Log.Warn("查禁止领取记录失败", "user", userID, "role", roleID, "err", err)
		return "查领取资格失败，请稍后再试"
	}
	if ban == nil {
		return ""
	}
	return fmt.Sprintf("你被禁止领取 <@&%s>，有疑问请联系管理", roleID)
}

// precheckClaim 发组前过一遍能力表（含暂停开关、任职规则、前置组），能领返回空串。
// 不走 CheckOnly：那个会去改面板消息。
func precheckClaim(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) string {
	if rt.Paused(ctx) && !rt.Cfg.IsSuper(actor.UserID) {
		return "bot 已被暂停，现在不能做写操作"
	}
	h, _ := core.HandlerFor(kindClaim)
	req, err := h.Request(ctx, rt, a, actor)
	if err != nil {
		return err.Error()
	}
	req.Action, req.Actor = kindClaim, actor
	if d := rt.Policy.Check(req); !d.Allowed {
		return d.Reason
	}
	return ""
}

// workExtra 把作品信息放进操作里（发组时写创作者审核记录、执行前再确认一次）。
func workExtra(extra map[string]string, w *worksource.Work, source string) {
	if w == nil {
		return
	}
	extra["work_source"] = source
	extra["work_link"] = w.Link
	extra["work_title"] = w.Title
	extra["work_place"] = w.Place
	extra["work_guild"] = w.SourceGuildID
	extra["work_forum"] = w.ForumID
	extra["work_thread"] = w.ThreadID
	extra["reactions"] = fmt.Sprint(w.Reactions)
	extra["required"] = fmt.Sprint(w.Required)
	extra["created"] = fmt.Sprint(w.CreatedAt.Unix())
}

// submitApply 提交申请：再实时查一遍全部条件，direct 直接发；vote 发投票面板。
func submitApply(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string, rule *config.RoleApply, reason, link string) {
	uid := i.Member.User.ID
	ack(rt, i)
	label := applyLabel(rt, i.GuildID, roleID, rule)
	if rt.Paused(ctx) && !rt.Cfg.IsSuper(uid) {
		show(rt, i, "❌ bot 已被暂停，现在不能做写操作", nil, nil)
		return
	}
	if slices.Contains(i.Member.Roles, roleID) {
		show(rt, i, "ℹ️ 你已拥有 <@&"+roleID+">，无需重复申请。", nil, nil)
		return
	}
	if a, waiting := pendingFor(ctx, rt, i.GuildID, uid)[roleID]; waiting {
		show(rt, i, pendingText(rt, a), nil, withdrawButton(a.ID))
		return
	}
	if reason == "" && rule.ReasonMode() == config.ReasonRequired {
		show(rt, i, "❌ 请填写申请理由。", nil, nil)
		return
	}
	if n := rule.ReasonTooShort(reason); n > 0 {
		show(rt, i, fmt.Sprintf("❌ 申请理由至少要写 %d 个字。", n), nil, nil)
		return
	}
	f, err := gatherFacts(ctx, rt, i.GuildID, i.Member, roleID, rule)
	if err != nil {
		show(rt, i, fmt.Sprintf("❌ **%s**: 处理失败，请联系管理员。", label), nil, nil)
		return
	}
	// 作品条件：其他条件都够了才去查作品（要调好几次 Discord 接口）
	pre := evaluate(roleID, rule, f, func(id string) string { return roleName(rt, i.GuildID, id) })
	if rule.Creator != nil && passed(pre) {
		if link == "" {
			show(rt, i, "❌ 请填写作品链接。", nil, nil)
			return
		}
		src, ok := worksource.Get(rule.Creator.Source)
		if !ok {
			show(rt, i, "❌ 系统配置错误：没有作品来源 "+rule.Creator.Source+"。请联系管理员。", nil, nil)
			return
		}
		w, deny := src.Check(ctx, rt, uid, link, rule.Creator, time.Now())
		if deny != "" {
			// 作品没过：直接给完整说明
			show(rt, i, deny, nil, nil)
			return
		}
		f.Work = &w
	}
	list := evaluate(roleID, rule, f, func(id string) string { return roleName(rt, i.GuildID, id) })
	if !passed(list) || hasLater(list) {
		show(rt, i, applyResultHead+msgNotEligible(label, failures(list)), []*discordgo.MessageEmbed{roleCard(roleID, label, rule, list)}, nil)
		return
	}
	extra := map[string]string{"apply": "direct"}
	if rule.Creator != nil {
		workExtra(extra, f.Work, rule.Creator.Source)
	}
	if rule.Approval != config.ApplyVote {
		a := &core.Action{Kind: kindClaim, GuildID: i.GuildID, ChannelID: i.ChannelID, ActorID: uid,
			Targets: []string{uid}, RoleID: roleID, Reason: reason, Extra: extra}
		if why := precheckClaim(ctx, rt, a, core.SubjectOf(i.Member)); why != "" {
			show(rt, i, "❌ "+why, nil, nil)
			return
		}
		ok, msg := rt.RunApproved(ctx, a, "")
		pokePanels()
		prefix := ""
		if f.Work != nil && f.Work.Passed != "" {
			prefix = f.Work.Passed + "\n\n"
		}
		if ok {
			show(rt, i, prefix+"✅ "+msg, nil, nil)
		} else {
			show(rt, i, prefix+"❌ "+strings.TrimPrefix(msg, "执行失败："), nil, nil)
		}
		return
	}
	submitVote(ctx, rt, i, roleID, rule, reason, f.Work)
}

func hasLater(list []cond) bool {
	return slices.ContainsFunc(list, func(c cond) bool { return c.Later })
}

// submitVote 要投票审核的组：建申请、发投票面板。
func submitVote(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string, rule *config.RoleApply, reason string, w *worksource.Work) {
	uid := i.Member.User.ID
	if w != nil {
		// 作品链接写进理由里，审核的人看得到
		reason = strings.TrimSpace(reason + "\n作品：" + w.Link)
	}
	appID := core.NewID()
	a := &core.Action{ID: appID, Kind: kindClaim, GuildID: i.GuildID, ChannelID: i.ChannelID, ActorID: uid,
		Targets: []string{uid}, RoleID: roleID, Reason: reason, Extra: map[string]string{"apply": appID}}
	// 资格预审：能力表 role_claim、前置组、不兼任、暂停开关，和真正发组时是同一套检查
	if why := precheckClaim(ctx, rt, a, core.SubjectOf(i.Member)); why != "" {
		show(rt, i, "❌ "+why, nil, nil)
		return
	}
	name := applyLabel(rt, i.GuildID, roleID, rule)
	label := "<@&" + roleID + ">"
	app := store.RoleApplication{
		ID: appID, GuildID: i.GuildID, ChannelID: i.ChannelID, UserID: uid, RoleID: roleID, Reason: reason,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(rule.Expire.D()),
	}
	if err := rt.Store.CreateApplication(ctx, app); err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			show(rt, i, "⏳ "+label+"：您的身份组申请正在人工审核阶段，请耐心等候。如需撤回，请重新打开申请面板选择该身份组。", nil, nil)
			return
		}
		show(rt, i, "❌ "+label+"：提交审核失败，请联系管理员。（"+err.Error()+"）", nil, nil)
		return
	}
	app.Status = store.AppPending
	rv := review{App: &app, RoleName: name, Rule: *rule}
	rv.Holders, rv.Waiting = capacity(ctx, rt, i.GuildID, roleID)
	msg, err := postReview(ctx, rt, rule.ReviewChannel, fmt.Sprintf("身份组申请-%s-%s", name, i.Member.User.Username), &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{rv.embed()}, Components: reviewButtons(appID),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	if err != nil {
		_ = rt.Store.ResolveApplication(ctx, appID, store.AppPending, store.AppFailed, "", "发审核面板失败："+err.Error())
		rt.Log.Warn("发身份组申请审核面板失败", "err", err)
		show(rt, i, "❌ "+label+"：提交审核失败，请联系管理员。（"+core.ExplainError(err)+"）", nil, nil)
		return
	}
	_ = rt.Store.SetReviewMessage(ctx, appID, msg.ChannelID, msg.ID)
	_ = rt.Store.Log(ctx, appID, uid, "apply_created", map[string]any{"role_id": roleID, "reason": reason, "review_message": msg.ID})
	rt.Audit(i.GuildID, fmt.Sprintf("📜 **身份组申请** · 申请人 <@%s> · 身份组 <@&%s> · 审核 https://discord.com/channels/%s/%s/%s · 编号 `%s`",
		uid, roleID, i.GuildID, msg.ChannelID, msg.ID, appID))
	pokePanels()
	show(rt, i, fmt.Sprintf("⏳ %s：资格审查通过，已提交社区审核。结果会私信通知您（%s 内没有结果会自动过期）。",
		label, config.HumanDuration(rule.Expire.D())), nil, nil)
}

// withdrawCooldown 撤回申请后多久才能再申请同一个身份组。
const withdrawCooldown = time.Hour

// withdraw 本人撤回进行中的申请。
func withdraw(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, appID string) {
	app, err := rt.Store.GetApplication(ctx, appID)
	if err != nil || app.UserID != i.Member.User.ID {
		respond(rt, i, "❌ 未找到你的这个申请。", nil)
		return
	}
	if err := rt.Store.ResolveApplication(ctx, appID, store.AppPending, store.AppWithdrawn, app.UserID, "申请人撤回"); err != nil {
		rt.ReplyEphemeral(i, "这个申请已经处理完了，不能撤回。")
		return
	}
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: fmt.Sprintf("✅ 已撤回你对 <@&%s> 的申请。", app.RoleID),
			Components: []discordgo.MessageComponent{}, Embeds: []*discordgo.MessageEmbed{}, AllowedMentions: &discordgo.MessageAllowedMentions{}},
	})
	// 撤回后过一会儿才能再申请同一个组（每次申请都要发一张审核面板，不限的话能「申请—撤回—再申请」无限循环）
	if err := rt.Store.SetCooldown(ctx, app.GuildID, app.RoleID, app.UserID, time.Now().Add(withdrawCooldown)); err != nil {
		rt.Log.Warn("记撤回冷却失败", "app", appID, "err", err)
	}
	_ = rt.Store.Log(ctx, appID, app.UserID, "apply_withdrawn", nil)
	rt.Audit(app.GuildID, fmt.Sprintf("🚫 **身份组申请撤回** · 申请人 <@%s> · 身份组 <@&%s> · 编号 `%s`", app.UserID, app.RoleID, appID))
	refreshReview(ctx, rt, appID, "🚫 **申请人已撤回申请**。")
	pokePanels()
}

// refreshReview 按数据库里的最新状态重画投票面板。结束了就去掉按钮。
func refreshReview(ctx context.Context, rt *core.Runtime, appID, note string) {
	app, err := rt.Store.GetApplication(ctx, appID)
	if err != nil || app.ReviewMessageID == "" {
		return
	}
	votes, err := rt.Store.Votes(ctx, appID)
	if err != nil {
		rt.Log.Warn("查投票失败", "err", err)
	}
	rule := config.RoleApply{}
	if r := ruleOf(rt, app.RoleID); r != nil {
		rule = *r
	}
	rv := review{App: app, RoleName: applyLabel(rt, app.GuildID, app.RoleID, &rule), Rule: rule, T: countVotes(votes), Note: note}
	if app.Status == store.AppPending {
		rv.Holders, rv.Waiting = capacity(ctx, rt, app.GuildID, app.RoleID)
	}
	comps := []discordgo.MessageComponent{}
	if app.Status == store.AppPending {
		comps = reviewButtons(appID)
	}
	embeds := []*discordgo.MessageEmbed{rv.embed()}
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{
		Channel: app.ReviewChannelID, ID: app.ReviewMessageID, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}); err != nil {
		rt.Log.Warn("更新审核面板失败", "app", appID, "err", err)
	}
}

// ---- 投票 ----

func showRejectForm(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, appID string) {
	app, err := rt.Store.GetApplication(ctx, appID)
	if err != nil {
		respond(rt, i, "❌ 找不到对应投票面板，可能已结束。", nil)
		return
	}
	if why := voterProblem(ruleOf(rt, app.RoleID), core.SubjectOf(i.Member), app.UserID); why != "" {
		respond(rt, i, why, nil)
		return
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: voteModal + appID,
			Title:    "填写反对理由（可选）",
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
				CustomID: voteReasonFld, Label: "反对理由（可选）", Style: discordgo.TextInputParagraph,
				Placeholder: "可选：简要说明反对原因，便于申请人理解改进方向。", Required: false, MaxLength: 300,
			}}}},
		},
	}); err != nil {
		rt.Log.Warn("弹出反对理由表单失败", "err", err)
	}
}

func vote(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, appID, v, reason string) {
	// 先回「处理中」（只有投票人看得到），后面可能要实时查人、发组
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral},
	}); err != nil {
		rt.Log.Warn("回应「处理中」失败", "err", err)
	}
	say := func(text string) {
		_, _ = rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, AllowedMentions: &discordgo.MessageAllowedMentions{}})
	}
	app, err := rt.Store.GetApplication(ctx, appID)
	if err != nil {
		say("❌ 找不到对应投票面板，可能已结束。")
		return
	}
	if app.Status != store.AppPending {
		say("❌ 此申请已结束或已失效，无法继续投票。")
		return
	}
	if !app.ExpiresAt.IsZero() && time.Now().After(app.ExpiresAt) {
		say("❌ 此申请已过期，无法继续投票。")
		return
	}
	rule := ruleOf(rt, app.RoleID)
	voter := core.SubjectOf(i.Member)
	if why := voterProblem(rule, voter, app.UserID); why != "" {
		say(why)
		return
	}
	if rt.Paused(ctx) {
		say("❌ bot 已被暂停，现在不处理投票，您的操作未被记录。")
		return
	}
	reason = cleanReason(reason)
	votes, err := rt.Store.CastVote(ctx, appID, voter.UserID, v, reason, time.Now())
	if err != nil {
		if errors.Is(err, store.ErrStale) {
			say("❌ 投票正在处理中或已结束，您的操作未被记录。")
		} else {
			say("❌ 处理投票时发生错误，请稍后重试。")
			rt.Log.Warn("记票失败", "err", err)
		}
		return
	}
	_ = rt.Store.Log(ctx, appID, voter.UserID, "apply_vote", map[string]string{"vote": v, "reason": reason})
	t := countVotes(votes)
	switch decide(t, *rule) {
	case store.AppApproved:
		say(approve(ctx, rt, app, *rule, t, voter.UserID))
	case store.AppRejected:
		say(reject(ctx, rt, app, *rule, t, voter.UserID))
	default:
		refreshReview(ctx, rt, appID, "")
		say(voteRecorded(v, reason))
	}
}

// approve 够票：锁定申请，再按申请人现在的身份组走能力表发组。
func approve(ctx context.Context, rt *core.Runtime, app *store.RoleApplication, rule config.RoleApply, t tally, by string) string {
	detail := fmt.Sprintf("社区投票通过（支持 %d / 反对 %d）", len(t.Yes), len(t.No))
	if err := rt.Store.ResolveApplication(ctx, app.ID, store.AppPending, store.AppApproved, by, detail); err != nil {
		return "❌ 该申请已被其他审核操作处理，本次终结已跳过。"
	}
	a := &core.Action{
		Kind: kindClaim, GuildID: app.GuildID, ChannelID: app.ChannelID, ActorID: app.UserID,
		Targets: []string{app.UserID}, RoleID: app.RoleID, Reason: app.Reason,
		Extra: map[string]string{"apply": app.ID, "voted": "1", "detail": detail},
	}
	ok, msg := rt.RunApproved(ctx, a, by)
	_ = rt.Store.Log(ctx, app.ID, by, "apply_approved", map[string]any{"ok": ok, "result": msg, "action": a.ID})
	if !ok {
		_ = rt.Store.ResolveApplication(ctx, app.ID, store.AppApproved, store.AppFailed, "", msg)
		refreshReview(ctx, rt, app.ID, "⚠️ 投票已通过，但身份组发放失败："+msg)
		rt.DM(app.UserID, dmFailed(applyLabel(rt, app.GuildID, app.RoleID, &rule), msg))
		return "⚠️ 投票已达通过阈值，但身份组发放失败：" + msg
	}
	refreshReview(ctx, rt, app.ID, "✅ "+msg)
	return "✅ 投票已结束，申请已处理。"
}

func reject(ctx context.Context, rt *core.Runtime, app *store.RoleApplication, rule config.RoleApply, t tally, by string) string {
	detail := fmt.Sprintf("社区投票未通过（支持 %d / 反对 %d）", len(t.Yes), len(t.No))
	if err := rt.Store.ResolveApplication(ctx, app.ID, store.AppPending, store.AppRejected, by, detail); err != nil {
		return "❌ 该申请已被其他审核操作处理，本次终结已跳过。"
	}
	_ = rt.Store.Log(ctx, app.ID, by, "apply_rejected", detail)
	rt.Audit(app.GuildID, fmt.Sprintf("❎ **身份组申请未通过** · 申请人 <@%s> · 身份组 <@&%s> · %s · 编号 `%s`", app.UserID, app.RoleID, detail, app.ID))
	// 被拒后的冷却期（配了才有）
	if rule.Cooldown > 0 {
		if err := rt.Store.SetCooldown(ctx, app.GuildID, app.RoleID, app.UserID, time.Now().Add(rule.Cooldown.D())); err != nil {
			rt.Log.Warn("记冷却期失败", "app", app.ID, "err", err)
		}
	}
	refreshReview(ctx, rt, app.ID, "")
	pokePanels()
	rt.DM(app.UserID, dmRejectedText(&rule, applyLabel(rt, app.GuildID, app.RoleID, &rule), roleName(rt, app.GuildID, app.RoleID), app.UserID, t.Reasons))
	return "✅ 投票已结束，申请已处理。"
}

// ---- 过期 ----

// expireLoop 每分钟把到期还没结果的申请标成过期，更新投票面板并私信本人。
func expireLoop(ctx context.Context, rt *core.Runtime) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	var lastReconcile time.Time
	for {
		expireApplications(ctx, rt)
		// 每小时核对一次现任记录（人退服了、身份组被别的途径摘了，就结束记录，见 stale.go）
		if time.Since(lastReconcile) >= time.Hour && !rt.Paused(ctx) {
			lastReconcile = time.Now()
			reconcileGrants(ctx, rt)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func expireApplications(ctx context.Context, rt *core.Runtime) {
	list, err := rt.Store.DueApplications(ctx, time.Now())
	if err != nil {
		rt.Log.Warn("查过期申请失败", "err", err)
		return
	}
	for _, app := range list {
		if err := rt.Store.ResolveApplication(ctx, app.ID, store.AppPending, store.AppExpired, "", "过期"); err != nil {
			continue
		}
		_ = rt.Store.Log(ctx, app.ID, "", "apply_expired", nil)
		refreshReview(ctx, rt, app.ID, "⌛ **该申请已过期**（超过期限未完成审核）。")
		ttl := app.ExpiresAt.Sub(app.CreatedAt)
		rt.DM(app.UserID, dmExpired(applyLabel(rt, app.GuildID, app.RoleID, ruleOf(rt, app.RoleID)), ttl))
	}
}
