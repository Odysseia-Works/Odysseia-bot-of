package titleguard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/llm"
)

// 处置流程的执行层：检测一个帖子 → 建案 → 通知作者 → 到期整改 → 记账/还原。
//
//	detected ──通知──> notified ──倒计时──> 到期
//	                      │                   │
//	        作者自助修改 ──┤                   ├──> 自动整改 ──> resolved
//	        管理组覆盖  ──┤                   └──> pending_admin（定不了/校验没过）
//	        申请复核    ──┴──> pending_admin（倒计时暂停）
//
// 每次动手前都存原值（/标题规范 还原 一条命令能还原）；改标题遵守 Discord 限流（同帖 2 次 / 10 分钟）；
// 归档帖先解归档才能改，改完恢复原来的归档状态。
//
// 自动发通知、到期自动整改是机器人自己做的写操作，不经过确认卡：每一步都记 oplog，
// 紧急暂停时整个调度停下；dry_run（默认）时照常检测、建案、记日志，但不发通知、不改帖子，
// 只把「本来要做什么」发到 report_channel。

// api 是这个模块用到的 Discord 接口，测试里换成假的。
type api interface {
	Channel(ctx context.Context, id string) (*discordgo.Channel, error)
	EditChannel(ctx context.Context, id string, e *discordgo.ChannelEdit, reason string) (*discordgo.Channel, error)
	Send(ctx context.Context, channelID string, m *discordgo.MessageSend) (*discordgo.Message, error)
	EditMessage(ctx context.Context, e *discordgo.MessageEdit) error
	Message(ctx context.Context, channelID, messageID string) (*discordgo.Message, error)
	// Member 不在服务器里返回 nil, nil
	Member(ctx context.Context, guildID, userID string) (*discordgo.Member, error)
	ActiveThreads(ctx context.Context, guildID string) ([]*discordgo.Channel, error)
	ArchivedThreads(ctx context.Context, forumID string, before *time.Time, limit int) (*discordgo.ThreadsList, error)
}

type service struct {
	api    api
	st     *tgStore
	log    *slog.Logger
	cfg    config.TitleGuard
	guild  string
	llm    *llm.Client
	now    func() time.Time
	paused func(context.Context) bool
	// oplog 记一条操作日志
	oplog func(ctx context.Context, event string, detail map[string]any)
	botID string
	// 能力表里有 titleguard_review / titleguard_alert 的身份组（申诉转人工、出事时 @ 谁）
	reviewRoles func() []string
	alertRoles  func() []string

	drafts *drafts

	mu       sync.Mutex
	compiled map[string]compiledEntry
	renames  map[string][]time.Time
}

type compiledEntry struct {
	c   *engine.CompiledConfig
	ver int
}

func (s *service) dryRun() bool { return s.cfg.IsDryRun() }

func (s *service) nowMs() int64 { return s.now().UnixMilli() }

func (s *service) logOp(ctx context.Context, event string, detail map[string]any) {
	if s.oplog != nil {
		s.oplog(ctx, event, detail)
	}
}

// compiledFor 编译好的判定配置（词典改动后自动失效）
func (s *service) compiledFor(ctx context.Context, guildID string) (*engine.CompiledConfig, error) {
	ver := s.st.ver()
	s.mu.Lock()
	if e, ok := s.compiled[guildID]; ok && e.ver == ver {
		s.mu.Unlock()
		return e.c, nil
	}
	s.mu.Unlock()
	st, err := s.st.Settings(ctx, guildID)
	if err != nil {
		return nil, err
	}
	gc, err := s.st.GuardConfig(ctx, guildID, st)
	if err != nil {
		return nil, err
	}
	c := engine.Compile(gc)
	s.mu.Lock()
	if s.compiled == nil {
		s.compiled = map[string]compiledEntry{}
	}
	s.compiled[guildID] = compiledEntry{c: c, ver: ver}
	s.mu.Unlock()
	return c, nil
}

// ============================================================
// 帖子读取
// ============================================================

func isForum(ch *discordgo.Channel) bool {
	return ch != nil && ch.Type == discordgo.ChannelTypeGuildForum
}

func isArchived(th *discordgo.Channel) bool {
	return th.ThreadMetadata != nil && th.ThreadMetadata.Archived
}

// fetchThread 读一个论坛帖和它的论坛。不是论坛帖返回 nil。
func (s *service) fetchThread(ctx context.Context, id string) (*discordgo.Channel, *discordgo.Channel) {
	th, err := s.api.Channel(ctx, id)
	if err != nil || th == nil || th.Type != discordgo.ChannelTypeGuildPublicThread || th.ParentID == "" {
		return nil, nil
	}
	forum, err := s.api.Channel(ctx, th.ParentID)
	if err != nil || !isForum(forum) {
		return nil, nil
	}
	return th, forum
}

// forumTags 论坛可用的全部 TAG 及其分类组映射
func (s *service) forumTags(ctx context.Context, guildID string, forum *discordgo.Channel) []engine.AppliedTag {
	mapping := map[string]string{}
	if list, err := s.st.TagMap(ctx, guildID, forum.ID); err == nil {
		for _, m := range list {
			mapping[m.TagID] = m.Group
		}
	}
	out := make([]engine.AppliedTag, 0, len(forum.AvailableTags))
	for _, t := range forum.AvailableTags {
		out = append(out, engine.AppliedTag{TagID: t.ID, TagName: t.Name, Group: mapping[t.ID]})
	}
	return out
}

// appliedTags 帖子当前挂的 TAG 映射成分类组
func appliedTags(th *discordgo.Channel, forumTags []engine.AppliedTag) []engine.AppliedTag {
	byID := map[string]engine.AppliedTag{}
	for _, t := range forumTags {
		byID[t.TagID] = t
	}
	out := make([]engine.AppliedTag, 0, len(th.AppliedTags))
	for _, id := range th.AppliedTags {
		if t, ok := byID[id]; ok {
			out = append(out, t)
		} else {
			out = append(out, engine.AppliedTag{TagID: id, TagName: id})
		}
	}
	return out
}

func tagNamesOf(forum *discordgo.Channel) map[string]string {
	m := map[string]string{}
	if forum != nil {
		for _, t := range forum.AvailableTags {
			m[t.ID] = t.Name
		}
	}
	return m
}

// lastActivityAt 帖子最后一次有动静的时间：最后一条消息的雪花自带时间戳；没有就退回归档时间、建帖时间
func lastActivityAt(th *discordgo.Channel) time.Time {
	if th.LastMessageID != "" {
		if t, err := discordgo.SnowflakeTimestamp(th.LastMessageID); err == nil {
			return t
		}
	}
	if th.ThreadMetadata != nil && !th.ThreadMetadata.ArchiveTimestamp.IsZero() {
		return th.ThreadMetadata.ArchiveTimestamp
	}
	if t, err := discordgo.SnowflakeTimestamp(th.ID); err == nil {
		return t
	}
	return time.Now()
}

// isOldPost 看最近活跃时间，不看发帖时间：没归档的都是活帖；已归档且沉寂超过门槛的才是老帖
func (s *service) isOldPost(th *discordgo.Channel, inactiveHours int) bool {
	if !isArchived(th) {
		return false
	}
	return s.now().Sub(lastActivityAt(th)) > time.Duration(inactiveHours)*time.Hour
}

// firstPostExcerpt 首楼开头 600 字，给模型定性用
func (s *service) firstPostExcerpt(ctx context.Context, th *discordgo.Channel) string {
	m, err := s.api.Message(ctx, th.ID, th.ID)
	if err != nil || m == nil {
		return ""
	}
	return clipRunes(strings.TrimSpace(m.Content), 600)
}

// ============================================================
// 检测
// ============================================================

type inspection struct {
	thread    *discordgo.Channel
	forum     *discordgo.Channel
	compiled  *engine.CompiledConfig
	detect    *engine.DetectResult
	tags      []engine.AppliedTag
	forumTags []engine.AppliedTag
	plan      *engine.RewritePlan
	judgement *engine.Judgement
	// 模型看过之后结论是「这帖子不用动」
	llmCleared bool
	// 规则判得清楚但方案出不来，兜底问了模型
	llmFallback bool
	// 本论坛要求所有问题都先经模型
	llmForced bool
	// 需要模型定性但没拿到结论（试跑、没配、调用失败）：这种状态不该给作者发通知
	llmPending bool
	llmError   string
	skipped    string
}

type inspectOpts struct {
	// dryRun 不调模型（批量扫描、作者面板预览用）
	dryRun       bool
	authorChoice string
	forceModel   bool
	bypassCache  bool
}

func (s *service) inspect(ctx context.Context, th, forum *discordgo.Channel, o inspectOpts) (*inspection, error) {
	ins := &inspection{thread: th, forum: forum}
	if forum == nil {
		ins.skipped = "不是论坛帖子"
		return ins, nil
	}
	guildID := th.GuildID
	fc, err := s.st.Forum(ctx, guildID, forum.ID)
	if err != nil {
		return nil, err
	}
	if fc == nil || !fc.Enabled {
		ins.skipped = "该论坛未纳入管理"
		return ins, nil
	}
	if ex, err := s.st.IsExempt(ctx, guildID, th.ID, th.Name); err != nil {
		return nil, err
	} else if ex {
		ins.skipped = "已被管理组豁免"
		return ins, nil
	}
	c, err := s.compiledFor(ctx, guildID)
	if err != nil {
		return nil, err
	}
	ins.compiled = c
	ins.forumTags = s.forumTags(ctx, guildID, forum)
	ins.tags = appliedTags(th, ins.forumTags)
	ins.detect = engine.Detect(th.Name, ins.tags, c)
	if len(ins.detect.Violations) == 0 {
		return ins, nil
	}
	settings, err := s.st.Settings(ctx, guildID)
	if err != nil {
		return nil, err
	}
	ins.llmForced = o.forceModel || fc.ForceLLMReview
	stageIn := engine.StageInput{Detect: ins.detect, Tags: ins.tags, ForumTags: ins.forumTags, Compiled: c}
	stage := engine.PlanProgramStage(stageIn)
	pending := engine.PendingHits(ins.detect, stage)
	if ins.llmForced {
		pending = engine.JudgeHitsOf(ins.detect)
	}

	callModel := func(feedback string) *engine.Judgement {
		body := ""
		if fc.SendBodyToLLM {
			body = s.firstPostExcerpt(ctx, th)
		}
		in := engine.JudgeInput{
			Title: th.Name, ForumName: forum.Name,
			Hits:          engine.BuildJudgeHits(ins.detect, pending, c.Raw),
			TagPlan:       engine.PreviewTagPlan(stageIn),
			Rules:         engine.BuildJudgeRules(c.Raw),
			BodyExcerpt:   body,
			RetryFeedback: feedback,
		}
		for _, seg := range ins.detect.Segments {
			kind := "正文"
			if seg.Kind == engine.SegMarker && seg.Confident {
				kind = "标签区"
			}
			in.Segments = append(in.Segments, engine.JudgeSegment{Kind: kind, Text: seg.Text})
		}
		for _, t := range ins.tags {
			in.Tags = append(in.Tags, engine.JudgeTag{Name: t.TagName, Group: t.Group})
		}
		for _, v := range ins.detect.Violations {
			in.Violations = append(in.Violations, v.Message)
		}
		j, err := s.judge(ctx, in, settings.LLMEnabled, !o.bypassCache)
		if err != nil {
			ins.llmError = llm.Kind(err) + ": " + err.Error()
			s.log.Warn("标题规范：模型判定失败", "thread", th.ID, "kind", llm.Kind(err), "err", err)
			return nil
		}
		return j
	}
	askModel := func() {
		if ins.judgement == nil {
			ins.judgement = callModel("")
		}
	}
	planBase := func() engine.BuildPlanInput {
		in := stageIn
		in.AuthorChoice = o.authorChoice
		return engine.BuildPlanInput{StageInput: in, Judgement: ins.judgement, ModelHandlesAll: ins.llmForced && !o.dryRun}
	}

	if (ins.detect.NeedsLLM || ins.llmForced) && !o.dryRun {
		askModel()
	}
	canRewrite := !o.dryRun && settings.LLMEnabled
	rewrite := func(fb string) *engine.Judgement {
		if !canRewrite {
			return nil
		}
		return callModel(fb)
	}
	plan, j, _ := engine.PlanWithModel(planBase(), rewrite)
	ins.plan, ins.judgement = plan, j

	if !plan.AutoFixable && ins.judgement == nil && canRewrite {
		askModel()
		if ins.judgement != nil {
			ins.llmFallback = true
			ins.plan, ins.judgement, _ = engine.PlanWithModel(planBase(), rewrite)
		}
	}
	p := ins.plan
	ins.llmCleared = ins.judgement != nil && p.AutoFixable && p.NewTitle == p.OriginalTitle &&
		len(p.RemoveTagIDs) == 0 && len(p.AddTagIDs) == 0
	ins.llmPending = (ins.detect.NeedsLLM || ins.llmForced) && ins.judgement == nil
	return ins, nil
}

// judge 问一次模型：缓存 → 带首楼调用 → 被内容审核拦了就去掉首楼再试
func (s *service) judge(ctx context.Context, in engine.JudgeInput, enabled, useCache bool) (*engine.Judgement, error) {
	if !enabled {
		return nil, &engine.LLMError{Kind: engine.FailDisabled, Msg: "LLM 判定已在配置中关闭"}
	}
	if s.llm == nil {
		return nil, &engine.LLMError{Kind: engine.FailDisabled, Msg: "没有配置模型接口（title_guard.llm）"}
	}
	key := engine.JudgeCacheKey(s.llm.Model(), in)
	if useCache {
		if j, ok := s.st.CacheGet(ctx, key); ok {
			return j, nil
		}
	}
	j, _, err := llm.Call(ctx, s.llm, engine.BuildJudgeSpec(in), engine.ParseJudgement)
	if err != nil && llm.Kind(err) == engine.FailModeration && in.BodyExcerpt != "" {
		noBody := in
		noBody.BodyExcerpt = ""
		j, _, err = llm.Call(ctx, s.llm, engine.BuildJudgeSpec(noBody), engine.ParseJudgement)
	}
	if err != nil {
		return nil, err
	}
	s.st.CacheSet(ctx, key, j)
	return j, nil
}

// effectiveViolations 模型看过之后以方案为准：方案说「不用改」就是真没事
func effectiveViolations(ins *inspection) []*engine.Violation {
	if ins == nil || ins.detect == nil {
		return nil
	}
	p := ins.plan
	if ins.judgement == nil || p == nil {
		return ins.detect.Violations
	}
	noChange := p.NewTitle == p.OriginalTitle && len(p.RemoveTagIDs) == 0 && len(p.AddTagIDs) == 0
	if noChange && p.AutoFixable {
		return nil
	}
	return ins.detect.Violations
}

func llmDriven(ins *inspection, vs []*engine.Violation) bool {
	if ins.llmForced {
		return true
	}
	for _, v := range vs {
		if v.Arbiter == engine.ArbiterLLM {
			return true
		}
	}
	return false
}

// openCaseFor 检出违规就建案（同一帖子同时只会有一个未结案件）。返回 nil 表示无需建案。
func (s *service) openCaseFor(ctx context.Context, ins *inspection) (*Case, bool, error) {
	if ins.skipped != "" || ins.detect == nil {
		return nil, false, nil
	}
	vs := effectiveViolations(ins)
	if len(vs) == 0 {
		return nil, false, nil
	}
	th := ins.thread
	if cur, err := s.st.OpenCase(ctx, th.ID); err != nil || cur != nil {
		return cur, false, err
	}
	settings, err := s.st.Settings(ctx, th.GuildID)
	if err != nil {
		return nil, false, err
	}
	old := s.isOldPost(th, settings.OldPostInactiveHours)
	grace := settings.GraceNewHours
	if old {
		grace = settings.GraceOldHours
	}
	c, err := s.st.CreateCase(ctx, &Case{
		GuildID: th.GuildID, ForumID: th.ParentID, ThreadID: th.ID, AuthorID: th.OwnerID,
		OriginalTitle: th.Name, OriginalTagIDs: append([]string(nil), th.AppliedTags...),
		Violations: storeViolations(ins.detect, vs), Plan: ins.plan,
		Deadline:  s.now().Add(time.Duration(grace) * time.Hour).UnixMilli(),
		IsOldPost: old, WasArchived: isArchived(th), LLMDriven: llmDriven(ins, vs),
		LLMReason: engine.SummarizeJudgement(ins.judgement),
	})
	if err != nil {
		return nil, false, err
	}
	s.logOp(ctx, "titleguard_case_open", map[string]any{"case": c.ID, "thread": th.ID, "title": th.Name, "violations": ruleCodes(c.Violations)})
	return c, true, nil
}

func ruleCodes(vs []StoredViolation) string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Rule)
	}
	return strings.Join(uniq(out), " ")
}

// ============================================================
// 实际动手改帖子
// ============================================================

var errRenameLimited = errors.New("改名过于频繁（Discord 限制 2 次/10 分钟），稍后重试")

func (s *service) canRename(threadID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.renames == nil {
		s.renames = map[string][]time.Time{}
	}
	now := s.now()
	var keep []time.Time
	for _, t := range s.renames[threadID] {
		if now.Sub(t) < 10*time.Minute {
			keep = append(keep, t)
		}
	}
	s.renames[threadID] = keep
	return len(keep) < 2
}

func (s *service) noteRename(threadID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.renames[threadID] = append(s.renames[threadID], s.now())
}

type applyResult struct {
	titleChanged, tagsChanged bool
	afterTags                 []string
}

func tagsAfter(before []string, plan *engine.RewritePlan) []string {
	rm := map[string]bool{}
	for _, id := range plan.RemoveTagIDs {
		rm[id] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, id := range before {
		if !rm[id] && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range plan.AddTagIDs {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]bool{}
	for _, x := range a {
		m[x] = true
	}
	for _, x := range b {
		if !m[x] {
			return false
		}
	}
	return true
}

// withUnarchived 归档帖先解归档，做完恢复归档
func (s *service) withUnarchived(ctx context.Context, th *discordgo.Channel, why string, fn func() error) error {
	was := isArchived(th)
	if was {
		f := false
		if _, err := s.api.EditChannel(ctx, th.ID, &discordgo.ChannelEdit{Archived: &f}, "标题规范："+why+"前解归档"); err != nil {
			return err
		}
	}
	err := fn()
	if was {
		t := true
		if _, e := s.api.EditChannel(ctx, th.ID, &discordgo.ChannelEdit{Archived: &t}, "标题规范："+why+"后恢复归档"); e != nil {
			s.log.Warn("标题规范：恢复归档失败", "thread", th.ID, "err", e)
		}
	}
	return err
}

// applyPlan 把方案落到帖子上，记下原值供还原
func (s *service) applyPlan(ctx context.Context, th *discordgo.Channel, plan *engine.RewritePlan, actor string, caseID int64) (applyResult, error) {
	before := append([]string(nil), th.AppliedTags...)
	after := tagsAfter(before, plan)
	wantTitle := plan.NewTitle != th.Name
	wantTags := !sameSet(after, before)
	if !wantTitle && !wantTags {
		return applyResult{}, nil
	}
	if wantTitle && !s.canRename(th.ID) {
		return applyResult{}, errRenameLimited
	}
	err := s.withUnarchived(ctx, th, "整改", func() error {
		if wantTitle {
			if _, err := s.api.EditChannel(ctx, th.ID, &discordgo.ChannelEdit{Name: plan.NewTitle}, "标题规范：自动整改"); err != nil {
				return err
			}
			s.noteRename(th.ID)
		}
		if wantTags {
			t := after
			if len(t) > 5 { // Discord 单帖 TAG 上限 5 个
				t = t[:5]
			}
			if _, err := s.api.EditChannel(ctx, th.ID, &discordgo.ChannelEdit{AppliedTags: &t}, "标题规范：整理分类 TAG"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return applyResult{}, err
	}
	action := "retag"
	switch {
	case wantTitle && wantTags:
		action = "both"
	case wantTitle:
		action = "rename"
	}
	rec := ActionRecord{CaseID: caseID, ThreadID: th.ID, Action: action, BeforeTitle: th.Name, BeforeTags: before, AfterTags: after, Actor: actor}
	if wantTitle {
		rec.AfterTitle = plan.NewTitle
	}
	if err := s.st.RecordAction(ctx, th.GuildID, rec); err != nil {
		s.log.Warn("标题规范：记录改动失败", "thread", th.ID, "err", err)
	}
	s.logOp(ctx, "titleguard_apply", map[string]any{"case": caseID, "thread": th.ID, "actor": actor,
		"before_title": th.Name, "after_title": plan.NewTitle, "before_tags": before, "after_tags": after})
	return applyResult{titleChanged: wantTitle, tagsChanged: wantTags, afterTags: after}, nil
}

// revertLast 还原机器人对某个帖子最近一次未被还原的改动
func (s *service) revertLast(ctx context.Context, th *discordgo.Channel, actor string) (string, error) {
	a, err := s.st.LastAction(ctx, th.ID)
	if err != nil {
		return "", err
	}
	if a == nil {
		return "", errors.New("没有可还原的改动记录")
	}
	err = s.withUnarchived(ctx, th, "还原", func() error {
		if a.BeforeTitle != "" && a.BeforeTitle != th.Name {
			if !s.canRename(th.ID) {
				return errors.New("改名过于频繁（Discord 限制 2 次/10 分钟），请稍后再试")
			}
			if _, err := s.api.EditChannel(ctx, th.ID, &discordgo.ChannelEdit{Name: a.BeforeTitle}, "标题规范：管理组还原"); err != nil {
				return err
			}
			s.noteRename(th.ID)
		}
		if len(a.BeforeTags) > 0 {
			t := a.BeforeTags
			if _, err := s.api.EditChannel(ctx, th.ID, &discordgo.ChannelEdit{AppliedTags: &t}, "标题规范：管理组还原"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	_ = s.st.MarkReverted(ctx, a.ID)
	s.logOp(ctx, "titleguard_revert", map[string]any{"thread": th.ID, "actor": actor, "to_title": a.BeforeTitle, "to_tags": a.BeforeTags})
	title := a.BeforeTitle
	if title == "" {
		title = th.Name
	}
	return "已还原为「" + title + "」", nil
}

// ============================================================
// 通知
// ============================================================

var buttonStyles = map[string]discordgo.ButtonStyle{
	"primary": discordgo.PrimaryButton, "secondary": discordgo.SecondaryButton, "danger": discordgo.DangerButton,
}

func noticeEmbed(c *Case, tagNames map[string]string) (*discordgo.MessageEmbed, noticeContent) {
	content := buildNoticeContent(noticeInputOf(c, tagNames))
	color := 0xf0a30a
	if c.ClosedAt != 0 {
		color = 0x3ba55d
	}
	e := &discordgo.MessageEmbed{Title: content.Title, Color: color, Description: content.Description,
		Footer: &discordgo.MessageEmbedFooter{Text: content.Footer}}
	for _, f := range content.Fields {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: f.Name, Value: clipRunes(f.Value, 1024)})
	}
	return e, content
}

func appealRoute(c *Case) string {
	if !c.AIReviewUsed {
		return "ai"
	}
	if c.AIReviewUpheld == nil {
		return "running"
	}
	return "human"
}

// noticeComponents 通知上的按钮。结案之后只留「AI 判定依据」（作者和管理组仍可回看）。
func noticeComponents(c *Case) []discordgo.MessageComponent {
	id := fmt.Sprint(c.ID)
	aiBtn := discordgo.Button{Label: "AI 判定依据", Style: discordgo.SecondaryButton, CustomID: idAI + id, Emoji: &discordgo.ComponentEmoji{Name: "🤖"}}
	touched := c.LLMReason != "" || c.AIReviewUpheld != nil
	if c.ClosedAt != 0 {
		if !touched {
			return []discordgo.MessageComponent{}
		}
		return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{aiBtn}}}
	}
	row := []discordgo.MessageComponent{discordgo.Button{Label: "我要修改", Style: discordgo.PrimaryButton, CustomID: idFix + id,
		Emoji: &discordgo.ComponentEmoji{Name: "✏️"}}}
	if c.State == statePendingAdmin {
		row = append(row, discordgo.Button{Label: "驳回申诉", Style: discordgo.SecondaryButton, CustomID: idReject + id,
			Emoji: &discordgo.ComponentEmoji{Name: "📌"}})
	} else {
		route := appealRoute(c)
		label := map[string]string{"ai": "申请复核", "running": "AI 复核进行中", "human": "申请人工复核"}[route]
		row = append(row, discordgo.Button{Label: label, Style: discordgo.SecondaryButton, CustomID: idAppeal + id + ":" + route,
			Emoji: &discordgo.ComponentEmoji{Name: "⚖️"}, Disabled: route == "running"})
	}
	if touched {
		row = append(row, aiBtn)
	}
	row = append(row, discordgo.Button{Label: "人工覆盖", Style: discordgo.DangerButton, CustomID: idOverride + id,
		Emoji: &discordgo.ComponentEmoji{Name: "🛡️"}})
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: row}}
}

// report 试运行报告：发到 report_channel（没配就只记日志）
func (s *service) report(ctx context.Context, text string, embed *discordgo.MessageEmbed) {
	s.log.Info("标题规范试运行", "report", text)
	if s.cfg.ReportChannel == "" {
		return
	}
	m := &discordgo.MessageSend{Content: "🧪 **试运行** " + text, AllowedMentions: &discordgo.MessageAllowedMentions{}}
	if embed != nil {
		m.Embeds = []*discordgo.MessageEmbed{embed}
	}
	if _, err := s.api.Send(ctx, s.cfg.ReportChannel, m); err != nil {
		s.log.Warn("标题规范：发试运行报告失败", "err", err)
	}
}

// sendNotice 在帖子里发通知并 @ 作者。归档的老帖会先解归档、发完再归档回去。
func (s *service) sendNotice(ctx context.Context, th, forum *discordgo.Channel, c *Case) error {
	embed, _ := noticeEmbed(c, tagNamesOf(forum))
	if s.dryRun() {
		s.report(ctx, fmt.Sprintf("本来要在 <#%s> 发下面这条整改通知（案件 #%d，没有真的发）：", th.ID, c.ID), embed)
		c.State = stateNotified
		if err := s.st.SaveCase(ctx, c); err != nil {
			return err
		}
		s.logOp(ctx, "titleguard_notice_dry_run", map[string]any{"case": c.ID, "thread": th.ID})
		return nil
	}
	var msg *discordgo.Message
	err := s.withUnarchived(ctx, th, "发送整改通知", func() error {
		m := &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{embed}, Components: noticeComponents(c),
			AllowedMentions: &discordgo.MessageAllowedMentions{}}
		if c.AuthorID != "" {
			m.Content = "<@" + c.AuthorID + ">"
			m.AllowedMentions.Users = []string{c.AuthorID}
		}
		var err error
		msg, err = s.api.Send(ctx, th.ID, m)
		return err
	})
	if err != nil {
		return err
	}
	c.State, c.NoticeChannelID, c.NoticeMessageID = stateNotified, th.ID, msg.ID
	if err := s.st.SaveCase(ctx, c); err != nil {
		return err
	}
	s.logOp(ctx, "titleguard_notice", map[string]any{"case": c.ID, "thread": th.ID, "message": msg.ID, "author": c.AuthorID})
	return nil
}

// refreshNotice 案件状态变了，把原来那条通知重画一遍。消息被删了就静默跳过。
func (s *service) refreshNotice(ctx context.Context, caseID int64) {
	c, err := s.st.Case(ctx, caseID)
	if err != nil || c == nil || c.NoticeMessageID == "" {
		return
	}
	var forum *discordgo.Channel
	if c.ForumID != "" {
		forum, _ = s.api.Channel(ctx, c.ForumID)
	}
	embed, _ := noticeEmbed(c, tagNamesOf(forum))
	comps := noticeComponents(c)
	embeds := []*discordgo.MessageEmbed{embed}
	if err := s.api.EditMessage(ctx, &discordgo.MessageEdit{Channel: c.NoticeChannelID, ID: c.NoticeMessageID,
		Embeds: &embeds, Components: &comps}); err != nil {
		s.log.Debug("标题规范：刷新通知失败（可能已被删）", "case", caseID, "err", err)
	}
}

// postToThread 在帖子里发一条（归档帖先解归档）。试运行时只发报告。
func (s *service) postToThread(ctx context.Context, th *discordgo.Channel, content string) {
	if s.dryRun() {
		s.report(ctx, fmt.Sprintf("本来要在 <#%s> 发：\n%s", th.ID, content), nil)
		return
	}
	_ = s.withUnarchived(ctx, th, "发送消息", func() error {
		_, err := s.api.Send(ctx, th.ID, &discordgo.MessageSend{Content: content, AllowedMentions: &discordgo.MessageAllowedMentions{}})
		return err
	})
}

func roleMentions(ids []string) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "<@&" + id + ">"
	}
	return strings.Join(out, " ")
}

// notifyAdminPending 「有帖子需要人工处理」发到接警频道，@ 有接警能力的身份组
func (s *service) notifyAdminPending(ctx context.Context, c *Case, reason string) {
	settings, err := s.st.Settings(ctx, c.GuildID)
	if err != nil || settings.AlertChannelID == "" {
		return
	}
	text := fmt.Sprintf("⚠️ 有帖子需要人工处理：<#%s>\n标题：`%s`\n原因：%s", c.ThreadID, c.OriginalTitle, reason)
	var roles []string
	if s.alertRoles != nil {
		roles = s.alertRoles()
	}
	if len(roles) > 0 {
		text = roleMentions(roles) + "\n" + text
	}
	if s.dryRun() {
		s.report(ctx, "本来要在接警频道发：\n"+text, nil)
		return
	}
	if _, err := s.api.Send(ctx, settings.AlertChannelID, &discordgo.MessageSend{Content: text,
		AllowedMentions: &discordgo.MessageAllowedMentions{Roles: roles}}); err != nil {
		s.log.Warn("标题规范：发接警消息失败", "err", err)
	}
}

// updateFromInspection 把最新的检测结果写进案件
func updateFromInspection(c *Case, ins *inspection, vs []*engine.Violation) {
	c.Violations = storeViolations(ins.detect, vs)
	c.Plan = ins.plan
	c.LLMReason = engine.SummarizeJudgement(ins.judgement)
	c.LLMDriven = llmDriven(ins, vs)
}

// closeResolved 已合规：结案、重画通知、在帖子里说一声
func (s *service) closeResolved(ctx context.Context, th *discordgo.Channel, c *Case) error {
	if err := s.st.CloseCase(ctx, c.ID, stateResolved); err != nil {
		return err
	}
	s.logOp(ctx, "titleguard_case_resolved", map[string]any{"case": c.ID, "thread": c.ThreadID})
	if c.NoticeMessageID == "" {
		return nil // 没发过通知（试运行或还没通知），不用在帖子里说
	}
	s.refreshNotice(ctx, c.ID)
	if th != nil {
		s.postToThread(ctx, th, buildResolvedMessage())
	}
	return nil
}
