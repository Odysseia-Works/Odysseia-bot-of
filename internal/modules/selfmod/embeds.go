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

func link(url string) string { return fmt.Sprintf("[打开消息](%s)", url) }

// conditionText 执行条件。
func (r rules) conditionText(typ string, now time.Time) string {
	if typ == typeDelete {
		return fmt.Sprintf("满 %d 个⚠️就删除 (%s)", r.deleteThreshold(now), timeMode(now))
	}
	return fmt.Sprintf("满 %d 个🚫禁言 %d 分钟，之后每票加 %d 分钟 (%s)", r.muteThreshold(now), muteBaseMin, mutePerVoteMin, timeMode(now))
}

// startEmbed 投票启动公告。conflict 是这条消息上进行中的另一类投票（没有就是空）。
func (r rules) startEmbed(v *Vote, count int, conflict string, now time.Time) *discordgo.MessageEmbed {
	var e *discordgo.MessageEmbed
	if v.Type == typeSerious {
		desc := "支持严肃禁言的话，给目标消息点🚫，**在这条公告下点🚫也算**。\n\n" +
			fmt.Sprintf("**目标消息：** %s\n**作者：** <@%s>\n**发起人：** <@%s>\n**截止时间：** %s\n\n", link(v.URL()), v.TargetUserID, v.InitiatorID, ts(v.EndAt))
		if v.EarlyDelete {
			desc += fmt.Sprintf("满 %d 个 🚫 会先删掉目标消息", r.earlyDeleteAt())
		} else {
			desc += "这次没开提前删除：只有禁言真正执行时，目标消息才会一起删掉。"
		}
		e = &discordgo.MessageEmbed{
			Title: "【严肃禁言】这次是严肃禁言，投票前请想清楚。", Description: desc, Color: colorRed,
			Footer: &discordgo.MessageEmbedFooter{Text: "🚫 会定时清点，够数就自动执行。目标消息和这条公告上的 🚫 合起来算，每人只算一票。"},
			Fields: []*discordgo.MessageEmbedField{
				{Name: "近 15 天已被严肃禁言", Value: fmt.Sprintf("%d 次", v.InitialPrev), Inline: true},
				{Name: "本时段所需票数", Value: fmt.Sprintf("%d 人", v.SeriousBase), Inline: true},
				{Name: "刚好够票时的禁言时长", Value: formatMinutes(seriousTotal(v.InitialPrev + 1))},
			},
		}
		if v.OriginalDesc != "" {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "发起人的说明", Value: v.OriginalDesc})
		}
	} else {
		em := voteEmoji(v.Type)
		name := actionName(v.Type)
		e = &discordgo.MessageEmbed{
			Title: "🗳️ 发起了" + name + "投票",
			Description: fmt.Sprintf("有人发起了%s投票。支持的话，给目标消息点%s，**在这条公告下点%s也算**。\n\n**目标消息：** %s\n**作者：** <@%s>\n**发起人：** <@%s>\n**截止时间：** %s\n**现在的%s：** %d\n**执行条件：** %s",
				name, em, em, link(v.URL()), v.TargetUserID, v.InitiatorID, ts(v.EndAt), em, count, r.conditionText(v.Type, now)),
			Color:  colorOrange,
			Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("%s 会定时清点，够数就自动执行。目标消息和这条公告上的 %s 合起来算，每人只算一票。", em, em)},
		}
	}
	if conflict != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "⚠️ 注意",
			Value: fmt.Sprintf("这条消息上还有一个%s投票。删除投票先够数的话，会等禁言投票结束再删。", shortName(conflict))})
	}
	e.Timestamp = now.Format(time.RFC3339)
	return e
}

// liveMuteDesc 普通禁言投票票数变化时更新的公告正文。
func (r rules) liveMuteDesc(v *Vote, now time.Time) string {
	total, th := r.linearMute(v.Count, now)
	var b strings.Builder
	b.WriteString("有人发起了禁言搬屎用户投票。支持的话，给目标消息点🚫，**在这条公告下点🚫也算**。\n\n")
	fmt.Fprintf(&b, "**目标消息：** %s\n**作者：** <@%s>\n**发起人：** <@%s>\n**截止时间：** %s\n**现在的🚫：** %d\n",
		link(v.URL()), v.TargetUserID, v.InitiatorID, ts(v.EndAt), v.Count)
	fmt.Fprintf(&b, "**执行条件：** 满 %d 个🚫禁言 %d 分钟，超过 %d 个后每票加 %d 分钟", th, muteBaseMin, th, mutePerVoteMin)
	if total > 0 {
		fmt.Fprintf(&b, "\n\n**目前共禁言：** %s", formatMinutes(total))
		if v.Executed && !v.MuteEndAt.IsZero() {
			fmt.Fprintf(&b, "\n**解禁时间：** %s ✅（禁言已生效）", ts(v.MuteEndAt))
		}
	}
	return b.String()
}

// goneEmbed 删除投票的目标消息被提前删了。
func goneEmbed(v *Vote, now time.Time) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title: "📝 目标消息已经没了",
		Description: fmt.Sprintf("**删除消息**投票还没结束，目标消息已经被删了，投票随之结束。\n\n**目标消息：** %s\n**作者：** <@%s>\n**发起人：** <@%s>\n**最终⚠️：** %d（每人一票）\n**结果：** 目标已不在，投票结束\n\n💡 目标消息和公告上的 ⚠️ 合起来算，每人只算一票",
			link(v.URL()), v.TargetUserID, v.InitiatorID, v.Count),
		Color: colorGray, Timestamp: now.Format(time.RFC3339), Footer: &discordgo.MessageEmbedFooter{Text: "目标消息被删，投票结束"},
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
	desc := fmt.Sprintf("**%s**投票到时间了\n\n**目标消息：** %s\n**作者：** <@%s>\n**发起人：** <@%s>\n**最终⚠️：** %d（每人一票）\n**需要：** %d\n\n",
		shortName(v.Type), link(v.URL()), v.TargetUserID, v.InitiatorID, v.Count, threshold)
	if ok {
		desc += "✅ 票数够了，已执行"
	} else {
		desc += "❌ 票数不够，不执行"
	}
	if v.Type != typeDelete && del.Tried {
		switch {
		case del.Deleted:
			desc += "\n**目标消息：** ✅ 已删除"
			if del.Archived {
				desc += "\n**归档状态：** ✅ 已归档"
			} else {
				desc += "\n**归档状态：** ❌ 未归档"
			}
		case del.Already:
			desc += "\n**目标消息：** ✅ 早已不在"
		default:
			desc += "\n**目标消息：** ❌ 没删掉"
		}
	}
	if j != nil {
		desc += fmt.Sprintf("\n\n**📈 跳档：** 票数够多，时长翻 %d 倍\n**最终禁言：** %s\n**新的解禁时间：** %s", j.Multiplier, formatMinutes(j.Total), ts(v.MuteEndAt))
	}
	desc += "\n\n💡 目标消息和公告上的 ⚠️ 合起来算，每人只算一票"
	color := colorGray
	if ok {
		color = colorGreen
	}
	return &discordgo.MessageEmbed{Title: "⏰ 投票结束", Description: desc, Color: color, Timestamp: now.Format(time.RFC3339),
		Footer: &discordgo.MessageEmbedFooter{Text: "投票已截止"}}
}

// deletedEmbed 删除投票执行成功。
func deletedEmbed(v *Vote, archived bool, now time.Time) *discordgo.MessageEmbed {
	desc := fmt.Sprintf("⚠️ 到了 **%d** 个（每人一票），这条消息已删除：\n\n**消息链接：** %s\n**作者：** <@%s>\n**删除时间：** %s",
		v.Count, v.URL(), v.TargetUserID, ts(now))
	if archived {
		desc += "\n**归档状态：** ✅ 已归档"
	} else {
		desc += "\n**归档状态：** ❌ 未归档"
	}
	if v.AnnMessageID != "" {
		desc += "\n\n💡 目标消息和公告上的 ⚠️ 合起来算，每人只算一票"
	}
	return &discordgo.MessageEmbed{Title: "🗑️ 已删除搬屎消息", Description: desc, Color: colorRed, Timestamp: now.Format(time.RFC3339)}
}

// mutedEmbed 禁言执行（或追加）。msgStatus 是第一次禁言时删消息的结果，空就不写。
func mutedEmbed(v *Vote, msgStatus string, now time.Time) *discordgo.MessageEmbed {
	desc := fmt.Sprintf("🚫 到了 **%d** 个（每人一票），<@%s> 在这个频道被禁言：\n\n**共禁言：** %s\n**解禁时间：** %s\n**目标消息：** %s",
		v.Count, v.TargetUserID, formatMinutes(v.LastTargetTotal), ts(v.MuteEndAt), v.URL())
	if msgStatus != "" {
		desc += "\n\n**消息删除：** " + msgStatus
	}
	if v.JumpMultiplier > 1 {
		desc += fmt.Sprintf("\n\n**📈 跳档：** 截止时有 %d 票，时长翻 %d 倍", v.Count, v.JumpMultiplier)
	}
	if v.AnnMessageID != "" {
		desc += "\n\n💡 目标消息和公告上的 🚫 合起来算，每人只算一票"
	}
	title := "🔇 已禁言搬屎用户"
	if v.Type == typeSerious {
		title = "🔇 已执行严肃禁言"
	}
	return &discordgo.MessageEmbed{Title: title, Description: desc, Color: colorMuted, Timestamp: now.Format(time.RFC3339)}
}

// msgStatusText 第一次禁言时删消息的结果。
func msgStatusText(targetExisted bool, del deleteOutcome, errText string) string {
	switch {
	case !targetExisted || del.Already:
		return "✅ 已删除"
	case del.Deleted && del.Archived:
		return "✅ 已删除，✅ 已归档"
	case del.Deleted:
		return "✅ 已删除"
	case errText != "":
		return "❌ 没删掉（" + errText + "）"
	}
	return "❌ 没删掉"
}

// statusOf 追加禁言、跳档时改通知用：按记下的结果重新写「消息删除」那一行。
func statusOf(v *Vote) string {
	switch {
	case v.MsgDeleted && v.MsgArchived:
		return "✅ 已删除，✅ 已归档"
	case v.MsgDeleted:
		return "✅ 已删除"
	}
	return "❌ 没删掉"
}

func failEmbed(typ, errText string, now time.Time) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{Title: "❌ 没能执行", Description: fmt.Sprintf("%s的时候出错了：\n```%s```", shortName(typ), errText),
		Color: colorFail, Timestamp: now.Format(time.RFC3339)}
}
