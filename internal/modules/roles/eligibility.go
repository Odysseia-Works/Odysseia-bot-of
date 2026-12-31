package roles

// 申请相关的小工具：名额、剩余时间、给申请人看的几句话、通过 / 被拒私信的模板，
// 以及名额核对。条件判断本身在 conditions.go。

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// vacancy 还剩几个名额。max 为 0（不限）时返回 -1。
func vacancy(max, holders, pending int) int {
	if max <= 0 {
		return -1
	}
	return maxInt(0, max-holders-pending)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// remainText 把剩余时间写成「3天2小时5分钟」。
func remainText(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	days := int(d / (24 * time.Hour))
	hours := int(d % (24 * time.Hour) / time.Hour)
	mins := int(d % time.Hour / time.Minute)
	s := ""
	if days > 0 {
		s += fmt.Sprintf("%d天", days)
	}
	if hours > 0 {
		s += fmt.Sprintf("%d小时", hours)
	}
	if mins > 0 {
		s += fmt.Sprintf("%d分钟", mins)
	}
	if s == "" {
		return "不到1分钟"
	}
	return s
}

// 给申请人看的几句话。label 是身份组的显示名。
func msgNotEligible(label string, why []string) string {
	return fmt.Sprintf("❌ **%s**: 申请失败，原因：%s", label, strings.Join(why, "； "))
}

func msgFull(label string, holders, max, pending int) string {
	return fmt.Sprintf("❌ **%s**: 当前已满员（现任 %d/%d，待审核 %d），暂无空缺，无法申请。", label, holders, max, pending)
}

func msgCooldown(label string, remain time.Duration) string {
	return fmt.Sprintf("❌ **%s**: 您的身份组申请未通过人工审核，已进入冷却期，还有 %s 结束。", label, remainText(remain))
}

const applyResultHead = "**身份组申请结果:**\n\n"

// ---- 私信模板 ----

const (
	defaultDMApproved = "🎉 恭喜！您申请的身份组 **{roleLabel}** 已通过社区审核。"
	defaultDMRejected = "很遗憾，您申请的身份组 **{roleLabel}** 未能通过社区审核。"
)

// cooldownDays 冷却期折成天数（不足一天按一天算），没有冷却返回 0。
func cooldownDays(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int((d + 24*time.Hour - 1) / (24 * time.Hour))
}

func cooldownNotice(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	// 冷却一般按天配，提示也按天写；不足一天的（开发服测试用）照实写时长
	if d%(24*time.Hour) != 0 {
		return fmt.Sprintf("提示：您已进入 **%s** 冷却期，期间无法再次申请此身份组。", config.HumanDuration(d))
	}
	return fmt.Sprintf("提示：您已进入 **%d** 天冷却期，期间无法再次申请此身份组。", cooldownDays(d))
}

// renderDM 把模板里的 {roleLabel} {roleName} {applicantMention} {cooldownDays} {cooldownNotice} 换掉。
func renderDM(tmpl string, rule *config.RoleApply, label, name, userID string) string {
	var cd time.Duration
	if rule != nil {
		cd = rule.Cooldown.D()
	}
	days := ""
	if n := cooldownDays(cd); n > 0 {
		days = fmt.Sprint(n)
	}
	if name == "" {
		name = label
	}
	return strings.NewReplacer(
		"{roleLabel}", label,
		"{roleName}", name,
		"{applicantMention}", "<@"+userID+">",
		"{cooldownDays}", days,
		"{cooldownNotice}", cooldownNotice(cd),
	).Replace(tmpl)
}

// dmApprovedText 申请通过后私信本人的话。
func dmApprovedText(rule *config.RoleApply, label, name, userID string) string {
	tmpl := defaultDMApproved
	if rule != nil && strings.TrimSpace(rule.DMApproved) != "" {
		tmpl = rule.DMApproved
	}
	return renderDM(tmpl, rule, label, name, userID)
}

// dmRejectedText 被拒后私信本人的话：模板 + 匿名拒绝理由 + 冷却提示（模板里自己写了冷却就不重复）。
func dmRejectedText(rule *config.RoleApply, label, name, userID string, reasons []string) string {
	tmpl := defaultDMRejected
	if rule != nil && strings.TrimSpace(rule.DMRejected) != "" {
		tmpl = rule.DMRejected
	}
	s := renderDM(tmpl, rule, label, name, userID)
	if len(reasons) > 0 {
		s += "\n\n以下是审核时提交的匿名拒绝理由：\n" + truncate(bullets(reasons), 1500)
	}
	if rule != nil && rule.Cooldown > 0 && !strings.Contains(tmpl, "{cooldownDays}") && !strings.Contains(tmpl, "{cooldownNotice}") {
		s += "\n\n" + cooldownNotice(rule.Cooldown.D())
	}
	return s
}

// ---- 要查数据库 / Discord 的部分 ----

// applyLabel 身份组的显示名：配置里的 label，没有就用身份组现在的名字，再没有用 ID。
func applyLabel(rt *core.Runtime, guildID, roleID string, rule *config.RoleApply) string {
	if rule != nil && strings.TrimSpace(rule.Label) != "" {
		return rule.Label
	}
	return roleLabel(roleName(rt, guildID, roleID), "身份组 "+roleID)
}

// capacity 某个组现在的现任人数（经申请流程发出去的）和待审核数。查不到按 0 算并记日志。
func capacity(ctx context.Context, rt *core.Runtime, guildID, roleID string) (holders, pending int) {
	holders, err := rt.Store.CountGrants(ctx, guildID, roleID)
	if err != nil {
		rt.Log.Warn("查现任人数失败", "role", roleID, "err", err)
	}
	pending, err = rt.Store.CountPendingApplications(ctx, guildID, roleID, time.Now())
	if err != nil {
		rt.Log.Warn("查待审核数失败", "role", roleID, "err", err)
	}
	return holders, pending
}
