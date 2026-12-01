package invite

import (
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// 受控邀请给成员看的提示、入口消息和日志 embed。

const (
	colorBlue   = 0x5865F2
	colorGreen  = 0x57F287
	colorYellow = 0xFEE75C
	colorRed    = 0xED4245
)

func ts(t time.Time) string { return fmt.Sprintf("<t:%d:R>", t.Unix()) }

// 申请时给成员看的话
const (
	msgOverload     = "🚦 现在申请的人有点多，正在排队，过 15~30 秒再点一次吧。"
	msgBusy         = "⏳ 你的申请还在处理，不用重复点。"
	msgNoConfig     = "❌ 受控邀请的配置有问题，请告诉管理员"
	msgDisabled     = "❌ 受控邀请现在关着"
	msgBlacklisted  = "🚫 你不能再申请邀请码了"
	msgAlreadyInSub = "❌ 你已经在分服里了，不用再申请"
)

func msgCooldown(next time.Time) string {
	return "⏳ 还在冷却，" + ts(next) + "再来吧"
}

func msgNotEligible(roles []string) string {
	ms := make([]string, len(roles))
	for i, r := range roles {
		ms[i] = "<@&" + r + ">"
	}
	return "❌ 你暂时不能申请，需要有下面任一身份组：\n" + strings.Join(ms, ", ")
}

func msgExisting(r *request) string {
	return fmt.Sprintf("❌ 你手上还有一个能用的邀请码：\n🔗 %s\n⏱️ 失效时间：%s", r.URL, ts(r.ExpiresAt))
}

func msgCreateFailed(why string) string { return "❌ 邀请码没生成出来：" + why }

// createdEmbed 邀请码生成成功。
func createdEmbed(subName, url string, expires time.Time) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title: "🔗 你的邀请码",
		Description: strings.Join([]string{
			"**分服**：" + subName,
			"**链接**：" + url,
			"**失效时间**：" + ts(expires),
			"",
			"> ⚠️ 这个邀请码只给你自己用，别发给别人。",
			"> 发给别人的话，你以后就再也领不到邀请码了。",
		}, "\n"),
		Color:     colorGreen,
		Timestamp: time.Now().Format(time.RFC3339),
	}
}

// entrySub 入口消息上的一个分服。
type entrySub struct {
	GuildID string
	Name    string
	MaxAge  time.Duration
}

// requestPrefix 入口按钮的 custom_id 前缀，为了识别旧数据保留（旧入口消息不用重发）。
const requestPrefix = "ci_request:"

// entryMessage 入口消息（只列开着的分服）。
func entryMessage(subs []entrySub) ([]*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	if len(subs) == 0 {
		return []*discordgo.MessageEmbed{{Title: "🔒 分服受控邀请", Description: "现在没有开放的分服入口。", Color: colorRed}},
			[]discordgo.MessageComponent{}
	}
	minutes := int(subs[0].MaxAge.Round(time.Minute) / time.Minute)
	embed := &discordgo.MessageEmbed{
		Title: "🔑 分服受控邀请",
		Description: strings.Join([]string{
			"想去分服的话，点下面的按钮，领一个只给你用、只能用一次的邀请码。",
			"",
			fmt.Sprintf("⏱️ **邀请码 %d 分钟内有效**，过时自动作废。", minutes),
			"",
			"> ⚠️ **请注意**",
			"> • 邀请码只给你自己用，**发给别人的话，你以后就再也领不到了**",
			"> • **用别人领的邀请码进分服，会被踢出，严重的会封禁**",
		}, "\n"),
		Color:     colorBlue,
		Footer:    &discordgo.MessageEmbedFooter{Text: "分服受控邀请"},
		Timestamp: time.Now().Format(time.RFC3339),
	}
	row := discordgo.ActionsRow{}
	for _, s := range subs {
		label := s.Name
		if len(subs) == 1 {
			label = "领取邀请码 · " + s.Name
		}
		row.Components = append(row.Components, discordgo.Button{
			Label: truncate(label, 80), Style: discordgo.PrimaryButton, CustomID: requestPrefix + s.GuildID,
			Emoji: &discordgo.ComponentEmoji{Name: "🔗"},
		})
	}
	return []*discordgo.MessageEmbed{embed}, []discordgo.MessageComponent{row}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// logColor 按日志内容定颜色：红＝严重，黄＝警告，绿＝成功，蓝＝信息。
func logColor(msg string) int {
	for _, k := range []string{"🔴", "❌", "封禁", "拉黑", "异常", "非法"} {
		if strings.Contains(msg, k) {
			return colorRed
		}
	}
	for _, k := range []string{"⚠️", "🟡", "疑似", "踢出"} {
		if strings.Contains(msg, k) {
			return colorYellow
		}
	}
	if strings.Contains(msg, "✅") {
		return colorGreen
	}
	return colorBlue
}

// logEmbed 把「**标题**\n内容」样式的日志做成 embed。
func logEmbed(msg, mainID, subID string) *discordgo.MessageEmbed {
	lines := strings.Split(msg, "\n")
	title := strings.TrimSpace(strings.ReplaceAll(lines[0], "**", ""))
	if title == "" {
		title = "受控邀请日志"
	}
	detail := strings.TrimSpace(strings.Join(lines[1:], "\n"))
	if detail == "" {
		detail = "（没有更多内容）"
	}
	return &discordgo.MessageEmbed{
		Title: title, Description: detail, Color: logColor(msg),
		Footer:    &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("主服 %s · 分服 %s", mainID, subID)},
		Timestamp: time.Now().Format(time.RFC3339),
	}
}

func yesNo(b bool) string {
	if b {
		return "是"
	}
	return "否"
}
