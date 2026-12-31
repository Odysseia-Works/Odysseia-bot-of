package contest

// 作品展示、完整列表、投稿入口的 embed 和按钮。custom_id 不能改：已经发出去的旧消息上的按钮还在用这些 ID。

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

const (
	colorDisplay = 0x87CEEB
	colorInfo    = 0xFFD700
	colorEntry   = 0x00FF00
	colorGreen   = 0x99FF99
)

// 作品展示、完整列表上的按钮前缀（旧消息也在用，不能改）
const (
	idRefresh   = "c_ref_"
	idViewAll   = "c_all_"
	idIPP       = "c_ipp" // c_ipp5_ / c_ipp10_ / c_ipp20_
	idFullRef   = "c_fref_"
	idTextList  = "c_td_"
	idFullFirst = "c_ff_"
	idFullPrev  = "c_fp_"
	idFullNext  = "c_fn_"
	idFullLast  = "c_fl_"
	idPageJump  = "c_fpj_"
	idCopy      = "c_cp_"

	idSelect      = "manage_select_submission_"
	idQuickDelete = "manage_quick_delete_"
	idDeleteWhy   = "manage_delete_with_reason_"
	idDeletePage  = "manage_delete_page_"
	idAwardSet    = "award_set_"
	idAwardRemove = "award_remove_"
	idFinish      = "contest_finish_"
	idSubmit      = "contest_submit_"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func joinLines(l []string) string { return strings.Join(l, "\n") }

// cut 按字符（rune）截断。
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// truncDesc 稿件说明最多 300 字，超出加 .....。
func truncDesc(s string) string {
	if s == "" {
		s = "作者未提供稿件说明"
	}
	if utf8.RuneCountInString(s) > 300 {
		return cut(s, 300) + "....."
	}
	return s
}

// entryText 一条投稿在列表里的样子。n 是编号，sourceGuild 是外部投稿的来源服务器名（只在最近展示里显示）。
func entryText(s *Submission, n int, sourceGuild string, recent bool) string {
	var b strings.Builder
	publish := s.CachedPreview.Timestamp / 1000
	if s.IsExternal {
		fmt.Fprintf(&b, "%d. %s\n", n, s.WorkURL())
		if recent {
			fmt.Fprintf(&b, "👤投稿者: <@%s> · 📡 来自 %s\n", s.SubmitterID, sourceGuild)
		} else {
			fmt.Fprintf(&b, "👤投稿者: <@%s>\n", s.SubmitterID)
		}
		fmt.Fprintf(&b, "📅投稿时间：<t:%d:f>\n", publish)
	} else {
		fmt.Fprintf(&b, "%d. %s\n", n, s.WorkURL())
		fmt.Fprintf(&b, "👤作者：<@%s>\n", s.SubmitterID)
		fmt.Fprintf(&b, "📅发布时间：<t:%d:f>\n", publish)
	}
	fmt.Fprintf(&b, "📝作品介绍: %s\n", truncDesc(s.SubmissionDescription))
	fmt.Fprintf(&b, "🆔投稿ID：`%d`\n", s.ContestSubmissionID)
	if s.HasAward() {
		fmt.Fprintf(&b, "🏆 **获奖信息：** %s\n", s.AwardInfo.AwardName)
		if s.AwardInfo.AwardMessage != "" {
			fmt.Fprintf(&b, "💬 %s\n", s.AwardInfo.AwardMessage)
		}
	}
	if s.IsExternal && !s.ContentVerified {
		b.WriteString("ℹ️ 外部服务器投稿，有问题请联系主办\n")
	}
	return b.String()
}

// recentSubmissions 最近 5 个（按投稿时间倒序）。
func recentSubmissions(valid []*Submission) []*Submission {
	out := append([]*Submission(nil), valid...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].submittedTime().After(out[j].submittedTime()) })
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

// recentEmbed 频道里置顶的「🎨 最近投稿作品展示」。guildName 查外部投稿的来源服务器名。
func recentEmbed(recent []*Submission, total int, guildName func(string) string, now string) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{Title: "🎨 最近投稿作品展示", Color: colorDisplay, Timestamp: now,
		Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("显示最近 %d 个作品 | 共 %d 个作品", len(recent), total)}}
	if len(recent) == 0 {
		e.Description = "暂无投稿作品\n\n快来成为第一个投稿的参赛者吧！"
		return e
	}
	parts := make([]string, 0, len(recent))
	for k, s := range recent {
		src := ""
		if s.IsExternal {
			src = guildName(s.ParsedInfo.GuildID)
		}
		parts = append(parts, entryText(s, k+1, src, true))
	}
	e.Description = cut(strings.Join(parts, "\n"), 4096)
	return e
}

// recentComponents 作品展示上的按钮。platformURL 是这个赛事在平台上的书单地址（迁到平台的赛事书单），
// 有就多一个「📚 平台书单」链接按钮。
func recentComponents(ch, platformURL string) []discordgo.MessageComponent {
	cs := []discordgo.MessageComponent{
		button(idRefresh+ch, "🔄 刷新展示", discordgo.SecondaryButton, false),
		button(idViewAll+ch, "📋 查看所有投稿作品", discordgo.PrimaryButton, false),
	}
	if platformURL != "" {
		cs = append(cs, discordgo.Button{Label: "📚 平台书单", Style: discordgo.LinkButton, URL: platformURL})
	}
	return []discordgo.MessageComponent{row(cs...)}
}

// pageInfo 分页信息。
type pageInfo struct {
	Page, TotalPages, Total, Start, End int
}

func paginate(total, page, per int) pageInfo {
	if per <= 0 {
		per = 5
	}
	tp := (total + per - 1) / per
	if tp < 1 {
		tp = 1
	}
	if page < 1 {
		page = 1
	}
	if page > tp {
		page = tp
	}
	start := (page - 1) * per
	end := min(start+per, total)
	if start > total {
		start = total
	}
	return pageInfo{Page: page, TotalPages: tp, Total: total, Start: start, End: end}
}

// fullEmbed 「🎨 全部参赛作品」（只有本人看得到的那张）。
func fullEmbed(valid []*Submission, p pageInfo, per int, now string) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{Title: "🎨 所有参赛作品", Color: colorDisplay, Timestamp: now,
		Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("第 %d 页 / 共 %d 页 | 共 %d 个作品 | 每页 %d 个", p.Page, p.TotalPages, p.Total, per)}}
	data := valid[p.Start:p.End]
	if len(data) == 0 {
		e.Description = "暂无投稿作品\n\n快来成为第一个投稿的参赛者吧！"
		return e
	}
	const budget = 3800
	var desc strings.Builder
	truncated := false
	for k, s := range data {
		t := entryText(s, (p.Page-1)*per+k+1, "", false)
		if k < len(data)-1 {
			t += "\n"
		}
		if utf8.RuneCountInString(desc.String())+utf8.RuneCountInString(t) > budget {
			truncated = true
			break
		}
		desc.WriteString(t)
	}
	if truncated {
		desc.WriteString("\n**(部分内容因长度限制未显示，建议减少每页显示数量)**")
	}
	e.Description = desc.String()
	return e
}

func style(on bool) discordgo.ButtonStyle {
	if on {
		return discordgo.SuccessButton
	}
	return discordgo.SecondaryButton
}

// fullComponents 完整列表下面的按钮；主办人多一个选稿下拉和拒稿、获奖、完赛按钮。
func fullComponents(p pageInfo, ch string, per int, organizer bool, pageSubs []*Submission) []discordgo.MessageComponent {
	textLabel := "📄 输出投稿作品总列表"
	if organizer {
		textLabel = "📄 公开投稿作品总列表"
	}
	out := []discordgo.MessageComponent{row(
		button(idIPP+"5_"+ch, "5/页", style(per == 5), false),
		button(idIPP+"10_"+ch, "10/页", style(per == 10), false),
		button(idIPP+"20_"+ch, "20/页", style(per == 20), false),
		button(idFullRef+ch, "🔄 刷新", discordgo.SecondaryButton, false),
		button(idTextList+ch, textLabel, discordgo.SecondaryButton, false),
	)}
	if p.TotalPages > 1 {
		out = append(out, row(
			button(idFullFirst+ch, "⏮️ 首页", discordgo.SecondaryButton, p.Page <= 1),
			button(idFullPrev+ch, "◀️ 上一页", discordgo.PrimaryButton, p.Page <= 1),
			button(idPageJump+ch, fmt.Sprintf("%d / %d", p.Page, p.TotalPages), discordgo.SecondaryButton, false),
			button(idFullNext+ch, "下一页 ▶️", discordgo.PrimaryButton, p.Page >= p.TotalPages),
			button(idFullLast+ch, "尾页 ⏭️", discordgo.SecondaryButton, p.Page >= p.TotalPages),
		))
	}
	if organizer && len(pageSubs) > 0 {
		opts := make([]discordgo.SelectMenuOption, 0, len(pageSubs))
		for k, s := range pageSubs {
			if k >= 25 {
				break
			}
			author := s.CachedPreview.AuthorName
			if author == "" {
				author = "未知作者"
			}
			label := fmt.Sprintf("%d. %s - ID:%d", (p.Page-1)*per+k+1, author, s.ContestSubmissionID)
			if utf8.RuneCountInString(label) > 100 {
				label = cut(label, 97) + "..."
			}
			link := s.WorkURL()
			if len(link) > 80 {
				link = link[:77] + "..."
			}
			opts = append(opts, discordgo.SelectMenuOption{Label: label, Description: link, Value: itoa(s.GlobalID)})
		}
		one := 1
		out = append(out,
			row(discordgo.SelectMenu{CustomID: idSelect + ch, Placeholder: "选择要操作的投稿作品...", MinValues: &one, MaxValues: 1, Options: opts}),
			row(
				button(idQuickDelete+ch, "🗑️ 直接拒稿", discordgo.DangerButton, false),
				button(idDeleteWhy+ch, "📝 拒稿并说明理由", discordgo.SecondaryButton, false),
				button(idDeletePage+ch, "🗂️ 拒稿整页稿件", discordgo.DangerButton, false),
			),
			row(
				button(idAwardSet+ch, "🏆 设置获奖作品", discordgo.SuccessButton, false),
				button(idAwardRemove+ch, "❌ 移除获奖作品", discordgo.SecondaryButton, false),
				button(idFinish+ch, "🏁 完赛", discordgo.PrimaryButton, false),
			),
		)
	}
	return out
}

var (
	reFooterPage = regexp.MustCompile(`第 (\d+) 页 / 共 (\d+) 页`)
	reFooterPer  = regexp.MustCompile(`每页 (\d+) 个`)
)

// parseFooter 从完整列表的页脚读当前页、总页数、每页条数。状态只记在页脚里，「第 N 页 / 共 N 页」「每页 N 个」两段格式不能改，旧面板也靠它。
func parseFooter(text string) (page, totalPages, per int) {
	page, per = 1, 5
	if m := reFooterPage.FindStringSubmatch(text); m != nil {
		page, _ = strconv.Atoi(m[1])
		totalPages, _ = strconv.Atoi(m[2])
	}
	if m := reFooterPer.FindStringSubmatch(text); m != nil {
		per, _ = strconv.Atoi(m[1])
	}
	return
}

func footerOf(m *discordgo.Message) string {
	if m == nil || len(m.Embeds) == 0 || m.Embeds[0].Footer == nil {
		return ""
	}
	return m.Embeds[0].Footer.Text
}

// lastSegment custom_id 最后一段（频道 ID）。
func lastSegment(id string) string {
	if k := strings.LastIndex(id, "_"); k >= 0 {
		return id[k+1:]
	}
	return id
}

// ippFromID 每页条数按钮：c_ipp10_<频道> → 10（只认 5/10/20，其余当 5）。
func ippFromID(id string) int {
	for _, n := range []int{10, 20} {
		if strings.HasPrefix(id, idIPP+strconv.Itoa(n)+"_") || strings.HasPrefix(id, "contest_items_per_page_"+strconv.Itoa(n)+"_") {
			return n
		}
	}
	return 5
}

// listLines 「📄 导出作品列表」：每条一行，按 3800 字切成几段。
func listLines(valid []*Submission) []string {
	const budget = 3800
	var out []string
	cur := ""
	for k, s := range valid {
		var line string
		if s.IsExternal {
			line = fmt.Sprintf("%d. %s\n", k+1, s.WorkURL())
		} else {
			base, extra, has := strings.Cut(s.OriginalURL, "~")
			line = fmt.Sprintf("%d.  [%s](%s)", k+1, s.CachedPreview.Title, base)
			if has {
				line += "~" + extra
			}
			line += "\n"
		}
		if cur != "" && utf8.RuneCountInString(cur)+utf8.RuneCountInString(line) >= budget {
			out = append(out, cur)
			cur = ""
		}
		cur += line
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// awardListText 获奖清单（完赛确认和公布用）。indent 是确认卡里链接和人前面的缩进。
func awardListText(awarded []*Submission, indent string) string {
	var b strings.Builder
	for k, s := range awarded {
		fmt.Fprintf(&b, "%d. **%s**\n", k+1, s.AwardInfo.AwardName)
		fmt.Fprintf(&b, "%s%s\n", indent, s.WorkURL())
		fmt.Fprintf(&b, "%s<@%s>\n", indent, s.SubmitterID)
		if s.AwardInfo.AwardMessage != "" {
			fmt.Fprintf(&b, "   %s\n", s.AwardInfo.AwardMessage)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// submissionEntryDescription 投稿入口的说明。
func submissionEntryDescription(external bool) string {
	d := "点击下方按钮提交您的参赛作品\n\n**投稿要求：**\n• 只能投稿自己的作品\n• 支持消息链接和频道链接\n• 确保作品符合比赛要求"
	if external {
		d += "\n\nℹ️ 本比赛也收外部服务器的作品，有问题请联系主办。"
	}
	return d
}

func submissionEntry(ch string, external bool) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	return &discordgo.MessageEmbed{Title: "📝 作品投稿入口", Description: submissionEntryDescription(external), Color: colorEntry},
		[]discordgo.MessageComponent{row(button(idSubmit+ch, "📝 投稿作品", discordgo.PrimaryButton, false))}
}
