package botmsg

// 这个文件都是纯函数：解析消息/频道定位、颜色、标签，取消息快照，算频道可见性。

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

// Discord 的上限
const (
	limitContent     = 2000
	limitEmbedTitle  = 256
	limitEmbedDesc   = 4096
	limitEmbedFooter = 2048
	limitModalInput  = 4000 // 表单输入框最多 4000 字，比卡片描述的 4096 小
	limitEmbeds      = 10
	limitTitle       = 100
	limitTags        = 5
)

var (
	messageLinkRe = regexp.MustCompile(`(?:https?://)?(?:canary\.|ptb\.)?discord(?:app)?\.com/channels/(\d{17,20}|@me)/(\d{17,20})/(\d{17,20})`)
	channelLinkRe = regexp.MustCompile(`(?:https?://)?(?:canary\.|ptb\.)?discord(?:app)?\.com/channels/(\d{17,20}|@me)/(\d{17,20})`)
	pairRe        = regexp.MustCompile(`^(\d{17,20})[-_](\d{17,20})$`)
	rawIDRe       = regexp.MustCompile(`^(\d{17,20})$`)
	mentionChanRe = regexp.MustCompile(`^<#(\d{17,20})>$`)
)

type msgRef struct{ GuildID, ChannelID, MessageID string }

// parseMessageRef 解析「消息」参数：消息链接、「频道ID-消息ID」、或纯消息 ID（在 fallbackChannel 里找）。
func parseMessageRef(input, fallbackChannel string) (msgRef, bool) {
	text := strings.TrimSpace(input)
	if text == "" {
		return msgRef{}, false
	}
	if m := messageLinkRe.FindStringSubmatch(text); m != nil {
		g := m[1]
		if g == "@me" {
			g = ""
		}
		return msgRef{GuildID: g, ChannelID: m[2], MessageID: m[3]}, true
	}
	if m := pairRe.FindStringSubmatch(text); m != nil {
		return msgRef{ChannelID: m[1], MessageID: m[2]}, true
	}
	if m := rawIDRe.FindStringSubmatch(text); m != nil && fallbackChannel != "" {
		return msgRef{ChannelID: fallbackChannel, MessageID: m[1]}, true
	}
	return msgRef{}, false
}

// parseChannelRef 解析「帖子或频道」参数：链接（后面带不带消息 ID 都行）、<#ID>、纯 ID。
func parseChannelRef(input string) (guildID, channelID string, ok bool) {
	text := strings.TrimSpace(input)
	if text == "" {
		return "", "", false
	}
	if m := channelLinkRe.FindStringSubmatch(text); m != nil {
		g := m[1]
		if g == "@me" {
			g = ""
		}
		return g, m[2], true
	}
	if m := mentionChanRe.FindStringSubmatch(text); m != nil {
		return "", m[1], true
	}
	if m := rawIDRe.FindStringSubmatch(text); m != nil {
		return "", m[1], true
	}
	return "", "", false
}

var (
	hex6Re = regexp.MustCompile(`^[0-9a-fA-F]{6}$`)
	hex3Re = regexp.MustCompile(`^[0-9a-fA-F]{3}$`)
	decRe  = regexp.MustCompile(`^\d{1,8}$`)
)

var errColor = errors.New("❌ 颜色看不懂，填十六进制色值（例如 `#5865F2`），或者空着。")

// parseColor 解析色条颜色。留空返回 set=false。
func parseColor(input string) (color int, set bool, err error) {
	text := strings.TrimSpace(input)
	if text == "" {
		return 0, false, nil
	}
	hex := strings.TrimPrefix(text, "#")
	switch {
	case hex6Re.MatchString(hex):
		n, _ := strconv.ParseInt(hex, 16, 32)
		return int(n), true, nil
	case hex3Re.MatchString(hex):
		var b strings.Builder
		for _, c := range hex {
			b.WriteRune(c)
			b.WriteRune(c)
		}
		n, _ := strconv.ParseInt(b.String(), 16, 32)
		return int(n), true, nil
	case decRe.MatchString(text):
		if n, _ := strconv.Atoi(text); n <= 0xFFFFFF {
			return n, true, nil
		}
	}
	return 0, false, errColor
}

func colorToHex(color int) string {
	if color <= 0 {
		return ""
	}
	return fmt.Sprintf("#%06X", color)
}

// richEmbeds 取出 bot 自己发的嵌入卡片。正文带链接时 Discord 自动生成的预览（link/image/video/article…）
// 也在 embeds 里，它们跟着正文变，不能编辑，也不能在编辑时写回去（会被固化成真的卡片）。
func richEmbeds(embeds []*discordgo.MessageEmbed) []*discordgo.MessageEmbed {
	out := []*discordgo.MessageEmbed{}
	for _, e := range embeds {
		if e != nil && (e.Type == "" || e.Type == discordgo.EmbedTypeRich) {
			out = append(out, cleanEmbed(e))
		}
	}
	return out
}

// cleanEmbed 复制一份卡片，去掉 Discord 回填的只读内容（代理地址、尺寸、视频、来源）。
func cleanEmbed(e *discordgo.MessageEmbed) *discordgo.MessageEmbed {
	c := *e
	c.Type = ""
	c.Video, c.Provider = nil, nil
	if e.Image != nil {
		c.Image = &discordgo.MessageEmbedImage{URL: e.Image.URL}
	}
	if e.Thumbnail != nil {
		c.Thumbnail = &discordgo.MessageEmbedThumbnail{URL: e.Thumbnail.URL}
	}
	if e.Footer != nil {
		c.Footer = &discordgo.MessageEmbedFooter{Text: e.Footer.Text, IconURL: e.Footer.IconURL}
	}
	if e.Author != nil {
		c.Author = &discordgo.MessageEmbedAuthor{Name: e.Author.Name, URL: e.Author.URL, IconURL: e.Author.IconURL}
	}
	return &c
}

// snapshot 是一条消息的文字内容：正文和 bot 自己的卡片。历史记录和撤销用它。
type snapshot struct {
	Content string
	Embeds  []*discordgo.MessageEmbed
}

func snapshotOf(m *discordgo.Message) snapshot {
	return snapshot{Content: m.Content, Embeds: richEmbeds(m.Embeds)}
}

func (s snapshot) empty() bool { return s.Content == "" && len(s.Embeds) == 0 }

// text 把快照转成给人看的文字（日志用）。
func (s snapshot) text() string {
	var parts []string
	if s.Content != "" {
		parts = append(parts, s.Content)
	}
	for i, e := range s.Embeds {
		lines := []string{fmt.Sprintf("[嵌入卡片 #%d]", i+1)}
		if e.Title != "" {
			lines = append(lines, "标题："+e.Title)
		}
		if e.Description != "" {
			lines = append(lines, e.Description)
		}
		if e.Footer != nil && e.Footer.Text != "" {
			lines = append(lines, "页脚："+e.Footer.Text)
		}
		parts = append(parts, strings.Join(lines, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-3]) + "..."
}

// embedForm 是卡片表单的 5 个输入框。
type embedForm struct{ Title, Description, Color, Footer, Image string }

var httpRe = regexp.MustCompile(`(?i)^https?://`)

// validate 检查颜色、图片链接、描述长度，返回颜色。
func (f embedForm) validate() (color int, set bool, err error) {
	color, set, err = parseColor(f.Color)
	if err != nil {
		return 0, false, err
	}
	if f.Image != "" && !httpRe.MatchString(f.Image) {
		return 0, false, errors.New("❌ 图片链接要以 `http://` 或 `https://` 开头。")
	}
	if utf8.RuneCountInString(f.Description) > limitEmbedDesc {
		return 0, false, fmt.Errorf("❌ 正文最多 %d 字。", limitEmbedDesc)
	}
	return color, set, nil
}

// build 用表单内容做一张新卡片（发送、发帖用）。
func (f embedForm) build() (*discordgo.MessageEmbed, error) {
	if f.Title == "" && f.Description == "" && f.Image == "" {
		return nil, errors.New("❌ 标题、正文、图片至少填一样，不然卡片是空的。")
	}
	color, _, err := f.validate()
	if err != nil {
		return nil, err
	}
	return f.apply(nil, color), nil
}

// apply 把表单内容写到一张卡片上（old 为 nil 就是新卡片）。表单管不到的部分（字段栏、作者、缩略图）保留。
func (f embedForm) apply(old *discordgo.MessageEmbed, color int) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{}
	if old != nil {
		e = cleanEmbed(old)
	}
	e.Title, e.Description, e.Color = f.Title, f.Description, color
	icon := ""
	if e.Footer != nil {
		icon = e.Footer.IconURL
	}
	e.Footer = nil
	if f.Footer != "" {
		e.Footer = &discordgo.MessageEmbedFooter{Text: f.Footer, IconURL: icon}
	}
	e.Image = nil
	if f.Image != "" {
		e.Image = &discordgo.MessageEmbedImage{URL: f.Image}
	}
	return e
}

// wouldBeEmpty 标题、描述、图片、页脚全空，原卡片也没有字段栏、作者、缩略图：等于删掉这张卡片。
func (f embedForm) wouldBeEmpty(old *discordgo.MessageEmbed) bool {
	if f.Title != "" || f.Description != "" || f.Image != "" || f.Footer != "" {
		return false
	}
	return old == nil || (len(old.Fields) == 0 && old.Author == nil && old.Thumbnail == nil)
}

var tagSplit = regexp.MustCompile(`[,，]`)

// resolveTags 把「标签」（标签名或 ID，逗号分隔）换成标签 ID。论坛要求必须选标签而没填时报错。
func resolveTags(forum *discordgo.Channel, input string) ([]string, error) {
	var names []string
	for _, t := range forum.AvailableTags {
		names = append(names, "`"+t.Name+"`")
	}
	list := strings.Join(names, "、")
	var raw []string
	for _, s := range tagSplit.Split(input, -1) {
		if s = strings.TrimSpace(s); s != "" {
			raw = append(raw, s)
		}
	}
	if len(raw) == 0 {
		if forum.Flags&discordgo.ChannelFlagRequireTag != 0 {
			if list == "" {
				list = "（这个论坛没有能用的标签，请管理员看看论坛设置）"
			}
			return nil, fmt.Errorf("❌ <#%s> 的帖子至少要带一个标签。\n能用的标签：%s", forum.ID, list)
		}
		return nil, nil
	}
	var ids, unknown []string
	for _, token := range raw {
		hit := ""
		for _, t := range forum.AvailableTags {
			if t.ID == token || strings.EqualFold(t.Name, token) {
				hit = t.ID
				break
			}
		}
		if hit == "" {
			unknown = append(unknown, "`"+token+"`")
			continue
		}
		dup := false
		for _, id := range ids {
			dup = dup || id == hit
		}
		if !dup {
			ids = append(ids, hit)
		}
	}
	if len(unknown) > 0 {
		if list == "" {
			list = "（这个论坛没有能用的标签）"
		}
		return nil, fmt.Errorf("❌ 没有这些标签：%s\n能用的标签：%s", strings.Join(unknown, "、"), list)
	}
	if len(ids) > limitTags {
		return nil, fmt.Errorf("❌ 一个帖子最多 %d 个标签。", limitTags)
	}
	return ids, nil
}

// canView 按 Discord 的规则算一个成员看不看得到频道（帖子传它的上级频道）。
// 身份组必须是实时的。服务器所有者和管理员都看得到。
func canView(g *discordgo.Guild, ch *discordgo.Channel, userID string, roles []string) bool {
	if userID == g.OwnerID {
		return true
	}
	has := func(id string) bool {
		for _, r := range roles {
			if r == id {
				return true
			}
		}
		return false
	}
	var perms int64
	for _, r := range g.Roles {
		if r.ID == g.ID || has(r.ID) {
			perms |= r.Permissions
		}
	}
	if perms&discordgo.PermissionAdministrator != 0 {
		return true
	}
	var allow, deny int64
	for _, ow := range ch.PermissionOverwrites {
		if ow.Type == discordgo.PermissionOverwriteTypeRole && ow.ID == g.ID {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	for _, ow := range ch.PermissionOverwrites {
		if ow.Type == discordgo.PermissionOverwriteTypeRole && ow.ID != g.ID && has(ow.ID) {
			deny |= ow.Deny
			allow |= ow.Allow
		}
	}
	perms = perms&^deny | allow
	for _, ow := range ch.PermissionOverwrites {
		if ow.Type == discordgo.PermissionOverwriteTypeMember && ow.ID == userID {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	return perms&discordgo.PermissionViewChannel != 0
}

func messageLink(guildID, channelID, messageID string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", guildID, channelID, messageID)
}
