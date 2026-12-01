package roles

// 统一的领取条件：每个组从同一套条件里挑着用（写在领取规则里）。evaluate 是纯函数，
// 输入「这个人现在的情况」（facts），输出逐条的 ✅ / ❌ 和差距，面板上的条件清单、提交前的检查都用它。

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/worksource"
)

// facts 判断条件要用的、这个人现在的情况。由 gatherFacts 实时查好。
type facts struct {
	Now           time.Time
	UserID        string
	Roles         []string  // 现在的身份组（来自这次交互，实时的）
	JoinedAt      time.Time // 入服时间，查不到是零值
	Activity      store.Activity
	ActiveDays    int
	LastPunish    time.Time // 最近 no_punish_days 天里最近一次禁言/警告，没有是零值
	Holders       int
	Pending       int       // 这个组的待审核数
	CooldownUntil time.Time // 被拒后的冷却期，没有是零值
	Exclusive     []string  // offices.exclusive 里和这个组不能兼任、他已经有的组
	OfficePrereq  []string  // offices.prerequisites 要求、他一个都没有时的前置组
	Work          *worksource.Work
	WorkDeny      string // 提交了作品但没通过时的原因
}

// cond 是一条条件的判断结果。
type cond struct {
	Key     string
	Label   string // 条件本身，如「入服满 30 天」
	OK      bool
	Later   bool   // 提交时才能判断（作品条件）：清单上显示 📝
	Detail  string // 现状或差距，如「已 45 天」「还差 3 天」
	Blocker bool   // 不满足时连提交按钮都不给（暂停招募等）
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// roleList 把身份组列成「A 或 B」。
func roleList(ids []string, name func(string) string, sep string) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		if n := name(id); n != "" {
			parts[i] = "**" + n + "**"
		} else {
			parts[i] = "<@&" + id + ">"
		}
	}
	return strings.Join(parts, sep)
}

// accountCreated 用户 ID（雪花）里的注册时间。
func accountCreated(userID string) time.Time {
	t, err := discordgo.SnowflakeTimestamp(userID)
	if err != nil {
		return time.Time{}
	}
	return t
}

// evaluate 逐条判断。rule 为 nil 返回空。name 把身份组 ID 换成名字（查不到返回空串）。
func evaluate(roleID string, rule *config.RoleApply, f facts, name func(string) string) []cond {
	if rule == nil {
		return nil
	}
	var out []cond
	add := func(c cond) { out = append(out, c) }

	if rule.Paused {
		add(cond{Key: "paused", Label: "暂停招募", Detail: "这个身份组现在暂停招募，不能申请", Blocker: true})
	}
	has := func(ids []string) []string {
		var got []string
		for _, id := range ids {
			if slices.Contains(f.Roles, id) {
				got = append(got, id)
			}
		}
		return got
	}
	if len(rule.Prerequisite) > 0 {
		ok := len(has(rule.Prerequisite)) > 0
		add(cond{Key: "prerequisite", Label: "需要拥有 " + roleList(rule.Prerequisite, name, " 或 ") + " 身份组", OK: ok, Detail: map[bool]string{true: "已拥有", false: "还没有"}[ok]})
	}
	if len(f.OfficePrereq) > 0 {
		add(cond{Key: "office_prerequisite", Label: "需要拥有 " + roleList(f.OfficePrereq, name, " 或 ") + " 身份组（任职规则）", Detail: "还没有"})
	}
	if len(rule.Forbid) > 0 {
		got := has(rule.Forbid)
		c := cond{Key: "forbid", Label: "不能拥有 " + roleList(rule.Forbid, name, "、"), OK: len(got) == 0, Detail: "没有"}
		if !c.OK {
			c.Detail = "你有 " + roleList(got, name, "、")
		}
		add(c)
	}
	if len(f.Exclusive) > 0 {
		add(cond{Key: "exclusive", Label: "不能兼任", Detail: "你已担任 " + roleList(f.Exclusive, name, "、") + "，要先卸任才能申请"})
	}
	if n := rule.JoinDays; n > 0 {
		c := cond{Key: "join_days", Label: fmt.Sprintf("入服满 %d 天", n)}
		switch {
		case f.JoinedAt.IsZero():
			c.Detail = "查不到你的入服时间"
		case f.Now.Sub(f.JoinedAt) >= days(n):
			c.OK, c.Detail = true, fmt.Sprintf("已 %d 天", int(f.Now.Sub(f.JoinedAt)/days(1)))
		default:
			c.Detail = "还差 " + remainText(days(n)-f.Now.Sub(f.JoinedAt))
		}
		add(c)
	}
	if n := rule.AccountDays; n > 0 {
		c := cond{Key: "account_days", Label: fmt.Sprintf("Discord 账号注册满 %d 天", n)}
		created := accountCreated(f.UserID)
		switch {
		case created.IsZero():
			c.Detail = "算不出注册时间"
		case f.Now.Sub(created) >= days(n):
			c.OK, c.Detail = true, fmt.Sprintf("已 %d 天", int(f.Now.Sub(created)/days(1)))
		default:
			c.Detail = "还差 " + remainText(days(n)-f.Now.Sub(created))
		}
		add(c)
	}
	if n := rule.NoPunishDays; n > 0 {
		c := cond{Key: "no_punish_days", Label: fmt.Sprintf("最近 %d 天没有被禁言或警告", n), OK: true, Detail: "没有"}
		if !f.LastPunish.IsZero() && f.Now.Sub(f.LastPunish) < days(n) {
			c.OK = false
			c.Detail = fmt.Sprintf("<t:%d:D> 有一次，还差 %s", f.LastPunish.Unix(), remainText(days(n)-f.Now.Sub(f.LastPunish)))
		}
		add(c)
	}
	if a := rule.Activity; a != nil {
		where := channelList(a.Channels)
		num := func(key, what string, have, need int) {
			if need <= 0 {
				return
			}
			c := cond{Key: key, Label: fmt.Sprintf("在 %s %s达到 **%d**", where, what, need), OK: have >= need, Detail: fmt.Sprintf("当前 %d", have)}
			if !c.OK {
				c.Detail += fmt.Sprintf("，还差 %d", need-have)
			}
			add(c)
		}
		num("messages", "发言数", f.Activity.Messages, a.Messages)
		num("mentioned", "被提及数", f.Activity.Mentioned, a.Mentioned)
		num("mentioning", "主动提及数", f.Activity.Mentioning, a.Mentioning)
		if a.ActiveDays > 0 {
			c := cond{Key: "active_days", Label: fmt.Sprintf("在 %s 每日发言 **%d** 条以上的天数达到 **%d** 天", where, a.DailyMessages, a.ActiveDays),
				OK: f.ActiveDays >= a.ActiveDays, Detail: fmt.Sprintf("当前 %d 天", f.ActiveDays)}
			if !c.OK {
				c.Detail += fmt.Sprintf("，还差 %d 天", a.ActiveDays-f.ActiveDays)
			}
			add(c)
		}
	}
	if rule.MaxMembers > 0 {
		v := vacancy(rule.MaxMembers, f.Holders, f.Pending)
		add(cond{Key: "max_members", Label: fmt.Sprintf("名额 %d 人", rule.MaxMembers), OK: v > 0,
			Detail: fmt.Sprintf("现任 %d，待审核 %d，空缺 %d", f.Holders, f.Pending, v)})
	}
	if !f.CooldownUntil.IsZero() && f.CooldownUntil.After(f.Now) {
		add(cond{Key: "cooldown", Label: "不在被拒后的冷却期", Detail: "还有 " + remainText(f.CooldownUntil.Sub(f.Now)) + " 结束"})
	}
	if c := rule.Creator; c != nil {
		x := cond{Key: "creator", Label: fmt.Sprintf("提交一个自己发布满 %s、首楼有 **%d** 个不重复反应的作品", config.HumanDuration(c.MinPostAge.D()), c.Reactions)}
		switch {
		case f.WorkDeny != "":
			x.Detail = firstLine(f.WorkDeny)
		case f.Work != nil:
			x.OK, x.Detail = true, fmt.Sprintf("%d/%d 个反应", f.Work.Reactions, f.Work.Required)
		default:
			x.Later, x.Detail = true, "提交申请时填作品链接"
		}
		add(x)
	}
	return out
}

// passed 全部满足（Later 的算待定，不挡提交按钮）。
func passed(list []cond) bool {
	for _, c := range list {
		if !c.OK && !c.Later {
			return false
		}
	}
	return true
}

// failures 不满足的条件，写成给申请人看的一句句话。
func failures(list []cond) []string {
	var out []string
	for _, c := range list {
		if c.OK || c.Later {
			continue
		}
		s := c.Label
		if c.Detail != "" {
			s += "（" + c.Detail + "）"
		}
		out = append(out, s)
	}
	return out
}

// renderChecklist 条件清单：每条一行 ✅ / ❌ / 📝。
func renderChecklist(list []cond) string {
	if len(list) == 0 {
		return "没有额外条件。"
	}
	var b strings.Builder
	for i, c := range list {
		if i > 0 {
			b.WriteString("\n")
		}
		mark := "❌"
		switch {
		case c.OK:
			mark = "✅"
		case c.Later:
			mark = "📝"
		}
		b.WriteString(mark + " " + c.Label)
		if c.Detail != "" {
			b.WriteString(" — " + c.Detail)
		}
	}
	return b.String()
}

// shownChannel 给成员看的频道列表里要不要列这个频道；nil 表示都列（单元测试）。
// 启动时设成「bot 看得到、且属于配置里的服务器」，开发服的测试频道之类不出现在成员面前。
var shownChannel func(id string) bool

// channelList 给成员看的统计频道列表（去掉别的服务器的频道；全去掉了就照原样列）。
func channelList(ids []string) string {
	if shownChannel != nil {
		var keep []string
		for _, id := range ids {
			if shownChannel(id) {
				keep = append(keep, id)
			}
		}
		if len(keep) > 0 {
			ids = keep
		}
	}
	return channelListAll(ids)
}

// channelListAll 全部列出（管理编辑规则时看）。
func channelListAll(ids []string) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = "<#" + id + ">"
	}
	if len(parts) > 1 {
		return strings.Join(parts, "+") + "（合计）"
	}
	return strings.Join(parts, "")
}

func firstLine(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "❌"))
	if i := strings.Index(s, "\n"); i >= 0 {
		s = s[:i]
	}
	return truncate(strings.Trim(s, "* "), 200)
}

// ruleSummary 面板和下拉里的条件摘要（不含个人情况）。
func ruleSummary(rule *config.RoleApply, name func(string) string) string {
	if rule == nil {
		return "直接领取"
	}
	var parts []string
	if rule.Approval == config.ApplyVote {
		parts = append(parts, fmt.Sprintf("投票审核 %d 支持/%d 反对", rule.ApproveVotes, rule.RejectVotes))
	} else {
		parts = append(parts, "条件够了直接发")
	}
	if len(rule.Prerequisite) > 0 {
		parts = append(parts, "前置 "+roleList(rule.Prerequisite, name, "/"))
	}
	if len(rule.Forbid) > 0 {
		parts = append(parts, "不能有 "+roleList(rule.Forbid, name, "/"))
	}
	if rule.JoinDays > 0 {
		parts = append(parts, fmt.Sprintf("入服 %d 天", rule.JoinDays))
	}
	if rule.AccountDays > 0 {
		parts = append(parts, fmt.Sprintf("账号 %d 天", rule.AccountDays))
	}
	if rule.NoPunishDays > 0 {
		parts = append(parts, fmt.Sprintf("近 %d 天无禁言警告", rule.NoPunishDays))
	}
	if a := rule.Activity; a != nil {
		var act []string
		if a.Messages > 0 {
			act = append(act, fmt.Sprintf("发言≥%d", a.Messages))
		}
		if a.Mentioned > 0 {
			act = append(act, fmt.Sprintf("被提及≥%d", a.Mentioned))
		}
		if a.Mentioning > 0 {
			act = append(act, fmt.Sprintf("主动提及≥%d", a.Mentioning))
		}
		if a.ActiveDays > 0 {
			act = append(act, fmt.Sprintf("日发言≥%d 的天数≥%d", a.DailyMessages, a.ActiveDays))
		}
		parts = append(parts, "活跃度 "+channelList(a.Channels)+" "+strings.Join(act, "，"))
	}
	if c := rule.Creator; c != nil {
		parts = append(parts, fmt.Sprintf("作品首楼 %d 个反应", c.Reactions))
	}
	switch rule.ReasonMode() {
	case config.ReasonRequired:
		if rule.ReasonMinLen > 2 {
			parts = append(parts, fmt.Sprintf("要填理由（至少 %d 字）", rule.ReasonMin()))
		} else {
			parts = append(parts, "要填理由")
		}
	case config.ReasonOptional:
		parts = append(parts, "理由可选")
	}
	if rule.ExpireAfter > 0 {
		parts = append(parts, "发放后 "+config.HumanDuration(rule.ExpireAfter.D())+" 到期")
	}
	if t := rule.Term; t != nil {
		s := "任期"
		if t.AskEvery > 0 {
			s += "每 " + config.HumanDuration(t.AskEvery.D()) + " 问留任"
		}
		if t.Max > 0 {
			s += "，最长 " + config.HumanDuration(t.Max.D())
		}
		parts = append(parts, s)
	}
	if len(rule.Bundle) > 0 {
		parts = append(parts, "附带 "+roleList(rule.Bundle, name, "/"))
	}
	return strings.Join(parts, "；")
}
