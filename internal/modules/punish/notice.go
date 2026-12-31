package punish

// 处罚执行后的三种通知：
//   - 公示频道的 embed（字段顺序兼容 TPB 的处罚公告格式）
//   - 发起操作的频道里一条简短的公开提示（不 @ 任何人）
//   - 私信本人（带处罚编号和申诉说明）

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// 公示的标题和颜色。
var (
	noticeTitles = map[string]string{
		"ban":         "⛔ 永久封禁",
		"ban_request": "⛔ 永久封禁",
		"timeout":     "🔇禁言处罚",
		"warn":        "⚠️警告处罚",
		"kick":        "👋踢出处罚",
		"untimeout":   "🔓解除禁言",
		"unban":       "🔓解除封禁",
		"revoke":      "🔓撤销处罚",
	}
	noticeColors = map[string]int{
		"ban":         0xED4245, // 红
		"ban_request": 0xED4245,
		"timeout":     0xF39C12, // 橙
		"warn":        0xF39C12,
		"kick":        0xF39C12,
		"untimeout":   0xD56CFF, // 粉紫（撤销类）
		"unban":       0xD56CFF,
		"revoke":      0xD56CFF,
	}
)

// Announcement 是一条处罚公示需要的全部信息。
type Announcement struct {
	Kind       string // timeout / warn / ban / ban_request / kick / untimeout / unban / revoke
	UserID     string
	ActorID    string
	ApproverID string
	Reason     string
	Ref        string
	Duration   time.Duration // 禁言时长、警告有效期
	// WarnDuration 禁言时同时附加的警告；0＝没有。
	WarnDuration time.Duration
	// Scope 执行成功的服务器名（处罚范围、撤销范围）。
	Scope []string
	// PunishmentID 这条处罚的编号；WarnID 附加警告的编号。
	PunishmentID, WarnID int64
	// 解除禁言、解封、撤销时：原处罚的种类和编号。
	OrigKind string
	OrigID   int64
	// Also 撤销时和原处罚一起撤的（同一次处罚的禁言和附加警告），公示里和原处罚写在一起。
	Also []OrigRef
	// AvatarURL 对象的头像，可空。
	AvatarURL string
	// ByMid 是中层在 /中层 面板里做的：「管理员」一栏写成「执行人（中层）」。
	ByMid bool
	// Image 公示和留痕卡片里带的图，可空。
	Image *core.File
	// Quiet 不公示：公示区不发，留痕区卡片上标出来。
	Quiet bool
	// 下面这些只写进处罚留痕区的留档卡片（LogEmbed），不公开。
	Detail    string // 额外说明
	ChannelID string // 在哪个频道发起
	ActionID  string // 操作编号
}

func clampText(s string, n int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "未说明"
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// OrigRef 一条原处罚：种类和编号。
type OrigRef struct {
	Kind string
	ID   int64
}

func origKindLabel(kind string) string {
	switch kind {
	case "timeout":
		return "禁言"
	case "ban":
		return "永久封禁"
	case "warn":
		return "警告处罚"
	case "kick":
		return "踢出"
	case "":
		return "未知"
	}
	return verb(kind)
}

// PublicEmbed 生成处罚公示。字段顺序（兼容 TPB 的公示格式）：
//
//	禁言：时长、成员、管理员、原因、警告时长、处罚范围
//	警告：时长、成员、管理员、原因、处罚范围
//	封禁、踢出：成员、管理员、（空）、原因、处罚范围
//	解除、撤销：成员、管理员、（空）、原因、处罚类型、原处罚ID、撤销范围
//
// 之后是我们自己的「批准人」「处罚编号」。依据不公开。
func PublicEmbed(n Announcement) *discordgo.MessageEmbed {
	title, ok := noticeTitles[n.Kind]
	if !ok {
		title = "处罚公告"
	}
	color, ok := noticeColors[n.Kind]
	if !ok {
		color = 0x5865F2
	}
	field := func(name, value string, inline bool) *discordgo.MessageEmbedField {
		return &discordgo.MessageEmbedField{Name: name, Value: value, Inline: inline}
	}
	member := field("成员", fmt.Sprintf("<@%s>（%s）", n.UserID, n.UserID), true)
	adminName := "管理员"
	switch {
	case n.ByMid:
		adminName = "执行人（中层）"
	}
	admin := field(adminName, fmt.Sprintf("<@%s>", n.ActorID), true)
	blank := field("​", "​", true)
	reason := field("原因", clampText(n.Reason, 1024), false)
	scopeText := clampText(strings.Join(n.Scope, "、"), 1024)
	if len(n.Scope) == 0 {
		scopeText = "当前服务器"
	}
	dur := "未提供"
	if n.Duration > 0 {
		dur = config.HumanDuration(n.Duration)
	}

	var f []*discordgo.MessageEmbedField
	switch n.Kind {
	case "timeout":
		warn := "无"
		if n.WarnDuration > 0 {
			warn = config.HumanDuration(n.WarnDuration)
		}
		f = append(f, field("时长", dur, true), member, admin, reason,
			field("警告时长", warn, true), field("处罚范围", scopeText, true))
	case "warn":
		f = append(f, field("时长", dur, true), member, admin, reason, field("处罚范围", scopeText, false))
	case "ban", "ban_request", "kick":
		f = append(f, member, admin, blank, reason, field("处罚范围", scopeText, false))
	case "untimeout", "unban", "revoke":
		orig := "未知（未找到原处罚记录）"
		if n.OrigID > 0 {
			orig = fmt.Sprintf("`%d`", n.OrigID)
		}
		kinds := origKindLabel(n.OrigKind)
		for _, o := range n.Also {
			kinds += " + " + origKindLabel(o.Kind)
			orig += fmt.Sprintf("、`%d`", o.ID)
		}
		f = append(f, member, admin, blank, reason,
			field("处罚类型", kinds, true), field("原处罚ID", orig, true), field("撤销范围", scopeText, true))
	default:
		f = append(f, member, admin, reason)
	}

	// 依据（工单号、消息链接）不公开：工单号本身不公开，只进确认卡、日志频道和处罚记录。
	if n.ApproverID != "" {
		f = append(f, field("批准人", fmt.Sprintf("<@%s>", n.ApproverID), true))
	}
	if n.PunishmentID > 0 {
		v := fmt.Sprintf("%d", n.PunishmentID)
		if n.WarnID > 0 {
			v += fmt.Sprintf("（附加警告 %d）", n.WarnID)
		}
		f = append(f, field("处罚编号", v, true))
	}
	e := &discordgo.MessageEmbed{Title: title, Color: color, Fields: f}
	if n.AvatarURL != "" {
		e.Thumbnail = &discordgo.MessageEmbedThumbnail{URL: n.AvatarURL}
	}
	return e
}

// LogEmbed 处罚留痕区的留档卡片（处罚的同时在留痕频道发一张，和公示一样的卡片），
// 在公示内容后面加上不公开的依据、额外说明、发起频道、操作编号。
func LogEmbed(n Announcement) *discordgo.MessageEmbed {
	e := PublicEmbed(n)
	add := func(name, value string, inline bool) {
		if strings.TrimSpace(value) != "" {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: name, Value: value, Inline: inline})
		}
	}
	if n.Quiet {
		add("公示", "🔕 不公示（公示区和发起频道都没发）", false)
	}
	add("依据（不公开）", clampIfAny(n.Ref, 1024), false)
	add("额外说明（不公开）", clampIfAny(n.Detail, 1024), false)
	if n.ChannelID != "" {
		add("发起频道", "<#"+n.ChannelID+">", true)
	}
	if n.ActionID != "" {
		add("操作编号", "`"+n.ActionID+"`", true)
	}
	if len(e.Fields) > 25 {
		e.Fields = e.Fields[:25]
	}
	return e
}

func clampIfAny(s string, n int) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return clampText(s, n)
}

// ChannelNotice 是执行成功后在发起频道发的一句话。不需要发的种类返回空串。
// warn 是禁言时附加的警告（确实加上了才传）。
func ChannelNotice(kind, uid, reason string, d, warn time.Duration) string {
	because := ""
	if r := strings.TrimSpace(reason); r != "" {
		because = "因「" + clampText(r, 200) + "」"
	}
	var s string
	switch kind {
	case "timeout":
		s = fmt.Sprintf("🔇 <@%s> %s被禁言 %s", uid, because, config.HumanDuration(d))
		if warn > 0 {
			s += "，并警告 " + config.HumanDuration(warn)
		}
	case "warn":
		s = fmt.Sprintf("⚠️ <@%s> %s被警告 %s", uid, because, config.HumanDuration(d))
	case "kick":
		s = fmt.Sprintf("👋 <@%s> %s被踢出服务器", uid, because)
	case "ban":
		s = fmt.Sprintf("⛔ <@%s> %s被永久封禁", uid, because)
	default:
		return ""
	}
	return s + "。"
}

// DMText 私信本人的文案，guild 是服务器名。不需要私信的种类返回空串。
func DMText(kind, guild, reason string, d, warn time.Duration, pid, warnID int64) string {
	r := clampText(reason, 300)
	var title, body string
	switch kind {
	case "timeout":
		title = "🔇 禁言处罚"
		body = fmt.Sprintf("您在 **%s** 因 **%s** 被禁言 %s", guild, r, config.HumanDuration(d))
		if warn > 0 {
			body += "，并被警告 " + config.HumanDuration(warn)
		}
		body += "。"
	case "warn":
		title = "⚠️ 警告处罚"
		body = fmt.Sprintf("您在 **%s** 因 **%s** 被警告 %s。", guild, r, config.HumanDuration(d))
	case "kick":
		title = "👋 移出服务器"
		body = fmt.Sprintf("您因 **%s** 被踢出 **%s**。", r, guild)
	case "ban", "ban_request":
		title = "⛔ 永久封禁"
		body = fmt.Sprintf("您因 **%s** 被 **%s** 永久封禁。", r, guild)
	case "untimeout":
		title = "🔓 解除禁言"
		body = fmt.Sprintf("您在 **%s** 的禁言已解除。", guild)
	case "unban":
		title = "🔓 解除封禁"
		body = fmt.Sprintf("您在 **%s** 的封禁已解除。", guild)
	default:
		return ""
	}
	msg := "**" + title + "**\n" + body
	if pid > 0 {
		msg += fmt.Sprintf("\n处罚编号：%d", pid)
		if warnID > 0 {
			msg += fmt.Sprintf("（附加警告 %d）", warnID)
		}
		msg += "。如有异议，可以带上编号通过工单联系管理组申诉。"
	} else if kind == "kick" || kind == "ban" || kind == "ban_request" {
		msg += "\n如有异议，请联系管理组成员。"
	}
	return msg
}

// guildDisplayName 优先用 Discord 上的服务器名，取不到用配置里的 key。
func guildDisplayName(rt *core.Runtime, gid string) string {
	if rt.S != nil && rt.S.State != nil {
		if g, err := rt.S.State.Guild(gid); err == nil && g != nil && g.Name != "" {
			return g.Name
		}
	}
	return guildName(rt, gid)
}

func guildNames(rt *core.Runtime, gids []string) []string {
	out := make([]string, 0, len(gids))
	for _, g := range gids {
		out = append(out, guildDisplayName(rt, g))
	}
	return out
}

func avatarURL(rt *core.Runtime, uid string) string {
	if u, err := rt.S.User(uid); err == nil && u != nil {
		return u.AvatarURL("256")
	}
	return ""
}

// announce 发到每个相关服务器的公示频道。
func announce(rt *core.Runtime, a *core.Action, n Announcement) {
	n.AvatarURL = avatarURL(rt, n.UserID)
	// 调用方先写进 Detail 的提示（比如踢出并删消息的解封没成功）放在前面，后面接操作人填的额外说明
	n.Detail = strings.TrimSpace(n.Detail + "\n" + a.Extra["detail"])
	n.ChannelID, n.ActionID = a.ChannelID, a.ID
	e := PublicEmbed(n)
	var comps []discordgo.MessageComponent
	if n.PunishmentID > 0 {
		// 留痕区的记录带「改理由」「撤销」（禁言、警告还有「改时长」；禁言、封禁还有「提前解除」「解封」；禁言带了附加警告的还有「一起撤销禁言和警告」），一直能点
		comps = recordButtons(n.PunishmentID, n.Kind, true, n.Duration > 0, n.WarnID > 0 && n.Kind == "timeout" && a.Extra[extraAff] == "")
	}
	ctx := context.Background()
	for _, gid := range guildsFor(rt, a) {
		var pub *discordgo.Message
		if !n.Quiet {
			pub = rt.AnnounceMsgFile(gid, "announce", e, nil, n.Image)
		}
		log := rt.AnnounceMsgFile(gid, "log", LogEmbed(n), comps, n.Image) // 处罚留痕区（没配的服务器跳过）
		// 记下消息，改理由时原地改（附加警告和主处罚是同一条公示）
		for _, pid := range []int64{n.PunishmentID, n.WarnID} {
			if pid <= 0 {
				continue
			}
			for kind, m := range map[string]*discordgo.Message{"announce": pub, "log": log} {
				if m != nil {
					_ = rt.Store.AddPunishmentMessage(ctx, store.PunishmentMessage{PunishmentID: pid, Kind: kind, ChannelID: m.ChannelID, MessageID: m.ID})
				}
			}
		}
	}
}

// postChannelNotice 在发起操作的频道发一句公开提示。发起频道本身就是公示频道时不重复发。
func postChannelNotice(rt *core.Runtime, a *core.Action, uid string, warn time.Duration) {
	if !rt.Cfg.Punish.ChannelNoticeOn() || a.ChannelID == "" {
		return
	}
	text := ChannelNotice(a.Kind, uid, a.Reason, a.Duration, warn)
	if text == "" {
		return
	}
	if g := rt.Cfg.Guild(a.GuildID); g != nil && g.Channels["announce"] == a.ChannelID {
		return
	}
	if _, err := rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{
		Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}); err != nil {
		rt.Log.Warn("发频道处罚提示失败", "channel", a.ChannelID, "err", err)
	}
}

func notifyTarget(rt *core.Runtime, a *core.Action, uid string, warn time.Duration, pid, warnID int64) {
	if msg := DMText(a.Kind, guildDisplayName(rt, a.GuildID), a.Reason, a.Duration, warn, pid, warnID); msg != "" {
		if no, err := strconv.Atoi(a.Extra[extraAff]); err == nil && no > 0 {
			msg += affDMNote(rt.Cfg.Aff, no)
		}
		rt.DM(uid, msg)
	}
}

// keepAttachedImages 原地改公示卡片前调用：卡片大图如果是这条消息自己的附件，把地址换回 attachment://文件名。
// 不换的话，改完以后 Discord 会把那个附件当成普通附件在卡片外面再显示一遍。
func keepAttachedImages(m *discordgo.Message) {
	for _, e := range m.Embeds {
		if e == nil || e.Image == nil {
			continue
		}
		u, err := url.Parse(e.Image.URL)
		if err != nil {
			continue
		}
		for _, att := range m.Attachments {
			if att != nil && att.Filename != "" && path.Base(u.Path) == att.Filename {
				e.Image = &discordgo.MessageEmbedImage{URL: "attachment://" + att.Filename}
				break
			}
		}
	}
}
