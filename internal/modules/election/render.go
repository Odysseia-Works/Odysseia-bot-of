package election

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// 募选的入口面板、投票面板、候选人公示、结果和得票明细。

const (
	colorEntry     = 0x5865F2
	colorPublic    = 0x57F287
	colorAdmin     = 0xFEE75C
	colorResult    = 0xEB459E
	colorPending   = 0xFAA61A
	colorTie       = 0xED4245
	colorCancelled = 0x99AAB5
	maxOptions     = 25 // Discord 单个下拉的上限
)

func ts(t interface{ Unix() int64 }, style string) string {
	return fmt.Sprintf("<t:%d:%s>", t.Unix(), style)
}

func itoa(n int) string { return strconv.Itoa(n) }

func mentionJoin(ids []string) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "<@" + id + ">"
	}
	return strings.Join(out, "、")
}

// nameTag「昵称 <@id>」：Discord 偶尔把 <@id> 显示成裸 ID，昵称是兜底；解析不到就只有 mention。
func nameTag(names map[string]string, id string) string {
	if n := names[id]; n != "" {
		return n + " <@" + id + ">"
	}
	return "<@" + id + ">"
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// preview 自荐宣言压成一行，超过 n 字加省略号。
func preview(s string, n int) string {
	p := strings.Join(strings.Fields(s), " ")
	if len([]rune(p)) > n {
		return cut(p, n) + "…"
	}
	return p
}

func row(cs ...discordgo.MessageComponent) discordgo.ActionsRow {
	return discordgo.ActionsRow{Components: cs}
}

// ---- 入口面板（空位需求 + 自荐按钮） ----

// entryMessage 入口面板。closedLabel 不为空表示自荐已结束：按钮变灰、显示这段文字，其余内容不变。
func entryMessage(r *Round, nominees int, closedLabel string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	var votes []string
	if r.EnablePublic {
		votes = append(votes, "大众投票")
	}
	if r.EnableAdmin {
		votes = append(votes, "管理内部投票")
	}
	way := strings.Join(votes, " + ")
	if way == "" {
		way = "（待定）"
	}
	e := &discordgo.MessageEmbed{
		Title: "🗳️ 管理组募选：" + r.Title,
		Color: colorEntry,
		Description: strings.Join([]string{
			fmt.Sprintf("**空位数**：%d（可选/录取名额）", r.VacancyCount),
			"**投票方式**：" + way,
			fmt.Sprintf("**自荐截止**：%s（%s）", ts(r.NominateDeadline, "f"), ts(r.NominateDeadline, "R")),
			fmt.Sprintf("**公示期**：%s 至 %s（管理组审核阶段）", ts(r.NominateDeadline, "f"), ts(r.PublicityDeadline, "f")),
			fmt.Sprintf("**投票时间**：%s 至 %s", ts(r.PublicityDeadline, "f"), ts(r.VoteDeadline, "f")),
			"",
			"候选池成员点击下方按钮自荐并填写自荐宣言；自荐截止后进入公示期，再开启投票。",
		}, "\n"),
		Fields: []*discordgo.MessageEmbedField{{Name: "当前自荐人数", Value: itoa(nominees), Inline: true}},
		Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("募选 #%d", r.ID)},
	}
	btn := discordgo.Button{CustomID: nominateID(r.ID), Label: "🙋 我要自荐", Style: discordgo.PrimaryButton}
	if closedLabel != "" {
		btn.Label, btn.Style, btn.Disabled = closedLabel, discordgo.SecondaryButton, true
	}
	return e, []discordgo.MessageComponent{row(btn)}
}

func cancelledEntry(r *Round) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{Title: fmt.Sprintf("🗳️ 募选 #%d：%s", r.ID, r.Title), Color: colorCancelled, Description: "❌ 本场募选已取消。"}
}

// ---- 投票面板 ----

// jointSplit 联合投票时大众、管理各占的百分比（大众那份四舍五入到整数，管理取剩下的）。
func jointSplit(r *Round) (pub, adm int) {
	tot := r.WeightPublic + r.WeightAdmin
	pub = 50
	if tot > 0 {
		pub = int(math.Round(r.WeightPublic / tot * 100))
	}
	return pub, 100 - pub
}

func candidateLines(cands []Nomination, names map[string]string) []string {
	var lines []string
	for i, c := range cands {
		if i >= maxOptions {
			break
		}
		l := fmt.Sprintf("**%d.** %s", i+1, nameTag(names, c.UserID))
		if p := preview(c.Statement, 120); p != "" {
			l += "\n> " + p
		}
		lines = append(lines, l)
	}
	return lines
}

// votePanel 投票面板（大众投票频道 / 管理子区）。
func votePanel(r *Round, kind string, cands []Nomination, names map[string]string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	lines := []string{
		fmt.Sprintf("**空位数**：%d（每人最多可选 %d 名）", r.VacancyCount, r.VacancyCount),
		fmt.Sprintf("**投票截止**：%s（%s）", ts(r.VoteDeadline, "f"), ts(r.VoteDeadline, "R")),
	}
	if r.EnablePublic && r.EnableAdmin && kind == KindPublic {
		p, a := jointSplit(r)
		lines = append(lines, fmt.Sprintf("🤝 **本轮为联合投票**：最终得分 = 大众得票率 × %d%% + 管理内部得票率 × %d%%。", p, a))
	}
	lines = append(lines, "", "⚠️ 本次为**实名投票**，投票情况将在结束后公示。",
		"点击下方「投票 / 改票」进行投票。可重复点击修改，一人一票。", "", "**候选人：**")
	lines = append(lines, candidateLines(cands, names)...)
	color := colorPublic
	if kind == KindAdmin {
		color = colorAdmin
	}
	e := &discordgo.MessageEmbed{
		Title:       "🗳️ " + kindLabel(kind) + "：" + r.Title,
		Color:       color,
		Description: cut(strings.Join(lines, "\n"), 4000),
		Footer:      &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("募选 #%d", r.ID)},
	}
	return e, []discordgo.MessageComponent{row(discordgo.Button{CustomID: voteID(r.ID, kind), Label: "🗳️ 投票 / 改票", Style: discordgo.PrimaryButton})}
}

// ---- 公示名单 ----

func publicityEmbed(r *Round, cands []Nomination, names map[string]string) *discordgo.MessageEmbed {
	var active, rejected []Nomination
	for _, c := range cands {
		if c.Rejected {
			rejected = append(rejected, c)
		} else {
			active = append(active, c)
		}
	}
	lines := []string{
		fmt.Sprintf("**空位数**：%d｜**有效候选**：%d 人", r.VacancyCount, len(active)),
		fmt.Sprintf("**投票开始**：%s（%s）", ts(r.PublicityDeadline, "f"), ts(r.PublicityDeadline, "R")),
		"",
		"以下为本场候选人名单，正在公示。管理员如认为某人不宜参选，可用 `/募选管理 打回` 处理。",
		"",
		"**候选人：**",
	}
	if len(active) == 0 {
		lines = append(lines, "（暂无有效候选人）")
	}
	for i, c := range active {
		l := fmt.Sprintf("**%d.** %s", i+1, nameTag(names, c.UserID))
		if p := preview(c.Statement, 120); p != "" {
			l += "\n> " + p
		}
		lines = append(lines, l)
	}
	if len(rejected) > 0 {
		lines = append(lines, "", "**已打回（不参与投票）：**")
		for _, c := range rejected {
			why := "已被管理组打回"
			if c.RejectReason != "" {
				why = "因「" + c.RejectReason + "」被管理组打回"
			}
			lines = append(lines, "~~"+nameTag(names, c.UserID)+"~~ — "+why)
		}
	}
	return &discordgo.MessageEmbed{
		Title:       "📋 候选人公示：" + r.Title,
		Color:       colorEntry,
		Description: cut(strings.Join(lines, "\n"), 4000),
		Footer:      &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("募选 #%d", r.ID)},
	}
}

// ---- 结果 ----

func pct(x float64, digits int) string { return strconv.FormatFloat(x*100, 'f', digits, 64) + "%" }

func shareText(r *Round, x Result) string {
	var parts []string
	if r.EnablePublic {
		parts = append(parts, "民 "+pct(x.PublicShare, 1))
	}
	if r.EnableAdmin {
		parts = append(parts, "管 "+pct(x.AdminShare, 1))
	}
	if len(parts) == 0 {
		return ""
	}
	return "（" + strings.Join(parts, " / ") + "）"
}

// resultEmbed 结果公示（pending＝待确认预览）。
func resultEmbed(r *Round, results []Result, names map[string]string, pending bool) *discordgo.MessageEmbed {
	tied, seats := TieInfo(r.VacancyCount, results)
	var winners []string
	for _, x := range results {
		if x.Elected {
			winners = append(winners, nameTag(names, x.UserID))
		}
	}
	var weights []string
	if r.EnablePublic {
		weights = append(weights, "大众×"+fmtWeight(r.WeightPublic))
	}
	if r.EnableAdmin {
		weights = append(weights, "管理×"+fmtWeight(r.WeightAdmin))
	}
	w := strings.Join(weights, " + ")
	if w == "" {
		w = "—"
	}
	win := strings.Join(winners, "、")
	if win == "" {
		win = "（无）"
	}
	lines := []string{fmt.Sprintf("**空位数**：%d｜**加权**：%s", r.VacancyCount, w), "**当选**：" + win}
	if len(tied) > 0 {
		lines = append(lines, "")
		if noVotesAtAll(results) {
			lines = append(lines, "🤝 **本场无人投票**：所有候选人得票均为 0，排不出名次，需管理员人工决定或作废本场。")
		} else {
			tn := make([]string, len(tied))
			for i, x := range tied {
				tn[i] = nameTag(names, x.UserID)
			}
			lines = append(lines, fmt.Sprintf("🤝 **平票待裁定**：%s 得分完全相同，争夺剩余 **%d** 个名额，需管理员人工决定，暂未计入当选。", strings.Join(tn, "、"), seats))
		}
	}
	lines = append(lines, "", "**完整排名：**")
	for _, x := range results {
		icon := "▫️"
		switch {
		case x.Tied:
			icon = "🤝"
		case x.Elected:
			icon = "🏆"
		}
		lines = append(lines, fmt.Sprintf("%s #%d %s — 综合 **%s** %s", icon, x.Rank, nameTag(names, x.UserID), pct(x.FinalScore, 1), shareText(r, x)))
	}
	title, color := "📢 募选结果："+r.Title, colorResult
	if pending {
		title, color = "🕵️ 待确认 募选结果："+r.Title, colorPending
	}
	if len(tied) > 0 {
		color = colorTie
	}
	return &discordgo.MessageEmbed{
		Title: title, Color: color,
		Description: cut(strings.Join(lines, "\n"), 4000),
		Footer:      &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("募选 #%d", r.ID)},
	}
}

// ---- 得票明细 ----

// 两类票合计不超过 detailAll 时全展示；超过时大众、管理分别只展示前若干名，并附完整名单文件。
const (
	detailAll       = 50
	detailPublicCap = 40
	detailAdminCap  = 10
)

func listSection(names map[string]string, ids []string, limit int) string {
	if len(ids) == 0 {
		return "（无）"
	}
	var lines []string
	for i, id := range ids {
		if i >= limit {
			lines = append(lines, "......")
			break
		}
		lines = append(lines, nameTag(names, id))
	}
	return strings.Join(lines, "\n")
}

// detailEmbed 一位候选人的实名得票明细；incomplete＝展示不全，要附完整名单文件。
func detailEmbed(r *Round, x Result, names map[string]string, pv, av []string) (*discordgo.MessageEmbed, bool) {
	showAll := len(pv)+len(av) <= detailAll
	pubLimit, admLimit := len(pv), len(av)
	if !showAll {
		pubLimit, admLimit = detailPublicCap, detailAdminCap
	}
	incomplete := len(pv) > pubLimit || len(av) > admLimit
	body := []string{fmt.Sprintf("%s　·　综合 **%s**　·　大众 %d / 管理 %d", nameTag(names, x.UserID), pct(x.FinalScore, 1), len(pv), len(av)), ""}
	if r.EnablePublic {
		body = append(body, fmt.Sprintf("**🟢 大众投票者（%d）**", len(pv)), listSection(names, pv, pubLimit), "")
	}
	if r.EnableAdmin {
		body = append(body, fmt.Sprintf("**🟡 管理投票者（%d）**", len(av)), listSection(names, av, admLimit))
	}
	title := fmt.Sprintf("#%d %s", x.Rank, orID(names, x.UserID))
	color := colorCancelled
	if x.Elected {
		title += " 🏆"
		color = colorResult
	}
	e := &discordgo.MessageEmbed{Title: cut(title, 256), Color: color, Description: cut(strings.Join(body, "\n"), 4096)}
	if incomplete {
		e.Footer = &discordgo.MessageEmbedFooter{Text: "投票人过多，此处仅展示部分，完整名单见附件"}
	}
	return e, incomplete
}

func orID(names map[string]string, id string) string {
	if n := names[id]; n != "" {
		return n
	}
	return id
}

// candidateMarkdown 一位候选人的完整得票表（md 文件）。
func candidateMarkdown(r *Round, x Result, names map[string]string, pv, av []string) string {
	table := func(ids []string) string {
		if len(ids) == 0 {
			return "（无）\n"
		}
		rows := []string{"| # | 昵称 | 用户ID |", "| ---: | --- | --- |"}
		for i, id := range ids {
			n := names[id]
			if n == "" {
				n = "—"
			}
			rows = append(rows, fmt.Sprintf("| %d | %s | %s |", i+1, strings.ReplaceAll(n, "|", "\\|"), id))
		}
		return strings.Join(rows, "\n") + "\n"
	}
	head := fmt.Sprintf("## #%d %s（%s）", x.Rank, orID(names, x.UserID), x.UserID)
	if x.Elected {
		head += " — 当选"
	}
	parts := []string{
		fmt.Sprintf("# 募选 #%d｜%s", r.ID, r.Title), head,
		"- 综合得票率：" + pct(x.FinalScore, 2),
		fmt.Sprintf("- 大众票：%d　管理票：%d", len(pv), len(av)), "",
	}
	if r.EnablePublic {
		parts = append(parts, fmt.Sprintf("### 大众投票者（%d 人）", len(pv)), table(pv))
	}
	if r.EnableAdmin {
		parts = append(parts, fmt.Sprintf("### 管理投票者（%d 人）", len(av)), table(av))
	}
	return strings.Join(parts, "\n")
}
