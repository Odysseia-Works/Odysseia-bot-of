package punish

// /查记录：单独查处罚记录的指令和面板（查记录单独做，不然容易找不到）。
//
//   - /查记录：不填人＝本服最近的处罚；填「用户」＝这个人的全部处罚（离开了的人也行）；填「编号」＝只看这一条。
//   - 面板上可以换人（下拉选人或输入 ID）、按种类筛、翻页。导入的历史记录标出来源。
//   - 谁能用：能力表里有 history 的人（管理组、总管理、风纪委员、反商业化委员会）。每次查都记一笔日志。
//   - 「选一条记录处理」：弹出那条记录的详情，带「改理由」「撤销」「提前解除 / 解封」（权限在点的时候查，见 reason.go、lift.go）。
//   - 查某个人时还有「四字恢复」「补记 1 次 aff」（能力表有 fourword_restore / aff_backfill 才出现）。
//   - 查某个人时还有「按 ID 解封」（能力表有 unban 才出现）：不用先找到封禁记录，直接解封这个人。
//     给别的 bot 封的、导入的历史记录里的封禁用（这些记录不能在「选一条记录处理」里选）。和记录上的「解封」走同一个流程。

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	cmdRecords = "查记录"
	rcPrefix   = "rc:"
	rcPageSize = 10
)

// recordKinds 种类筛选下拉：值 → 显示名。空＝全部。
var recordKinds = []struct{ Value, Label string }{
	{"", "全部种类"}, {"timeout", "禁言"}, {"warn", "警告"}, {"ban", "封禁"}, {"kick", "踢出"},
	{"unban", "解封"}, {"untimeout", "解除禁言"}, {kindAffMark, "aff 记次"},
}

func recordsCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        cmdRecords,
		Description: "查处罚记录：不填看本服最近的处罚，填人看他的全部记录（含导入的历史记录）",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionUser, Name: "用户", Description: "可选：查这个人（离开了的人也可以，粘贴 ID）"},
			{Type: discordgo.ApplicationCommandOptionInteger, Name: "编号", Description: "可选：只看这一条（公示里的处罚编号）", MinValue: ptrFloat(1)},
		},
	}
}

func ptrFloat(f float64) *float64 { return &f }

// rcState 面板状态，放在 custom_id 里：rc:<操作>:<用户>:<种类>:<页>。
type rcState struct {
	User string
	Kind string
	Page int
}

func (s rcState) id(op string) string {
	return fmt.Sprintf("%s%s:%s:%s:%d", rcPrefix, op, s.User, s.Kind, s.Page)
}

func parseRC(id string) (string, rcState, bool) {
	parts := strings.Split(strings.TrimPrefix(id, rcPrefix), ":")
	if !strings.HasPrefix(id, rcPrefix) || len(parts) != 4 {
		return "", rcState{}, false
	}
	page, err := strconv.Atoi(parts[3])
	if err != nil || page < 0 {
		return "", rcState{}, false
	}
	return parts[0], rcState{User: parts[1], Kind: parts[2], Page: page}, true
}

// recordsGate 能不能查记录：能力表 history（看所在频道）。
func recordsGate(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject, uid string) string {
	a := &core.Action{ID: core.NewID(), Kind: kindHistory, GuildID: i.GuildID, ChannelID: i.ChannelID, ActorID: actor.UserID}
	if uid != "" {
		a.Targets = []string{uid}
	}
	req, err := historyAction{}.Request(ctx, rt, a, actor)
	if err != nil {
		return "出错了：" + err.Error()
	}
	req.Action, req.Actor = kindHistory, actor
	if d := rt.Policy.Check(req); !d.Allowed {
		return d.Reason
	}
	_ = rt.Store.Log(ctx, a.ID, a.ActorID, "query", a)
	return ""
}

func handleRecordsCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	actor := core.SubjectOf(i.Member)
	_, o := core.Options(i)
	rt.Defer(i)
	if n := o.Int("编号"); n > 0 {
		if why := recordsGate(ctx, rt, i, actor, ""); why != "" {
			editRecords(rt, i, "❌ "+why, nil, nil)
			return
		}
		p, err := rt.Store.GetPunishment(ctx, int64(n))
		if err != nil || p == nil {
			editRecords(rt, i, fmt.Sprintf("❌ 没有编号 %d 的处罚记录。", n), nil, nil)
			return
		}
		e, comps := recordDetail(rt, actor, p)
		editRecords(rt, i, "", e, comps)
		return
	}
	s := rcState{User: o.ID("用户")}
	if why := recordsGate(ctx, rt, i, actor, s.User); why != "" {
		editRecords(rt, i, "❌ "+why, nil, nil)
		return
	}
	e, comps := renderRecords(ctx, rt, i.GuildID, actor, s)
	editRecords(rt, i, "", e, comps)
}

func editRecords(rt *core.Runtime, i *discordgo.InteractionCreate, text string, e *discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	embeds := []*discordgo.MessageEmbed{}
	if e != nil {
		embeds = append(embeds, e)
	}
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("发查记录面板失败", "err", err)
	}
}

// recordDetail 一条记录的详情。
func recordDetail(rt *core.Runtime, actor policy.Subject, p *store.Punishment) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	var b strings.Builder
	fmt.Fprintf(&b, "对象：<@%s>（`%s`）\n", p.UserID, p.UserID)
	b.WriteString(recordLine(p, time.Now(), false))
	if p.Reason != "" && len([]rune(p.Reason)) > 200 {
		b.WriteString("\n\n完整理由：" + truncate(p.Reason, 3000))
	}
	if p.Ref != "" {
		b.WriteString("\n依据：" + truncate(p.Ref, 500))
	}
	if p.RevokeReason != "" {
		b.WriteString("\n撤销理由：" + truncate(p.RevokeReason, 500))
	}
	if edits, err := rt.Store.ReasonEdits(context.Background(), p.ID); err == nil && len(edits) > 0 {
		b.WriteString("\n\n理由修改过：")
		for _, ed := range edits {
			fmt.Fprintf(&b, "\n%s <@%s>：%s → %s", ed.At.In(jst).Format("01-02 15:04"), ed.By, truncate(ed.OldReason, 150), truncate(ed.NewReason, 150))
		}
	}
	if edits, err := rt.Store.DurationEdits(context.Background(), p.ID); err == nil && len(edits) > 0 {
		b.WriteString("\n\n时长修改过：")
		for _, ed := range edits {
			fmt.Fprintf(&b, "\n%s <@%s>：%s → %s", ed.At.In(jst).Format("01-02 15:04"), ed.By,
				config.HumanDuration(ed.OldExpires.Sub(p.CreatedAt).Round(time.Minute)), config.HumanDuration(ed.NewExpires.Sub(p.CreatedAt).Round(time.Minute)))
		}
	}
	e := &discordgo.MessageEmbed{Title: fmt.Sprintf("处罚记录 %d", p.ID), Description: truncate(b.String(), 4000), Color: 0xE04040}
	var comps []discordgo.MessageComponent
	if p.RevokedAt.IsZero() && !store.IsHistorySource(p.Source) {
		// 改理由、改时长（还在生效的禁言、警告）、撤销、提前解除 / 解封，同一次处罚还有没撤的禁言 / 警告时加「一起撤销」（没权限的人点了只回一句话）
		comps = recordButtons(p.ID, p.Kind, liftable(p, time.Now()), durationEditable(p, time.Now()), len(revokePair(context.Background(), rt, p)) > 0)
	}
	comps = append(comps, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "看这个人的全部记录", Style: discordgo.SecondaryButton, CustomID: rcState{User: p.UserID}.id("go")},
	}})
	return e, comps
}

// renderRecords 列表面板：说明、这一页的记录、换人、种类筛选、翻页、撤销按钮。
func renderRecords(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject, s rcState) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	f := store.PunishFilter{UserID: s.User, Kind: s.Kind}
	if s.User == "" {
		f.GuildID = guildID // 不选人时只看本服；选了人看他在各服的记录
	}
	list, total, err := rt.Store.SearchPunishments(ctx, f, s.Page*rcPageSize, rcPageSize)
	var b strings.Builder
	title := "处罚记录：本服最近"
	if s.User != "" {
		title = "处罚记录"
		fmt.Fprintf(&b, "对象：<@%s>（`%s`）\n", s.User, s.User)
	}
	if s.Kind != "" {
		fmt.Fprintf(&b, "种类：%s\n", kindLabel(s.Kind))
	}
	pages := max(1, (total+rcPageSize-1)/rcPageSize)
	switch {
	case err != nil:
		b.WriteString("查询出错：" + err.Error())
	case total == 0:
		b.WriteString("\n没有处罚记录。")
	default:
		fmt.Fprintf(&b, "共 %d 条，第 %d / %d 页（从新到旧）\n\n", total, s.Page+1, pages)
		now := time.Now()
		for _, p := range list {
			b.WriteString(recordLine(p, now, s.User == "") + "\n")
		}
	}
	b.WriteString("\n〔〕里是导入的历史记录来自哪个 bot。看某一条的完整内容：`/查记录 编号:数字`。")
	var comps []discordgo.MessageComponent
	// 选一条记录处理：弹出那条记录的详情，带「改理由」「撤销」「提前解除 / 解封」
	var opts []discordgo.SelectMenuOption
	for _, p := range list {
		if !p.RevokedAt.IsZero() || store.IsHistorySource(p.Source) {
			continue
		}
		opts = append(opts, discordgo.SelectMenuOption{Label: truncate(fmt.Sprintf("%d %s", p.ID, kindLabel(p.Kind)), 100),
			Value: strconv.FormatInt(p.ID, 10), Description: truncate(p.Reason, 100)})
	}
	if len(opts) > 0 {
		b.WriteString("\n要改理由、撤销、提前解除或解封哪条，在下面「选一条记录处理」里选。导入的历史记录不能在这里处理。")
		comps = append(comps, discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			CustomID: s.id("p"), Placeholder: "选一条记录处理（改理由 / 改时长 / 撤销 / 提前解除 / 解封）", Options: opts}}})
	}
	// 查人时：按 ID 解封、四字恢复、aff 补录
	if s.User != "" {
		var extra []discordgo.MessageComponent
		if rt.Policy.Can(actor, "unban") {
			b.WriteString("\n找不到能选的封禁记录（别的 bot 封的、导入的历史记录）也能解封：点下面「按 ID 解封」，或直接用 /解封。")
			extra = append(extra, discordgo.Button{Label: "按 ID 解封", Style: discordgo.SecondaryButton, CustomID: s.id("ub")})
		}
		if rt.Cfg.FourWord.Enabled() && rt.Policy.Can(actor, fourword.KindRestore) {
			extra = append(extra, discordgo.Button{Label: "四字恢复", Style: discordgo.SecondaryButton, CustomID: s.id("fw")})
		}
		if rt.Policy.Can(actor, KindAffBackfill) {
			extra = append(extra, discordgo.Button{Label: "补记 1 次 aff", Style: discordgo.SecondaryButton, CustomID: s.id("ab")})
		}
		if len(extra) > 0 {
			comps = append(comps, discordgo.ActionsRow{Components: extra})
		}
	}
	e := &discordgo.MessageEmbed{Title: title, Description: truncate(b.String(), 4000), Color: 0xE04040}

	var kindOpts []discordgo.SelectMenuOption
	for _, k := range recordKinds {
		kindOpts = append(kindOpts, discordgo.SelectMenuOption{Label: k.Label, Value: "k" + k.Value, Default: k.Value == s.Kind})
	}
	minV := 1
	comps = append(comps,
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			MenuType: discordgo.UserSelectMenu, CustomID: s.id("u"), Placeholder: "换一个人查（还在服务器里的）", MinValues: &minV, MaxValues: 1}}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			CustomID: s.id("k"), Placeholder: "按种类筛选", Options: kindOpts}}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "上一页", Style: discordgo.SecondaryButton, CustomID: s.id("prev"), Disabled: s.Page == 0},
			discordgo.Button{Label: "下一页", Style: discordgo.SecondaryButton, CustomID: s.id("next"), Disabled: s.Page+1 >= pages},
			discordgo.Button{Label: "输入用户 ID", Style: discordgo.SecondaryButton, CustomID: s.id("id")},
			discordgo.Button{Label: "看本服最近", Style: discordgo.SecondaryButton, CustomID: rcState{}.id("go"), Disabled: s.User == "" && s.Kind == ""},
		}},
	)
	return e, comps
}

// handleRecordsComponent 查记录面板上的操作。不是的返回 false。
func handleRecordsComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	id := componentID(i)
	if !strings.HasPrefix(id, rcPrefix) {
		return false
	}
	op, s, ok := parseRC(id)
	if !ok || i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新用 /查记录 打开。")
		return true
	}
	actor := core.SubjectOf(i.Member)
	switch op {
	case "p", "fw", "ab":
		recordAction(ctx, rt, i, actor, op, s)
		return true
	case "id":
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseModal,
			Data: &discordgo.InteractionResponseData{
				CustomID: s.id("im"), Title: "输入用户 ID",
				Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
					CustomID: "uid", Label: "用户 ID（一串数字）", Style: discordgo.TextInputShort, Required: true, MinLength: 15, MaxLength: 30,
					Placeholder: "开发者模式下右键这个人 → 复制用户 ID；也可以直接粘贴 <@...>",
				}}}},
			},
		})
		return true
	case "ub", "ubm":
		unbanByID(ctx, rt, i, actor, op, s)
		return true
	case "im":
		uid := parseUserID(modalValues(i.ModalSubmitData())["uid"])
		if uid == "" {
			rt.ReplyEphemeral(i, "❌ 这不是用户 ID。用户 ID 是一串 17 到 20 位的数字。")
			return true
		}
		s = rcState{User: uid, Kind: s.Kind}
	case "u":
		if v := i.MessageComponentData().Values; len(v) > 0 {
			s = rcState{User: v[0], Kind: s.Kind}
		}
	case "k":
		if v := i.MessageComponentData().Values; len(v) > 0 {
			s.Kind, s.Page = strings.TrimPrefix(v[0], "k"), 0
		}
	case "prev":
		s.Page = max(0, s.Page-1)
	case "next":
		s.Page++
	case "go":
	default:
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新用 /查记录 打开。")
		return true
	}
	// 每次换人、翻页都重新查权限、记日志（所在频道可能不同；也防止被收回权限后继续用旧面板）
	if why := recordsGate(ctx, rt, i, actor, s.User); why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return true
	}
	e, comps := renderRecords(ctx, rt, i.GuildID, actor, s)
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: "", Embeds: []*discordgo.MessageEmbed{e}, Components: comps,
			AllowedMentions: &discordgo.MessageAllowedMentions{}},
	})
	return true
}

// unbanByID 查记录面板上的「按 ID 解封」：ub 弹出填理由的表单，ubm 提交后交给统一流程（和记录上的「解封」一样是 unban）。
// 不看有没有封禁记录；这个人其实没被封时，执行那一步会报 Discord 的错。
func unbanByID(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject, op string, s rcState) {
	switch {
	case s.User == "":
		rt.ReplyEphemeral(i, "请先选人。")
		return
	case !rt.Policy.Can(actor, "unban"):
		rt.ReplyEphemeral(i, "❌ 你不能解封，需要的话请找管理组。")
		return
	}
	if why := recordsGate(ctx, rt, i, actor, s.User); why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return
	}
	if op == "ub" {
		data := &discordgo.InteractionResponseData{CustomID: s.id("ubm"), Title: "按 ID 解封",
			Components: []discordgo.MessageComponent{textRow(fReason, "解封理由", discordgo.TextInputShort, "", "会写进公示", true, 300)}}
		if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: data}); err != nil {
			rt.Log.Warn("弹出按 ID 解封表单失败", "err", err)
		}
		return
	}
	reason := modalValues(i.ModalSubmitData())[fReason]
	rt.DeferEphemeral(i) // 确认卡另回一条，不改查记录面板
	rt.Propose(ctx, i, &core.Action{Kind: "unban", Targets: []string{s.User}, Reason: reason})
}

// recordAction 查记录面板上的「选一条记录处理」「四字恢复」「补记 1 次 aff」。
func recordAction(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject, op string, s rcState) {
	if why := recordsGate(ctx, rt, i, actor, s.User); why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return
	}
	switch op {
	case "p":
		v := i.MessageComponentData().Values
		if len(v) == 0 {
			return
		}
		pid, _ := strconv.ParseInt(v[0], 10, 64)
		p, err := rt.Store.GetPunishment(ctx, pid)
		if err != nil || p == nil {
			rt.ReplyEphemeral(i, fmt.Sprintf("❌ 没有编号 %s 的处罚记录。", v[0]))
			return
		}
		e, comps := recordDetail(rt, actor, p)
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{e}, Components: comps,
				Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: &discordgo.MessageAllowedMentions{}},
		})
	case "fw", "ab":
		if s.User == "" {
			rt.ReplyEphemeral(i, "请先选人。")
			return
		}
		rt.DeferEphemeral(i) // 确认卡另回一条，不改查记录面板
		if op == "fw" {
			rt.Propose(ctx, i, fourword.Action(false, s.User, ""))
		} else {
			rt.Propose(ctx, i, AffAction(true, s.User, "", "", ""))
		}
	}
}
