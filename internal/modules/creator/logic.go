package creator

// 创作者审核里不碰 Discord 的部分：解析帖子链接、各种提示的文案。

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// postLink 是解析出来的帖子链接。
type postLink struct {
	GuildID   string
	ChannelID string // 论坛帖子的 ID
	MessageID string // 链接带消息 ID 时才有
}

var (
	// 两种都要整段匹配：链接前后带了别的内容一律不认，免得多出来的内容跟着链接进日志、进提示
	linkWithMessage = regexp.MustCompile(`^https://(?:discord|discordapp)\.com/channels/(\d+)/(\d+)/(\d+)$`)
	linkThreadOnly  = regexp.MustCompile(`^https://(?:discord|discordapp)\.com/channels/(\d+)/(\d+)$`)
)

// URL 用解析出来的 ID 重新拼出规范链接。存库、写日志、给成员看都用这个，不用成员填的原文。
func (l postLink) URL() string {
	u := "https://discord.com/channels/" + l.GuildID + "/" + l.ChannelID
	if l.MessageID != "" {
		u += "/" + l.MessageID
	}
	return u
}

// parseLink 认两种写法：帖子整体链接 …/channels/服务器/帖子，帖子首条消息链接 …/channels/服务器/帖子/消息。
// 去掉首尾空白后必须整段就是链接。
func parseLink(s string) (postLink, bool) {
	s = strings.TrimSpace(s)
	if m := linkWithMessage.FindStringSubmatch(s); m != nil {
		return postLink{GuildID: m[1], ChannelID: m[2], MessageID: m[3]}, true
	}
	if m := linkThreadOnly.FindStringSubmatch(s); m != nil {
		return postLink{GuildID: m[1], ChannelID: m[2]}, true
	}
	return postLink{}, false
}

// post 是给成员看的帖子信息。
type post struct {
	GuildName string
	ForumName string
	Name      string
	Link      string
	CreatedAt time.Time
}

const (
	msgNoSettings   = "找不到审核设置。请联系管理员设置审核入口。"
	msgBadLink      = "❌ 无效的Discord帖子链接格式。\n\n支持的格式：\n• `https://discord.com/channels/服务器ID/频道ID` (帖子整体)\n• `https://discord.com/channels/服务器ID/频道ID/消息ID` (帖子首条消息)"
	msgGuildDenied  = "❌ 目前机器人只能审核当前服务器的帖子。"
	msgNoGuild      = "❌ 无法访问目标服务器，机器人可能不在该服务器中。"
	msgNoChannel    = "❌ 无法访问指定的频道，请检查链接是否正确或机器人是否有权限访问该频道。"
	msgNotForumPost = "❌ 指定的链接不是论坛帖子。只能审核论坛帖子。"
	msgNotStarter   = "❌ 只能提交帖子本身或帖子首楼的链接，帖子内的回复不能用于创作者审核。\n\n请在帖子标题处复制链接，或复制帖子首条消息的链接后重新提交。"
	msgNotOwner     = "❌ 您只能提交自己发表的帖子进行审核。"
	msgFailed       = "❌ 处理您的审核提交时出现错误，请稍后重试。"
)

func msgForumDenied(p post) string {
	return fmt.Sprintf("❌ 该论坛频道不在允许审核范围内。\n\n**论坛信息：**\n• 服务器：%s\n• 论坛：%s\n\n请联系管理员将该论坛频道添加到允许列表中。", p.GuildName, p.ForumName)
}

// msgTooNew 帖子发布时间不够。minAge 是要求的时长，now 是现在。
func msgTooNew(p post, minAge time.Duration, now time.Time) string {
	hours := int(minAge / time.Hour)
	remain := minAge - now.Sub(p.CreatedAt)
	if remain < 0 {
		remain = 0
	}
	return fmt.Sprintf("❌ **审核未通过 — 帖子发布时间不足**\n\n您的帖子需要发布满 **%d 小时**后才能提交审核。\n\n**帖子信息：**\n• 服务器：%s\n• 帖子：%s\n• 发布时间：<t:%d:F>\n• 距离可提交还需：**%d 小时 %d 分钟**\n• 链接：[点击查看](%s)\n\n请在帖子满 %d 小时后再次提交。",
		hours, p.GuildName, p.Name, p.CreatedAt.Unix(), int(remain/time.Hour), int(remain%time.Hour/time.Minute), p.Link, hours)
}

func msgNotEnough(p post, got, need int) string {
	return fmt.Sprintf("❌ **审核未通过**\n\n您的帖子当前有 **%d** 个独特用户的反应，需要达到 **%d** 个独特用户的反应才能通过审核。\n\n**帖子信息：**\n• 服务器：%s\n• 帖子：%s\n• 链接：[点击查看](%s)\n\n请继续努力获取更多独特用户的反应后再次提交。",
		got, need, p.GuildName, p.Name, p.Link)
}

// passedText 作品达标时的说明（发身份组的结果由领取流程接在后面）。
func passedText(p post, got, need int) string {
	return fmt.Sprintf("**作品审核通过！**\n\n🎉 您的帖子已获得 **%d** 个独特用户的反应。\n\n**帖子信息：**\n• 服务器：%s\n• 帖子：%s\n• 不重复反应用户数：%d/%d\n• 帖子链接：[点击查看](%s)",
		got, p.GuildName, p.Name, got, need, p.Link)
}

// entryText 审核入口消息的内容。
func entryText(need int, roleID string) string {
	return fmt.Sprintf("🔍 **作品审核提交入口**\n请点击下方按钮提交您的作品链接进行审核。\n\n**审核要求：**\n• 提交作品链接\n• 作品需要达到 **%d** 个反应\n• 审核通过后将获得 <@&%s> 身份组\n\n**注意事项：**\n• 请确保作品帖子链接正确且可访问\n• 只有达到反应数要求的作品才能通过审核\n• 每个用户每次只能提交一个作品",
		need, roleID)
}

func entryDone(channelID string, need int, roleID, messageID string) string {
	return fmt.Sprintf("✅ **审核入口设置完成！**\n\n**配置信息：**\n• **当前频道：** <#%s>\n• **所需反应数：** %d\n• **奖励身份组：** <@&%s>\n• **入口消息ID：** `%s`\n\n用户现在可以点击按钮提交作品的帖子链接进行审核。",
		channelID, need, roleID, messageID)
}

// uniqueSet 把每个表情下的反应者合成一个不重复的集合。
func uniqueSet(users [][]string) map[string]bool {
	seen := map[string]bool{}
	for _, list := range users {
		for _, id := range list {
			seen[id] = true
		}
	}
	return seen
}

// countUnique 数不重复的人。users 是每个表情下点了反应的人，bot 已经去掉。
func countUnique(users [][]string) int { return len(uniqueSet(users)) }

// ageOK 帖子是不是已经发布满 minAge。
func ageOK(created, now time.Time, minAge time.Duration) bool {
	return now.Sub(created) >= minAge
}
