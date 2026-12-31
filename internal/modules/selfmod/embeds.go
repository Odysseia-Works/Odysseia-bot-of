package selfmod

import (
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// 搬石公投的公告（发起、实时票数、结算）和执行通知。

const (
	colorOrange = 0xFFA500
	colorRed    = 0xFF0000
	colorGreen  = 0x00FF00
	colorGray   = 0x808080
	colorMuted  = 0xFF8C00
	colorFail   = 0x8B0000
)

func ts(t time.Time) string { return fmt.Sprintf("<t:%d:f>", t.Unix()) }

func link(url string) string { return fmt.Sprintf("[消息链接](%s)", url) }

// conditionText 执行条件。
func (r rules) conditionText(typ string, now time.Time) string {
	if typ == typeDelete {
		return fmt.Sprintf("%d个⚠️删除消息 (%s)", r.deleteThreshold(now), timeMode(now))
	}
	return fmt.Sprintf("%d个🚫开始禁言(%d分钟)，每票+%d分钟 (%s)", r.muteThreshold(now), muteBaseMin, mutePerVoteMin, timeMode(now))
}

// startEmbed 投票启动公告。conflict 是这条消息上进行中的另一类投票（没有就是空）。
func (r rules) startEmbed(v *Vote, count int, conflict string, now time.Time) *discordgo.MessageEmbed {
	var e *discordgo.MessageEmbed
	if v.Type == typeSerious {
		desc := "请前往目标消息添加🚫反应支持严肃禁言，**或者直接对本消息添加🚫反应**。\n\n" +
			fmt.Sprintf("**目标消息：** %s\n**消息作者：** <@%s>\n**发起人：** <@%s>\n**投票结束时间：** %s\n\n", link(v.URL()), v.TargetUserID, v.InitiatorID, ts(v.EndAt))
		if v.EarlyDelete {
			desc += fmt.Sprintf("达到 %d 个 🚫 将立即删除被引用消息", r.earlyDeleteAt())
		} else {
			desc += "本投票不启用提前删除。仅当禁言投票达到阈值并执行禁言时才删除原消息。"
		}
		e = &discordgo.MessageEmbed{
			Title: "【严肃禁言】这是一场严肃禁言，请仔细思考后投票。", Description: desc, Color: colorRed,
			Footer: &discordgo.MessageEmbedFooter{Text: "🚫反应数量会定时检查，达到条件后会自动执行相应操作。可以对目标消息或本公告添加🚫反应，同一用户只计算一次。"},
			Fields: []*discordgo.MessageEmbedField{
				{Name: "当前累计（近15天）", Value: fmt.Sprintf("%d 次", v.InitialPrev), Inline: true},
				{Name: "严肃禁言阈值（当前时段）", Value: fmt.Sprintf("%d 人", v.SeriousBase), Inline: true},
				{Name: "若仅达基础反应的最低禁言时长", Value: formatMinutes(seriousTotal(v.InitialPrev + 1))},
			},
		}
		if v.OriginalDesc != "" {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "原消息描述", Value: v.OriginalDesc})
		}
	} else {
		em := voteEmoji(v.Type)
		name := actionName(v.Type)
		e = &discordgo.MessageEmbed{
			Title: "🗳️ " + name + "投票已启动",
			Description: fmt.Sprintf("有用户发起了%s投票，请大家前往目标消息添加%s反应来表达支持，**或者直接对本消息添加%s反应**。\n\n**目标消息：** %s\n**消息作者：** <@%s>\n**发起人：** <@%s>\n**投票结束时间：** %s\n**当前%s数量：** %d\n**执行条件：** %s",
				name, em, em, link(v.URL()), v.TargetUserID, v.InitiatorID, ts(v.EndAt), em, count, r.conditionText(v.Type, now)),
			Color:  colorOrange,
			Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("%s反应数量会定时检查，达到条件后会自动执行相应操作。可以对目标消息或本公告添加%s反应，同一用户只计算一次。", em, em)},
		}
	}
	if conflict != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "⚠️ 注意",
			Value: fmt.Sprintf("该消息同时存在%s投票，两个投票分别计票，先达到条件的先执行。", shortName(conflict))})
	}
	e.Timestamp = now.Format(time.RFC3339)
	return e
}

// liveMuteDesc 普通禁言投票票数变化时更新的公告正文。
func (r rules) liveMuteDesc(v *Vote, now time.Time) string {
	total, th := r.linearMute(v.Count, now)
	var b strings.Builder
	b.WriteString("有用户发起了禁言搬屎用户投票，请大家前往目标消息添加🚫反应来表达支持，**或者直接对本消息添加🚫反应**。\n\n")
	fmt.Fprintf(&b, "**目标消息：** %s\n**消息作者：** <@%s>\n**发起人：** <@%s>\n**投票结束时间：** %s\n**当前🚫数量：** %d\n",
		link(v.URL()), v.TargetUserID, v.InitiatorID, ts(v.EndAt), v.Count)
	fmt.Fprintf(&b, "**执行条件：** %d个🚫开始禁言(%d分钟)，%d个🚫后每票+%d分钟", th, muteBaseMin, th, mutePerVoteMin)
	if total > 0 {
		fmt.Fprintf(&b, "\n\n**当前总禁言时长：** %s", formatMinutes(total))
		if v.Executed && !v.MuteEndAt.IsZero() {
			fmt.Fprintf(&b, "\n**解禁时间：** %s ✅ (已执行禁言)", ts(v.MuteEndAt))
		}
	}
	return b.String()
}

// goneEmbed 删除投票的目标消息被提前删了。
func goneEmbed(v *Vote, now time.Time) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title: "📝 目标消息已被删除",
		Description: fmt.Sprintf("**删除消息**投票的目标消息已被提前删除，投票自动结束。\n\n**原目标消息：** %s\n**消息作者：** <@%s>\n**发起人：** <@%s>\n**最终⚠️数量：** %d（去重后）\n**状态：** 目标已删除，投票终止\n\n💡 反应统计包含目标消息和投票公告的所有⚠️反应（同一用户只计算一次）",
			link(v.URL()), v.TargetUserID, v.InitiatorID, v.Count),
		Color: colorGray, Timestamp: now.Format(time.RFC3339), Footer: &discordgo.MessageEmbedFooter{Text: "投票因目标消息被删除而终止"},
	}
}

// deleteOutcome 禁言投票结束时目标消息的处理结果。
type deleteOutcome struct {
	Tried    bool
	Deleted  bool
	Already  bool
	Archived bool
}

// expiredEmbed 投票时间到了。
func expiredEmbed(v *Vote, threshold int, del deleteOutcome, j *jump, now time.Time) *discordgo.MessageEmbed {
	ok := v.Count >= threshold
	desc := fmt.Sprintf("**%s**投票已结束\n\n**目标消息：** %s\n**消息作者：** <@%s>\n**发起人：** <@%s>\n**最终⚠️数量：** %d（去重后）\n**所需数量：** %d\n\n",
		shortName(v.Type), link(v.URL()), v.TargetUserID, v.InitiatorID, v.Count, threshold)
	switch {
	case ok && v.Executed:
		desc += "✅ 已达到执行条件并执行"
	case ok:
		desc += "⚠️ 已达到执行条件，但投票截止时机器人未能及时检查，本次未执行"
	default:
		desc += "❌ 未达到执行条件，投票结束"
	}
	if v.Type != typeDelete && del.Tried {
		switch {
		case del.Deleted:
			desc += "\n**消息状态：** ✅ 已删除"
			if del.Archived {
				desc += "\n**归档状态：** ✅ 已归档"
			} else {
				desc += "\n**归档状态：** ❌ 未归档"
			}
		case del.Already:
			desc += "\n**消息状态：** ✅ 消息已不存在"
		default:
			desc += "\n**消息状态：** ❌ 删除失败"
		}
	}
	if j != nil {
		desc += fmt.Sprintf("\n\n**📈 票数跳跃：** 触发 %dx 跳跃\n**最终禁言时长：** %s\n**新解禁时间：** %s", j.Multiplier, formatMinutes(j.Total), ts(v.MuteEndAt))
	}
	desc += "\n\n💡 反应统计包含目标消息和投票公告的所有⚠️反应（同一用户只计算一次）"
	color := colorGray
	if ok {
		color = colorGreen
	}
	return &discordgo.MessageEmbed{Title: "⏰ 投票时间已结束", Description: desc, Color: color, Timestamp: now.Format(time.RFC3339),
		Footer: &discordgo.MessageEmbedFooter{Text: "投票已结束"}}
}

// deletedEmbed 删除投票执行成功。
func deletedEmbed(v *Vote, archived bool, now time.Time) *discordgo.MessageEmbed {
	desc := fmt.Sprintf("由于⚠️反应数量达到 **%d** 个（去重后），以下消息已被删除：\n\n**原消息链接：** %s\n**消息作者：** <@%s>\n**执行时间：** %s",
		v.Count, v.URL(), v.TargetUserID, ts(now))
	if archived {
		desc += "\n**归档状态：** ✅ 已归档"
	} else {
		desc += "\n**归档状态：** ❌ 未归档"
	}
	if v.AnnMessageID != "" {
		desc += "\n\n💡 反应统计包含目标消息和投票公告的所有⚠️反应（同一用户只计算一次）"
	}
	return &discordgo.MessageEmbed{Title: "🗑️ 搬屎消息已删除", Description: desc, Color: colorRed, Timestamp: now.Format(time.RFC3339)}
}

// mutedEmbed 禁言执行（或追加）。msgStatus 是第一次禁言时删消息的结果，空就不写。
func mutedEmbed(v *Vote, msgStatus string, now time.Time) *discordgo.MessageEmbed {
	desc := fmt.Sprintf("由于🚫反应数量达到 **%d** 个（去重后），<@%s> 已在此频道被禁言：\n\n**总禁言时长：** %s\n**解禁时间：** %s\n**目标消息：** %s",
		v.Count, v.TargetUserID, formatMinutes(v.LastTargetTotal), ts(v.MuteEndAt), v.URL())
	if msgStatus != "" {
		desc += "\n\n**消息处理：** " + msgStatus
	}
	if v.JumpMultiplier > 1 {
		desc += fmt.Sprintf("\n\n**📈 票数跳跃：** 投票结束时票数达到 %d，触发 %dx 跳跃", v.Count, v.JumpMultiplier)
	}
	if v.AnnMessageID != "" {
		desc += "\n\n💡 反应统计包含目标消息和投票公告的所有🚫反应（同一用户只计算一次）"
	}
	title := "🔇 搬屎用户已被禁言"
	if v.Type == typeSerious {
		title = "🔇 严肃禁言已执行"
	}
	return &discordgo.MessageEmbed{Title: title, Description: desc, Color: colorMuted, Timestamp: now.Format(time.RFC3339)}
}

// msgStatusText 第一次禁言时删消息的结果。
func msgStatusText(targetExisted bool, del deleteOutcome, errText string) string {
	switch {
	case !targetExisted || del.Already:
		return "✅ 消息已被删除"
	case del.Deleted && del.Archived:
		return "✅ 已删除 | ✅ 已归档"
	case del.Deleted:
		return "✅ 消息已被删除"
	case errText != "":
		return "❌ 删除失败 (" + errText + ")"
	}
	return "❌ 删除失败"
}

// statusOf 追加禁言、跳档时改通知用：按记下的结果重新写「消息删除」那一行。
func statusOf(v *Vote) string {
	switch {
	case v.MsgDeleted && v.MsgArchived:
		return "✅ 已删除 | ✅ 已归档"
	case v.MsgDeleted:
		return "✅ 消息已被删除"
	}
	return "❌ 删除失败"
}

func failEmbed(typ, errText string, now time.Time) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{Title: "❌ 惩罚执行失败", Description: fmt.Sprintf("执行%s时出现错误：\n```%s```", shortName(typ), errText),
		Color: colorFail, Timestamp: now.Format(time.RFC3339)}
}
