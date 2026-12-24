package wishboard

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 愿望类型。创作合作、其他合作不收，指到交流合作区。
const (
	kindBuild = "build"
	kindLarge = "large"
)

var kinds = []struct{ Key, Name, Desc string }{
	{kindBuild, "建设合作", "社区成员就能做的事，谁都可以认领"},
	{kindLarge, "大型工程", "只有管理组或Admin能做的事，由有权限的负责人认领，也可以不接"},
}

func kindName(k string) string {
	for _, x := range kinds {
		if x.Key == k {
			return x.Name
		}
	}
	return k
}

const (
	maxTitle = 80
	maxWant  = 800
	maxOther = 300
	maxPart  = 100
	maxNote  = 300
	maxParty = 10 // 一个愿望最多几名冒险者

	colorOpen  = 0x5865F2
	colorDoing = 0xFEE75C
	colorDone  = 0x57F287
	colorOff   = 0x99AAB5
)

// 许愿论坛的标签：四个状态 + 两个类型。
var tagNames = map[string]string{
	stOpen: "待认领", stDoing: "执行中", stDone: "已完成", stWithdrawn: "已撤下",
	kindBuild: "建设合作", kindLarge: "大型工程",
}

var tagOrder = []string{stOpen, stDoing, stDone, stWithdrawn, kindBuild, kindLarge}

var tagEmoji = map[string]string{stOpen: "✨", stDoing: "⚔️", stDone: "🎉", stWithdrawn: "🍂", kindBuild: "🧱", kindLarge: "🏗️"}

// missingTags 论坛里还缺哪些标签（按名字找）。只有管理和 bot 能贴。
func missingTags(have []discordgo.ForumTag) []discordgo.ForumTag {
	var out []discordgo.ForumTag
	for _, k := range tagOrder {
		if !slices.ContainsFunc(have, func(t discordgo.ForumTag) bool { return t.Name == tagNames[k] }) {
			out = append(out, discordgo.ForumTag{Name: tagNames[k], EmojiName: tagEmoji[k], Moderated: true})
		}
	}
	return out
}

// tagsFor 愿望帖该贴的标签：状态 + 类型。
func tagsFor(have []discordgo.ForumTag, w *wish) []string {
	var out []string
	for _, k := range []string{w.Status, w.Kind} {
		for _, t := range have {
			if t.Name == tagNames[k] {
				out = append(out, t.ID)
				break
			}
		}
	}
	return out
}

// oneLine 标题、分工这类单行文字：换行和多余空白并成一个空格。
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func body(w *wish) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**许愿人**：<@%s>　**类型**：%s\n\n**想做什么**\n%s", w.UserID, kindName(w.Kind), w.Want)
	fmt.Fprintf(&b, "\n\n**自己能做什么**\n%s\n\n**还需要谁帮忙**\n%s", w.Offer, w.Need)
	return b.String()
}

// tooLong Discord 一条消息 2000 字（表情按两个字算）。
func tooLong(s string) bool { return len(utf16.Encode([]rune(s))) > 2000 }

func statusEmbed(w *wish, party []claim) *discordgo.MessageEmbed {
	var b strings.Builder
	color := colorOff
	switch w.Status {
	case stOpen:
		color = colorOpen
		b.WriteString("愿意接这单就点「认领」，写明自己负责的部分，成为这单的冒险者。认领前帖子里只有bot和管理组能发言，其他消息会自动删除；有人认领后大家就可以在帖内讨论。")
		if w.Kind == kindLarge {
			b.WriteString("\n大型工程只能由有权限的负责人认领。**即使具备条件，管理组也可以不接**，没人认领也不会自动转交管理组。")
		}
	case stDoing:
		color = colorDoing
		b.WriteString("现在可以发言了，请在帖内讨论分工、更新进度。做完后由许愿人点「结愿」。")
	case stDone:
		color = colorDone
		b.WriteString("愿望达成！")
	case stWithdrawn:
		b.WriteString("愿望已撤下。")
	}
	if len(party) > 0 {
		b.WriteString("\n\n**冒险者**")
		if w.Status == stDone {
			b.WriteString("（完成委托）")
		}
		for _, c := range party {
			fmt.Fprintf(&b, "\n- <@%s>：%s", c.UserID, c.Part)
		}
	}
	if w.CloseNote != "" {
		b.WriteString("\n\n**留言**：" + w.CloseNote)
	}
	return &discordgo.MessageEmbed{Title: strings.TrimSpace(tagEmoji[w.Status] + " " + tagNames[w.Status]), Description: b.String(), Color: color}
}

func btn(id, label, emoji string, style discordgo.ButtonStyle) discordgo.Button {
	return discordgo.Button{CustomID: id, Label: label, Style: style, Emoji: &discordgo.ComponentEmoji{Name: emoji}}
}

func row(bs ...discordgo.MessageComponent) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: bs}
}

// postButtons 首楼的按钮。待认领：认领、修改（认领过就没有了）、管理；执行中：认领、结愿、管理；结束后没有。
func postButtons(w *wish) []discordgo.MessageComponent {
	take, manage := btn(idClaim, "认领", "⚔️", discordgo.SuccessButton), btn(idManage, "管理", "⚙️", discordgo.SecondaryButton)
	switch {
	case w.Status == stOpen && !w.EverClaimed:
		return []discordgo.MessageComponent{row(take, btn(idEdit, "修改", "✏️", discordgo.SecondaryButton), manage)}
	case w.Status == stOpen:
		return []discordgo.MessageComponent{row(take, manage)}
	case w.Status == stDoing:
		take.Style = discordgo.SecondaryButton
		return []discordgo.MessageComponent{row(take, btn(idFinish, "结愿", "🎉", discordgo.SuccessButton), manage)}
	}
	return []discordgo.MessageComponent{}
}

func panelMessage(c *config.WishBoard) *discordgo.MessageSend {
	desc := "想让社区有什么、想找人一起做什么，都可以在这里许愿。全体成员都能许愿，不用审核，也没有联署和投票。\n\n" +
		"**怎么玩**\n" +
		"- 点「许愿」填表，bot会替你发一个帖子。一愿一帖。\n" +
		"- `待认领`：等人认领，这时帖子里只有bot和管理组能发言，其他消息会自动删除。第一次有人认领前，你可以修改；没人在做时，你可以撤下。\n" +
		"- `执行中`：有人点「认领」就成为这单的**冒险者**，大家在帖内讨论分工、更新进度。冒险者做不下去可以说明情况后退出，没人继续时会退回待认领。\n" +
		"- `已完成`：许愿人点「结愿」，bot记下完成委托的冒险者，锁帖归档。\n\n" +
		fmt.Sprintf("每人同时最多占用%d个许愿名额，结愿或撤下后释放。\n", c.MaxOpenOrDefault()) +
		"只有管理组或Admin能做的事，请选「大型工程」。管理组可以不接，也不会逐帖回复。\n" +
		"许愿不等于提案。需要走提案或开工单的事，认领后仍要走相应流程。"
	if c.CoopChannel != "" {
		desc += "\n创作合作和其他合作请直接去 <#" + c.CoopChannel + ">。"
	}
	return &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{Title: "🌠 许愿区", Description: desc, Color: colorOpen}},
		Components: []discordgo.MessageComponent{row(
			btn(idNew, "许愿", "🌠", discordgo.PrimaryButton), btn(idMine, "我的愿望和委托", "📜", discordgo.SecondaryButton))},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
}

func input(id, label, desc, value string, style discordgo.TextInputStyle, required bool, limit int) discordgo.MessageComponent {
	return core.ModalLabel{Label: label, Description: desc,
		Component: core.ModalText{CustomID: id, Style: style, Value: value, Required: required, MaxLength: limit}}
}

// wishForm 许愿、修改共用的表单。w 是修改前的内容，新许愿传空的。
func wishForm(customID, title string, w *wish) *discordgo.InteractionResponseData {
	var opts []discordgo.SelectMenuOption
	for _, k := range kinds {
		opts = append(opts, discordgo.SelectMenuOption{Label: k.Name, Value: k.Key, Description: k.Desc, Default: k.Key == w.Kind})
	}
	return &discordgo.InteractionResponseData{CustomID: customID, Title: title, Components: []discordgo.MessageComponent{
		core.ModalLabel{Label: "类型", Component: core.ModalSelect{CustomID: fKind, Placeholder: "选择类型", Options: opts, Required: true}},
		input(fTitle, "标题", "", w.Title, discordgo.TextInputShort, true, maxTitle),
		input(fWant, "想做什么", "", w.Want, discordgo.TextInputParagraph, true, maxWant),
		input(fOffer, "自己能做什么", "", w.Offer, discordgo.TextInputParagraph, true, maxOther),
		input(fNeed, "还需要谁帮忙", "", w.Need, discordgo.TextInputParagraph, true, maxOther),
	}}
}

// noteForm 只有一格的表单（认领分工、退出说明、撤下、结愿、移出）。
func noteForm(customID, title, label, desc string, required bool, limit int) *discordgo.InteractionResponseData {
	return &discordgo.InteractionResponseData{CustomID: customID, Title: title, Components: []discordgo.MessageComponent{
		input(fNote, label, desc, "", discordgo.TextInputParagraph, required, limit)}}
}

func threadLink(w *wish) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s", w.GuildID, w.ThreadID)
}
