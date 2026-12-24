package core

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// Announce 发到某个服务器配置里的某个频道（announce 处罚公示 / appoint 任命公示）。
func (rt *Runtime) Announce(guildID, channelKey string, e *discordgo.MessageEmbed) {
	g := rt.Cfg.Guild(guildID)
	if g == nil || g.Channels[channelKey] == "" {
		return
	}
	if e.Timestamp == "" {
		e.Timestamp = time.Now().Format(time.RFC3339)
	}
	if _, err := rt.S.ChannelMessageSendComplex(g.Channels[channelKey], &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{e}, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}); err != nil {
		rt.Log.Warn("公示发送失败", "channel", channelKey, "err", err)
	}
}

// AnnounceMsg 同 Announce，可以带按钮，返回发出去的消息（没配频道或发送失败返回 nil）。
func (rt *Runtime) AnnounceMsg(guildID, channelKey string, e *discordgo.MessageEmbed, comps []discordgo.MessageComponent) *discordgo.Message {
	g := rt.Cfg.Guild(guildID)
	if g == nil || g.Channels[channelKey] == "" {
		return nil
	}
	if e.Timestamp == "" {
		e.Timestamp = time.Now().Format(time.RFC3339)
	}
	m, err := rt.S.ChannelMessageSendComplex(g.Channels[channelKey], &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{e}, Components: comps, AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	if err != nil {
		rt.Log.Warn("公示发送失败", "channel", channelKey, "err", err)
		return nil
	}
	return m
}

// File 随公示一起发的一张图。
type File struct {
	Name string // 文件名（只用英文、数字和扩展名）
	Data []byte
}

// AnnounceMsgFile 同 AnnounceMsg，多带一张图：图当附件传上去，放在卡片的大图位置。img 为 nil 时和 AnnounceMsg 一样。
func (rt *Runtime) AnnounceMsgFile(guildID, channelKey string, e *discordgo.MessageEmbed, comps []discordgo.MessageComponent, img *File) *discordgo.Message {
	if img == nil || len(img.Data) == 0 || img.Name == "" {
		return rt.AnnounceMsg(guildID, channelKey, e, comps)
	}
	g := rt.Cfg.Guild(guildID)
	if g == nil || g.Channels[channelKey] == "" {
		return nil
	}
	withImg := *e
	withImg.Image = &discordgo.MessageEmbedImage{URL: "attachment://" + img.Name}
	if withImg.Timestamp == "" {
		withImg.Timestamp = time.Now().Format(time.RFC3339)
	}
	m, err := rt.S.ChannelMessageSendComplex(g.Channels[channelKey], &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{&withImg}, Components: comps, AllowedMentions: &discordgo.MessageAllowedMentions{},
		Files: []*discordgo.File{{Name: img.Name, Reader: bytes.NewReader(img.Data)}},
	})
	if err != nil {
		// 图发不上去（比如频道不让 bot 传附件）不能让公示丢了：不带图再发一次
		rt.Log.Warn("带图的公示发送失败，改成不带图再发", "channel", channelKey, "err", err)
		return rt.AnnounceMsg(guildID, channelKey, e, comps)
	}
	return m
}

// AnnounceTo 发公示到指定频道（不按服务器配置的频道键）。
func (rt *Runtime) AnnounceTo(channelID string, e *discordgo.MessageEmbed) {
	if channelID == "" {
		return
	}
	if e.Timestamp == "" {
		e.Timestamp = time.Now().Format(time.RFC3339)
	}
	if _, err := rt.S.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{e}, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}); err != nil {
		rt.Log.Warn("公示发送失败", "channel", channelID, "err", err)
	}
}

// DM 私信一个人，失败（关了私信）就算了。
func (rt *Runtime) DM(userID, text string) {
	ch, err := rt.S.UserChannelCreate(userID)
	if err != nil {
		return
	}
	_, _ = rt.S.ChannelMessageSend(ch.ID, text)
}

func (rt *Runtime) auditLine(a *Action) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**%s** · 发起 <@%s>", config.ActionLabel(a.Kind), a.ActorID)
	if len(a.Targets) > 0 {
		b.WriteString(" · 对象 ")
		for i, t := range a.Targets {
			if i > 0 {
				b.WriteString(" ")
			}
			if i >= 10 {
				fmt.Fprintf(&b, "等 %d 人", len(a.Targets))
				break
			}
			fmt.Fprintf(&b, "<@%s>", t)
		}
	}
	if a.RoleID != "" {
		fmt.Fprintf(&b, " · 身份组 <@&%s>", a.RoleID)
	}
	if a.Duration > 0 {
		fmt.Fprintf(&b, " · %s", config.HumanDuration(a.Duration))
	}
	if a.Reason != "" {
		fmt.Fprintf(&b, " · 理由：%s", a.Reason)
	}
	if a.Ref != "" {
		fmt.Fprintf(&b, " · 依据：%s", a.Ref)
	}
	if d := a.Extra["detail"]; d != "" {
		fmt.Fprintf(&b, " · 说明：%s", d)
	}
	fmt.Fprintf(&b, " · <#%s> · 编号 `%s`", a.ChannelID, a.ID)
	return b.String()
}

// 日志频道键。处罚留痕区（log）只放处罚：处罚留档卡片，加上没有卡片的处罚的成功记录（PunishTextKinds）；
// 其余 bot 日志（审批结果、被拒绝、执行失败、面板发布、身份组申请、自动任务等）一律发 BOT监控室（bot_monitor）。
// 没配 bot_monitor 的服务器退回 log。
const (
	LogKey     = "log"
	MonitorKey = "bot_monitor"
)

func (rt *Runtime) audit(guildID, text string) { rt.auditIn(guildID, MonitorKey, text) }

// auditIn 往服务器配置里的某个频道键写一行日志；这个键没配就退回操作日志频道 log。
func (rt *Runtime) auditIn(guildID, key, text string) {
	g := rt.Cfg.Guild(guildID)
	if g == nil {
		return
	}
	ch := g.Channels[key]
	if ch == "" {
		ch = g.Channels["log"]
	}
	if ch == "" {
		return
	}
	if len(text) > 1900 {
		text = text[:1900] + "…"
	}
	_, _ = rt.S.ChannelMessageSendComplex(ch, &discordgo.MessageSend{Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{}})
}

// LogChannelOf 动作种类 → 日志频道键，单独指定某个动作的文字记录发到哪里。没登记的按下面的规则：
// 执行成功且是 PunishTextKinds 里的处罚 → log（处罚留痕区）；其余 → bot_monitor（BOT监控室）。
// 模块在 init 里登记。
var LogChannelOf = map[string]string{}

// PunishTextKinds 没有留档卡片、成功时靠一行文字留档的处罚（批量永封、aff 补录、四字恢复）。
// 这些执行成功的记录留在处罚留痕区；被拒绝、执行失败照样去 BOT监控室。模块在 init 里登记。
var PunishTextKinds = map[string]bool{}

// actionLogKey 某个动作的文字记录发到哪个频道键；ok＝执行成功。
func actionLogKey(kind string, ok bool) string {
	if key := LogChannelOf[kind]; key != "" {
		return key
	}
	if ok && PunishTextKinds[kind] {
		return LogKey
	}
	return MonitorKey
}

func (rt *Runtime) auditAction(a *Action, text string, ok bool) {
	rt.auditIn(a.GuildID, actionLogKey(a.Kind, ok), text)
}

// CardKinds 执行成功后模块自己会往处罚留痕区发留档卡片的动作，成功时不再另发一行文字记录。
// 被拒绝、执行失败照样发文字（发到 BOT监控室）。模块在 init 里登记。
var CardKinds = map[string]bool{}

func (rt *Runtime) AuditDenied(a *Action, reason string) {
	// 同一个人同一种操作反复被拒，5 分钟只发一条（谁都能反复点，不合并会把监控室刷屏）
	text := "🚫 拒绝 " + rt.auditLine(a) + "\n原因：" + reason
	if rt.denied != nil {
		emit, skipped := rt.denied.pass(a.GuildID + ":" + a.ActorID + ":" + a.Kind)
		if !emit {
			return
		}
		if skipped > 0 {
			text += fmt.Sprintf("\n（这之前同样的操作还被拒了 %d 次，没逐条发）", skipped)
		}
	}
	rt.auditAction(a, text, false)
}

func (rt *Runtime) AuditResult(a *Action, approver, result string) {
	s := rt.auditLine(a)
	if approver != "" {
		s += fmt.Sprintf(" · 批准 <@%s>", approver)
	}
	rt.auditAction(a, s+"\n"+result, strings.HasPrefix(result, "✅"))
}

// Audit 写一条不属于具体操作的日志（自动任务等）。
func (rt *Runtime) Audit(guildID, text string) { rt.audit(guildID, text) }

// AuditIn 同 Audit，但写到指定频道键（没配就退回 log）。
func (rt *Runtime) AuditIn(guildID, key, text string) { rt.auditIn(guildID, key, text) }
