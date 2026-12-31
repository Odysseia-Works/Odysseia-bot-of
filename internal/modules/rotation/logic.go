package rotation

// 这个文件里都是不碰 Discord、不碰数据库的纯逻辑（时间计算、资格判断、面板内容），方便写单元测试。

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // 服务器上可能没装时区数据，问询时间按 IANA 时区算

	"github.com/bwmarrin/discordgo"
)

// 创建配置后的默认值：每月 15 日 09:00（Asia/Shanghai）问询 48 小时、最低入服 0 天。
const (
	defaultDay      = 15
	defaultTime     = "09:00"
	defaultTimezone = "Asia/Shanghai"
	defaultHours    = 48
)

var clockRe = regexp.MustCompile(`^(?:[01]\d|2[0-3]):[0-5]\d$`)

func validClock(s string) bool { return clockRe.MatchString(s) }

func loadZone(name string) (*time.Location, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("时区为空")
	}
	return time.LoadLocation(name)
}

// nextMonthlyRun 严格晚于 after 的下一次月度执行时间。日期限制 1-28，保证每个月都有这一天。
func nextMonthlyRun(day int, clock, zone string, after time.Time) (time.Time, error) {
	if day < 1 || day > 28 {
		return time.Time{}, errors.New("每月问询日必须是 1-28")
	}
	if !validClock(clock) {
		return time.Time{}, errors.New("问询时间必须是 HH:mm 格式")
	}
	loc, err := loadZone(zone)
	if err != nil {
		return time.Time{}, errors.New("无效的 IANA 时区")
	}
	h, _ := strconv.Atoi(clock[:2])
	m, _ := strconv.Atoi(clock[3:])
	local := after.In(loc)
	c := time.Date(local.Year(), local.Month(), day, h, m, 0, 0, loc)
	if !c.After(after) {
		c = time.Date(local.Year(), local.Month()+1, day, h, m, 0, 0, loc)
	}
	return c, nil
}

// cycleKey 某个时间在配置时区里属于哪个月（每月最多一个定时场次）。
func cycleKey(t time.Time, zone string) string {
	loc, err := loadZone(zone)
	if err != nil {
		loc = time.UTC
	}
	l := t.In(loc)
	return fmt.Sprintf("%04d-%02d", l.Year(), int(l.Month()))
}

var channelMention = regexp.MustCompile(`^<#(\d{15,25})>$`)
var snowflake = regexp.MustCompile(`^\d{15,25}$`)

// parseChannelID 读「频道或子区id」：纯 ID 或 <#ID>。
func parseChannelID(raw string) string {
	s := strings.TrimSpace(raw)
	if m := channelMention.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	if snowflake.MatchString(s) {
		return s
	}
	return ""
}

// supportedDestination 能配成通知/招募频道的类型：文字/公告频道、论坛/媒体频道，公开/私密/公告子区。
func supportedDestination(t discordgo.ChannelType) bool {
	switch t {
	case discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews, discordgo.ChannelTypeGuildForum, discordgo.ChannelTypeGuildMedia,
		discordgo.ChannelTypeGuildPublicThread, discordgo.ChannelTypeGuildPrivateThread, discordgo.ChannelTypeGuildNewsThread:
		return true
	}
	return false
}

func threadOnly(t discordgo.ChannelType) bool {
	return t == discordgo.ChannelTypeGuildForum || t == discordgo.ChannelTypeGuildMedia
}

func vacancies(capacity, current int) int { return max(0, capacity-current) }

// applicant 判断申请资格要的信息（都是点按钮那一刻实时查的）。
type applicant struct {
	InGuild   bool
	IsBot     bool
	Roles     []string
	JoinedAt  time.Time
	Applied   bool // 本轮已经申请成功过
	Current   int  // 实时非 Bot 人数
	BotCanAdd bool
}

// checkApplicant 返回不能申请的原因；空＝可以。按下面的顺序检查，先不满足的先报。
func checkApplicant(c *Config, a applicant, now time.Time) string {
	if !a.InGuild {
		return "无法读取你的服务器成员信息。"
	}
	if a.IsBot {
		return "Bot 账号不能参与申请。"
	}
	if slices.Contains(a.Roles, c.RoleID) {
		return "你已经拥有该身份组。"
	}
	if a.Applied {
		return "你已经在本轮申请成功。"
	}
	if a.JoinedAt.IsZero() {
		return "无法确认你的入服时间，请联系管理员。"
	}
	need := time.Duration(c.MinTenureDays) * 24 * time.Hour
	if now.Sub(a.JoinedAt) < need {
		at := a.JoinedAt.Add(need)
		sec := at.Unix()
		if at.Nanosecond() > 0 {
			sec++
		}
		return fmt.Sprintf("入服时间尚未达到 %d 天；可在 <t:%d:f> 后申请。", c.MinTenureDays, sec)
	}
	var conflicts []string
	for _, id := range c.ConflictRoles {
		if slices.Contains(a.Roles, id) {
			conflicts = append(conflicts, "<@&"+id+">")
		}
	}
	if len(conflicts) > 0 {
		return "你持有冲突身份组：" + strings.Join(conflicts, "、") + "。"
	}
	if a.Current >= c.Capacity {
		return msgFull
	}
	if !a.BotCanAdd {
		return "机器人目前无法授予该身份组，请联系管理员检查权限和身份组顺序。"
	}
	return ""
}

const msgFull = "名额已经满了。"

// settleTally 结算的统计。
type settleTally struct{ Kept, Removed, Failed int }

func statusLabel(s string) string {
	switch s {
	case statusInquiry:
		return "问询中"
	case statusRecruiting:
		return "招募中"
	case statusClosed:
		return "已结束"
	case "cancelled":
		return "已取消"
	case statusFailed:
		return "失败"
	}
	return s
}

func channelKindLabel(kind string) string {
	if kind == kindNotify {
		return "通知频道"
	}
	return "招募频道"
}

var auditLabels = map[string]string{
	"config_created":              "创建配置",
	"config_updated":              "修改规则",
	"config_deleted":              "删除配置",
	"channel_added":               "添加频道",
	"channel_removed":             "移除频道",
	"conflict_added":              "添加冲突身份组",
	"conflict_removed":            "移除冲突身份组",
	"frog_role_set":               "设置蛙人身份组",
	"frog_role_cleared":           "清除蛙人身份组",
	"frog_cooldown_set":           "设置蛙人冷却",
	"frog_called":                 "呼唤蛙人",
	"inquiry_started":             "发起问询",
	"inquiry_failed":              "问询发布失败",
	"inquiry_settled":             "结算问询",
	"recruitment_started_manual":  "立即发起招募",
	"response_keep":               "选择继续担任",
	"response_leave":              "选择不再担任",
	"role_removed_leave":          "按选择卸任",
	"role_removed_timeout":        "超时卸任",
	"role_remove_failed":          "卸任失败",
	"application_accepted":        "申请成功",
	"role_grant_failed":           "授予失败",
	"recruitment_closed":          "结束招募",
	"membership_added_detected":   "检测到成员加入",
	"membership_removed_detected": "检测到成员离开",
}

func auditLabel(e string) string {
	if v, ok := auditLabels[e]; ok {
		return v
	}
	return e
}

// ---- 面板 ----

const (
	idPrefix = "rotation:"
	idKeep   = idPrefix + "keep:"
	idLeave  = idPrefix + "leave:"
	idApply  = idPrefix + "apply:"
)

func roundButtonID(prefix string, roundID int64) string {
	return prefix + strconv.FormatInt(roundID, 10)
}

// readRoundID 从 custom_id 里取场次编号；不是这个前缀或格式不对返回 0。
func readRoundID(customID, prefix string) int64 {
	if !strings.HasPrefix(customID, prefix) {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(customID, prefix), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// inquiryMessage 问询面板。result 不为空＝已结算（按钮变灰）。
func inquiryMessage(c *Config, r *Round, participants int, result *settleTally) *discordgo.MessageSend {
	closed := result != nil
	dl := r.InquiryDeadline.Unix()
	desc := strings.Join([]string{
		fmt.Sprintf("<@&%s> 的非 Bot 成员请在截止前确认是否继续担任。", c.RoleID),
		fmt.Sprintf("截止时间：<t:%d:f>（<t:%d:R>）", dl, dl),
		"",
		"未在截止前作答将被自动卸任；选择一经提交不可修改。",
		"多个通知频道共享同一份回答记录，只需在任意一个频道作答一次。",
	}, "\n")
	title, color := "📋 月度留任确认", 0x5865f2
	if closed {
		title, color = "📋 月度留任问询已结束", 0x99aab5
		desc = fmt.Sprintf("本轮 <@&%s> 留任问询已经结束。\n保留：**%d** 人｜卸任：**%d** 人｜处理失败：**%d** 人",
			c.RoleID, result.Kept, result.Removed, result.Failed)
	}
	content := ""
	mentions := &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}
	if !closed {
		content = "<@&" + c.RoleID + ">"
		mentions.Roles = []string{c.RoleID}
	}
	return &discordgo.MessageSend{
		Content: content,
		Embeds: []*discordgo.MessageEmbed{{
			Title: title, Color: color, Description: desc,
			Fields: []*discordgo.MessageEmbedField{{Name: "本轮问询人数", Value: strconv.Itoa(participants), Inline: true}},
			Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("轮替场次 #%d", r.ID)},
		}},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "继续担任", Emoji: &discordgo.ComponentEmoji{Name: "✅"}, Style: discordgo.SuccessButton,
				CustomID: roundButtonID(idKeep, r.ID), Disabled: closed},
			discordgo.Button{Label: "不再担任", Emoji: &discordgo.ComponentEmoji{Name: "👋"}, Style: discordgo.DangerButton,
				CustomID: roundButtonID(idLeave, r.ID), Disabled: closed},
		}}},
		AllowedMentions: mentions,
	}
}

// recruitMessage 招募面板。closedReason 不为空或名额已满＝已结束。conflictNames 用纯文本名称，不触发身份组提及。
func recruitMessage(c *Config, r *Round, current int, closedReason string, conflictNames []string) *discordgo.MessageSend {
	left := vacancies(c.Capacity, current)
	closed := closedReason != "" || left == 0
	conflict := "无"
	if len(conflictNames) > 0 {
		parts := make([]string, len(conflictNames))
		for i, n := range conflictNames {
			parts[i] = "`" + strings.ReplaceAll(n, "`", "ˋ") + "`"
		}
		conflict = strings.Join(parts, "、")
	}
	tenure := fmt.Sprintf("**%d 天**", c.MinTenureDays)
	if c.MinTenureDays == 0 {
		tenure += "（不限制）"
	}
	tail := "点击申请后会出现仅你可见的二次确认。最终确认通过的先后顺序决定名额。"
	if closed {
		why := "名额已满"
		if closedReason != "" {
			why = closedReason
		}
		tail = "本轮招募已结束：" + why + "。"
	}
	title, color := "📣 分管身份组公开招募", 0x57f287
	label, style := "申请担任", discordgo.PrimaryButton
	if closed {
		title, color = "📣 分管身份组招募已结束", 0x99aab5
		label, style = "招募已结束", discordgo.SecondaryButton
	}
	return &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{
			Title: title, Color: color,
			Description: strings.Join([]string{
				fmt.Sprintf("招募身份组：<@&%s>", c.RoleID),
				fmt.Sprintf("当前人数：**%d/%d**｜剩余名额：**%d**", current, c.Capacity, left),
				"最低入服时长：" + tenure,
				"冲突身份组：" + conflict,
				"",
				tail,
			}, "\n"),
			Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("轮替场次 #%d", r.ID)},
		}},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: label, Emoji: &discordgo.ComponentEmoji{Name: "🙋"}, Style: style,
				CustomID: roundButtonID(idApply, r.ID), Disabled: closed},
		}}},
		AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}},
	}
}

// readableDM 私信里 <@&id> <@id> <#id> 显示不出名字，换成可读的文字。names 查不到就用 ID。
func readableDM(content string, roleName, userName, channelName func(string) string) string {
	content = regexp.MustCompile(`<@&(\d+)>`).ReplaceAllStringFunc(content, func(s string) string {
		id := s[3 : len(s)-1]
		if n := roleName(id); n != "" {
			return "@" + n
		}
		return "@身份组 " + id
	})
	content = regexp.MustCompile(`<@!?(\d+)>`).ReplaceAllStringFunc(content, func(s string) string {
		id := strings.TrimPrefix(s[2:len(s)-1], "!")
		if n := userName(id); n != "" {
			return "@" + n
		}
		return "@" + id
	})
	return regexp.MustCompile(`<#(\d+)>`).ReplaceAllStringFunc(content, func(s string) string {
		id := s[2 : len(s)-1]
		if n := channelName(id); n != "" {
			return "#" + n
		}
		return "#" + id
	})
}

// frogWait 冷却还剩几秒（至少 1 秒）。
func frogWait(retryAt, now time.Time) int {
	s := int((retryAt.Sub(now) + time.Second - 1) / time.Second)
	return max(1, s)
}

// joinMentions 把 ID 列表拼成提及，空就返回 def。
func joinMentions(ids []string, prefix, def string) string {
	if len(ids) == 0 {
		return def
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = prefix + id + ">"
	}
	return strings.Join(parts, "、")
}

// addUnique / removeItem 维护频道、冲突身份组列表，返回新列表和有没有变化。
func addUnique(list []string, v string) ([]string, bool) {
	if slices.Contains(list, v) {
		return list, false
	}
	return append(slices.Clone(list), v), true
}

func removeItem(list []string, v string) ([]string, bool) {
	if !slices.Contains(list, v) {
		return list, false
	}
	out := make([]string, 0, len(list)-1)
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out, true
}

// truncateRunes 按字符截断。
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
