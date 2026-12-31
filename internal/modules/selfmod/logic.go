package selfmod

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// 下面的门槛、时长写死在代码里，不进配置文件。

// 投票类型。值和旧版投票记录一致，为了识别旧数据保留。
const (
	typeDelete  = "delete"
	typeMute    = "mute"
	typeSerious = "serious_mute"
)

const (
	voteDuration   = 10 * time.Minute // 投票持续 10 分钟
	checkInterval  = 30 * time.Second // 每 30 秒数一次反应
	dayStartHour   = 8                // 北京时间 8 点到 23 点是白天
	dayEndHour     = 23
	baseDelete     = 5    // 白天 5 个 ⚠️ 删除
	nightDeleteMul = 0.7  // 夜晚删除门槛 = 白天 × 0.7（向下取整）
	baseMute       = 10   // 白天 10 个 🚫 开始禁言
	nightMuteMul   = 0.75 // 夜晚禁言门槛 = 白天 × 0.75（向下取整）
	muteBaseMin    = 10   // 到门槛先禁 10 分钟
	mutePerVoteMin = 3    // 之后每多 1 票加 3 分钟
	seriousMinBase = 5    // 严肃禁言门槛下限
	earlyDeleteAt  = 5    // 严肃禁言选了「提前删除」时，5 个 🚫 就先删消息
	historyWindow  = 15 * 24 * time.Hour
	maxUnmuteTries = 5
)

// seriousSteps 严肃禁言按近 15 天的次数递增的总时长（分钟）：3、6、12、24、48、72 小时。
var seriousSteps = []int{180, 360, 720, 1440, 2880, 4320}

var beijing = time.FixedZone("UTC+8", 8*3600)

// isDay 北京时间 8:00～23:00 是白天。
func isDay(t time.Time) bool {
	h := t.In(beijing).Hour()
	return h >= dayStartHour && h < dayEndHour
}

func timeMode(t time.Time) string {
	if isDay(t) {
		return "☀️ 白天模式"
	}
	return "🌙 夜晚模式"
}

// rules 一个时刻的门槛。Test 非 0 时所有门槛都换成它（只给开发服测试用）。
type rules struct {
	Test     int
	Duration time.Duration // 投票时长，0＝10 分钟
}

func (r rules) voteDuration() time.Duration {
	if r.Duration > 0 {
		return r.Duration
	}
	return voteDuration
}

// deleteThreshold 删除门槛：白天 5，夜晚 3。
func (r rules) deleteThreshold(t time.Time) int {
	if r.Test > 0 {
		return r.Test
	}
	if isDay(t) {
		return baseDelete
	}
	return int(math.Floor(baseDelete * nightDeleteMul))
}

// muteThreshold 禁言门槛：白天 10，夜晚 7。
func (r rules) muteThreshold(t time.Time) int {
	if r.Test > 0 {
		return r.Test
	}
	if isDay(t) {
		return baseMute
	}
	return int(math.Floor(baseMute * nightMuteMul))
}

// seriousBase 严肃禁言门槛：禁言门槛 × 1.5 向上取整，至少 5。白天 15，夜晚 11。
func (r rules) seriousBase(t time.Time) int {
	if r.Test > 0 {
		return r.Test
	}
	return max(int(math.Ceil(float64(r.muteThreshold(t))*1.5)), seriousMinBase)
}

func (r rules) earlyDeleteAt() int {
	if r.Test > 0 {
		return r.Test
	}
	return earlyDeleteAt
}

// linearMute 普通禁言的总时长（分钟）：到门槛 10 分钟，每多 1 票加 3 分钟。没到门槛返回 0。
func (r rules) linearMute(count int, t time.Time) (minutes, threshold int) {
	threshold = r.muteThreshold(t)
	if count < threshold {
		return 0, threshold
	}
	return muteBaseMin + (count-threshold)*mutePerVoteMin, threshold
}

// seriousTotal 严肃禁言第 level 次（从 1 起）的总时长，超过 6 次按 72 小时。
func seriousTotal(level int) int {
	level = max(level, 1)
	return seriousSteps[min(level, len(seriousSteps))-1]
}

// threshold 投票现在的执行门槛。严肃禁言用发起时冻结的门槛。
func (r rules) threshold(v *Vote, t time.Time) int {
	switch v.Type {
	case typeDelete:
		return r.deleteThreshold(t)
	case typeSerious:
		if v.SeriousBase > 0 {
			return v.SeriousBase
		}
		return r.seriousBase(t)
	default:
		return r.muteThreshold(t)
	}
}

// ---- 一次检查要做什么（纯函数，状态流转都在这里） ----

type stepKind int

// lateExecute 投票截止后多久以内，够票但还没执行的照样执行。
const lateExecute = 5 * time.Minute

const (
	stepNone        stepKind = iota // 什么都不做
	stepTargetGone                  // 删除投票的目标消息已经没了：结束
	stepExecute                     // 到门槛：执行（删除，或禁言/追加禁言）
	stepExpire                      // 到时间：结算
	stepAlreadyDone                 // 到门槛但禁言时长没变：不用动
)

// plan 是一次检查的决定。
type plan struct {
	Kind        stepKind
	EarlyDelete bool // 严肃禁言：先删消息
	// 禁言：应该的总时长、要追加的时长（分钟）
	MuteTotal int
	MuteAdd   int
	// 结算时：是否到过门槛、严肃禁言的跳档
	Reached bool
	Jump    *jump
}

type jump struct {
	Multiplier int
	Level      int
	Total      int // 新的总时长（分钟）
	Add        int // 要追加的（分钟）
}

// decide 根据投票现在的票数、目标消息还在不在、现在的时间，决定这次检查要做什么。
func (r rules) decide(v *Vote, count int, targetExists bool, now time.Time) plan {
	if v.Status != statusActive {
		return plan{Kind: stepNone}
	}
	if v.Type == typeDelete && !targetExists {
		return plan{Kind: stepTargetGone}
	}
	p := plan{}
	if v.Type == typeSerious && v.EarlyDelete && !v.EarlyDeleted && count >= r.earlyDeleteAt() {
		p.EarlyDelete = true
	}
	th := r.threshold(v, now)
	reached := count >= th
	// 最后一轮清点之后才够票的，到期这一轮补执行，下一轮再结算；停机太久的不补，结算时写明没执行。
	late := reached && !v.Executed && now.Sub(v.EndAt) <= lateExecute
	if !now.Before(v.EndAt) && !late {
		p.Kind = stepExpire
		p.Reached = reached
		if reached && v.Type == typeSerious && v.Executed {
			p.Jump = r.seriousJump(v, count)
		}
		return p
	}
	if !reached {
		p.Kind = stepNone
		return p
	}
	switch v.Type {
	case typeDelete:
		p.Kind = stepExecute
	case typeMute:
		total, _ := r.linearMute(count, now)
		add := total - v.MutedMinutes
		if add <= 0 {
			p.Kind = stepAlreadyDone
			return p
		}
		p.Kind, p.MuteTotal, p.MuteAdd = stepExecute, total, add
	case typeSerious:
		total := seriousTotal(v.InitialPrev + 1) // 投票期间不跳档，跳档在结束时算
		add := total - v.MutedMinutes
		if total <= v.LastTargetTotal || add <= 0 {
			p.Kind = stepAlreadyDone
			return p
		}
		p.Kind, p.MuteTotal, p.MuteAdd = stepExecute, total, add
	}
	return p
}

// seriousJump 严肃禁言结束时：票数是门槛的几倍就跳几档。倍数 ≤1 或新时长不比已执行的长就不跳。
func (r rules) seriousJump(v *Vote, count int) *jump {
	base := max(v.SeriousBase, seriousMinBase)
	if r.Test > 0 {
		base = max(v.SeriousBase, 1)
	}
	mult := max(1, count/base)
	if mult <= 1 {
		return nil
	}
	level := v.InitialPrev + mult
	total := seriousTotal(level)
	if total <= v.MutedMinutes {
		return nil
	}
	return &jump{Multiplier: mult, Level: level, Total: total, Add: total - v.MutedMinutes}
}

// muteEnd 解禁时间。严肃禁言在原解禁时间上累加（原来的还没到期时）；普通禁言从现在起算总时长。
func muteEnd(typ string, oldEnd, now time.Time, total, add int) time.Time {
	if typ == typeSerious && oldEnd.After(now) {
		return oldEnd.Add(time.Duration(add) * time.Minute)
	}
	return now.Add(time.Duration(total) * time.Minute)
}

// ---- 冷却、时间限制、链接 ----

// cooldownLeft 还要等几分钟（按整分钟算已经过去多久）。cooldown 为 0 或没用过返回 0。
func cooldownLeft(cooldown time.Duration, last, now time.Time) int {
	if cooldown <= 0 || last.IsZero() {
		return 0
	}
	elapsed := int(now.Sub(last) / time.Minute)
	return max(0, int(cooldown/time.Minute)-elapsed)
}

// hm 「X小时Y分钟」，冷却提示用。
func hm(minutes int) string {
	s := ""
	if h := minutes / 60; h > 0 {
		s += fmt.Sprintf("%d小时", h)
	}
	if m := minutes % 60; m > 0 {
		s += fmt.Sprintf("%d分钟", m)
	}
	return s
}

// tooOld 消息是不是超过了时间限制。返回过去了几小时（向下取整）。
func tooOld(limit time.Duration, sent, now time.Time) (bool, int) {
	if limit <= 0 {
		return false, 0
	}
	el := now.Sub(sent)
	return el > limit, int(el / time.Hour)
}

// limitText 「X天Y小时」，消息时间限制提示用。
func limitText(limit time.Duration) string {
	hours := int(limit / time.Hour)
	s := ""
	if d := hours / 24; d > 0 {
		s += fmt.Sprintf("%d天", d)
	}
	if h := hours % 24; h > 0 {
		s += fmt.Sprintf("%d小时", h)
	}
	return s
}

// formatMinutes 时长的写法：不到 1 小时写分钟，不到 1 天写小时分钟，再长写天小时。
func formatMinutes(m int) string {
	switch {
	case m < 60:
		return fmt.Sprintf("%d分钟", m)
	case m < 1440:
		if m%60 == 0 {
			return fmt.Sprintf("%d小时", m/60)
		}
		return fmt.Sprintf("%d小时%d分钟", m/60, m%60)
	default:
		if (m%1440)/60 == 0 {
			return fmt.Sprintf("%d天", m/1440)
		}
		return fmt.Sprintf("%d天%d小时", m/1440, (m%1440)/60)
	}
}

var linkRe = regexp.MustCompile(`https://(?:(?:ptb|canary)\.)?discord(?:app)?\.com/channels/(\d+)/(\d+)/(\d+)`)

// parseLink 解析消息链接。
func parseLink(s string) (guildID, channelID, messageID string, ok bool) {
	m := linkRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

func messageLink(g, c, m string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", g, c, m)
}

// parseEarlyDelete 右键弹窗里「是否提前删除消息」的自由文本。留空＝是；认不出返回 ok=false。
func parseEarlyDelete(raw string) (val, ok bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "是", "是的", "要", "y", "yes", "true", "1":
		return true, true
	case "否", "不", "不要", "n", "no", "false", "0":
		return false, true
	}
	return false, false
}

// emojisFor 投票用的表情：删除 ⚠️，禁言和严肃禁言 🚫（也认 🚯）。
func emojisFor(typ string) []string {
	if typ == typeDelete {
		return []string{"⚠️", "⚠"}
	}
	return []string{"🚫", "🚯"}
}

func voteEmoji(typ string) string { return emojisFor(typ)[0] }

func actionName(typ string) string {
	if typ == typeDelete {
		return "删除搬屎消息"
	}
	return "禁言搬屎用户"
}

func shortName(typ string) string {
	if typ == typeDelete {
		return "删除消息"
	}
	return "禁言用户"
}

// cooldownLabel 冷却提示里的功能名。
func cooldownLabel(typ string) string {
	switch typ {
	case typeDelete:
		return "删除消息"
	case typeSerious:
		return "严肃禁言"
	}
	return "禁言用户"
}

// kindFor 发起这种投票要的动作（严肃禁言用禁言的权限）。
func kindFor(typ string) string {
	if typ == typeDelete {
		return kindDelete
	}
	return kindMute
}
