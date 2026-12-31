package manage

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	rolemod "github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/roles"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// 批量加减身份组。流程：
//
//	/管理 身份组 批量操作 → 逐个查一遍成员出预览 → 确认卡（能力表 role_bulk）→ 建任务 → 后台逐个处理
//	/管理 身份组 任务     → 查进度、取消、把失败的人重新发起一次
//
// 任务存在数据库里，bot 重启后接着跑；取消只停掉还没做的部分，已经改了的不撤销。

const (
	kindBulk = "role_bulk"
	opAdd    = "add"
	opRemove = "remove"

	maxInputLen = 6000
	maxBulkIDs  = 200
	scanPace    = 50 * time.Millisecond
)

func init() { core.Register(kindBulk, bulkHandler{}) }

var userIDRe = regexp.MustCompile(`^[1-9]\d{16,19}$`)

// parseIDs 解析「用户id列表」：英文逗号分隔，去重，最多 200 个。inputCount 是去重前的个数。
func parseIDs(value string) (ids []string, inputCount int, err error) {
	if strings.TrimSpace(value) == "" {
		return nil, 0, errors.New("用户ID列表不能为空。")
	}
	if len([]rune(value)) > maxInputLen {
		return nil, 0, fmt.Errorf("用户ID列表不能超过 %d 字符。", maxInputLen)
	}
	tokens := strings.Split(value, ",")
	for n, t := range tokens {
		t = strings.TrimSpace(t)
		if !userIDRe.MatchString(t) {
			return nil, 0, fmt.Errorf("第 %d 项不是合法的 Discord 用户 ID（仅接受 17–20 位十进制 Snowflake，以英文逗号分隔，不能有空项）。", n+1)
		}
		if _, perr := strconv.ParseUint(t, 10, 64); perr != nil {
			return nil, 0, fmt.Errorf("第 %d 项不是合法的 Discord 用户 ID（仅接受 17–20 位十进制 Snowflake，以英文逗号分隔，不能有空项）。", n+1)
		}
		if !slices.Contains(ids, t) {
			ids = append(ids, t)
		}
	}
	if len(ids) > maxBulkIDs {
		return nil, 0, fmt.Errorf("去重后 %d 人，单次最多 %d 人。", len(ids), maxBulkIDs)
	}
	return ids, len(tokens), nil
}

func opLabel(op string) string {
	if op == opAdd {
		return "添加"
	}
	return "移除"
}

// roleProblem 这个身份组能不能批量操作。reserved 是别的功能在管的身份组（ID → 说明）。
// botTop、actorTop 是 bot 和发起人最高身份组的位置。
func roleProblem(role *discordgo.Role, guildID string, botTop, actorTop int, reserved map[string]string) string {
	switch {
	case role == nil:
		return "目标身份组不存在。"
	case role.ID == guildID:
		return "禁止操作 @everyone。"
	case role.Managed:
		return "禁止操作 Discord 托管身份组。"
	case role.Permissions&discordgo.PermissionAdministrator != 0:
		return "禁止操作拥有 Administrator 权限的身份组。"
	}
	if why := reserved[role.ID]; why != "" {
		return why
	}
	if role.Position >= actorTop {
		return "目标身份组高于或等于操作者最高身份组（所有者也不豁免）。"
	}
	if role.Position >= botTop {
		return "目标身份组高于或等于 Bot 最高身份组。"
	}
	return ""
}

// reservedRoles 由别的功能自动发放、回收的身份组，批量操作不碰。
// ruleRoles 是领取规则里的组（含在 Discord 里新加的）。
func reservedRoles(cfg *config.Config, guildID string, ruleRoles []string) map[string]string {
	out := map[string]string{}
	if g := cfg.Guild(guildID); g != nil && g.Roles["warned"] != "" {
		out[g.Roles["warned"]] = "该身份组是处罚警告身份组，拒绝批量操作。"
	}
	for id := range cfg.RoleApply {
		out[id] = "该身份组由自助身份组或生命周期机制管理，拒绝批量操作。"
	}
	for _, id := range ruleRoles {
		out[id] = "该身份组由自助身份组或生命周期机制管理，拒绝批量操作。"
	}
	if cfg.FourWord.Enabled() {
		out[cfg.FourWord.NormalRole] = "该身份组是四字的正常身份组，拒绝批量操作。"
		out[cfg.FourWord.PenaltyRole] = "该身份组是四字的处罚身份组，拒绝批量操作。"
	}
	return out
}

func topPosition(roles []*discordgo.Role, has []string) int {
	top := 0
	for _, r := range roles {
		if slices.Contains(has, r.ID) && r.Position > top {
			top = r.Position
		}
	}
	return top
}

// checkRole 实时查服务器的身份组、bot 和发起人，判断这个身份组能不能批量操作。
func checkRole(ctx context.Context, rt *core.Runtime, guildID, roleID, actorID string) error {
	roles, err := rt.S.GuildRoles(guildID, discordgo.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("查身份组失败：%s", core.ExplainError(err))
	}
	var role *discordgo.Role
	for _, r := range roles {
		if r.ID == roleID {
			role = r
		}
	}
	actor, err := rt.Member(ctx, guildID, actorID)
	if err != nil {
		return fmt.Errorf("查成员失败：%s", core.ExplainError(err))
	}
	if actor == nil {
		return errors.New("操作者已经不在服务器里。")
	}
	botTop := 1 << 30
	if rt.S.State != nil && rt.S.State.User != nil {
		bot, err := rt.Member(ctx, guildID, rt.S.State.User.ID)
		if err != nil || bot == nil {
			return errors.New("查不到 Bot 自己的身份组，已拒绝操作。")
		}
		botTop = topPosition(roles, bot.Roles)
	}
	reserved := reservedRoles(rt.Cfg, guildID, rolemod.RuleRoleIDs(rt))
	// 荣誉组：只有 admin 能批量给、摘；admin 可以动它，即使它有领取规则
	if rt.IsHonor(ctx, roleID) {
		if why := rt.HonorDenied(ctx, core.SubjectOf(actor), roleID); why != "" {
			return errors.New(why)
		}
		delete(reserved, roleID)
	}
	if why := roleProblem(role, guildID, botTop, topPosition(roles, actor.Roles), reserved); why != "" {
		return errors.New(why)
	}
	return nil
}

// ---- 指令 ----

func onBulkStart(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, op, roleID, input, parentID, honorMode string) {
	if op != opAdd && op != opRemove {
		rt.ReplyEphemeral(i, "❌ 操作必须为添加或移除。")
		return
	}
	ids, inputCount, err := parseIDs(input)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	actor := core.SubjectOf(i.Member)
	if !rt.Policy.Can(actor, kindBulk) {
		rt.ReplyEphemeral(i, "❌ 你没有「"+config.ActionLabel(kindBulk)+"」的权限")
		return
	}
	rt.Defer(i) // 下面要逐个查成员，先回应
	if err := checkRole(ctx, rt, i.GuildID, roleID, actor.UserID); err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	// 预览：逐个查一遍现在的状态。只读，不改任何人。
	var change, already, absent, other int
	for _, id := range ids {
		m, err := rt.Member(ctx, i.GuildID, id)
		switch {
		case err != nil:
			other++
		case m == nil:
			absent++
		case slices.Contains(m.Roles, roleID) == (op == opAdd):
			already++
		default:
			change++
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(scanPace):
		}
	}
	a := &core.Action{Kind: kindBulk, RoleID: roleID, Targets: ids, Extra: map[string]string{
		"op": op, "input": strconv.Itoa(inputCount), "change": strconv.Itoa(change), "already": strconv.Itoa(already),
		"absent": strconv.Itoa(absent), "other": strconv.Itoa(other),
	}}
	if parentID != "" {
		a.Extra["parent"] = parentID
	}
	// 摘荣誉组时问一句：保留资格（默认，之后本人能在荣誉面板找回）还是撤销资格（找不回）
	if op == opRemove && honorMode == honorRevoke && rt.IsHonor(ctx, roleID) {
		a.Extra["honor"] = honorRevoke
	}
	rt.Propose(ctx, i, a)
}

func onBulkJob(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, jobID, op string) {
	if !rt.Policy.Can(core.SubjectOf(i.Member), kindBulk) {
		rt.ReplyEphemeral(i, "❌ 操作者当前没有管理权限。")
		return
	}
	rt.Defer(i)
	db := rt.Store.DB()
	if err := ensureSchema(ctx, db); err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	actorID := i.Member.User.ID
	var j *bulkJob
	var err error
	if jobID = strings.TrimSpace(jobID); jobID != "" {
		j, err = getJob(ctx, db, jobID)
		if j != nil && (j.GuildID != i.GuildID || j.ActorID != actorID) {
			j = nil // 只能看自己在这个服务器发起的任务
		}
	} else {
		j, err = latestJob(ctx, db, i.GuildID, actorID)
	}
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 查询失败："+err.Error())
		return
	}
	if j == nil {
		rt.ReplyEphemeral(i, "❌ 任务不存在，您在此服务器还没有批量身份组任务。")
		return
	}
	rows, err := jobRows(ctx, db, j.ID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 查询失败："+err.Error())
		return
	}
	switch op {
	case "retry":
		if j.active() {
			rt.ReplyEphemeral(i, "❌ 请等待原任务结束后重试失败项。")
			return
		}
		var failed []string
		for _, r := range rows {
			if r.Status == rowFailed {
				failed = append(failed, r.UserID)
			}
		}
		if len(failed) == 0 {
			rt.ReplyEphemeral(i, "❌ 此任务没有最终失败成员。未执行成员可从结果附件重新提交。")
			return
		}
		onBulkStart(ctx, rt, i, j.Action, j.RoleID, strings.Join(failed, ","), j.ID, "")
		return
	case "cancel":
		// 取消只是让任务停下，bot 暂停时也允许
		if ok, err := requestCancel(ctx, db, j.ID, time.Now()); err != nil {
			rt.ReplyEphemeral(i, "❌ 取消失败："+err.Error())
			return
		} else if ok {
			_ = rt.Store.Log(ctx, j.ID, actorID, "bulk_role_cancel_requested", nil)
			kickBulk()
		}
		j, _ = getJob(ctx, db, j.ID)
	}
	text, files := jobReport(j, rows)
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Files: files,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("发批量任务结果失败", "err", err)
	}
}

// ---- 结果展示 ----

var jobStateText = map[string]string{jobQueued: "等待中", jobRunning: "执行中", jobCompleted: "已结束", jobStopped: "安全停止", jobCancelled: "已取消"}

var failReasonText = map[string]string{
	"read_forbidden": "成员读取被拒绝", "write_forbidden": "身份组变更被拒绝（权限或层级）",
	"read_network": "成员读取网络错误", "write_network": "变更请求网络错误",
	"read_server": "成员读取服务端错误", "write_server": "变更请求服务端错误",
	"read_rate_limit": "成员读取限流", "write_rate_limit": "变更请求限流",
	"read_api_error": "其他成员读取错误", "write_api_error": "其他变更 API 错误",
	"read_role_deleted": "目标身份组已删除", "write_role_deleted": "目标身份组已删除",
	"retry_exhausted": "已达到有限尝试次数",
}

func reasonLabel(reason string) string {
	if why, ok := strings.CutPrefix(reason, "not_allowed:"); ok {
		return "不能动（" + why + "）"
	}
	if s, ok := failReasonText[reason]; ok {
		return s
	}
	return "其他错误"
}

// jobSummary 任务结果的文字。
func jobSummary(j *bulkJob, rows []bulkRow) string {
	count := map[string]int{}
	var reasons []string
	reasonN := map[string]int{}
	for _, r := range rows {
		count[r.Status]++
		if r.Status == rowFailed {
			l := reasonLabel(r.Reason)
			if reasonN[l] == 0 {
				reasons = append(reasons, l)
			}
			reasonN[l]++
		}
	}
	reasonText := "无"
	if len(reasons) > 0 {
		parts := make([]string, len(reasons))
		for n, l := range reasons {
			parts[n] = fmt.Sprintf("%s：%d", l, reasonN[l])
		}
		reasonText = strings.Join(parts, "；")
	}
	state := jobStateText[j.Status]
	if state == "" {
		state = j.Status
	}
	if j.CancelRequested && j.active() {
		state += "（已请求取消）"
	}
	pendingLabel := "未执行"
	if j.active() {
		pendingLabel = "尚未完成"
	}
	lines := []string{
		fmt.Sprintf("任务 ID：`%s`；状态：%s", j.ID, state),
		fmt.Sprintf("操作：%s；目标身份组：<@&%s>", opLabel(j.Action), j.RoleID),
		fmt.Sprintf("总人数：%d；成功（API 已确认）：%d", len(rows), count[rowSuccess]),
		fmt.Sprintf("跳过：%d（已是目标状态 %d，不在服务器 %d）", count[rowAlready]+count[rowAbsent], count[rowAlready], count[rowAbsent]),
		fmt.Sprintf("失败：%d；%s：%d", count[rowFailed], pendingLabel, count[rowPending]),
		"失败原因分类：" + reasonText,
	}
	if j.Reason != "" {
		why := j.Reason
		if l, ok := failReasonText[why]; ok {
			why = l
		}
		lines = append(lines, "任务说明："+string([]rune(why)[:min(240, len([]rune(why)))]))
	}
	if j.active() && !j.NextAt.IsZero() {
		lines = append(lines, fmt.Sprintf("下次尝试：<t:%d:R>", j.NextAt.Unix()))
	}
	lines = append(lines, fmt.Sprintf("最近更新：<t:%d:F>", j.UpdatedAt.Unix()),
		"使用 `/管理 身份组 任务` 查询或取消；「重试失败」只为失败成员生成新预览，仍需确认。")
	return strings.Join(lines, "\n")
}

// jobReport 结果文字，加上任务结束后的失败名单、未执行名单附件（逗号分隔，可以直接再贴回指令里）。
func jobReport(j *bulkJob, rows []bulkRow) (string, []*discordgo.File) {
	var files []*discordgo.File
	if !j.active() {
		var failed, pending []string
		for _, r := range rows {
			switch r.Status {
			case rowFailed:
				failed = append(failed, r.UserID)
			case rowPending:
				pending = append(pending, r.UserID)
			}
		}
		if len(failed) > 0 {
			files = append(files, &discordgo.File{Name: "failed-" + j.ID + ".txt", ContentType: "text/plain", Reader: strings.NewReader(strings.Join(failed, ","))})
		}
		if len(pending) > 0 {
			files = append(files, &discordgo.File{Name: "unexecuted-" + j.ID + ".txt", ContentType: "text/plain", Reader: strings.NewReader(strings.Join(pending, ","))})
		}
	}
	return jobSummary(j, rows), files
}

// ---- 动作 ----

type bulkHandler struct{}

func (bulkHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	op := a.Extra["op"]
	if (op != opAdd && op != opRemove) || a.RoleID == "" || len(a.Targets) == 0 {
		return policy.Request{}, errors.New("要指定操作、身份组和成员")
	}
	if len(a.Targets) > maxBulkIDs {
		return policy.Request{}, fmt.Errorf("单次最多 %d 人。", maxBulkIDs)
	}
	if err := checkRole(ctx, rt, a.GuildID, a.RoleID, actor.UserID); err != nil {
		return policy.Request{}, err
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	// 这里只带对象的 ID（用来数人数、挡住「对自己」）。每个人现在的身份组、排位、任职规则，
	// 由后台任务在动手前逐个实时查（见 liveEnv.Eligible），不在这里一次查 200 个人。
	req := policy.Request{RoleID: a.RoleID, Channels: chain, Reason: a.Reason}
	for _, id := range a.Targets {
		req.Targets = append(req.Targets, policy.Subject{UserID: id})
	}
	return req, nil
}

func (bulkHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	x := a.Extra
	lines := []string{
		"**批量身份组操作预览（尚未修改任何成员）**",
		fmt.Sprintf("操作：%s；目标身份组：<@&%s>", opLabel(x["op"]), a.RoleID),
		fmt.Sprintf("输入人数：%s；去重后人数：%d", x["input"], len(a.Targets)),
		fmt.Sprintf("实际需要修改人数：%s", x["change"]),
		fmt.Sprintf("已经处于目标状态：%s；不在服务器：%s；其他异常：%s", x["already"], x["absent"], x["other"]),
		"执行时会重新读取实际状态。",
	}
	if x["honor"] == honorRevoke {
		lines = append(lines, "🏅 荣誉资格：**撤销**（这些人的永久记录作废，之后不能在荣誉面板找回）。")
	} else if x["op"] == opRemove && rt != nil && rt.IsHonor(context.Background(), a.RoleID) {
		lines = append(lines, "🏅 荣誉资格：保留（之后本人能在荣誉面板找回；要撤销请在指令里选「荣誉资格：撤销」）。")
	}
	lines = append(lines,
		"只有您可以确认或取消。确认后使用后台任务执行；取消只停止尚未执行的部分，不撤销已完成修改。")
	if p := x["parent"]; p != "" {
		lines = append(lines, "这是任务 `"+p+"` 失败成员的重试。")
	}
	return lines
}

func (bulkHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	db := rt.Store.DB()
	if err := ensureSchema(ctx, db); err != nil {
		return "", err
	}
	j := bulkJob{ID: a.ID, GuildID: a.GuildID, ChannelID: a.ChannelID, ActorID: a.ActorID, RoleID: a.RoleID,
		Action: a.Extra["op"], ParentID: a.Extra["parent"]}
	if err := createJob(ctx, db, j, a.Targets, time.Now()); err != nil {
		return "", err
	}
	if a.Extra["honor"] == honorRevoke {
		now := time.Now()
		for _, uid := range a.Targets {
			if err := rt.Store.SetHonorRevoked(ctx, a.GuildID, uid, a.RoleID, true, a.ActorID, now); err != nil {
				rt.Log.Warn("撤销荣誉资格失败", "user", uid, "role", a.RoleID, "err", err)
			}
		}
	}
	kickBulk()
	return fmt.Sprintf("批量任务已创建，后台逐个处理 %d 人。任务 ID：`%s`\n用 `/管理 身份组 任务` 查询进度或取消；结束后结果会记在日志频道。", len(a.Targets), a.ID), nil
}

// ---- 后台 ----

var bulkKick = make(chan struct{}, 1)

// kickBulk 叫醒后台任务（有新任务、有人取消）。
func kickBulk() {
	select {
	case bulkKick <- struct{}{}:
	default:
	}
}

// liveEnv 是 bulkEnv 的真实实现。
type liveEnv struct{ rt *core.Runtime }

func (e liveEnv) Paused(ctx context.Context) bool { return e.rt.Paused(ctx) }

func (e liveEnv) Authorize(ctx context.Context, j *bulkJob) error {
	actor, err := e.rt.Subject(ctx, j.GuildID, j.ActorID)
	if err != nil {
		return fmt.Errorf("无法刷新关键权限或安全配置（%s），停止剩余操作。", classify(err))
	}
	chain, _, _ := e.rt.ChannelChain(ctx, j.ChannelID)
	d := e.rt.Policy.Check(policy.Request{Action: kindBulk, Actor: actor, RoleID: j.RoleID, Channels: chain})
	if !d.Allowed {
		return errors.New("发起人现在不能做这个操作：" + d.Reason)
	}
	return checkRole(ctx, e.rt, j.GuildID, j.RoleID, j.ActorID)
}

func (e liveEnv) Member(ctx context.Context, guildID, userID string) (*discordgo.Member, error) {
	return e.rt.Member(ctx, guildID, userID)
}

func (e liveEnv) Eligible(ctx context.Context, j *bulkJob, m *discordgo.Member) string {
	actor, err := e.rt.Subject(ctx, j.GuildID, j.ActorID)
	if err != nil {
		return "查不到发起人现在的身份组"
	}
	return memberProblem(e.rt.Policy, actor, core.SubjectOf(m), j.Action, j.RoleID)
}

// memberProblem 发起人能不能动这个成员：不能是 bot、不能是自己、对方排位要比自己低；加组时还要过任职规则。
func memberProblem(p *policy.Engine, actor, target policy.Subject, op, roleID string) string {
	if target.IsBot {
		return "对象是 bot"
	}
	if target.UserID == actor.UserID {
		return "不能对自己操作"
	}
	if tr, ar := p.Rank(target), p.Rank(actor); tr >= 0 && (ar < 0 || ar >= tr) {
		return "对方的职务不比发起人低"
	}
	if op == opAdd {
		if why := p.OfficeConflict(target.RoleIDs, roleID); why != "" {
			return "任职规则不允许"
		}
	}
	return ""
}

func (e liveEnv) Change(ctx context.Context, j *bulkJob, userID string) error {
	reason := core.AuditReason(fmt.Sprintf("批量身份组 任务 %s 发起人 %s %s", j.ID, j.ActorID, opLabel(j.Action)))
	if j.Action == opAdd {
		return e.rt.S.GuildMemberRoleAdd(j.GuildID, userID, j.RoleID, discordgo.WithContext(ctx), reason)
	}
	return e.rt.S.GuildMemberRoleRemove(j.GuildID, userID, j.RoleID, discordgo.WithContext(ctx), reason)
}

func (liveEnv) Wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// bulkLoop 后台循环：有任务就跑，没有就每 5 秒看一眼（也接着跑重启前没跑完的）。
func bulkLoop(ctx context.Context, rt *core.Runtime) {
	db := rt.Store.DB()
	env := liveEnv{rt}
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		if err := drain(ctx, db, env, time.Now, func(j *bulkJob) { bulkFinished(ctx, rt, j) }); err != nil {
			rt.Log.Warn("批量身份组任务暂停，保留断点，稍后再试", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-bulkKick:
		}
	}
}

// bulkFinished 任务结束：记日志、发到日志频道、私信发起人。
func bulkFinished(ctx context.Context, rt *core.Runtime, j *bulkJob) {
	rows, err := jobRows(ctx, rt.Store.DB(), j.ID)
	if err != nil {
		return
	}
	count := map[string]int{}
	for _, r := range rows {
		count[r.Status]++
	}
	_ = rt.Store.Log(ctx, j.ID, j.ActorID, "bulk_role_"+j.Status, map[string]any{"role": j.RoleID, "action": j.Action, "counts": count, "reason": j.Reason})
	state := jobStateText[j.Status]
	rt.Audit(j.GuildID, fmt.Sprintf("**批量加减身份组** · %s · 发起 <@%s> · %s <@&%s> · 共 %d 人：成功 %d、已是目标状态 %d、不在服务器 %d、失败 %d、未执行 %d · 编号 `%s`",
		state, j.ActorID, opLabel(j.Action), j.RoleID, len(rows), count[rowSuccess], count[rowAlready], count[rowAbsent], count[rowFailed], count[rowPending], j.ID))
	rt.DM(j.ActorID, fmt.Sprintf("你发起的批量身份组任务 `%s` %s：成功 %d、跳过 %d、失败 %d、未执行 %d。详情用 /管理 身份组 任务 查看。",
		j.ID, state, count[rowSuccess], count[rowAlready]+count[rowAbsent], count[rowFailed], count[rowPending]))
}
