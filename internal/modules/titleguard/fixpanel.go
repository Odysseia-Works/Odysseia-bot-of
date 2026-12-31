package titleguard

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
)

// 作者自助面板（仅本人可见）。
//
// 关键一条：作者提交的方案要过同一套检测，否则等于给了个绕过口。不通过就回显具体问题让他重提。
// 「多路线」由作者自己写——bot 绝不自动加，那等于替作者声明作品有多条路线。
//
// 这是帖主自助功能，不走确认卡：改动照常记 oplog 和改动记录（可用 /标题规范 还原 撤回），
// 紧急暂停时拒绝。

// drafts 作者在面板里选的主分类和自己敲的标题，只放内存（面板是临时的）
type drafts struct {
	mu      sync.Mutex
	choice  map[int64]string
	title   map[int64]string
	preview map[int64]string
}

func newDrafts() *drafts {
	return &drafts{choice: map[int64]string{}, title: map[int64]string{}, preview: map[int64]string{}}
}

func (d *drafts) get(id int64) (choice, title, preview string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.choice[id], d.title[id], d.preview[id]
}

func (d *drafts) setChoice(id int64, g string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.choice[id] = g
	delete(d.title, id) // 换了主分类，之前手敲的标题可能对不上了
}

func (d *drafts) setTitle(id int64, t string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.title[id] = t
}

func (d *drafts) setPreview(id int64, t string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.preview[id] = t
}

func (d *drafts) clear(id int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.choice, id)
	delete(d.title, id)
	delete(d.preview, id)
}

// candidateGroups 冲突涉及的候选分类组，供作者二选一
func candidateGroups(c *Case) []string {
	var gs []string
	for _, v := range c.Violations {
		if v.Rule == engine.RuleW || v.Rule == engine.RuleG || v.Rule == engine.RuleX {
			gs = append(gs, v.Groups...)
		}
	}
	return uniq(gs)
}

// fixPanel 画自助面板。返回 embed 和组件；帖子找不到时返回错误文案。
func (s *service) fixPanel(ctx context.Context, c *Case, extraNote string) (*discordgo.MessageEmbed, []discordgo.MessageComponent, string) {
	th, forum := s.fetchThread(ctx, c.ThreadID)
	if th == nil {
		return nil, nil, "❌ 找不到这个帖子了。"
	}
	choice, draft, _ := s.drafts.get(c.ID)
	ins, err := s.inspect(ctx, th, forum, inspectOpts{dryRun: true, authorChoice: choice})
	if err != nil {
		return nil, nil, "出错了：" + err.Error()
	}
	vs := effectiveViolations(ins)
	plan := ins.plan
	preview := draft
	if preview == "" {
		preview = th.Name
		if plan != nil {
			preview = plan.NewTitle
		}
	}
	s.drafts.setPreview(c.ID, preview)

	e := &discordgo.MessageEmbed{Title: "✏️ 调整你的帖子分类", Color: 0x3ba55d}
	add := func(name, value string) {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: name, Value: clipRunes(value, 1024)})
	}
	add("当前标题", "`"+th.Name+"`")
	add("调整后", "`"+preview+"`")
	if len(vs) > 0 {
		var ls []string
		for _, v := range vs {
			ls = append(ls, "• "+v.Message)
		}
		add("要解决的问题", strings.Join(ls, "\n"))
	}
	keep := "_尚未确定，请在下面选_"
	switch {
	case choice != "":
		keep = "**" + choice + "**（你选的）"
	case plan != nil && plan.KeepGroup != "":
		keep = "**" + plan.KeepGroup + "**（按 TAG 推断）"
	}
	add("保留的主分类", keep)
	if plan != nil && len(plan.RemoveTagIDs) > 0 {
		rm := map[string]bool{}
		for _, id := range plan.RemoveTagIDs {
			rm[id] = true
		}
		var names []string
		for _, t := range ins.tags {
			if rm[t.TagID] {
				names = append(names, t.TagName)
			}
		}
		v := strings.Join(names, "、")
		if v == "" {
			v = "—"
		}
		add("会摘掉的 TAG", v)
	}
	e.Footer = &discordgo.MessageEmbedFooter{Text: "如果作品确实有多条互斥路线，请在标题里自行加上「多路线」——机器人不会替你加。"}
	if extraNote != "" {
		add("提示", extraNote)
	}

	id := fmt.Sprint(c.ID)
	var rows []discordgo.MessageComponent
	if groups := candidateGroups(c); len(groups) > 1 {
		if len(groups) > 25 {
			groups = groups[:25]
		}
		var opts []discordgo.SelectMenuOption
		for _, g := range groups {
			opts = append(opts, discordgo.SelectMenuOption{Label: g, Value: g, Default: g == choice})
		}
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.SelectMenu{CustomID: idKeep + id, Placeholder: "选择要保留的主分类", Options: opts}}})
	}
	rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "自己改标题", Style: discordgo.SecondaryButton, CustomID: idTitle + id},
		discordgo.Button{Label: "确认并提交", Style: discordgo.SuccessButton, CustomID: idApply + id},
	}})
	return e, rows, ""
}

// titlePrefill 打开标题弹窗时的预填值（不能为了预填先请求 Discord：弹窗必须 3 秒内弹出）
func (s *service) titlePrefill(c *Case) string {
	_, draft, preview := s.drafts.get(c.ID)
	switch {
	case draft != "":
		return draft
	case preview != "":
		return preview
	case c.Plan != nil:
		return c.Plan.NewTitle
	}
	return c.OriginalTitle
}

// checkAuthorTitle 校验作者手敲的标题。通过就记下来，返回空串；不通过返回给作者看的原因。
func (s *service) checkAuthorTitle(ctx context.Context, c *Case, candidate string) string {
	th, forum := s.fetchThread(ctx, c.ThreadID)
	if th == nil {
		return "❌ 找不到这个帖子了。"
	}
	ins, err := s.inspect(ctx, th, forum, inspectOpts{dryRun: true})
	if err != nil {
		return "出错了：" + err.Error()
	}
	compiled, err := s.compiledFor(ctx, c.GuildID)
	if err != nil {
		return "出错了：" + err.Error()
	}
	candidate = strings.TrimSpace(candidate)
	if v := engine.ValidateNewTitle(candidate, candidate, ins.tags, compiled, true); !v.OK {
		return "❌ 这个标题还是不符合规范：" + v.Reason + "\n请再改一下。"
	}
	s.drafts.setTitle(c.ID, candidate)
	return ""
}

// applyAuthor 作者点「确认并提交」。返回给作者看的结果。
func (s *service) applyAuthor(ctx context.Context, caseID int64, userID string) string {
	if s.paused != nil && s.paused(ctx) {
		return "❌ bot 已被暂停，现在不能做写操作"
	}
	c, err := s.st.Case(ctx, caseID)
	if err != nil || c == nil {
		return "❌ 这条记录已经不存在了。"
	}
	if c.ClosedAt != 0 {
		return "这条记录已经结案了。"
	}
	th, forum := s.fetchThread(ctx, c.ThreadID)
	if th == nil {
		return "❌ 找不到这个帖子了。"
	}
	choice, manual, _ := s.drafts.get(c.ID)
	ins, err := s.inspect(ctx, th, forum, inspectOpts{dryRun: true, authorChoice: choice})
	if err != nil {
		return "出错了：" + err.Error()
	}
	compiled, err := s.compiledFor(ctx, c.GuildID)
	if err != nil {
		return "出错了：" + err.Error()
	}
	plan := ins.plan
	if manual != "" {
		if v := engine.ValidateNewTitle(manual, manual, ins.tags, compiled, true); !v.OK {
			return "❌ 这个标题还是不符合规范：" + v.Reason
		}
		if plan == nil {
			if ins.detect == nil {
				return "❌ 生成不了整改方案，请呼叫管理组处理。"
			}
			plan = engine.BuildPlan(engine.BuildPlanInput{StageInput: engine.StageInput{Detect: ins.detect, Tags: ins.tags,
				ForumTags: ins.forumTags, Compiled: compiled, AuthorChoice: choice}})
		}
		cp := *plan
		cp.NewTitle, cp.AutoFixable, cp.BlockedReason = manual, true, ""
		plan = &cp
	}
	if plan == nil {
		return "❌ 生成不了整改方案，请呼叫管理组处理。"
	}
	if !plan.AutoFixable && manual == "" {
		reason := plan.BlockedReason
		if reason == "" {
			reason = "无法自动判断"
		}
		return "❌ 这个情况需要人工处理：" + reason + "\n你可以点「自己改标题」手动给一个，或者呼叫管理组。"
	}
	if _, err := s.applyPlan(ctx, th, plan, "author:"+userID, c.ID); err != nil {
		return "❌ 修改失败：" + err.Error()
	}
	s.drafts.clear(c.ID)
	_ = s.st.CloseCase(ctx, c.ID, stateResolved)
	s.refreshNotice(ctx, c.ID)
	_ = s.withUnarchived(ctx, th, "发送消息", func() error {
		_, err := s.api.Send(ctx, th.ID, &discordgo.MessageSend{Content: fmt.Sprintf("✅ <@%s> 已自行完成调整，本次检查结束。", userID),
			AllowedMentions: &discordgo.MessageAllowedMentions{}})
		return err
	})
	return "✅ 已按你的方案调整完成，感谢配合！"
}
