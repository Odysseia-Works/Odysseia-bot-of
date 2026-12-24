package roles

// 身份组申请里不碰 Discord、不碰数据库的部分：票数判定、投票资格、审核面板和私信的文案。
// 申请审核面板、投票回执、给申请人的私信和申请面板下拉的文字都在这里。

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// tally 是一个申请现在的票。
type tally struct {
	Yes, No []string // 投票人
	Reasons []string // 反对理由（去重，不带投票人，私信给申请人时是匿名的）
}

func countVotes(votes []store.Vote) tally {
	var t tally
	for _, v := range votes {
		switch v.Vote {
		case store.VoteYes:
			t.Yes = append(t.Yes, v.VoterID)
		case store.VoteNo:
			t.No = append(t.No, v.VoterID)
			if r := strings.TrimSpace(v.Reason); r != "" && !slices.Contains(t.Reasons, r) {
				t.Reasons = append(t.Reasons, r)
			}
		}
	}
	return t
}

// decide 按票数判定：支持票够了就通过（优先），否则反对票够了就拒绝，否则继续投票。
func decide(t tally, rule config.RoleApply) string {
	if rule.ApproveVotes > 0 && len(t.Yes) >= rule.ApproveVotes {
		return store.AppApproved
	}
	if rule.RejectVotes > 0 && len(t.No) >= rule.RejectVotes {
		return store.AppRejected
	}
	return store.AppPending
}

// voterProblem 判断这个人能不能给这个申请投票，能投返回空串。
func voterProblem(rule *config.RoleApply, voter policy.Subject, applicantID string) string {
	if rule == nil || rule.Approval != config.ApplyVote {
		return "❌ 找不到这份申请对应的规则。"
	}
	if voter.UserID == applicantID {
		return "❌ 不能给自己的申请投票哦。"
	}
	if slices.Contains(rule.Voters, voter.UserID) {
		return ""
	}
	for _, r := range voter.RoleIDs {
		if slices.Contains(rule.Voters, r) {
			return ""
		}
	}
	return "❌ 你不在这份申请的投票人范围里。"
}

// applyGuard 防止绕过申请流程直接领取：配了 role_apply 的组，只有申请流程组出来的操作才能领。
// 返回空串表示可以。
func applyGuard(rule *config.RoleApply, a *core.Action) string {
	if rule == nil {
		return ""
	}
	if a.Extra["apply"] == "" {
		return "这个身份组要从申请面板提交申请"
	}
	if rule.ReasonMode() == config.ReasonRequired && strings.TrimSpace(a.Reason) == "" {
		return "申请这个身份组要填写申请理由"
	}
	// 投票通过的申请不再看暂停招募（提交时没暂停，投票期间暂停的照样按结果办）
	if rule.Paused && a.Extra["voted"] == "" {
		return "这个身份组现在暂停招募"
	}
	if rule.Creator != nil && rule.Approval != config.ApplyVote && a.Extra["work_link"] == "" {
		return "这个身份组要提交作品链接"
	}
	return ""
}

// 审核面板上的「状态」。
func appStatusText(status string) string {
	switch status {
	case store.AppPending:
		return "🗳️ 投票中"
	case store.AppApproved:
		return "✅ 已批准"
	case store.AppRejected:
		return "❌ 已拒绝"
	case store.AppExpired:
		return "⌛ 已过期"
	case store.AppWithdrawn:
		return "🚫 已撤回"
	case store.AppFailed:
		return "⚠️ 通过了，但身份组没发出去"
	}
	return status
}

func appColor(status string) int {
	switch status {
	case store.AppPending:
		return 0xFEE75C
	case store.AppApproved:
		return 0x57F287
	case store.AppRejected:
		return 0xED4245
	}
	return 0x747F8D
}

// review 是投票面板要显示的全部信息。每次都从数据库重新生成，不从旧消息里读。
type review struct {
	App      *store.RoleApplication
	RoleName string
	Rule     config.RoleApply
	T        tally
	Note     string // 结束时附加的说明（发放结果、撤回、过期等）
	// Holders 现任人数（经申请流程发出去的），Waiting 待审核数（含这一份）。只在投票中显示。
	Holders, Waiting int
}

func (r review) embed() *discordgo.MessageEmbed {
	a := r.App
	name := r.RoleName
	if name == "" {
		name = "<@&" + a.RoleID + ">"
	}
	desc := fmt.Sprintf("<@%s> 想要 **%s** 身份组，资格检查已经通过，现在请大家投票审核。", a.UserID, name)
	if r.Note != "" {
		desc += "\n\n" + r.Note
	}
	e := &discordgo.MessageEmbed{
		Title:       truncate("📜 身份组申请："+name, 250),
		Description: truncate(desc, 4000),
		Color:       appColor(a.Status),
		Footer:      &discordgo.MessageEmbedFooter{Text: "申请编号 " + a.ID},
		Timestamp:   a.CreatedAt.Format(time.RFC3339),
		Fields: []*discordgo.MessageEmbedField{
			{Name: "申请人", Value: "<@" + a.UserID + ">", Inline: true},
			{Name: "申请身份组", Value: "<@&" + a.RoleID + ">", Inline: true},
			{Name: "状态", Value: appStatusText(a.Status), Inline: true},
		},
	}
	if a.Status == store.AppPending {
		maxText, vacText := "∞", "∞"
		if r.Rule.MaxMembers > 0 {
			maxText = fmt.Sprint(r.Rule.MaxMembers)
			vacText = fmt.Sprint(vacancy(r.Rule.MaxMembers, r.Holders, r.Waiting))
		}
		e.Fields = append(e.Fields,
			&discordgo.MessageEmbedField{Name: "现任/上限", Value: fmt.Sprintf("%d / %s", r.Holders, maxText), Inline: true},
			&discordgo.MessageEmbedField{Name: "空缺", Value: vacText, Inline: true},
			&discordgo.MessageEmbedField{Name: "待审核", Value: fmt.Sprint(r.Waiting), Inline: true},
		)
	}
	e.Fields = append(e.Fields,
		&discordgo.MessageEmbedField{Name: "支持票数", Value: fmt.Sprintf("%d / %d", len(r.T.Yes), r.Rule.ApproveVotes), Inline: true},
		&discordgo.MessageEmbedField{Name: "反对票数", Value: fmt.Sprintf("%d / %d", len(r.T.No), r.Rule.RejectVotes), Inline: true},
	)
	if a.Status == store.AppPending && !a.ExpiresAt.IsZero() {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "过期时间", Value: fmt.Sprintf("<t:%d:R>", a.ExpiresAt.Unix()), Inline: true})
	}
	if len(r.Rule.Bundle) > 0 {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "配套身份组", Value: truncate(mentionAll(r.Rule.Bundle), 1024)})
	}
	if s := strings.TrimSpace(a.Reason); s != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "申请理由", Value: truncate(s, 1024)})
	}
	if a.Status != store.AppPending {
		e.Fields = append(e.Fields,
			&discordgo.MessageEmbedField{Name: "✅ 支持者", Value: mentionUsers(r.T.Yes)},
			&discordgo.MessageEmbedField{Name: "❌ 反对者", Value: mentionUsers(r.T.No)},
		)
		if len(r.T.Reasons) > 0 {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "📝 反对理由（可选）", Value: truncate(bullets(r.T.Reasons), 1024)})
		}
	}
	return e
}

// 审核面板的按钮，custom_id 只放申请编号，重启后照样能用。
const (
	votePrefix    = "ra:"
	voteYes       = votePrefix + "y:"
	voteNo        = votePrefix + "n:"
	voteNoReason  = votePrefix + "r:"
	voteModal     = votePrefix + "m:"
	voteReasonFld = "reason"
)

func reviewButtons(appID string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "✅ 支持", Style: discordgo.SuccessButton, CustomID: voteYes + appID},
		discordgo.Button{Label: "❌ 反对", Style: discordgo.DangerButton, CustomID: voteNo + appID},
		discordgo.Button{Label: "📝 反对并说明", Style: discordgo.SecondaryButton, CustomID: voteNoReason + appID},
	}}}
}

func mentionUsers(ids []string) string {
	if len(ids) == 0 {
		return "无"
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = "<@" + id + ">"
	}
	return truncate(strings.Join(parts, " "), 1024)
}

func bullets(lines []string) string {
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("• " + strings.Join(strings.Fields(l), " "))
	}
	return b.String()
}

// voteRecorded 投票后给投票人看的回执。
func voteRecorded(vote, reason string) string {
	switch {
	case vote == store.VoteYes:
		return "✅ 记下了，你投了支持。"
	case strings.TrimSpace(reason) != "":
		return "✅ 记下了，你投了反对，理由也收到了。"
	default:
		return "✅ 记下了，你投了反对。"
	}
}

// ---- 私信 ----

func roleLabel(name, id string) string {
	if name != "" {
		return name
	}
	return id
}

func dmExpired(roleName string, ttl time.Duration) string {
	return fmt.Sprintf("⌛ 你申请的 **%s** 身份组 %s 内没审完，申请自动作废了。还想要的话可以再申请一次。", roleName, config.HumanDuration(ttl))
}

func dmFailed(roleName, why string) string {
	return fmt.Sprintf("你申请的 **%s** 身份组审核通过了，但 bot 没能发给你：%s。请找管理员处理。", roleName, why)
}

// ---- 申请下拉 ----

// applyChoice 是下拉里的一个身份组。
type applyChoice struct {
	RoleID  string
	Name    string
	Has     bool // 已经有了（选它就是退出）
	Pending bool // 有进行中的申请（选它可以撤回）
	Rule    *config.RoleApply
	Vacancy int // 还剩几个名额；-1＝不限或不用显示
	// Category 不为空时标在选项名前面（几个分类混在一个下拉里时）
	Category string
}

func (c applyChoice) hint() string {
	switch {
	case c.Has && c.Rule != nil && c.Rule.NoExit:
		return "你已经有了"
	case c.Has:
		return "你已经有了，选它就是退出"
	case c.Pending:
		return "审核中，选它可以查看或撤回"
	case c.Rule != nil && c.Rule.Paused:
		return "暂停招募"
	case c.Rule == nil:
		return "直接领取"
	case strings.TrimSpace(c.Rule.Description) != "":
		return strings.Join(strings.Fields(c.Rule.Description), " ")
	case c.Rule.Approval == config.ApplyVote && c.Rule.NeedReason:
		return "要写理由，再经社区审核"
	case c.Rule.Approval == config.ApplyVote:
		return "要经社区审核"
	case c.Rule.NeedReason:
		return "要写理由"
	}
	return "直接领取"
}

func choiceOptions(list []applyChoice) []discordgo.SelectMenuOption {
	out := make([]discordgo.SelectMenuOption, 0, len(list))
	for _, c := range list {
		label := c.Name
		if label == "" {
			label = "身份组 " + c.RoleID
		}
		if c.Category != "" {
			label = "【" + c.Category + "】" + label
		}
		if c.Has {
			label = "✅ " + label
		} else if c.Pending {
			label = "⏳ " + label
		}
		desc := c.hint()
		if c.Vacancy == 0 && !c.Has && !c.Pending {
			desc = "已满员 · " + desc
		}
		if c.Vacancy > 0 {
			// 名额写在最后，说明太长就截说明，不截名额
			tail := fmt.Sprintf("（空缺%d）", c.Vacancy)
			desc = truncate(desc, 100-len([]rune(tail))) + tail
		}
		out = append(out, discordgo.SelectMenuOption{Label: truncate(label, 100), Value: c.RoleID, Description: truncate(desc, 100)})
	}
	return out
}
