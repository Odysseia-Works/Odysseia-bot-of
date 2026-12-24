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
	msgNoSettings   = "还没有设置审核入口，请联系管理员先设置。"
	msgBadLink      = "❌ 链接格式不对，没能认出是 Discord 帖子。\n\n可以用这两种链接：\n• `https://discord.com/channels/服务器ID/频道ID`（整个帖子）\n• `https://discord.com/channels/服务器ID/频道ID/消息ID`（帖子首楼消息）"
	msgGuildDenied  = "❌ 现在只审核本服务器里的帖子。"
	msgNoGuild      = "❌ 打不开目标服务器，bot 可能不在那个服务器里。"
	msgNoChannel    = "❌ 打不开这个频道：请确认链接没写错，或者 bot 有没有权限看这个频道。"
	msgNotForumPost = "❌ 这个链接指向的不是论坛帖子，只有论坛帖子可以审核。"
	msgNotStarter   = "❌ 请提交帖子本身或首楼的链接，帖子里的回复不能拿来做创作者审核。\n\n可以在帖子标题处复制链接，或复制首楼消息的链接，再提交一次。"
	msgNotOwner     = "❌ 只能提交你自己发的帖子。"
	msgFailed       = "❌ 处理这次提交时出错了，请过一会儿再试。"
)

func msgForumDenied(p post) string {
	return fmt.Sprintf("❌ 这个论坛不在可审核的范围里。\n\n**论坛信息：**\n• 服务器：%s\n• 论坛：%s\n\n如果需要审核这个论坛的帖子，请联系管理员把它加进允许列表。", p.GuildName, p.ForumName)
}

// msgTooNew 帖子发布时间不够。minAge 是要求的时长，now 是现在。
func msgTooNew(p post, minAge time.Duration, now time.Time) string {
	hours := int(minAge / time.Hour)
	remain := minAge - now.Sub(p.CreatedAt)
	if remain < 0 {
		remain = 0
	}
	return fmt.Sprintf("❌ **暂不能审核：帖子发布时间不够**\n\n帖子要发布满 **%d 小时**才能提交。\n\n**帖子信息：**\n• 服务器：%s\n• 帖子：%s\n• 发布时间：<t:%d:F>\n• 还要等：**%d 小时 %d 分钟**\n• 链接：[打开帖子](%s)\n\n满 %d 小时后再来提交就行。",
		hours, p.GuildName, p.Name, p.CreatedAt.Unix(), int(remain/time.Hour), int(remain%time.Hour/time.Minute), p.Link, hours)
}

func msgNotEnough(p post, got, need int) string {
	return fmt.Sprintf("❌ **这次没有通过**\n\n帖子现在有 **%d** 位不同成员点了反应，要 **%d** 位才能通过。\n\n**帖子信息：**\n• 服务器：%s\n• 帖子：%s\n• 链接：[打开帖子](%s)\n\n等反应的人数够了再提交一次。",
		got, need, p.GuildName, p.Name, p.Link)
}

// passedText 作品达标时的说明（发身份组的结果由领取流程接在后面）。
func passedText(p post, got, need int) string {
	return fmt.Sprintf("**作品达标！**\n\n🎉 你的帖子已经有 **%d** 位不同成员点了反应。\n\n**帖子信息：**\n• 服务器：%s\n• 帖子：%s\n• 不同成员反应数：%d/%d\n• 链接：[打开帖子](%s)",
		got, p.GuildName, p.Name, got, need, p.Link)
}

// entryText 审核入口消息的内容。
func entryText(need int, roleID string) string {
	return fmt.Sprintf("🔍 **作品审核**\n点下面的按钮，提交你的作品帖子链接。\n\n**条件：**\n• 提交自己作品帖子的链接\n• 帖子要有 **%d** 位不同成员点反应\n• 通过后会获得 <@&%s> 身份组\n\n**请注意：**\n• 确认链接正确、帖子能正常打开\n• 反应人数不够的不会通过\n• 每次只能提交一个作品",
		need, roleID)
}

func entryDone(channelID string, need int, roleID, messageID string) string {
	return fmt.Sprintf("✅ **审核入口已发布**\n\n**设置：**\n• **所在频道：** <#%s>\n• **需要的反应人数：** %d\n• **通过后获得：** <@&%s>\n• **入口消息 ID：** `%s`\n\n成员现在可以点按钮提交作品帖子了。",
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
