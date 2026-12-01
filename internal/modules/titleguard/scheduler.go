package titleguard

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// 后台调度，每分钟一轮：
//  1. 把刚检出、还没通知的案件发出通知
//  2. 到期复查：作者改好了就结案；没改好且能自动整改的就动手；定不了的转人工
//  3. 驱动整改队列：快队列（活跃帖 + 近期归档）一批 50 个歇 30 分钟；慢队列（沉寂老帖）5 分钟一个。
//     发通知一定会顶帖，所以必须限速。

const (
	tickEvery = time.Minute
	// laneBudget 一轮里最多花在一条队列上的时间，剩下的留到下一轮
	laneBudget = 45 * time.Second
)

type laneState struct {
	fastCount   int
	fastStarted time.Time
	lastSlow    time.Time
}

// processUnnotified 发通知。必须走完整检测（含模型）再发，否则通知里只能写「不知道怎么办」。
func (s *service) processUnnotified(ctx context.Context) {
	list, err := s.st.UnnotifiedCases(ctx, 10)
	if err != nil {
		s.log.Warn("标题规范：读未通知案件失败", "err", err)
		return
	}
	for _, c := range list {
		if ctx.Err() != nil {
			return
		}
		th, forum := s.fetchThread(ctx, c.ThreadID)
		if th == nil {
			_ = s.st.CloseCase(ctx, c.ID, stateFailed)
			continue
		}
		ins, err := s.inspect(ctx, th, forum, inspectOpts{})
		if err != nil {
			s.log.Warn("标题规范：检测失败", "thread", th.ID, "err", err)
			continue
		}
		vs := effectiveViolations(ins)
		if ins.skipped != "" || len(vs) == 0 {
			_ = s.st.CloseCase(ctx, c.ID, stateResolved)
			continue
		}
		updateFromInspection(c, ins, vs)
		if ins.llmPending {
			c.State, c.Deadline = statePendingAdmin, 0
			_ = s.st.SaveCase(ctx, c)
			s.notifyAdminPending(ctx, c, "需要语义判定但暂时无法取得结论")
			continue
		}
		authorGone := c.AuthorID == ""
		if !authorGone {
			m, err := s.api.Member(ctx, c.GuildID, c.AuthorID)
			authorGone = err == nil && m == nil
		}
		if authorGone {
			// 作者已退服/找不到人 → 跳过通知，直接进整改流程
			c.State, c.Deadline = stateNotified, s.nowMs()
			_ = s.st.SaveCase(ctx, c)
			s.logOp(ctx, "titleguard_author_gone", map[string]any{"case": c.ID, "thread": th.ID})
			continue
		}
		if err := s.sendNotice(ctx, th, forum, c); err != nil {
			s.log.Warn("标题规范：发送通知失败", "thread", th.ID, "err", err)
			_ = s.st.SaveCase(ctx, c)
		}
	}
}

// processDue 到期复查
func (s *service) processDue(ctx context.Context) {
	list, err := s.st.DueCases(ctx, s.nowMs(), 10)
	if err != nil {
		s.log.Warn("标题规范：读到期案件失败", "err", err)
		return
	}
	for _, c := range list {
		if ctx.Err() != nil {
			return
		}
		s.processDueCase(ctx, c)
	}
}

func (s *service) processDueCase(ctx context.Context, c *Case) {
	th, forum := s.fetchThread(ctx, c.ThreadID)
	if th == nil {
		_ = s.st.CloseCase(ctx, c.ID, stateFailed)
		return
	}
	settings, err := s.st.Settings(ctx, c.GuildID)
	if err != nil {
		return
	}
	ins, err := s.inspect(ctx, th, forum, inspectOpts{})
	if err != nil {
		s.log.Warn("标题规范：检测失败", "thread", th.ID, "err", err)
		return
	}
	vs := effectiveViolations(ins)
	if ins.skipped != "" || len(vs) == 0 {
		_ = s.closeResolved(ctx, th, c)
		return
	}
	updateFromInspection(c, ins, vs)
	plan := ins.plan
	pend := func(reason string, alert bool) {
		c.State, c.Deadline = statePendingAdmin, 0
		_ = s.st.SaveCase(ctx, c)
		s.logOp(ctx, "titleguard_case_pending", map[string]any{"case": c.ID, "thread": c.ThreadID, "reason": reason})
		if alert {
			s.notifyAdminPending(ctx, c, reason)
		}
		s.refreshNotice(ctx, c.ID)
	}
	if !settings.AutoFixEnabled {
		pend("自动整改未开启", false) // 总闸没开：只记录不动手
		return
	}
	if llmDriven(ins, vs) && settings.LLMNeedsConfirm {
		pend("需要管理组确认后才会执行", true)
		return
	}
	if plan == nil || !plan.AutoFixable {
		reason := "无法自动判断"
		if plan != nil && plan.BlockedReason != "" {
			reason = plan.BlockedReason
		}
		pend(reason, true)
		return
	}
	names := tagNamesOf(forum)
	if s.dryRun() {
		s.report(ctx, fmt.Sprintf("<#%s> 期限已到（案件 #%d），本来要做下面的整改（没有真的改）：\n%s", th.ID, c.ID,
			buildDoneMessage(plan.NewTitle != th.Name, plan.NewTitle, idsToNames(plan.RemoveTagIDs, names, ""), idsToNames(plan.AddTagIDs, names, "多路线"))), nil)
		_ = s.st.SaveCase(ctx, c)
		_ = s.st.CloseCase(ctx, c.ID, stateDryRun)
		s.logOp(ctx, "titleguard_apply_dry_run", map[string]any{"case": c.ID, "thread": th.ID, "new_title": plan.NewTitle,
			"remove_tags": plan.RemoveTagIDs, "add_tags": plan.AddTagIDs})
		return
	}
	res, err := s.applyPlan(ctx, th, plan, "bot", c.ID)
	if err != nil {
		if errors.Is(err, errRenameLimited) {
			c.Deadline = s.now().Add(15 * time.Minute).UnixMilli() // 临时失败：往后推 15 分钟再试
			_ = s.st.SaveCase(ctx, c)
			return
		}
		c.State, c.Deadline = stateFailed, 0
		_ = s.st.SaveCase(ctx, c)
		s.logOp(ctx, "titleguard_apply_failed", map[string]any{"case": c.ID, "thread": th.ID, "err": err.Error()})
		s.notifyAdminPending(ctx, c, "自动整改失败："+err.Error())
		return
	}
	_ = s.st.SaveCase(ctx, c)
	_ = s.st.CloseCase(ctx, c.ID, stateResolved)
	s.refreshNotice(ctx, c.ID)
	var rm, add []string
	if res.tagsChanged {
		rm, add = idsToNames(plan.RemoveTagIDs, names, ""), idsToNames(plan.AddTagIDs, names, "")
	}
	s.postToThread(ctx, th, buildDoneMessage(res.titleChanged, plan.NewTitle, rm, add))
}

func idsToNames(ids []string, names map[string]string, def string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		d := def
		if d == "" {
			d = id
		}
		out = append(out, nameOr(names, id, d))
	}
	return out
}

// processFastLane 快队列：一批 N 个，发满就歇 M 分钟。「跳过」不占配额、也不当成队列空。
func (s *service) processFastLane(ctx context.Context, guildID string, ls *laneState, settings Settings) {
	size := max(1, settings.FastBatchSize)
	pause := time.Duration(max(0, settings.FastBatchPauseMinutes)) * time.Minute
	now := s.now()
	if ls.fastCount >= size {
		if now.Sub(ls.fastStarted) < pause {
			return
		}
		ls.fastCount = 0
		ls.fastStarted = now
	}
	if ls.fastCount == 0 {
		ls.fastStarted = now
	}
	deadline := time.Now().Add(laneBudget)
	for ls.fastCount < size {
		r := s.runBackfillTick(ctx, guildID, "fast")
		if r == tickEmpty {
			return
		}
		if r == tickDone {
			ls.fastCount++
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return
		}
	}
}

// processSlowLane 慢队列：老老实实 N 分钟一个
func (s *service) processSlowLane(ctx context.Context, guildID string, ls *laneState, settings Settings) {
	interval := time.Duration(max(1, settings.QueueIntervalMinutes)) * time.Minute
	now := s.now()
	if now.Sub(ls.lastSlow) < interval {
		return
	}
	deadline := time.Now().Add(laneBudget)
	for {
		r := s.runBackfillTick(ctx, guildID, "slow")
		if r == tickEmpty {
			return
		}
		if r == tickDone {
			ls.lastSlow = now
			return
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return
		}
	}
}

// tick 一轮调度。紧急暂停或总开关关着时什么都不做。
func (s *service) tick(ctx context.Context, ls *laneState) {
	if s.paused != nil && s.paused(ctx) {
		return
	}
	settings, err := s.st.Settings(ctx, s.guild)
	if err != nil || !settings.Enabled {
		return
	}
	s.processUnnotified(ctx)
	s.processDue(ctx)
	if !settings.QueuePaused {
		s.processFastLane(ctx, s.guild, ls, settings)
		s.processSlowLane(ctx, s.guild, ls, settings)
	}
}

func (s *service) runScheduler(ctx context.Context) {
	if n, err := s.st.RecoverInterruptedAIReviews(ctx); err == nil && n > 0 {
		s.log.Warn("标题规范：进程中断时还在跑的 AI 复核已转交人工", "n", n)
	}
	ls := &laneState{}
	// 启动后先等一会儿再跑第一轮，让网关缓存先填好
	select {
	case <-ctx.Done():
		return
	case <-time.After(30 * time.Second):
	}
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		s.safeTick(ctx, ls)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *service) safeTick(ctx context.Context, ls *laneState) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("标题规范：调度器出错", "panic", r)
		}
	}()
	s.tick(ctx, ls)
}

// ---------- 整改队列单步 ----------

const (
	tickDone    = "done"
	tickSkipped = "skipped"
	tickEmpty   = "empty"
)

// runBackfillTick 从队列取一个帖子，过一遍完整检测（含模型）后建案。真正发通知由 processUnnotified 做。
func (s *service) runBackfillTick(ctx context.Context, guildID, lane string) string {
	item, err := s.st.NextQueueItem(ctx, guildID, lane)
	if err != nil || item == nil {
		return tickEmpty
	}
	th, forum := s.fetchThread(ctx, item.ThreadID)
	if th == nil {
		_ = s.st.FinishQueueItem(ctx, guildID, item.ThreadID, "skipped", "帖子已不存在")
		return tickSkipped
	}
	ins, err := s.inspect(ctx, th, forum, inspectOpts{})
	if err != nil {
		_ = s.st.FinishQueueItem(ctx, guildID, item.ThreadID, "failed", err.Error())
		s.log.Warn("标题规范：队列整改失败", "thread", item.ThreadID, "err", err)
		return tickSkipped
	}
	if ins.skipped != "" {
		_ = s.st.FinishQueueItem(ctx, guildID, item.ThreadID, "skipped", ins.skipped)
		return tickSkipped
	}
	if len(effectiveViolations(ins)) == 0 {
		_ = s.st.FinishQueueItem(ctx, guildID, item.ThreadID, "skipped", "复查已合规")
		_ = s.st.MarkClean(ctx, guildID, item.ForumID, []string{item.ThreadID})
		return tickSkipped
	}
	c, created, err := s.openCaseFor(ctx, ins)
	if err != nil {
		_ = s.st.FinishQueueItem(ctx, guildID, item.ThreadID, "failed", err.Error())
		return tickSkipped
	}
	if c == nil || !created {
		_ = s.st.FinishQueueItem(ctx, guildID, item.ThreadID, "skipped", "已有未结案件")
		return tickSkipped
	}
	_ = s.st.FinishQueueItem(ctx, guildID, item.ThreadID, "done", "")
	return tickDone
}

// ---------- 帖子事件 ----------

// checkThread 帖子新建或标题/TAG 变了：重新判定。宽限期内又改标题的，更新方案但不重置倒计时。
func (s *service) checkThread(ctx context.Context, threadID string) {
	if s.paused != nil && s.paused(ctx) {
		return
	}
	settings, err := s.st.Settings(ctx, s.guild)
	if err != nil || !settings.Enabled {
		return
	}
	th, forum := s.fetchThread(ctx, threadID)
	if th == nil {
		return
	}
	ins, err := s.inspect(ctx, th, forum, inspectOpts{})
	if err != nil {
		s.log.Warn("标题规范：检测失败", "thread", threadID, "err", err)
		return
	}
	if ins.skipped != "" {
		return
	}
	vs := effectiveViolations(ins)
	open, err := s.st.OpenCase(ctx, th.ID)
	if err != nil {
		return
	}
	_ = s.st.UnmarkClean(ctx, th.GuildID, th.ID)
	if len(vs) == 0 {
		_ = s.st.MarkClean(ctx, th.GuildID, th.ParentID, []string{th.ID})
		if open != nil {
			_ = s.closeResolved(ctx, th, open)
		}
		return
	}
	if open != nil {
		open.OriginalTitle = th.Name
		open.OriginalTagIDs = append([]string(nil), th.AppliedTags...)
		updateFromInspection(open, ins, vs)
		_ = s.st.SaveCase(ctx, open)
		s.refreshNotice(ctx, open.ID)
		return
	}
	if c, created, err := s.openCaseFor(ctx, ins); err == nil && created {
		s.log.Info("标题规范：新建案件", "case", c.ID, "title", th.Name)
	}
}
