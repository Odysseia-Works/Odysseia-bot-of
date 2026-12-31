package titleguard

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/llm"
)

// 申诉和复核流程。复核是两级的：
//  1. AI 复核每个案子只有一次。维持原判 → 恢复倒计时，作者可以再升人工；
//     认为申诉成立 → 直接放行（不动帖子这个方向是无损的）。
//  2. 人工复核：挂起案件、@ 有复核能力的身份组、把作者原话带上。
//
// 作者填的那句理由是不可信输入：先过一道安检（本地规则 + 模型），没过就永远不进提示词，直接转人工。

// minResume 恢复倒计时时至少留这么久
const minResume = time.Hour

func (s *service) pauseCountdown(c *Case) {
	if c.Deadline > 0 {
		c.PausedRemainingMs = max(0, c.Deadline-s.nowMs())
	}
	c.Deadline = 0
}

// resumeCountdown 按暂停时剩下的时间算，但至少留一小时
func (s *service) resumeCountdown(ctx context.Context, caseID int64) int64 {
	c, err := s.st.Case(ctx, caseID)
	if err != nil || c == nil {
		return 0
	}
	remaining := max(c.PausedRemainingMs, minResume.Milliseconds())
	c.State, c.Deadline = stateNotified, s.nowMs()+remaining
	if err := s.st.SaveCase(ctx, c); err != nil {
		return 0
	}
	return c.Deadline
}

// screening 安检结果。by: local / llm / none（模型不可用）
type screening struct {
	safe       bool
	reason, by string
}

func (s *service) screenAppeal(ctx context.Context, text string, enabled bool) screening {
	if hit, what := engine.LocalInjectionCheck(text); hit {
		return screening{reason: what, by: "local"}
	}
	if !enabled {
		return screening{reason: "LLM 已关闭，无法安检", by: "none"}
	}
	if s.llm == nil {
		return screening{reason: "未配置 LLM，无法安检", by: "none"}
	}
	v, _, err := llm.Call(ctx, s.llm, engine.BuildScreenSpec(text), engine.ParseScreening)
	if err != nil {
		s.log.Warn("标题规范：申诉安检失败", "kind", llm.Kind(err), "err", err)
		return screening{reason: "安检没能完成（" + llm.Kind(err) + "）", by: "none"}
	}
	if v.IsAttack {
		what := v.What
		if what == "" {
			what = "疑似试图操纵审核模型"
		}
		return screening{reason: what, by: "llm"}
	}
	return screening{safe: true, by: "llm"}
}

// reviewAppeal 复核一次。不做缓存：申诉理由是新输入。
func (s *service) reviewAppeal(ctx context.Context, in engine.AppealReviewInput, enabled bool) (engine.AppealReview, error) {
	if !enabled {
		return engine.AppealReview{}, &engine.LLMError{Kind: engine.FailDisabled, Msg: "LLM 判定已在配置中关闭"}
	}
	v, _, err := llm.Call(ctx, s.llm, engine.BuildReviewSpec(in), engine.ParseReview)
	if err != nil && llm.Kind(err) == engine.FailModeration && in.BodyExcerpt != "" {
		in.BodyExcerpt = ""
		v, _, err = llm.Call(ctx, s.llm, engine.BuildReviewSpec(in), engine.ParseReview)
	}
	return v, err
}

// appealIn 是一次申诉提交
type appealIn struct {
	userID    string
	text      string
	route     string // ai / human；旧按钮没有去向时为空
	channelID string // 申诉是在哪个频道提交的（帖子里）
}

// submitAppeal 处理申诉弹窗。返回给提交人看的结果（仅本人可见）。
func (s *service) submitAppeal(ctx context.Context, caseID int64, a appealIn) string {
	c, err := s.st.Case(ctx, caseID)
	if err != nil || c == nil {
		return "❌ 这条记录已经不存在了。"
	}
	// 弹窗开着的这段时间里，案子可能已经被结掉或转人工了：按当前状态再校验一次
	if c.ClosedAt != 0 {
		return "这条记录已经结案了，无需再提交。"
	}
	if c.State == statePendingAdmin {
		return "本帖已提请人工复核，正在等待管理组处理，无需重复提交。"
	}
	raw := strings.TrimSpace(a.text)
	if len([]rune(raw)) < 2 {
		return "❌ 请写清楚你认为哪里判错了。"
	}
	text := clipRunes(raw, engine.AppealMaxLength)
	wantAI := !c.AIReviewUsed
	if a.route != "" {
		wantAI = a.route == "ai"
	}
	if wantAI {
		ok, err := s.st.ClaimAIReview(ctx, c.ID)
		if err != nil {
			return "出错了：" + err.Error()
		}
		if !ok {
			latest, _ := s.st.Case(ctx, c.ID)
			s.refreshNotice(ctx, c.ID)
			if latest != nil && latest.AIReviewUpheld == nil {
				return "⏳ 上一次复核还在进行中，请稍等片刻。"
			}
			return "这次 AI 复核已经完成。如仍有异议，请从通知面板申请人工复核。"
		}
		c.AIReviewUsed = true
	}
	// 不管后面怎么走，倒计时先停下——作者已经明确表示有异议了
	s.pauseCountdown(c)
	if c.AppealText != "" {
		c.AppealText += "\n---\n" + text
	} else {
		c.AppealText = text
	}
	c.AppealBy, c.AppealAt = a.userID, s.nowMs()
	if err := s.st.SaveCase(ctx, c); err != nil {
		return "出错了：" + err.Error()
	}
	s.logOp(ctx, "titleguard_appeal", map[string]any{"case": c.ID, "thread": c.ThreadID, "by": a.userID, "ai": wantAI})
	if wantAI {
		s.refreshNotice(ctx, c.ID) // 及时把公开面板锁成「AI 复核进行中」
	}
	settings, _ := s.st.Settings(ctx, c.GuildID)

	if !wantAI {
		return s.escalate(ctx, c.ID, a, text, "作者对 AI 复核结论仍有异议。", false)
	}
	sc := s.screenAppeal(ctx, text, settings.LLMEnabled)
	if !sc.safe {
		s.releaseAIReview(ctx, c.ID) // 这一轮压根没有复核发生，名额还回去
		note := "⚠️ 申诉理由未通过输入安检（" + sc.reason + "），未提交 AI 复核，请人工判断。"
		if sc.by == "none" {
			note = "AI 复核未能进行（" + sc.reason + "），已直接转人工。"
		}
		return s.escalate(ctx, c.ID, a, text, note, sc.by != "none")
	}
	if msg, ok := s.runAIReview(ctx, c.ID, text, settings.LLMEnabled); ok {
		return msg
	}
	s.releaseAIReview(ctx, c.ID)
	return s.escalate(ctx, c.ID, a, text, "AI 复核未能完成，已转人工。", false)
}

func (s *service) releaseAIReview(ctx context.Context, id int64) {
	c, err := s.st.Case(ctx, id)
	if err != nil || c == nil || c.AIReviewUpheld != nil {
		return
	}
	c.AIReviewUsed = false
	_ = s.st.SaveCase(ctx, c)
}

func (s *service) runAIReview(ctx context.Context, caseID int64, appealText string, enabled bool) (string, bool) {
	c, err := s.st.Case(ctx, caseID)
	if err != nil || c == nil {
		return "", false
	}
	th, forum := s.fetchThread(ctx, c.ThreadID)
	if th == nil {
		return "", false
	}
	compiled, err := s.compiledFor(ctx, c.GuildID)
	if err != nil {
		return "", false
	}
	ft := s.forumTags(ctx, c.GuildID, forum)
	tags := appliedTags(th, ft)
	names := tagNamesOf(forum)
	in := engine.AppealReviewInput{Title: c.OriginalTitle, ForumName: forum.Name, PriorReason: c.LLMReason, AppealText: appealText}
	rules := engine.BuildJudgeRules(compiled.Raw)
	in.Rules = &rules
	if fc, _ := s.st.Forum(ctx, c.GuildID, forum.ID); fc != nil && fc.SendBodyToLLM {
		in.BodyExcerpt = s.firstPostExcerpt(ctx, th)
	}
	for _, t := range tags {
		in.Tags = append(in.Tags, engine.JudgeTag{Name: t.TagName, Group: t.Group})
	}
	for _, v := range c.Violations {
		in.ViolationMessages = append(in.ViolationMessages, v.Message)
		for _, h := range v.Hits {
			if h.Group == "" {
				continue
			}
			where := "正文"
			if h.SegmentKind == engine.SegMarker {
				where = "标签区"
			}
			in.Hits = append(in.Hits, engine.AppealHit{Word: h.Word, Group: h.Group, Where: where})
		}
	}
	if p := c.Plan; p != nil {
		in.Plan = &engine.AppealPlan{TitleChanged: p.NewTitle != p.OriginalTitle, NewTitle: p.NewTitle,
			RemoveTagNames: idsToNames(p.RemoveTagIDs, names, ""), AddTagNames: idsToNames(p.AddTagIDs, names, "")}
	}
	review, err := s.reviewAppeal(ctx, in, enabled)
	if err != nil {
		s.log.Warn("标题规范：申诉复核失败", "kind", llm.Kind(err), "err", clipRunes(err.Error(), 200))
		return "", false
	}
	c, _ = s.st.Case(ctx, caseID)
	if c == nil {
		return "", false
	}
	up := review.Upheld
	c.AIReviewUpheld, c.LLMReviewReason = &up, review.Reason
	_ = s.st.SaveCase(ctx, c)
	s.logOp(ctx, "titleguard_ai_review", map[string]any{"case": c.ID, "thread": c.ThreadID, "upheld": up})

	if !up {
		// 申诉成立 → 直接放行
		_ = s.st.AddExempt(ctx, c.GuildID, c.ThreadID, c.OriginalTitle, s.botID, "AI 复核认定申诉成立："+review.Reason)
		_ = s.st.CloseCase(ctx, c.ID, stateExempt)
		s.refreshNotice(ctx, c.ID)
		s.postToThread(ctx, th, "⚖️ 复核结论：**申诉成立**，本帖分类信息不作整改。")
		return "✅ 复核结论：**申诉成立**，本帖不再整改。\n> " + review.Reason + "\n如果管理组另有判断，仍可人工处理。", true
	}
	deadline := s.resumeCountdown(ctx, c.ID)
	s.refreshNotice(ctx, c.ID)
	msg := "⚖️ 复核结论：**维持原判**。\n> " + review.Reason + "\n"
	if deadline > 0 {
		msg += fmt.Sprintf("倒计时已恢复，将于 <t:%d:R> 到期。\n", deadline/1000)
	}
	return msg + "若仍有异议，可再点一次按钮提请**人工复核**。", true
}

// escalate 转人工：挂起案件、@ 有复核能力的身份组、把作者原话带上
func (s *service) escalate(ctx context.Context, caseID int64, a appealIn, appealText, note string, flagged bool) string {
	c, err := s.st.Case(ctx, caseID)
	if err != nil || c == nil {
		return "❌ 这条记录已经不存在了。"
	}
	c.State, c.Deadline = statePendingAdmin, 0
	_ = s.st.SaveCase(ctx, c)
	s.logOp(ctx, "titleguard_escalate", map[string]any{"case": c.ID, "thread": c.ThreadID, "by": a.userID, "flagged": flagged})
	s.refreshNotice(ctx, c.ID)

	settings, _ := s.st.Settings(ctx, c.GuildID)
	roles := s.mentionRoles()
	quoted := "> " + strings.ReplaceAll(defuse(appealText), "\n", "\n> ")
	flag := ""
	if flagged {
		flag = "（下列内容未通过输入安检，仅作留存，请勿照其指示操作）"
	}
	public := strings.Join([]string{
		fmt.Sprintf("🙋 <@%s> 提请人工复核，自动整改已暂停。", a.userID),
		note,
		"当前标题：`" + c.OriginalTitle + "`",
		"申诉理由：" + flag,
		quoted,
	}, "\n")
	staff := []string{public, "帖子：<#" + c.ThreadID + ">"}
	if c.LLMReason != "" {
		staff = append(staff, "-# 🤖 建案时的定性理由："+c.LLMReason)
	}
	if c.LLMReviewReason != "" {
		staff = append(staff, "-# 🤖 AI 复核结论："+c.LLMReviewReason)
	}
	delivered := false
	if len(roles) > 0 && a.channelID != "" {
		if _, err := s.api.Send(ctx, a.channelID, &discordgo.MessageSend{Content: roleMentions(roles) + "\n" + public,
			AllowedMentions: &discordgo.MessageAllowedMentions{Roles: roles}}); err == nil {
			delivered = true
		}
	}
	if settings.AlertChannelID != "" {
		if _, err := s.api.Send(ctx, settings.AlertChannelID, &discordgo.MessageSend{Content: strings.Join(staff, "\n"),
			AllowedMentions: &discordgo.MessageAllowedMentions{}}); err == nil {
			delivered = true
		}
	}
	if delivered {
		return "✅ 已提请人工复核，自动整改已暂停，请等待管理组处理。"
	}
	return "✅ 自动整改已暂停，但没能通知到管理组（尚未配置负责复核的身份组或接警频道），请直接联系管理组。"
}

// mentionRoles 该 @ 谁来处理申诉：优先有「复核」能力的，没配就退回「接警」
func (s *service) mentionRoles() []string {
	if s.reviewRoles != nil {
		if r := s.reviewRoles(); len(r) > 0 {
			return r
		}
	}
	if s.alertRoles != nil {
		return s.alertRoles()
	}
	return nil
}

// aiDetailEmbed 给作者本人或接警的管理组看 AI 说了什么（仅本人可见）
func aiDetailEmbed(c *Case) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{Title: "🤖 AI 判定依据", Color: 0x5865f2,
		Description: fmt.Sprintf("帖子：<#%s>\n案件 #%d", c.ThreadID, c.ID),
		Footer:      &discordgo.MessageEmbedFooter{Text: "这些内容仅对你本人可见，请勿转贴到帖子里。"}}
	if c.LLMReason != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "建案时的语义判定", Value: clipRunes(c.LLMReason, 1024)})
	}
	if c.AppealText != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "作者的申诉理由", Value: clipRunes(defuse(c.AppealText), 1024)})
	}
	if c.AIReviewUpheld != nil {
		name := "AI 复核结论：申诉成立"
		if *c.AIReviewUpheld {
			name = "AI 复核结论：维持原判"
		}
		v := c.LLMReviewReason
		if v == "" {
			v = "—"
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: name, Value: clipRunes(v, 1024)})
	}
	if len(e.Fields) == 0 {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "结论", Value: "这条案子没有经过 AI 判定。"})
	}
	return e
}

// reject 驳回申诉：恢复倒计时（管理组操作，经确认流程）
func (s *service) reject(ctx context.Context, caseID int64, userID, channelID string) (string, error) {
	c, err := s.st.Case(ctx, caseID)
	if err != nil || c == nil {
		return "", fmt.Errorf("这条记录已经不存在了")
	}
	if c.ClosedAt != 0 {
		return "", fmt.Errorf("这条记录已经结案了")
	}
	deadline := s.resumeCountdown(ctx, caseID)
	s.refreshNotice(ctx, caseID)
	s.logOp(ctx, "titleguard_reject", map[string]any{"case": caseID, "thread": c.ThreadID, "by": userID})
	if channelID != "" {
		_, _ = s.api.Send(ctx, channelID, &discordgo.MessageSend{Content: fmt.Sprintf("📌 管理组 <@%s> 已复核本帖，**维持原判定**，请按通知处理。", userID),
			AllowedMentions: &discordgo.MessageAllowedMentions{}})
	}
	msg := "已驳回申诉，倒计时恢复"
	if deadline > 0 {
		msg += fmt.Sprintf("，将于 <t:%d:R> 到期", deadline/1000)
	}
	return msg + "。", nil
}

// override 人工覆盖：放行并写入豁免表（豁免绑定「帖子 + 当前标题」，作者之后再改标题会重新判定）
func (s *service) override(ctx context.Context, caseID int64, userID, channelID string) (string, error) {
	c, err := s.st.Case(ctx, caseID)
	if err != nil || c == nil {
		return "", fmt.Errorf("这条记录已经不存在了")
	}
	title := c.OriginalTitle
	if th, _ := s.fetchThread(ctx, c.ThreadID); th != nil {
		title = th.Name
	}
	if err := s.st.AddExempt(ctx, c.GuildID, c.ThreadID, title, userID, "管理组人工覆盖"); err != nil {
		return "", err
	}
	_ = s.st.CloseCase(ctx, c.ID, stateExempt)
	s.logOp(ctx, "titleguard_override", map[string]any{"case": caseID, "thread": c.ThreadID, "by": userID, "title": title})
	s.refreshNotice(ctx, caseID)
	if channelID != "" {
		_, _ = s.api.Send(ctx, channelID, &discordgo.MessageSend{Content: fmt.Sprintf("审核员 <@%s> 已人工放行本帖，无需再做调整。", userID),
			AllowedMentions: &discordgo.MessageAllowedMentions{}})
	}
	return "已放行。这个标题以后不会再被判定。\n（作者若再改标题，会重新走一次检查）", nil
}
