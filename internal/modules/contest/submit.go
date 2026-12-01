package contest

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// onSubmitButton 投稿入口「📝 投稿作品」：弹投稿表单（TPB createSubmissionModal）。
func (m *Module) onSubmitButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	showModal(rt, i, "contest_submission_"+ch, "投稿作品",
		discordgo.TextInput{CustomID: "submission_link", Label: "作品帖子链接", Style: discordgo.TextInputShort, Required: true,
			Placeholder: "请粘贴您的作品帖子链接（支持消息链接和频道链接）"},
		discordgo.TextInput{CustomID: "submission_description", Label: "稿件说明（可选）", Style: discordgo.TextInputParagraph,
			MaxLength: 150, Placeholder: "请简要描述您的作品内容、创作思路等（最多150字，可选填）"})
}

var (
	reMessageLink = regexp.MustCompile(`https://discord(?:app)?\.com/channels/(\d+)/(\d+)/(\d+)`)
	reChannelLink = regexp.MustCompile(`https://discord(?:app)?\.com/channels/(\d+)/(\d+)/?$`)
)

// parseLink 拆投稿链接（TPB parseDiscordUrl）。频道链接的 messageID 为空。
func parseLink(url string) (linkType string, p ParsedInfo, ok bool) {
	if m := reMessageLink.FindStringSubmatch(url); m != nil {
		return "message", ParsedInfo{GuildID: m[1], ChannelID: m[2], MessageID: m[3]}, true
	}
	if m := reChannelLink.FindStringSubmatch(url); m != nil {
		return "channel", ParsedInfo{GuildID: m[1], ChannelID: m[2]}, true
	}
	return "", ParsedInfo{}, false
}

// duplicate 同一个作品（服务器+频道+消息都一样）在这个赛事里已经投过（TPB checkDuplicateSubmission）。
func duplicate(subs []*Submission, p ParsedInfo) bool {
	for _, s := range subs {
		if s.IsValid && s.ParsedInfo.MessageID == p.MessageID && s.ParsedInfo.GuildID == p.GuildID && s.ParsedInfo.ChannelID == p.ChannelID {
			return true
		}
	}
	return false
}

type linkResult struct {
	linkType        string
	parsed          ParsedInfo
	preview         Preview
	external        bool
	contentVerified bool
}

// validateLink 验证投稿链接（TPB validateSubmissionLink）。返回给投稿人看的错误。
func (m *Module) validateLink(ctx context.Context, rt *core.Runtime, url, submitter, guildID string, c *Channel, st *Settings) (*linkResult, string) {
	lt, p, ok := parseLink(url)
	if !ok {
		return nil, "不支持的链接格式。请提供有效的Discord消息链接或频道链接。"
	}
	res := &linkResult{linkType: lt, parsed: p}
	if p.GuildID != guildID {
		res.external = true
		isSub := st != nil && slices.Contains(st.SubServers, p.GuildID)
		if !isSub {
			if !c.AllowExternalServers {
				return nil, "此比赛不允许外部服务器投稿，只能投稿本服务器的作品。"
			}
			if st == nil || !slices.Contains(st.AllowedExternalServers, p.GuildID) {
				return nil, "该外部服务器不在允许投稿的服务器列表中。"
			}
		} else if ch, err := rt.S.Channel(p.ChannelID, discordgo.WithContext(ctx)); err == nil && ch != nil {
			msg, why := m.findMessage(ctx, rt, ch, &res.parsed, submitter, lt)
			if why != "" {
				return nil, why
			}
			if msg.Author == nil || msg.Author.ID != submitter {
				return nil, "只能投稿自己的作品。"
			}
			res.preview = m.preview(ctx, rt, ch, msg)
			res.contentVerified = true
			return res, ""
		}
		// 普通外部服务器（或 bot 看不到分服的频道）：占位预览
		res.preview = Preview{Title: "外部服务器作品", Content: "机器人无法验证外部服务器内容", Timestamp: time.Now().UnixMilli(), AuthorName: "外部用户"}
		return res, ""
	}
	ch, err := rt.Channel(ctx, p.ChannelID)
	if err != nil || ch == nil {
		return nil, "无法访问指定的频道，请检查链接或确保机器人有权限访问。"
	}
	if st != nil && len(st.AllowedForumIDs) > 0 {
		where := ch.ID
		if ch.IsThread() && ch.ParentID != "" {
			where = ch.ParentID
		}
		if !slices.Contains(st.AllowedForumIDs, where) {
			return nil, "只能投稿指定论坛中的作品。请确保您的作品发布在允许投稿的论坛中。"
		}
	}
	msg, why := m.findMessage(ctx, rt, ch, &res.parsed, submitter, lt)
	if why != "" {
		return nil, why
	}
	if msg.Author == nil || msg.Author.ID != submitter {
		return nil, "只能投稿自己的作品。"
	}
	res.preview = m.preview(ctx, rt, ch, msg)
	return res, ""
}

// findMessage 消息链接取那条消息；频道链接在最近 50 条里找投稿人最新的一条（TPB 一样）。
func (m *Module) findMessage(ctx context.Context, rt *core.Runtime, ch *discordgo.Channel, p *ParsedInfo, submitter, linkType string) (*discordgo.Message, string) {
	if linkType == "message" {
		msg, err := rt.S.ChannelMessage(ch.ID, p.MessageID, discordgo.WithContext(ctx))
		if err != nil || msg == nil {
			return nil, "无法找到指定的消息，请检查链接。"
		}
		return msg, ""
	}
	msgs, err := rt.S.ChannelMessages(ch.ID, 50, "", "", "", discordgo.WithContext(ctx))
	if err != nil {
		return nil, "无法获取频道消息，请检查机器人权限。"
	}
	for _, msg := range msgs {
		if msg.Author != nil && msg.Author.ID == submitter {
			p.MessageID = msg.ID
			return msg, ""
		}
	}
	return nil, "在该频道中找不到您的消息。"
}

// preview 作品预览（TPB extractMessagePreview）：论坛帖子用帖子标题，否则内容第一行当标题。
func (m *Module) preview(ctx context.Context, rt *core.Runtime, ch *discordgo.Channel, msg *discordgo.Message) Preview {
	forumThread := false
	if ch.IsThread() && ch.ParentID != "" {
		if parent, err := rt.Channel(ctx, ch.ParentID); err == nil && parent != nil && parent.Type == discordgo.ChannelTypeGuildForum {
			forumThread = true
		}
	}
	return buildPreview(msg, ch.Name, forumThread)
}

func buildPreview(msg *discordgo.Message, channelName string, forumThread bool) Preview {
	title, content := "", msg.Content
	if forumThread {
		title = channelName
	} else {
		var lines []string
		for _, l := range strings.Split(content, "\n") {
			if strings.TrimSpace(l) != "" {
				lines = append(lines, l)
			}
		}
		if len(lines) > 1 && len([]rune(lines[0])) <= 100 {
			title = strings.TrimSpace(lines[0])
			content = strings.Join(lines[1:], "\n")
		}
	}
	img := ""
	if len(msg.Attachments) > 0 {
		if a := msg.Attachments[0]; strings.HasPrefix(a.ContentType, "image/") {
			img = a.URL
		}
	} else if len(msg.Embeds) > 0 {
		if e := msg.Embeds[0]; e.Image != nil && e.Image.URL != "" {
			img = e.Image.URL
		} else if e.Thumbnail != nil {
			img = e.Thumbnail.URL
		}
	}
	if title == "" {
		title = "无标题"
	}
	if content == "" {
		content = "无内容"
	}
	p := Preview{Title: title, Content: content, ImageURL: img, Timestamp: msg.Timestamp.UnixMilli(), AuthorName: "未知用户"}
	if msg.Author != nil {
		p.AuthorName = msg.Author.GlobalName
		if p.AuthorName == "" {
			p.AuthorName = msg.Author.Username
		}
		p.AuthorAvatar = msg.Author.AvatarURL("")
	}
	return p
}

// onSubmissionSubmit 投稿表单提交（TPB processContestSubmission）。
func (m *Module) onSubmissionSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	deferEph(rt, i)
	st := m.store(rt)
	c, err := st.Channel(ctx, ch)
	if err != nil {
		editText(rt, i, "❌ 处理投稿时出现错误："+err.Error()+"\n请稍后重试。")
		return
	}
	if c == nil {
		editText(rt, i, "❌ 无效的赛事频道。")
		return
	}
	if c.IsFinished {
		editText(rt, i, "❌ 本次比赛已结束，不再接受新的投稿。感谢您的参与！")
		return
	}
	if ok, why := can(ctx, rt, i, kindSubmit); !ok {
		editText(rt, i, "❌ "+why)
		return
	}
	v := modalValues(i)
	link := strings.TrimSpace(v["submission_link"])
	desc := strings.TrimSpace(v["submission_description"])
	edit(rt, i, "⏳ 正在验证投稿链接...", nil, nil)
	settings, err := st.Settings(ctx, i.GuildID)
	if err != nil {
		editText(rt, i, "❌ 处理投稿时出现错误："+err.Error()+"\n请稍后重试。")
		return
	}
	uid := userID(i)
	res, why := m.validateLink(ctx, rt, link, uid, i.GuildID, c, settings)
	if why != "" {
		editText(rt, i, "❌ "+why)
		return
	}
	if res.external {
		if res.contentVerified {
			edit(rt, i, "ℹ️ **分服务器投稿**\n\n您提交的是分服务器的作品，内容已由机器人验证。正在保存投稿信息...", nil, nil)
		} else {
			edit(rt, i, "ℹ️ 这是外部服务器的链接，机器人看不到内容。正在保存投稿信息...", nil, nil)
		}
	}
	subs, err := st.Submissions(ctx, ch)
	if err != nil {
		editText(rt, i, "❌ 处理投稿时出现错误："+err.Error()+"\n请稍后重试。")
		return
	}
	if duplicate(subs, res.parsed) {
		editText(rt, i, "❌ 该作品已经投稿过了，不能重复投稿。")
		return
	}
	edit(rt, i, "⏳ 正在保存投稿信息...", nil, nil)
	sub := &Submission{ContestChannelID: ch, SubmitterID: uid, OriginalURL: link, LinkType: res.linkType, ParsedInfo: res.parsed,
		CachedPreview: res.preview, SubmissionDescription: desc, SubmittedAt: nowISO(), IsValid: true,
		IsExternal: res.external, ContentVerified: res.contentVerified}
	if err := st.AddSubmission(ctx, sub); err != nil {
		editText(rt, i, "❌ 处理投稿时出现错误："+err.Error()+"\n请稍后重试。")
		return
	}
	m.forumAsync(rt, func(f *forumClient) error { return f.addSubmission(sub) })
	if i.Member != nil {
		m.grantOnSubmission(ctx, rt, i.GuildID, i.Member, c)
	}
	m.refreshDisplays(ctx, rt, c)
	note := ""
	switch {
	case res.external && !res.contentVerified:
		note = "\n\nℹ️ 这是外部服务器投稿，机器人看不到内容。"
	case res.external:
		note = "\n\nℹ️ 这是分服务器投稿，内容已验证。"
	}
	editText(rt, i, fmt.Sprintf("✅ **投稿成功！**\n\n🎨 **作品：** %s\n📝 **投稿ID：** `%d`\n\n您的作品已添加到展示列表中。%s",
		res.preview.Title, sub.ContestSubmissionID, note))
	rt.Log.Info("赛事投稿", "channel", ch, "user", uid, "id", sub.ContestSubmissionID, "global", sub.GlobalID, "external", res.external)
}

// grantOnSubmission 开了自动发放就给投稿人发参赛身份组（TPB grantRoleOnSubmission）：只发没有任何权限的组，bot 要排得比它高。
func (m *Module) grantOnSubmission(ctx context.Context, rt *core.Runtime, guildID string, mem *discordgo.Member, c *Channel) {
	if !c.AutoGrantRole || c.ParticipantRoleID == "" || slices.Contains(mem.Roles, c.ParticipantRoleID) {
		return
	}
	if why := roleProblem(ctx, rt, guildID, c.ParticipantRoleID); why != "" {
		rt.Log.Warn("赛事自动发参赛身份组跳过", "channel", c.ChannelID, "why", why)
		return
	}
	if err := rt.S.GuildMemberRoleAdd(guildID, mem.User.ID, c.ParticipantRoleID, discordgo.WithContext(ctx),
		core.AuditReason("赛事投稿自动发放参赛身份组 "+c.ChannelID)); err != nil {
		rt.Log.Warn("赛事自动发参赛身份组失败", "channel", c.ChannelID, "user", mem.User.ID, "err", err)
	}
}
