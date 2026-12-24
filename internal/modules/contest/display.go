package contest

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// validOf 一个赛事的有效投稿（按投稿时间排）。
func (m *Module) validOf(ctx context.Context, rt *core.Runtime, ch string) ([]*Submission, error) {
	subs, err := m.store(rt).Submissions(ctx, ch)
	if err != nil {
		return nil, err
	}
	return validSorted(subs), nil
}

// renderFull 完整列表的 embed 和按钮。主办人（申请人）多出管理按钮，和 TPB 一样只看申请人。
func (m *Module) renderFull(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, c *Channel, valid []*Submission, page, per int) ([]*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	p := paginate(len(valid), page, per)
	organizer := c.ApplicantID == userID(i)
	return []*discordgo.MessageEmbed{fullEmbed(valid, p, per, nowStamp())},
		fullComponents(p, c.ChannelID, per, organizer, valid[p.Start:p.End])
}

// showFull 回一张只有本人看得到的完整列表（已经 deferEph 过）。fromCommand 时提示语照 /查看赛事稿件。
func (m *Module) showFull(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string, page, per int, fromCommand bool) {
	c, err := m.store(rt).Channel(ctx, ch)
	if err != nil {
		editText(rt, i, "❌ 获取作品列表时出现错误，请稍后重试。如果问题持续存在，请联系管理员。")
		return
	}
	if c == nil {
		if fromCommand {
			editText(rt, i, "❌ 此频道不是赛事频道。\n\n💡 提示：此指令只能在赛事频道中使用。")
		} else {
			editText(rt, i, "❌ 找不到比赛数据。")
		}
		return
	}
	valid, err := m.validOf(ctx, rt, ch)
	if err != nil {
		editText(rt, i, "❌ 获取作品列表时出现错误，请稍后重试。如果问题持续存在，请联系管理员。")
		return
	}
	if len(valid) == 0 {
		editText(rt, i, "📝 当前没有任何投稿作品。")
		return
	}
	embeds, comps := m.renderFull(ctx, rt, i, c, valid, page, per)
	edit(rt, i, "", embeds, comps)
}

// redrawFull 在原来那张完整列表上换页（已经 deferUpdate 过）。
func (m *Module) redrawFull(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string, page, per int) {
	c, err := m.store(rt).Channel(ctx, ch)
	if err != nil || c == nil {
		return
	}
	valid, err := m.validOf(ctx, rt, ch)
	if err != nil {
		followup(rt, i, "❌ 页面导航时出现错误，请稍后重试。", nil, nil, true)
		return
	}
	embeds, comps := m.renderFull(ctx, rt, i, c, valid, page, per)
	edit(rt, i, "", embeds, comps)
}

func (m *Module) onPerPage(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string, per int) {
	deferUpdate(rt, i)
	m.redrawFull(ctx, rt, i, ch, 1, per)
}

func (m *Module) onFullNav(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	deferUpdate(rt, i)
	ch := lastSegment(id)
	page, _, per := parseFooter(footerOf(i.Message))
	valid, err := m.validOf(ctx, rt, ch)
	if err != nil {
		followup(rt, i, "❌ 页面导航时出现错误，请稍后重试。", nil, nil, true)
		return
	}
	total := paginate(len(valid), 1, per).TotalPages
	switch {
	case has(id, idFullFirst, "contest_full_first_"):
		page = 1
	case has(id, idFullPrev, "contest_full_prev_"):
		page = max(1, page-1)
	case has(id, idFullNext, "contest_full_next_"):
		page = min(total, page+1)
	case has(id, idFullLast, "contest_full_last_"):
		page = total
	}
	m.redrawFull(ctx, rt, i, ch, page, per)
}

func (m *Module) onPageJumpButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	page, total, _ := parseFooter(footerOf(i.Message))
	if total == 0 {
		reply(rt, i, "❌ 无法获取页面信息。")
		return
	}
	showModal(rt, i, "contest_page_jump_"+ch, "跳转到指定页面", discordgo.TextInput{
		CustomID: "target_page", Label: "请输入要跳转的页码", Style: discordgo.TextInputShort,
		Placeholder: fmt.Sprintf("请输入 1 到 %d 之间的页码", total), Required: true, MinLength: 1,
		MaxLength: len(strconv.Itoa(total)), Value: strconv.Itoa(page)})
}

func (m *Module) onPageJumpSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	deferUpdate(rt, i)
	target, err := strconv.Atoi(strings.TrimSpace(modalValues(i)["target_page"]))
	if err != nil || target < 1 {
		followup(rt, i, "❌ 请输入有效的页码（大于0的数字）。", nil, nil, true)
		return
	}
	c, err := m.store(rt).Channel(ctx, ch)
	if err != nil || c == nil {
		followup(rt, i, "❌ 找不到比赛数据。", nil, nil, true)
		return
	}
	_, _, per := parseFooter(footerOf(i.Message))
	valid, err := m.validOf(ctx, rt, ch)
	if err != nil {
		followup(rt, i, "❌ 页面跳转时出现错误，请稍后重试。", nil, nil, true)
		return
	}
	if p := paginate(len(valid), target, per); target > p.TotalPages {
		followup(rt, i, fmt.Sprintf("❌ 页码超出范围。总共只有 %d 页。", p.TotalPages), nil, nil, true)
		return
	}
	embeds, comps := m.renderFull(ctx, rt, i, c, valid, target, per)
	edit(rt, i, "", embeds, comps)
}

// onRecentRefresh 置顶的「最近投稿作品展示」上的 🔄（以及 TPB 更早的翻页按钮）：重画最近 5 个。
func (m *Module) onRecentRefresh(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	deferUpdate(rt, i)
	c, err := m.store(rt).Channel(ctx, ch)
	if err != nil || c == nil {
		return
	}
	valid, err := m.validOf(ctx, rt, ch)
	if err != nil {
		followup(rt, i, "❌ 刷新展示时出现错误，请稍后重试。", nil, nil, true)
		return
	}
	embed := recentEmbed(recentSubmissions(valid), len(valid), func(g string) string { return guildName(rt, g) }, nowStamp())
	edit(rt, i, "", []*discordgo.MessageEmbed{embed}, recentComponents(ch, m.platformURL(ctx, rt, ch)))
}

// refreshDisplays 投稿、拒稿后更新频道里的展示消息：记录里的那条，加上置顶里标题是展示的（TPB updateSubmissionDisplay）。
func (m *Module) refreshDisplays(ctx context.Context, rt *core.Runtime, c *Channel) {
	valid, err := m.validOf(ctx, rt, c.ChannelID)
	if err != nil {
		rt.Log.Warn("更新作品展示失败", "channel", c.ChannelID, "err", err)
		return
	}
	embed := recentEmbed(recentSubmissions(valid), len(valid), func(g string) string { return guildName(rt, g) }, nowStamp())
	comps := recentComponents(c.ChannelID, m.platformURL(ctx, rt, c.ChannelID))
	embeds := []*discordgo.MessageEmbed{embed}
	done := map[string]bool{}
	editOne := func(id string) {
		if id == "" || done[id] {
			return
		}
		done[id] = true
		if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: c.ChannelID, ID: id, Embeds: &embeds, Components: &comps,
			AllowedMentions: noMentions}, discordgo.WithContext(ctx)); err != nil {
			rt.Log.Warn("更新作品展示消息失败", "channel", c.ChannelID, "message", id, "err", err)
		}
	}
	editOne(c.DisplayMessage)
	pins, err := rt.S.ChannelMessagesPinned(c.ChannelID, discordgo.WithContext(ctx))
	if err != nil {
		return
	}
	for _, p := range pins {
		if isDisplayMessage(p) {
			editOne(p.ID)
		}
	}
}

// platformURL 赛事频道对应的平台书单地址（contest.platform.site_url + 对应关系），没有为空。
func (m *Module) platformURL(ctx context.Context, rt *core.Runtime, ch string) string {
	if strings.TrimSpace(rt.Cfg.Contest.Platform.SiteURL) == "" {
		return ""
	}
	id, err := m.store(rt).PlatformLink(ctx, ch)
	if err != nil {
		rt.Log.Warn("读平台书单对应关系失败", "channel", ch, "err", err)
		return ""
	}
	return rt.Cfg.Contest.Platform.BooklistURL(id)
}

// refreshPlatformLinks 启动后把对应关系新写过的赛事频道的作品展示重画一遍，带上「📚 平台书单」按钮
// （结束了的赛事没人投稿、展示不会自己更新）。慢慢来，每个频道间隔 2 秒；频道没了、没权限的记一条日志，也算画过。
func (m *Module) refreshPlatformLinks(ctx context.Context, rt *core.Runtime) {
	if strings.TrimSpace(rt.Cfg.Contest.Platform.SiteURL) == "" {
		return
	}
	st := m.store(rt)
	chs, err := st.PendingPlatformLinks(ctx)
	if err != nil {
		rt.Log.Warn("读待重画的平台书单对应关系失败", "err", err)
		return
	}
	for k, ch := range chs {
		if k > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		c, err := st.Channel(ctx, ch)
		if err == nil && c != nil {
			m.refreshDisplays(ctx, rt, c)
		}
		if err := st.MarkPlatformLinkShown(ctx, ch); err != nil {
			rt.Log.Warn("标记平台书单按钮已画失败", "channel", ch, "err", err)
		}
	}
	if len(chs) > 0 {
		rt.Log.Info("赛事作品展示已补上平台书单按钮", "channels", len(chs))
	}
}

func isDisplayMessage(p *discordgo.Message) bool {
	if p == nil || len(p.Embeds) == 0 {
		return false
	}
	t := p.Embeds[0].Title
	return strings.Contains(t, "🎨 最近投稿作品展示") || strings.Contains(t, "🎨 参赛作品展示")
}

// onTextList 「📄 导出/公开作品列表」：主办人点了公开发在频道里，其他人只自己看得到。
func (m *Module) onTextList(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	deferEph(rt, i)
	edit(rt, i, "📝 正在生成列表", nil, nil)
	c, err := m.store(rt).Channel(ctx, ch)
	if err != nil || c == nil {
		edit(rt, i, "❌ 无效的比赛ID，请重试。", nil, nil)
		return
	}
	organizer := c.ApplicantID == userID(i)
	valid, err := m.validOf(ctx, rt, ch)
	if err != nil {
		followup(rt, i, "❌ 处理输出参赛作品列表时出现错误，请稍后重试。", nil, nil, true)
		return
	}
	for _, part := range listLines(valid) {
		e := &discordgo.MessageEmbed{Title: "📝 作品列表", Description: part, Color: colorGreen, Timestamp: nowStamp()}
		followup(rt, i, "", []*discordgo.MessageEmbed{e},
			[]discordgo.MessageComponent{row(button(idCopy+ch, "📋 复制作品列表", discordgo.SecondaryButton, false))}, !organizer)
	}
	edit(rt, i, "✅️ 输出操作结束。", nil, nil)
}

// onCopy 把列表包进代码块，方便复制。
func (m *Module) onCopy(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Message == nil || len(i.Message.Embeds) == 0 {
		reply(rt, i, "❌ 源消息过久或不含embed。")
		return
	}
	e := &discordgo.MessageEmbed{Title: "📝 复制内容", Description: cut("```"+i.Message.Embeds[0].Description+"```", 4096), Color: colorGreen, Timestamp: nowStamp()}
	replyEmbeds(rt, i, []*discordgo.MessageEmbed{e}, nil)
}
