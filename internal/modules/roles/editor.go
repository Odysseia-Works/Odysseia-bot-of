package roles

// 领取规则管理（/领取面板 设置）：管理在 Discord 里新增、修改、停用可领取的身份组和它们的条件，不用改配置文件。
//
//	/领取面板 设置 → 私密消息：下拉选一个已有的组，或者用身份组选择器选任意组（没有规则的就是新增）
//	→ 编辑卡：当前规则一览 + 各分项按钮（基本、审核、身份组条件、活跃度、账号与处罚、时间限制、作品、私信模板），
//	  每个按钮弹一张表单，提交后改的是草稿（存在数据库 kv 里，按人、按组分开，重启不丢）
//	→「保存」：先显示改前改后对比的确认卡（走 rt.Propose，动作 role_rule_edit，本人确认），确认后写进 role_rules、
//	  马上生效，日志频道留一条（core 的审计日志，带改动摘要）。「停用此组」同样走确认卡。
//
// 安全（确认时用 Discord 实时数据再查一遍，见 ruleSafety）：
//   - @everyone、bot / 集成自带的组不能加；排在 bot 最高身份组之上或相同的组（含配套组）不能加；
//   - 排在操作者最高身份组之上或相同的组不能加、不能改（超管除外）；
//   - 带管理员、管理服务器、管理身份组、封禁、踢出、管理频道、管理 Webhook、禁言成员权限的组，以及职务组（ranks 里的组），
//     自己或配套组是这种组时只能设成 vote（投票审核），不能 direct。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	kindRuleEdit = "role_rule_edit"

	edPick    = "rr:pick"  // 已有规则的下拉
	edRole    = "rr:role"  // 身份组选择器
	edSection = "rr:e:"    // 分项按钮：rr:e:<分项>:<身份组>
	edForm    = "rr:f:"    // 分项表单：rr:f:<分项>:<身份组>
	edSave    = "rr:save:" // 保存：rr:save:<身份组>
	edOff     = "rr:off:"  // 停用：rr:off:<身份组>
	edDrop    = "rr:drop:" // 放弃草稿：rr:drop:<身份组>
)

func init() { core.Register(kindRuleEdit, ruleEditHandler{}) }

// ---- 草稿 ----

type draft struct {
	Rule     config.RoleApply `json:"rule"`
	Disabled bool             `json:"disabled"`
	New      bool             `json:"new"`
}

func draftKey(userID, roleID string) string { return "rruledraft:" + userID + ":" + roleID }

// currentRule 库里这个组的规则（含停用的）。没有返回 nil。
func currentRule(ctx context.Context, rt *core.Runtime, roleID string) (*config.RoleApply, bool, error) {
	row, err := rt.Store.RoleRuleOf(ctx, roleID)
	if err != nil {
		return nil, false, err
	}
	if row == nil {
		if r := ruleOf(rt, roleID); r != nil { // 库还没载入时退回配置
			return r, false, nil
		}
		return nil, false, nil
	}
	var r config.RoleApply
	if err := json.Unmarshal(row.Rule, &r); err != nil {
		return nil, false, err
	}
	return &r, row.Disabled, nil
}

// newRuleTemplate 新加一个组时的初始规则：先暂停招募，设好条件再打开。
func newRuleTemplate() config.RoleApply {
	return config.RoleApply{Approval: config.ApplyVote, ApproveVotes: 3, RejectVotes: 3, Paused: true, Category: "其他", Expire: config.DefaultApplyExpire}
}

func loadDraft(ctx context.Context, rt *core.Runtime, userID, roleID string) (draft, error) {
	if raw, _ := rt.Store.Get(ctx, draftKey(userID, roleID)); raw != "" {
		var d draft
		if json.Unmarshal([]byte(raw), &d) == nil {
			return d, nil
		}
	}
	r, disabled, err := currentRule(ctx, rt, roleID)
	if err != nil {
		return draft{}, err
	}
	if r == nil {
		return draft{Rule: newRuleTemplate(), New: true}, nil
	}
	return draft{Rule: *r, Disabled: disabled}, nil
}

func saveDraft(ctx context.Context, rt *core.Runtime, userID, roleID string, d draft) error {
	b, _ := json.Marshal(d)
	return rt.Store.Set(ctx, draftKey(userID, roleID), string(b))
}

// ---- 入口 ----

func openEditor(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if !rt.CheckOnly(ctx, i, &core.Action{ID: core.NewID(), Kind: kindRuleEdit}) {
		return
	}
	text, comps := pickerView(ctx, rt, i.GuildID)
	empty := []*discordgo.MessageEmbed{}
	_, _ = rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Components: &comps, Embeds: &empty,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
}

func pickerView(ctx context.Context, rt *core.Runtime, guildID string) (string, []discordgo.MessageComponent) {
	rows, _ := rt.Store.RoleRules(ctx)
	var opts []discordgo.SelectMenuOption
	for _, row := range rows {
		r, _ := decodeRule(row.RoleID, row.Rule)
		label := applyLabel(rt, guildID, row.RoleID, &r)
		desc := r.CategoryOf()
		if row.Disabled {
			desc += " · 已停用"
		} else if r.Paused {
			desc += " · 暂停招募"
		}
		if row.Source == "edited" {
			desc += " · 管理改过"
		}
		opts = append(opts, discordgo.SelectMenuOption{Label: truncate(label, 100), Value: row.RoleID, Description: truncate(desc, 100)})
	}
	text := "**身份组领取规则管理**\n在下拉里选一个已有的组修改，或者用第二个选择器选任意身份组（还没有规则的就是新增）。\n改动先存成草稿，点「保存」后会显示改前改后对比，确认后才生效。"
	if len(opts) > 25 {
		opts = opts[:25]
		text += "\n（已有的组超过 25 个，下拉只列前 25 个，其余的用第二个选择器选。）"
	}
	var comps []discordgo.MessageComponent
	if len(opts) > 0 {
		comps = append(comps, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.SelectMenu{CustomID: edPick, Placeholder: "选一个已有的组...", Options: opts}}})
	}
	comps = append(comps, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.SelectMenu{MenuType: discordgo.RoleSelectMenu, CustomID: edRole, Placeholder: "或者选任意身份组（新增）..."}}})
	return text, comps
}

// handleEditor 处理规则管理的下拉、按钮、表单。不是这里的返回 false。
func handleEditor(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	var id string
	switch i.Type {
	case discordgo.InteractionMessageComponent:
		id = i.MessageComponentData().CustomID
	case discordgo.InteractionModalSubmit:
		id = i.ModalSubmitData().CustomID
	default:
		return false
	}
	if !strings.HasPrefix(id, "rr:") {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return true
	}
	// 界面上先粗查一下有没有这个能力；真正保存时走 rt.Propose 全套检查
	if !rt.Policy.Can(core.SubjectOf(i.Member), kindRuleEdit) && !rt.Cfg.IsSuper(i.Member.User.ID) {
		respond(rt, i, "❌ 你没有「修改身份组领取规则」的权限", nil)
		return true
	}
	uid := i.Member.User.ID
	// 荣誉组的领取规则只有 admin 能改
	if roleID := editorRoleID(i, id); roleID != "" {
		if why := rt.HonorDenied(ctx, core.SubjectOf(i.Member), roleID); why != "" {
			respond(rt, i, "❌ "+why, nil)
			return true
		}
	}
	switch {
	case id == edPick || id == edRole:
		vals := i.MessageComponentData().Values
		if len(vals) == 0 {
			respond(rt, i, "❌ 没有选身份组。", nil)
			return true
		}
		_ = rt.Store.Set(ctx, draftKey(uid, vals[0]), "") // 重新选组＝从库里的版本开始
		updateEditor(ctx, rt, i, vals[0], "")
	case strings.HasPrefix(id, edSection):
		sec, roleID, _ := strings.Cut(strings.TrimPrefix(id, edSection), ":")
		d, err := loadDraft(ctx, rt, uid, roleID)
		if err != nil {
			respond(rt, i, "❌ 读规则失败："+err.Error(), nil)
			return true
		}
		openSection(rt, i, sec, roleID, &d.Rule)
	case strings.HasPrefix(id, edForm) && i.Type == discordgo.InteractionModalSubmit:
		sec, roleID, _ := strings.Cut(strings.TrimPrefix(id, edForm), ":")
		d, err := loadDraft(ctx, rt, uid, roleID)
		if err != nil {
			respond(rt, i, "❌ 读规则失败："+err.Error(), nil)
			return true
		}
		vals := map[string]string{}
		for _, row := range i.ModalSubmitData().Components {
			if r, ok := row.(*discordgo.ActionsRow); ok {
				for _, c := range r.Components {
					if ti, ok := c.(*discordgo.TextInput); ok {
						vals[ti.CustomID] = ti.Value
					}
				}
			}
		}
		note := ""
		if err := applySection(sec, &d.Rule, vals, rt.Cfg.Aliases, rt.Cfg.CreatorReview.Sources); err != nil {
			note = "⚠️ 这一项没改成：" + err.Error()
		} else if why := honorTimeErr(rt.IsHonor(ctx, roleID), &d.Rule); why != "" {
			note = "⚠️ 这一项没改成：" + why
		} else if err := saveDraft(ctx, rt, uid, roleID, d); err != nil {
			note = "⚠️ 草稿没存上：" + err.Error()
		} else {
			note = "✏️ 已改进草稿，还没生效。改完点「保存」。"
		}
		updateEditor(ctx, rt, i, roleID, note)
	case strings.HasPrefix(id, edDrop):
		roleID := strings.TrimPrefix(id, edDrop)
		_ = rt.Store.Set(ctx, draftKey(uid, roleID), "")
		text, comps := pickerView(ctx, rt, i.GuildID)
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Content: "已放弃 <@&" + roleID + "> 的草稿。\n\n" + text, Components: comps, Embeds: []*discordgo.MessageEmbed{}}})
	case strings.HasPrefix(id, edSave), strings.HasPrefix(id, edOff):
		off := strings.HasPrefix(id, edOff)
		roleID := strings.TrimPrefix(strings.TrimPrefix(id, edSave), edOff)
		proposeRuleEdit(ctx, rt, i, roleID, off)
	default:
		return false
	}
	return true
}

// updateEditor 把私密消息换成某个组的编辑卡。
func updateEditor(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID, note string) {
	d, err := loadDraft(ctx, rt, i.Member.User.ID, roleID)
	if err != nil {
		respond(rt, i, "❌ 读规则失败："+err.Error(), nil)
		return
	}
	before, disabled, _ := currentRule(ctx, rt, roleID)
	e := editorEmbed(rt, i.GuildID, roleID, d, before, disabled)
	content := note
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: content, Embeds: []*discordgo.MessageEmbed{e}, Components: editorButtons(roleID, d.New),
			AllowedMentions: &discordgo.MessageAllowedMentions{}}})
}

func editorEmbed(rt *core.Runtime, guildID, roleID string, d draft, before *config.RoleApply, disabled bool) *discordgo.MessageEmbed {
	status := "启用中"
	switch {
	case d.New:
		status = "新增（还没有规则）"
	case disabled:
		status = "已停用（保存后重新启用）"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "身份组：<@&%s>　状态：%s\n\n", roleID, status)
	for _, f := range ruleFields(&d.Rule) {
		fmt.Fprintf(&b, "**%s**：%s\n", f[0], f[1])
	}
	chk := d.Rule
	if probs := config.NormalizeRule(roleID, &chk, "规则"); len(probs) > 0 {
		b.WriteString("\n⚠️ 现在保存不了：\n• " + strings.Join(probs, "\n• "))
	}
	if before != nil {
		if diff := ruleDiff(before, &d.Rule); len(diff) > 0 {
			b.WriteString(fmt.Sprintf("\n\n草稿里改了 %d 项（还没生效）。", len(diff)))
		}
	}
	return &discordgo.MessageEmbed{Title: truncate("领取规则："+applyLabel(rt, guildID, roleID, &d.Rule), 250), Description: truncate(b.String(), 4000), Color: 0xF0A020}
}

func editorButtons(roleID string, isNew bool) []discordgo.MessageComponent {
	btn := func(label, sec string) discordgo.MessageComponent {
		return discordgo.Button{Label: label, Style: discordgo.SecondaryButton, CustomID: edSection + sec + ":" + roleID}
	}
	row3 := []discordgo.MessageComponent{
		discordgo.Button{Label: "保存（先看对比）", Style: discordgo.SuccessButton, CustomID: edSave + roleID},
		discordgo.Button{Label: "放弃草稿", Style: discordgo.SecondaryButton, CustomID: edDrop + roleID},
	}
	if !isNew {
		row3 = append(row3, discordgo.Button{Label: "停用此组", Style: discordgo.DangerButton, CustomID: edOff + roleID})
	}
	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{btn("基本", "basic"), btn("审核方式", "review"), btn("身份组条件", "roles"), btn("活跃度", "act"), btn("账号与处罚", "acct")}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{btn("时间限制", "time"), btn("作品条件", "work"), btn("私信、公示、退出", "dm")}},
		discordgo.ActionsRow{Components: row3},
	}
}

// ---- 分项表单 ----

type field struct {
	ID, Label, Value, Placeholder string
	Long                          bool
}

func idsText(ids []string) string { return strings.Join(ids, " ") }

func durText(d config.Duration) string {
	if d <= 0 {
		return ""
	}
	return compactDuration(d.D())
}

// compactDuration 写成能再读回来的短格式，如 30d、1d12h、2m。
func compactDuration(d time.Duration) string {
	var b strings.Builder
	for _, u := range []struct {
		s string
		d time.Duration
	}{{"d", 24 * time.Hour}, {"h", time.Hour}, {"m", time.Minute}, {"s", time.Second}} {
		if n := d / u.d; n > 0 {
			fmt.Fprintf(&b, "%d%s", n, u.s)
			d -= n * u.d
		}
	}
	return b.String()
}

func intText(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// sectionFields 一个分项表单里的输入框（带现在的值）。Discord 表单最多 5 个输入框。
func sectionFields(sec string, r *config.RoleApply) (string, []field) {
	switch sec {
	case "basic":
		reason := map[string]string{config.ReasonRequired: "必填", config.ReasonOptional: "可选"}[r.ReasonMode()]
		if reason == "必填" && r.ReasonMinLen > 2 {
			reason = fmt.Sprintf("必填 %d", r.ReasonMin())
		}
		return "基本", []field{
			{ID: "label", Label: "显示名（不填用身份组名）", Value: r.Label},
			{ID: "category", Label: "分类（如 答疑、中层、创作者、其他）", Value: r.Category},
			{ID: "description", Label: "说明", Value: r.Description, Long: true},
			{ID: "reason", Label: "申请理由：必填 / 可选 / 不问（必填可加最少字数）", Value: reason, Placeholder: "不问；要求至少 100 字写「必填 100」"},
			{ID: "paused", Label: "暂停招募：是 / 否", Value: map[bool]string{true: "是", false: "否"}[r.Paused]},
		}
	case "review":
		votes := ""
		if r.ApproveVotes > 0 || r.RejectVotes > 0 {
			votes = fmt.Sprintf("%d/%d", r.ApproveVotes, r.RejectVotes)
		}
		return "审核方式", []field{
			{ID: "approval", Label: "审核方式：direct 直接发 / vote 投票", Value: r.Approval},
			{ID: "review_channel", Label: "审核频道（ID 或别名，vote 必填）", Value: r.ReviewChannel},
			{ID: "voters", Label: "谁能投票（身份组或用户，空格分隔）", Value: idsText(r.Voters)},
			{ID: "votes", Label: "票数：支持/反对，如 3/3", Value: votes},
			{ID: "expire", Label: "申请多久没结果就过期，如 7d", Value: durText(r.Expire)},
		}
	case "roles":
		return "身份组条件", []field{
			{ID: "prerequisite", Label: "前置组（有其中任意一个才能申请）", Value: idsText(r.Prerequisite)},
			{ID: "forbid", Label: "排斥组（有其中任意一个就不能领）", Value: idsText(r.Forbid)},
			{ID: "bundle", Label: "配套组（通过时一并发）", Value: idsText(r.Bundle)},
			{ID: "max_members", Label: "名额上限（空＝不限）", Value: intText(r.MaxMembers)},
			{ID: "cooldown", Label: "被拒后冷却，如 7d（空＝没有）", Value: durText(r.Cooldown)},
		}
	case "act":
		a := r.Activity
		if a == nil {
			a = &config.ApplyActivity{}
		}
		daily := ""
		if a.DailyMessages > 0 || a.ActiveDays > 0 {
			daily = fmt.Sprintf("%d/%d", a.DailyMessages, a.ActiveDays)
		}
		return "活跃度（频道空＝不要求）", []field{
			{ID: "channels", Label: "统计哪些频道（几个合算，空格分隔）", Value: idsText(a.Channels)},
			{ID: "messages", Label: "发言数", Value: intText(a.Messages)},
			{ID: "mentioned", Label: "被提及数", Value: intText(a.Mentioned)},
			{ID: "mentioning", Label: "主动提及数", Value: intText(a.Mentioning)},
			{ID: "daily", Label: "每日发言数/天数，如 50/3", Value: daily},
		}
	case "acct":
		return "账号与处罚", []field{
			{ID: "join_days", Label: "入服满几天（空＝不要求）", Value: intText(r.JoinDays)},
			{ID: "account_days", Label: "Discord 账号注册满几天", Value: intText(r.AccountDays)},
			{ID: "no_punish_days", Label: "最近几天没有禁言或警告", Value: intText(r.NoPunishDays)},
		}
	case "time":
		var ask string
		if r.Term != nil {
			ask = durText(r.Term.AskEvery)
		}
		return "时间限制（和任期只能二选一）", []field{
			{ID: "expire_after", Label: "发放后多久自动收回，如 7d", Value: durText(r.ExpireAfter)},
			{ID: "ask_every", Label: "任期：每隔多久问留任，如 30d", Value: ask},
		}
	case "work":
		var n, age, src string
		if c := r.Creator; c != nil {
			n, age = intText(c.Reactions), durText(c.MinPostAge)
			var lines []string
			for _, s := range c.Sources {
				lines = append(lines, s.Guild+": "+strings.Join(s.Forums, " "))
			}
			src = strings.Join(lines, "\n")
		}
		return "作品条件（反应数空＝不要作品）", []field{
			{ID: "reactions", Label: "首楼不重复反应数", Value: n},
			{ID: "min_post_age", Label: "作品发布满多久，如 72h", Value: age},
			{ID: "sources", Label: "白名单：每行「服务器: 论坛 论坛」", Value: src, Long: true, Placeholder: "空＝用 creator_review 的白名单"},
		}
	case "dm":
		ann := r.Announce
		if ann == config.AnnounceOff {
			ann = "关"
		}
		exit := "能"
		if r.NoExit {
			exit = "不能"
		}
		style := "岗位"
		if r.Toggle {
			style = "开关"
		}
		return "私信、公示、退出、面板样式", []field{
			{ID: "dm_approved", Label: "通过时私信（空＝默认）", Value: r.DMApproved, Long: true},
			{ID: "dm_rejected", Label: "被拒时私信（空＝默认）", Value: r.DMRejected, Long: true},
			{ID: "announce", Label: "公示频道（空＝任命公示频道，关＝不公示）", Value: ann, Placeholder: "频道 ID、别名，或「关」"},
			{ID: "exit", Label: "成员能不能自己退出（能／不能）", Value: exit},
			{ID: "style", Label: "面板样式（岗位／开关）", Value: style, Placeholder: "开关＝不显示名额和活跃度，只有领取/退出按钮"},
		}
	}
	return "", nil
}

func openSection(rt *core.Runtime, i *discordgo.InteractionCreate, sec, roleID string, r *config.RoleApply) {
	title, fields := sectionFields(sec, r)
	if len(fields) == 0 {
		respond(rt, i, "❌ 不认识的分项。", nil)
		return
	}
	var rows []discordgo.MessageComponent
	for _, f := range fields {
		style := discordgo.TextInputShort
		if f.Long {
			style = discordgo.TextInputParagraph
		}
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
			CustomID: f.ID, Label: truncate(f.Label, 45), Style: style, Value: truncate(f.Value, 4000), Placeholder: truncate(f.Placeholder, 100),
			Required: false, MaxLength: 4000,
		}}})
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{CustomID: edForm + sec + ":" + roleID, Title: truncate(title, 45), Components: rows}}); err != nil {
		rt.Log.Warn("弹出规则表单失败", "err", err)
	}
}

var mentionWrap = regexp.MustCompile(`^<[@#][&!]?(\d+)>$`)

// parseIDs 读一串身份组、频道或用户：ID、<@&ID>、<#ID>、配置里的别名都行，用空格、逗号、顿号、换行分隔。
func parseIDs(s string, aliases map[string]string) ([]string, error) {
	toks := strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == ',' || r == '，' || r == '、' || r == '\n' || r == '\t' || r == '　'
	})
	var out []string
	for _, t := range toks {
		t = strings.TrimSpace(t)
		if m := mentionWrap.FindStringSubmatch(t); m != nil {
			t = m[1]
		}
		id := ""
		switch {
		case isID(t):
			id = t
		case isID(aliases[t]):
			id = aliases[t]
		default:
			return nil, fmt.Errorf("「%s」既不是 ID 也不是配置里的别名", t)
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

func parseInt(s, what string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "无" || s == "不限" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s要填不小于 0 的整数，写的是「%s」", what, s)
	}
	return n, nil
}

func parseDur(s, what string) (config.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" || s == "无" || s == "不限" {
		return 0, nil
	}
	d, err := config.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%s：%v", what, err)
	}
	return config.Duration(d), nil
}

// parsePair 读「3/3」这种两个数。
func parsePair(s, what string) (int, int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, nil
	}
	a, b, ok := strings.Cut(strings.NewReplacer("／", "/", " ", "/").Replace(s), "/")
	if !ok {
		return 0, 0, fmt.Errorf("%s要写成「数/数」，写的是「%s」", what, s)
	}
	x, err1 := parseInt(a, what)
	y, err2 := parseInt(b, what)
	if err := errors.Join(err1, err2); err != nil {
		return 0, 0, err
	}
	return x, y, nil
}

func yes(s string) (bool, error) {
	switch strings.TrimSpace(strings.ToLower(s)) {
	case "是", "yes", "y", "true", "1", "暂停":
		return true, nil
	case "否", "no", "n", "false", "0", "", "不":
		return false, nil
	}
	return false, fmt.Errorf("只能填「是」或「否」，写的是「%s」", s)
}

// applySection 把一张分项表单的内容写进规则。出错时规则不变。
func applySection(sec string, rule *config.RoleApply, v map[string]string, aliases map[string]string, defaultSources []config.CreatorSource) error {
	r := *rule
	var errs []error
	ids := func(k, what string) []string {
		out, err := parseIDs(v[k], aliases)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s：%w", what, err))
		}
		return out
	}
	num := func(k, what string) int {
		n, err := parseInt(v[k], what)
		errs = append(errs, err)
		return n
	}
	dur := func(k, what string) config.Duration {
		d, err := parseDur(v[k], what)
		errs = append(errs, err)
		return d
	}
	switch sec {
	case "basic":
		r.Label, r.Category, r.Description = strings.TrimSpace(v["label"]), strings.TrimSpace(v["category"]), strings.TrimSpace(v["description"])
		r.NeedReason = false
		mode, min, err := parseReason(v["reason"])
		r.Reason, r.ReasonMinLen = mode, min
		errs = append(errs, err)
		p, err := yes(v["paused"])
		r.Paused = p
		errs = append(errs, err)
	case "review":
		switch strings.TrimSpace(strings.ToLower(v["approval"])) {
		case config.ApplyVote, "投票":
			r.Approval = config.ApplyVote
		case config.ApplyDirect, "直接", "":
			r.Approval = config.ApplyDirect
		default:
			errs = append(errs, fmt.Errorf("审核方式只能是 direct 或 vote"))
		}
		ch := ids("review_channel", "审核频道")
		r.ReviewChannel = ""
		if len(ch) > 1 {
			errs = append(errs, fmt.Errorf("审核频道只能填一个"))
		} else if len(ch) == 1 {
			r.ReviewChannel = ch[0]
		}
		r.Voters = ids("voters", "投票人")
		var err error
		r.ApproveVotes, r.RejectVotes, err = parsePair(v["votes"], "票数")
		errs = append(errs, err)
		r.Expire = dur("expire", "过期时间")
	case "roles":
		r.Prerequisite = ids("prerequisite", "前置组")
		r.Forbid = ids("forbid", "排斥组")
		r.Bundle = ids("bundle", "配套组")
		r.MaxMembers = num("max_members", "名额上限")
		r.Cooldown = dur("cooldown", "冷却")
	case "act":
		a := &config.ApplyActivity{Channels: ids("channels", "活跃度频道")}
		a.Messages, a.Mentioned, a.Mentioning = num("messages", "发言数"), num("mentioned", "被提及数"), num("mentioning", "主动提及数")
		var err error
		a.DailyMessages, a.ActiveDays, err = parsePair(v["daily"], "每日发言数/天数")
		errs = append(errs, err)
		if len(a.Channels) == 0 {
			if a.Messages+a.Mentioned+a.Mentioning+a.DailyMessages+a.ActiveDays > 0 {
				errs = append(errs, fmt.Errorf("写了活跃度数字就要写统计哪些频道"))
			}
			a = nil
		} else {
			a.Channel = a.Channels[0]
		}
		r.Activity = a
	case "acct":
		r.JoinDays, r.AccountDays, r.NoPunishDays = num("join_days", "入服天数"), num("account_days", "账号天数"), num("no_punish_days", "无处罚天数")
	case "time":
		r.ExpireAfter = dur("expire_after", "到期时间")
		ask := dur("ask_every", "问留任间隔")
		old := r.Term
		r.Term = nil
		if ask > 0 {
			r.Term = &config.ApplyTerm{AskEvery: ask}
			if old != nil {
				r.Term.HandledBy = old.HandledBy // 只在配置文件里改，这里原样留着
			}
		}
	case "work":
		n := num("reactions", "反应数")
		if n == 0 {
			r.Creator = nil
			break
		}
		c := &config.ApplyCreator{Source: config.WorkSourceForum, Reactions: n, MinPostAge: dur("min_post_age", "发布时长")}
		for _, line := range strings.Split(v["sources"], "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			g, rest, ok := strings.Cut(strings.NewReplacer("：", ":").Replace(line), ":")
			if !ok {
				errs = append(errs, fmt.Errorf("白名单每行要写成「服务器: 论坛 论坛」：%s", line))
				continue
			}
			gid, err := parseIDs(g, aliases)
			forums, err2 := parseIDs(rest, aliases)
			if err = errors.Join(err, err2); err != nil || len(gid) != 1 {
				errs = append(errs, fmt.Errorf("白名单「%s」：%v", strings.TrimSpace(line), err))
				continue
			}
			c.Sources = append(c.Sources, config.CreatorSource{Guild: gid[0], Forums: forums})
		}
		if len(c.Sources) == 0 {
			c.Sources = append([]config.CreatorSource(nil), defaultSources...)
		}
		r.Creator = c
	case "dm":
		r.DMApproved, r.DMRejected = strings.TrimSpace(v["dm_approved"]), strings.TrimSpace(v["dm_rejected"])
		if e, ok := v["exit"]; ok {
			switch strings.TrimSpace(e) {
			case "", "能", "可以", "是", "yes":
				r.NoExit = false
			case "不能", "不可以", "否", "no":
				r.NoExit = true
			default:
				errs = append(errs, fmt.Errorf("「能不能自己退出」只能填「能」或「不能」，写的是「%s」", e))
			}
		}
		if st, ok := v["style"]; ok {
			switch strings.TrimSpace(st) {
			case "", "岗位":
				r.Toggle = false
			case "开关":
				r.Toggle = true
			default:
				errs = append(errs, fmt.Errorf("「面板样式」只能填「岗位」或「开关」，写的是「%s」", st))
			}
		}
		switch a := strings.TrimSpace(v["announce"]); a {
		case "":
			r.Announce = ""
		case "关", "不公示", "off", "无":
			r.Announce = config.AnnounceOff
		default:
			if list := ids("announce", "公示频道"); len(list) == 1 {
				r.Announce = list[0]
			} else if len(list) > 1 {
				errs = append(errs, fmt.Errorf("公示频道只能填一个"))
			}
		}
	default:
		return fmt.Errorf("不认识的分项 %s", sec)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	*rule = r
	return nil
}

// ---- 规则一览和改动对比 ----

func mentionIDs(ids []string, wrap string) string {
	if len(ids) == 0 {
		return "无"
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strings.Replace(wrap, "ID", id, 1)
	}
	return strings.Join(parts, " ")
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "无"
	}
	return s
}

func numOrNone(n int, unit string) string {
	if n <= 0 {
		return "无"
	}
	return strconv.Itoa(n) + unit
}

func durOrNone(d config.Duration) string {
	if d <= 0 {
		return "无"
	}
	return config.HumanDuration(d.D())
}

// ruleFields 规则的每一项，[名字, 值]。编辑卡和改动对比都用它。
func ruleFields(r *config.RoleApply) [][2]string {
	reason := r.ReasonText()
	approval := "直接发"
	if r.Approval == config.ApplyVote {
		approval = fmt.Sprintf("投票（%d 支持 / %d 反对，审核频道 %s，投票人 %s，%s 没结果过期）",
			r.ApproveVotes, r.RejectVotes, mentionIDs([]string{r.ReviewChannel}, "<#ID>"), mentionIDs(r.Voters, "<@&ID>"), config.HumanDuration(r.Expire.D()))
	}
	act := "无"
	if a := r.Activity; a != nil {
		act = fmt.Sprintf("%s 发言≥%d 被提及≥%d 主动提及≥%d 日发言≥%d 的天数≥%d", channelListAll(a.Channels), a.Messages, a.Mentioned, a.Mentioning, a.DailyMessages, a.ActiveDays)
	}
	term := "无"
	if t := r.Term; t != nil {
		term = fmt.Sprintf("每 %s 问留任", durOrNone(t.AskEvery))
		if t.HandledBy != "" {
			term = "留任由" + t.HandledBy + "询问（本 bot 不问）"
		}
	}
	work := "无"
	if c := r.Creator; c != nil {
		n := 0
		for _, s := range c.Sources {
			n += len(s.Forums)
		}
		work = fmt.Sprintf("首楼 %d 个反应，发布满 %s，白名单 %d 个服务器 %d 个论坛", c.Reactions, config.HumanDuration(c.MinPostAge.D()), len(c.Sources), n)
	}
	return [][2]string{
		{"显示名", orNone(r.Label)},
		{"分类", r.CategoryOf()},
		{"说明", truncate(orNone(strings.Join(strings.Fields(r.Description), " ")), 200)},
		{"暂停招募", map[bool]string{true: "是", false: "否"}[r.Paused]},
		{"申请理由", reason},
		{"审核方式", approval},
		{"前置组", mentionIDs(r.Prerequisite, "<@&ID>")},
		{"排斥组", mentionIDs(r.Forbid, "<@&ID>")},
		{"配套组", mentionIDs(r.Bundle, "<@&ID>")},
		{"名额", numOrNone(r.MaxMembers, " 人")},
		{"被拒冷却", durOrNone(r.Cooldown)},
		{"活跃度", act},
		{"入服天数", numOrNone(r.JoinDays, " 天")},
		{"账号天数", numOrNone(r.AccountDays, " 天")},
		{"近期无处罚", numOrNone(r.NoPunishDays, " 天")},
		{"到期收回", durOrNone(r.ExpireAfter)},
		{"任期", term},
		{"作品条件", work},
		{"通过私信", truncate(orNone(r.DMApproved), 100)},
		{"被拒私信", truncate(orNone(r.DMRejected), 100)},
		{"公示", announceText(r.Announce)},
		{"自己退出", exitText(r.NoExit)},
		{"面板样式", styleText(r.Toggle)},
	}
}

// ruleDiff 改前改后不一样的项，每项一行「名字：旧 → 新」。before 为 nil 表示新增。
func ruleDiff(before, after *config.RoleApply) []string {
	var out []string
	if before == nil {
		for _, f := range ruleFields(after) {
			out = append(out, f[0]+"："+f[1])
		}
		return out
	}
	old := ruleFields(before)
	for i, f := range ruleFields(after) {
		if old[i][1] != f[1] {
			out = append(out, fmt.Sprintf("%s：%s → %s", f[0], old[i][1], f[1]))
		}
	}
	return out
}

// ---- 安全检查 ----

// dangerousPerms 带这些权限的组只能投票审核，不能直接领。
const dangerousPerms = discordgo.PermissionAdministrator | discordgo.PermissionManageGuild | discordgo.PermissionManageRoles |
	discordgo.PermissionBanMembers | discordgo.PermissionKickMembers | discordgo.PermissionManageChannels |
	discordgo.PermissionManageWebhooks | discordgo.PermissionModerateMembers

type roleInfo struct {
	Exists   bool
	Name     string
	Position int
	Perms    int64
	Managed  bool
}

// ruleSafety 检查一条规则能不能存（见文件开头）。disabling 为 true 是停用：只查排位。
// actorTop、botTop 是操作者、bot 的最高身份组位置；ranked 是职务组（ranks 里的组）。返回问题列表。
func ruleSafety(guildID, roleID string, rule *config.RoleApply, disabling bool, info func(string) roleInfo, actorTop, botTop int, super bool, ranked func(string) bool) []string {
	var out []string
	check := func(id, what string) roleInfo {
		ri := info(id)
		switch {
		case id == guildID:
			out = append(out, what+"不能是 @everyone")
		case !ri.Exists:
			out = append(out, fmt.Sprintf("%s <@&%s> 在服务器里找不到", what, id))
		case ri.Managed:
			out = append(out, fmt.Sprintf("%s <@&%s> 是 bot 或集成自带的身份组，不能发", what, id))
		case ri.Position >= botTop:
			out = append(out, fmt.Sprintf("%s <@&%s> 排在 bot 的身份组之上或相同，bot 发不了", what, id))
		case !super && ri.Position >= actorTop:
			out = append(out, fmt.Sprintf("%s <@&%s> 不比你的最高身份组低，你不能把它设成可领取", what, id))
		}
		return ri
	}
	ri := check(roleID, "身份组")
	if disabling || rule == nil {
		return out
	}
	infos := map[string]roleInfo{roleID: ri}
	for _, b := range rule.Bundle {
		infos[b] = check(b, "配套组")
	}
	if rule.Approval != config.ApplyVote {
		for _, id := range append([]string{roleID}, rule.Bundle...) {
			x := infos[id]
			if x.Perms&dangerousPerms != 0 {
				out = append(out, fmt.Sprintf("<@&%s> 带管理类权限（管理员、管理服务器、管理身份组、封禁、踢出等），只能设成 vote 投票审核", id))
			} else if ranked(id) {
				out = append(out, fmt.Sprintf("<@&%s> 是职务组，只能设成 vote 投票审核", id))
			}
		}
	}
	return out
}

// liveSafety 用 Discord 的实时数据做 ruleSafety。
func liveSafety(ctx context.Context, rt *core.Runtime, guildID, roleID string, rule *config.RoleApply, disabling bool, actor policy.Subject) ([]string, error) {
	roles, err := rt.S.GuildRoles(guildID, discordgo.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("查服务器身份组失败：%w", err)
	}
	byID := map[string]*discordgo.Role{}
	for _, r := range roles {
		byID[r.ID] = r
	}
	top := func(ids []string) int {
		t := 0
		for _, id := range ids {
			if r, ok := byID[id]; ok && r.Position > t {
				t = r.Position
			}
		}
		return t
	}
	botTop := 0
	if rt.S.State != nil && rt.S.State.User != nil {
		if m, err := rt.Member(ctx, guildID, rt.S.State.User.ID); err == nil && m != nil {
			botTop = top(m.Roles)
		}
	}
	info := func(id string) roleInfo {
		r, ok := byID[id]
		if !ok {
			return roleInfo{}
		}
		return roleInfo{Exists: true, Name: r.Name, Position: r.Position, Perms: r.Permissions, Managed: r.Managed}
	}
	ranked := func(id string) bool { return rt.Policy.RoleRank(id) >= 0 }
	return ruleSafety(guildID, roleID, rule, disabling, info, top(actor.RoleIDs), botTop, rt.Cfg.IsSuper(actor.UserID), ranked), nil
}

// ---- 保存 / 停用（走 rt.Propose：确认卡上是改前改后对比） ----

func proposeRuleEdit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string, off bool) {
	d, err := loadDraft(ctx, rt, i.Member.User.ID, roleID)
	if err != nil {
		respond(rt, i, "❌ 读规则失败："+err.Error(), nil)
		return
	}
	before, disabled, _ := currentRule(ctx, rt, roleID)
	a := &core.Action{Kind: kindRuleEdit, RoleID: roleID, Extra: map[string]string{}}
	if off {
		if before == nil || disabled {
			respond(rt, i, "ℹ️ <@&"+roleID+"> 现在没有启用中的规则，不用停用。", nil)
			return
		}
		a.Extra["op"] = "disable"
		a.Extra["detail"] = "停用领取规则"
	} else {
		r := d.Rule
		if probs := config.NormalizeRule(roleID, &r, "规则"); len(probs) > 0 {
			respond(rt, i, "❌ 现在保存不了：\n• "+strings.Join(probs, "\n• "), nil)
			return
		}
		diff := ruleDiff(before, &r)
		if before != nil && len(diff) == 0 && !disabled {
			respond(rt, i, "ℹ️ 草稿和现在生效的规则一样，没有要保存的。", nil)
			return
		}
		if disabled {
			diff = append([]string{"状态：停用 → 启用"}, diff...)
		}
		b, _ := json.Marshal(r)
		a.Extra["op"] = "save"
		a.Extra["rule"] = string(b)
		a.Extra["diff"] = strings.Join(diff, "\n")
		a.Extra["detail"] = truncate(fmt.Sprintf("改了 %d 项：%s", len(diff), strings.Join(diff, "；")), 900)
		if before == nil {
			a.Extra["detail"] = truncate("新增："+strings.Join(diff, "；"), 900)
		}
	}
	rt.Propose(ctx, i, a)
}

type ruleEditHandler struct{}

func (ruleEditHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	if why := rt.HonorDenied(ctx, actor, a.RoleID); why != "" {
		return policy.Request{}, errors.New(why)
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	req := policy.Request{Channels: chain, RoleID: a.RoleID}
	if a.RoleID == "" { // 只是打开管理界面
		return req, nil
	}
	var rule *config.RoleApply
	if a.Extra["op"] == "save" {
		var r config.RoleApply
		if err := json.Unmarshal([]byte(a.Extra["rule"]), &r); err != nil {
			return req, fmt.Errorf("读不出规则：%w", err)
		}
		if probs := config.NormalizeRule(a.RoleID, &r, "规则"); len(probs) > 0 {
			return req, errors.New(strings.Join(probs, "；"))
		}
		if why := honorTimeErr(rt.IsHonor(ctx, a.RoleID), &r); why != "" {
			return req, errors.New(why)
		}
		rule = &r
	}
	probs, err := liveSafety(ctx, rt, a.GuildID, a.RoleID, rule, a.Extra["op"] == "disable", actor)
	if err != nil {
		return req, err
	}
	if len(probs) > 0 {
		return req, errors.New(strings.Join(probs, "；"))
	}
	return req, nil
}

func (ruleEditHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	if a.RoleID == "" {
		return []string{"打开身份组领取规则管理"}
	}
	if a.Extra["op"] == "disable" {
		return []string{fmt.Sprintf("停用 <@&%s> 的领取规则", a.RoleID), "停用后面板上不再列出它、不能再申请；已经发出去的不收回，到期和任期也不再处理。可以在 /管理 领取面板 设置 里重新保存来启用。"}
	}
	lines := []string{fmt.Sprintf("修改 <@&%s> 的领取规则（改前 → 改后）：", a.RoleID)}
	for _, l := range strings.Split(a.Extra["diff"], "\n") {
		lines = append(lines, "• "+l)
	}
	return []string{truncate(strings.Join(lines, "\n"), 3500)}
}

func (ruleEditHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	now := time.Now()
	var res string
	if a.Extra["op"] == "disable" {
		r, _, err := currentRule(ctx, rt, a.RoleID)
		if err != nil || r == nil {
			return "", errors.New("找不到这个组的规则")
		}
		b, _ := json.Marshal(r)
		if err := rt.Store.SaveRoleRule(ctx, a.RoleID, b, true, a.ActorID, now); err != nil {
			return "", err
		}
		res = fmt.Sprintf("已停用 <@&%s> 的领取规则", a.RoleID)
	} else {
		if err := rt.Store.SaveRoleRule(ctx, a.RoleID, []byte(a.Extra["rule"]), false, a.ActorID, now); err != nil {
			return "", err
		}
		res = fmt.Sprintf("已保存 <@&%s> 的领取规则，马上生效", a.RoleID)
	}
	_ = rt.Store.Set(ctx, draftKey(a.ActorID, a.RoleID), "")
	if err := reloadRules(ctx, rt); err != nil {
		return res + "；⚠️ 重新载入规则失败：" + err.Error(), nil
	}
	pokePanels()
	return res, nil
}

// styleText 面板样式给人看的样子。
func styleText(toggle bool) string {
	if toggle {
		return "开关（只有领取/退出按钮）"
	}
	return "岗位"
}

// exitText 成员能不能自己退出，给人看的样子。
func exitText(noExit bool) string {
	if noExit {
		return "不能"
	}
	return "能"
}

// announceText 规则里的公示设置给人看的样子。
func announceText(a string) string {
	switch a {
	case "":
		return "任命公示频道（默认）"
	case config.AnnounceOff:
		return "不公示"
	}
	return "<#" + a + ">"
}

// parseReason 读「申请理由」输入框：必填 / 可选 / 不问；必填后面可以跟最少字数（「必填 100」「必填，至少100字」都行）。
func parseReason(raw string) (mode string, min int, err error) {
	s := strings.TrimSpace(raw)
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	word := strings.TrimSpace(strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || strings.ContainsRune(" ，,、：:（）()至少字个", r) {
			return -1
		}
		return r
	}, s))
	switch word {
	case "必填", config.ReasonRequired:
		mode = config.ReasonRequired
	case "可选", config.ReasonOptional:
		mode = config.ReasonOptional
	case "", "不问", "无":
		mode = config.ReasonOff
	default:
		return "", 0, fmt.Errorf("申请理由只能填 必填 / 可选 / 不问（必填可加最少字数，如「必填 100」）")
	}
	if digits == "" {
		return mode, 0, nil
	}
	if mode != config.ReasonRequired {
		return "", 0, fmt.Errorf("最少字数只能和「必填」一起写，如「必填 100」")
	}
	n, e := strconv.Atoi(digits)
	if e != nil || n < 1 || n > config.ReasonMaxLen {
		return "", 0, fmt.Errorf("最少字数要在 1 到 %d 之间", config.ReasonMaxLen)
	}
	if n <= 2 {
		n = 0
	}
	return mode, n, nil
}

// editorRoleID 编辑器里这次交互针对的身份组（选组下拉、各分项按钮、表单、放弃、保存、停用）。
func editorRoleID(i *discordgo.InteractionCreate, id string) string {
	switch {
	case id == edPick || id == edRole:
		if i.Type != discordgo.InteractionMessageComponent {
			return ""
		}
		if vals := i.MessageComponentData().Values; len(vals) > 0 {
			return vals[0]
		}
		return ""
	case strings.HasPrefix(id, edSection):
		_, roleID, _ := strings.Cut(strings.TrimPrefix(id, edSection), ":")
		return roleID
	case strings.HasPrefix(id, edForm):
		_, roleID, _ := strings.Cut(strings.TrimPrefix(id, edForm), ":")
		return roleID
	case strings.HasPrefix(id, edSave):
		return strings.TrimPrefix(id, edSave)
	case strings.HasPrefix(id, edOff):
		return strings.TrimPrefix(id, edOff)
	}
	return ""
}
