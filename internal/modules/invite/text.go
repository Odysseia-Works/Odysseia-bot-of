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
	msgOverload     = "🚦 当前申请人数过多，系统正在排队处理，请稍后 15~30 秒再试。"
	msgBusy         = "⏳ 你的申请正在处理中，请勿重复点击按钮。"
	msgNoConfig     = "❌ 系统配置异常，请联系管理员"
	msgDisabled     = "❌ 受控邀请功能当前已禁用"
	msgBlacklisted  = "🚫 你已被禁止申请邀请码"
	msgAlreadyInSub = "❌ 你已经在分服中，无需申请邀请码"
)

func msgCooldown(next time.Time) string {
	return "⏳ 冷却中，请等待至 " + ts(next) + " 后再试"
}

func msgNotEligible(roles []string) string {
	ms := make([]string, len(roles))
	for i, r := range roles {
		ms[i] = "<@&" + r + ">"
	}
	return "❌ 你没有申请资格，需要以下身份组之一：\n" + strings.Join(ms, ", ")
}

func msgExisting(r *request) string {
	return fmt.Sprintf("❌ 你已有一个未过期的邀请码：\n🔗 %s\n⏱️ 过期时间: %s", r.URL, ts(r.ExpiresAt))
}

func msgCreateFailed(why string) string { return "❌ 创建邀请码失败: " + why }

// createdEmbed 邀请码生成成功。
func createdEmbed(subName, url string, expires time.Time) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title: "🔗 邀请码已生成",
		Description: strings.Join([]string{
			"**目标分服**: " + subName,
			"**邀请链接**: " + url,
			"**过期时间**: " + ts(expires),
			"",
			"> ⚠️ 此邀请码仅限本人使用，请勿分享给他人。",
			"> 分享邀请码将导致您被永久禁止再次获取邀请码。",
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
		return []*discordgo.MessageEmbed{{Title: "🔒 分服受控邀请", Description: "当前没有可用的分服入口。", Color: colorRed}},
			[]discordgo.MessageComponent{}
	}
	minutes := int(subs[0].MaxAge.Round(time.Minute) / time.Minute)
	embed := &discordgo.MessageEmbed{
		Title: "🔑 分服受控邀请",
		Description: strings.Join([]string{
			"点击下方按钮即可申请一次性专属邀请码，用于加入分服务器。",
			"",
			fmt.Sprintf("⏱️ **邀请码有效期为 %d 分钟**，过期后将自动失效。", minutes),
			"",
			"> ⚠️ **重要提醒**",
			"> • 邀请码仅限本人使用，**将邀请码分享给他人将导致您被永久禁止再次获取邀请码**",
			"> • **使用非本人申请的邀请码进入分服将被踢出甚至封禁**",
		}, "\n"),
		Color:     colorBlue,
		Footer:    &discordgo.MessageEmbedFooter{Text: "受控邀请系统"},
		Timestamp: time.Now().Format(time.RFC3339),
	}
	row := discordgo.ActionsRow{}
	for _, s := range subs {
		label := s.Name
		if len(subs) == 1 {
			label = "申请邀请码 - " + s.Name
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
		detail = "（无详细内容）"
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
