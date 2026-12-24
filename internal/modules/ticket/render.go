package ticket

// 模板和宏：工单头部消息、header_blocks、建单通知。都是纯函数。
//
// 宏只展开一遍：表单里填的内容（用户输入）即使写了 {type_label} 也不会再被展开。
// 提及只放行配置文字里写的身份组、用户和投诉人本人：表单内容里的 <@&身份组>、@everyone 不会触发提醒。

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

const (
	ticketPrefix = "工单"
	msgLimit     = 2000
)

var (
	macroPattern = regexp.MustCompile(`\{([^{}]+)\}`)
	userMention  = regexp.MustCompile(`<@!?(\d{15,22})>`)
	roleMention  = regexp.MustCompile(`<@&(\d{15,22})>`)
)

// ticketName 「工单-12」。
func ticketName(n int) string { return fmt.Sprintf("%s-%d", ticketPrefix, n) }

// parseTicketName 从频道名读出编号。
func parseTicketName(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, ticketPrefix+"-")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	return n, err == nil && n >= 0
}

// expand 把模板里的 {名字} 换掉，只走一遍。lookup 不认识的原样留着。
func expand(tpl string, lookup func(key string) (string, bool)) string {
	return macroPattern.ReplaceAllStringFunc(tpl, func(m string) string {
		if v, ok := lookup(m[1 : len(m)-1]); ok {
			return v
		}
		return m
	})
}

// groupMention {@组id} → 这个组所有身份组的提及，空格隔开。没有这个组＝空。
func groupMention(cfg *config.Ticket, key string) (string, bool) {
	id, ok := strings.CutPrefix(key, "@")
	if !ok {
		return "", false
	}
	g := cfg.Group(id)
	if g == nil {
		return "", true
	}
	parts := make([]string, 0, len(g.RoleIDs))
	for _, r := range g.RoleIDs {
		parts = append(parts, "<@&"+r+">")
	}
	return strings.Join(parts, " "), true
}

// formSection 表单内容，一项一行；没填的不写。
func formSection(cfg *config.Ticket, tp *config.TicketType, form map[string]string, en bool) string {
	var lines []string
	format := cfg.Templates.FieldFormat(en)
	for _, f := range tp.FormFields {
		v := form[f.Key]
		if v == "" {
			continue
		}
		lines = append(lines, expand(format, func(k string) (string, bool) {
			switch k {
			case "label":
				return f.LocLabel(en), true
			case "value":
				return v, true
			}
			return "", false
		}))
	}
	return strings.Join(lines, "\n")
}

// renderBlocks header_blocks 每行展开后拼起来。不认识的宏换成空（和原来一样）。
func renderBlocks(cfg *config.Ticket, tp *config.TicketType, number int, en bool) string {
	var lines []string
	for _, b := range tp.LocHeaderBlocks(en) {
		lines = append(lines, expand(b, func(k string) (string, bool) {
			if v, ok := groupMention(cfg, k); ok {
				return v, true
			}
			switch k {
			case "type_label":
				return tp.LocLabel(en), true
			case "type_emoji":
				return tp.Emoji, true
			case "ticket_number":
				return strconv.Itoa(number), true
			}
			return "", true
		}))
	}
	return strings.Join(lines, "\n")
}

type headerInput struct {
	Cfg         *config.Ticket
	Type        *config.TicketType
	Complainant string
	Form        map[string]string
	Number      int
	Unix        int64
	En          bool
}

// renderHeader 工单频道的第一条消息，以及这条消息允许触发的提及。
func renderHeader(in headerInput) (string, *discordgo.MessageAllowedMentions) {
	render := func(form string) string {
		return expand(in.Cfg.Templates.Header(in.En), func(k string) (string, bool) {
			switch k {
			case "complainant_mention":
				return "<@" + in.Complainant + ">", true
			case "type_label":
				return in.Type.LocLabel(in.En), true
			case "type_emoji":
				return in.Type.Emoji, true
			case "timestamp":
				return fmt.Sprintf("<t:%d:f>", in.Unix), true
			case "ticket_number":
				return strconv.Itoa(in.Number), true
			case "form_section":
				return form, true
			case "custom_section":
				return renderBlocks(in.Cfg, in.Type, in.Number, in.En), true
			}
			return "", false
		})
	}
	text := strings.TrimSpace(render(formSection(in.Cfg, in.Type, in.Form, in.En)))
	// 只看配置文字（表单内容留空）里出现的提及
	return text, mentionsIn(render(""), in.Complainant)
}

// renderNotify 建单通知的文字和允许的提及。
func renderNotify(cfg *config.Ticket, tp *config.TicketType, number int, complainant, channelID string, en bool) (string, *discordgo.MessageAllowedMentions) {
	text := expand(tp.NotifyMessage, func(k string) (string, bool) {
		if v, ok := groupMention(cfg, k); ok {
			return v, true
		}
		switch k {
		case "type_label":
			return tp.LocLabel(en), true
		case "type_emoji":
			return tp.Emoji, true
		case "ticket_number":
			return strconv.Itoa(number), true
		case "complainant":
			return "<@" + complainant + ">", true
		case "channel":
			return "<#" + channelID + ">", true
		}
		return "", true
	})
	return text, mentionsIn(text)
}

// mentionsIn 只放行 trusted 这段文字里写明的用户、身份组（再加 extraUsers）。@everyone、@here 一律不放行。
func mentionsIn(trusted string, extraUsers ...string) *discordgo.MessageAllowedMentions {
	am := &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}
	for _, u := range extraUsers {
		if u != "" && !slices.Contains(am.Users, u) {
			am.Users = append(am.Users, u)
		}
	}
	for _, m := range userMention.FindAllStringSubmatch(trusted, -1) {
		if !slices.Contains(am.Users, m[1]) && len(am.Users) < 100 {
			am.Users = append(am.Users, m[1])
		}
	}
	for _, m := range roleMention.FindAllStringSubmatch(trusted, -1) {
		if !slices.Contains(am.Roles, m[1]) && len(am.Roles) < 100 {
			am.Roles = append(am.Roles, m[1])
		}
	}
	return am
}

// noMentions 什么提及都不触发。
func noMentions() *discordgo.MessageAllowedMentions {
	return &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}
}

// u16 一段文字按 Discord 的算法（UTF-16）有多长。
func u16(r []rune) int {
	n := 0
	for _, c := range r {
		n++
		if c > 0xFFFF {
			n++
		}
	}
	return n
}

// splitMessage 把长文字按行拆成几条，每条不超过 limit（按 UTF-16 算，和 Discord 一样）。一行就超了的硬切。
func splitMessage(text string, limit int) []string {
	if limit <= 0 {
		limit = msgLimit
	}
	var out []string
	var cur []rune
	flush := func() {
		if s := strings.TrimRight(string(cur), "\n"); strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
		cur = cur[:0]
	}
	for _, line := range strings.SplitAfter(text, "\n") {
		r := []rune(line)
		for u16(r) > limit {
			flush()
			n := min(len(r), limit/2)
			out = append(out, string(r[:n]))
			r = r[n:]
		}
		if u16(cur)+u16(r) > limit {
			flush()
		}
		cur = append(cur, r...)
	}
	flush()
	return out
}

// cut 截到 n 个字。
func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}

// slicesSort 排序（小工具）。
func slicesSort(s []string) { slices.Sort(s) }
