// Package policy 是权限检查。它不碰 Discord、不碰数据库，只按配置文件判断一个操作能不能做，
// 所以可以完整地写单元测试。唯一的例外是 SetScope：模块可以把某个动作的频道范围换成内存里的一份名单
// （比如搬石公投的频道，管理组在 Discord 里改，存在模块自己的表里）。bot 的每个写操作执行前都要过这里，点确认、点批准时会再过一遍。
package policy

import (
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// Subject 是一个人：用户 ID 和他「现在」的身份组。身份组必须来自 Discord 事件或实时查询，不能来自缓存或 AI。
type Subject struct {
	UserID  string
	RoleIDs []string
	IsBot   bool
}

type Request struct {
	Action  string
	Actor   Subject
	Targets []Subject
	// RoleID 加减身份组时要动的组。
	RoleID string
	// Channels 发生操作的频道，以及它的上级（帖子→论坛→类别），用来判断范围。
	Channels []string
	// ThreadOwnerID 当前帖子的帖主，帖主自助时用。
	ThreadOwnerID string
	Duration      time.Duration
	Reason        string
	Ref           string
	// RecentCount 发起人过去一小时做了几次这个动作（由调用方查数据库填）。
	RecentCount int
	// RecentTargets 发起人过去 24 小时这个动作累计动了多少人（配了 approval.daily_targets 时由调用方填）；
	// NoDailyCap 为真时（超管）不看累计上限。
	RecentTargets int
	NoDailyCap    bool
	// BatchSize 这一次要动多少人（批量动作的名单人数；不填按 Targets 算）。
	BatchSize int
	// RuleManaged 这个组有启用中的领取规则（统一「身份组领取」，管理可以在 Discord 里加）。
	// 这时自助领取、退出不再看能力表条目里 roles 白名单：条件由领取规则管，规则本身改的时候查过安全。
	RuleManaged bool
}

const (
	Direct  = "direct"
	Confirm = "confirm"
	Second  = "second"
)

type Decision struct {
	Allowed   bool
	Reason    string // 拒绝原因（给发起人看）
	Approval  string // direct / confirm / second
	Approvers []string
	Grant     string
	Rule      config.Rule
}

func deny(format string, a ...any) Decision {
	return Decision{Allowed: false, Reason: fmt.Sprintf(format, a...)}
}

var refPattern = regexp.MustCompile(`^(?:#|工单)?\s*\d{1,9}$|^https://(?:ptb\.|canary\.)?discord(?:app)?\.com/channels/\d+/\d+/\d+$`)

// ValidRef 判断工单号或消息链接的格式。
func ValidRef(s string) bool { return refPattern.MatchString(s) }

func approvalLevel(s string) int {
	switch s {
	case Direct:
		return 0
	case Second:
		return 2
	default:
		return 1
	}
}

type Engine struct {
	cfg    *config.Config
	scopes sync.Map // 动作 → func() []string，见 SetScope
}

func New(cfg *config.Config) *Engine { return &Engine{cfg: cfg} }

// SetScope 让 action 的频道范围改用 f 给的名单：能力表里这个动作「写了 scope」的条目，范围换成 f() 的结果；
// 没写 scope 的条目（全服可用）不受影响。f 返回空名单＝哪个频道都不行（不会变成全服）。
// f 会在每次检查时调用，要快、不能查数据库，并且可以被多个 goroutine 同时调用。传 nil 取消。
func (e *Engine) SetScope(action string, f func() []string) {
	if f == nil {
		e.scopes.Delete(action)
		return
	}
	e.scopes.Store(action, f)
}

// scopeOf 这条条目实际的频道范围。只在 len(r.Scope) > 0 时有意义。
func (e *Engine) scopeOf(action string, r config.Rule) []string {
	if f, ok := e.scopes.Load(action); ok {
		return f.(func() []string)()
	}
	return r.Scope
}

func anyIn(scope, channels []string) bool {
	for _, ch := range channels {
		if slices.Contains(scope, ch) {
			return true
		}
	}
	return false
}

// Rank 返回一个人的排位：0 最高；没有排位返回 -1。
func (e *Engine) Rank(s Subject) int {
	for i, r := range e.cfg.Ranks {
		if slices.Contains(r.Users, s.UserID) {
			return i
		}
		for _, id := range s.RoleIDs {
			if slices.Contains(r.Roles, id) {
				return i
			}
		}
	}
	return -1
}

// RoleRank 返回一个身份组的排位，不在 ranks 里返回 -1。
func (e *Engine) RoleRank(roleID string) int {
	for i, r := range e.cfg.Ranks {
		if slices.Contains(r.Roles, roleID) {
			return i
		}
	}
	return -1
}

// higher 判断 a 是否严格高于 b（-1 表示没有排位，最低）。
func higher(a, b int) bool {
	if a < 0 {
		return false
	}
	if b < 0 {
		return true
	}
	return a < b
}

func matches(g config.Grant, s Subject) bool {
	if slices.Contains(g.Users, s.UserID) {
		return true
	}
	for _, id := range s.RoleIDs {
		if slices.Contains(g.Roles, id) {
			return true
		}
	}
	return false
}

// Check 判断一个操作能不能做。
func (e *Engine) Check(req Request) Decision {
	label := config.ActionLabel(req.Action)
	if req.Actor.UserID == "" {
		return deny("找不到发起人")
	}
	// 0. 禁删频道（提案区等）：删帖、删首楼谁都不能用，不看能力表。
	if noDeleteActions[req.Action] && anyIn(e.cfg.NoDelete, req.Channels) {
		return deny("这个区的帖子要留档，bot 不能删帖或删首楼")
	}

	// 1. 对象检查：不能对自己、不能对 bot。「只能对排位比自己低的人」放到能力表那一步按条目判断：
	// 娱乐、自助性质的动作（搬石公投、帖主自助）不比排位，见 rankExempt。
	actorRank := e.Rank(req.Actor)
	for _, t := range req.Targets {
		if t.UserID == req.Actor.UserID && !selfAllowed(req.Action) {
			return deny("不能对自己做「%s」", label)
		}
		if t.UserID == req.Actor.UserID {
			continue // 对自己的操作（领取、查自己）不比排位
		}
		if t.IsBot {
			return deny("不能对 bot 做「%s」", label)
		}
	}
	rankWhy := ""
	for _, t := range req.Targets {
		if t.UserID == req.Actor.UserID {
			continue
		}
		if tr := e.Rank(t); tr >= 0 && !higher(actorRank, tr) {
			rankWhy = fmt.Sprintf("<@%s> 的职务不比你低，不能对他做「%s」", t.UserID, label)
			break
		}
	}

	// 2. 身份组检查：只能动比自己排位低的组；任职规则。
	if req.RoleID != "" {
		if rr := e.RoleRank(req.RoleID); rr >= 0 && !higher(actorRank, rr) && req.Action != "role_claim" && req.Action != "role_unclaim" {
			return deny("<@&%s> 不比你的职务低，你不能发或收这个组", req.RoleID)
		}
		if req.Action == "role_add" || req.Action == "role_claim" {
			for _, t := range req.Targets {
				if why := e.OfficeConflict(t.RoleIDs, req.RoleID); why != "" {
					return deny("%s", why)
				}
			}
		}
	}

	// 3. 能力表：在发起人匹配的所有条目里，找一条能通过的，取确认要求最低的。
	var best *Decision
	firstFail := ""
	found := false
	for _, g := range e.cfg.Grants {
		if !matches(g, req.Actor) {
			continue
		}
		rule, ok := g.Actions[req.Action]
		if !ok {
			continue
		}
		found = true
		if rankWhy != "" && !rankExempt(req.Action, rule) {
			if firstFail == "" {
				firstFail = rankWhy
			}
			continue
		}
		if why := e.checkRule(req, rule); why != "" {
			if firstFail == "" {
				firstFail = why
			}
			continue
		}
		d := Decision{Allowed: true, Approval: rule.Approval, Grant: g.Name, Rule: rule}
		if d.Approval == "" {
			d.Approval = Confirm
		}
		d.Approvers = rule.Approvers
		if len(d.Approvers) == 0 {
			d.Approvers = e.cfg.Approval.Approvers
		}
		if best == nil || approvalLevel(d.Approval) < approvalLevel(best.Approval) {
			best = &d
		}
	}
	if !found {
		return deny("你没有「%s」的权限", label)
	}
	if best == nil {
		return deny("%s", firstFail)
	}
	return *best
}

// noDeleteActions 在禁删频道（config no_delete）里一律不允许的动作：会让整个帖子没了的那几种。
var noDeleteActions = map[string]bool{
	"thread_delete":     true,
	"delete_first_post": true,
}

// funActions 娱乐、自助性质的动作：由成员投票或自己发起，不是正式管理处罚，
// 所以不套「同级不能用、管理组不能作为目标」的排位限制。
// 处罚、身份组、批量操作等正式管理动作不在这里，照旧比排位。
var funActions = map[string]bool{
	"selfmod_delete": true, // 搬石公投：删除搬屎消息
	"selfmod_mute":   true, // 搬石公投：禁言
}

// rankExempt 这次操作是否不比排位：娱乐/自助动作，或者命中的是帖主自助条目（own_thread，只能在自己帖子里用）。
func rankExempt(action string, r config.Rule) bool {
	return funActions[action] || r.OwnThread
}

func selfAllowed(action string) bool {
	return action == "role_claim" || action == "role_unclaim" || action == "history"
}

func (e *Engine) checkRule(req Request, r config.Rule) string {
	label := config.ActionLabel(req.Action)
	if len(r.Scope) > 0 && !anyIn(e.scopeOf(req.Action, r), req.Channels) {
		return fmt.Sprintf("你只能在指定的频道里用「%s」", label)
	}
	if r.OwnThread {
		if req.ThreadOwnerID == "" || req.ThreadOwnerID != req.Actor.UserID {
			return fmt.Sprintf("「%s」只能在你自己开的帖子里用", label)
		}
	}
	if r.Max > 0 && req.Duration > r.Max.D() {
		return fmt.Sprintf("「%s」你最多只能给 %s", label, config.HumanDuration(r.Max.D()))
	}
	if r.RequireRef && !ValidRef(req.Ref) {
		return "要填工单号或被 @ 的消息链接"
	}
	if len(r.Reasons) > 0 && !slices.Contains(r.Reasons, req.Reason) {
		return fmt.Sprintf("理由只能选：%v", r.Reasons)
	}
	if r.MaxTargets > 0 && len(req.Targets) > r.MaxTargets {
		return fmt.Sprintf("一次最多 %d 个对象", r.MaxTargets)
	}
	selfService := req.RuleManaged && (req.Action == "role_claim" || req.Action == "role_unclaim")
	if req.RoleID != "" && len(r.Roles) > 0 && !slices.Contains(r.Roles, req.RoleID) && !selfService {
		return fmt.Sprintf("你不能发或收 <@&%s>", req.RoleID)
	}
	limit := r.PerHour
	if limit == 0 {
		limit = e.cfg.Approval.PerHour[req.Action]
	}
	if limit > 0 && req.RecentCount >= limit {
		return fmt.Sprintf("「%s」每小时最多 %d 次，请稍后再试或找上级", label, limit)
	}
	if max := e.cfg.Approval.DailyTargets[req.Action]; max > 0 && !req.NoDailyCap {
		n := req.BatchSize
		if n == 0 {
			n = len(req.Targets)
		}
		if req.RecentTargets+n > max {
			return fmt.Sprintf("「%s」每人 24 小时内累计最多 %d 人（你已经 %d 人，这次 %d 人）。确实需要请找超管", label, max, req.RecentTargets, n)
		}
	}
	return ""
}

// OfficeConflict 检查给一个人加 roleID 是否违反任职规则，返回原因；没问题返回空串。
func (e *Engine) OfficeConflict(current []string, roleID string) string {
	if pre, ok := e.cfg.Offices.Prerequisites[roleID]; ok && len(pre) > 0 {
		has := false
		for _, p := range pre {
			if slices.Contains(current, p) {
				has = true
				break
			}
		}
		if !has {
			return fmt.Sprintf("没有前置身份组（%s），不能发 <@&%s>", mentionRoles(pre), roleID)
		}
	}
	for _, grp := range e.cfg.Offices.Exclusive {
		if !slices.Contains(grp, roleID) {
			continue
		}
		for _, other := range grp {
			if other != roleID && slices.Contains(current, other) {
				return fmt.Sprintf("<@&%s> 和 <@&%s> 不能兼任", roleID, other)
			}
		}
	}
	return ""
}

// Orphaned 返回因为前置组没了而应该收回的身份组。
func (e *Engine) Orphaned(current []string) []string {
	var out []string
	for role, pre := range e.cfg.Offices.Prerequisites {
		if !slices.Contains(current, role) {
			continue
		}
		ok := false
		for _, p := range pre {
			if slices.Contains(current, p) {
				ok = true
				break
			}
		}
		if !ok {
			out = append(out, role)
		}
	}
	slices.Sort(out)
	return out
}

// CanApprove 判断 approver 能不能批准 actorID 发起的、需要第二人批准的操作。
func (e *Engine) CanApprove(approver Subject, actorID string, d Decision) string {
	if approver.UserID == actorID {
		return "不能批准自己发起的操作"
	}
	if slices.Contains(d.Approvers, approver.UserID) {
		return ""
	}
	for _, id := range approver.RoleIDs {
		if slices.Contains(d.Approvers, id) {
			return ""
		}
	}
	return "你不能批准这个操作"
}

func mentionRoles(ids []string) string {
	s := ""
	for i, id := range ids {
		if i > 0 {
			s += " 或 "
		}
		s += "<@&" + id + ">"
	}
	return s
}

// Can 粗查：发起人有没有哪条能力表条目包含这个动作（不看对象、时长、理由等细则）。
// 用来决定面板里给他列哪些选项；真正执行前仍然走 Check。
func (e *Engine) Can(actor Subject, action string) bool {
	for _, g := range e.cfg.Grants {
		if _, ok := g.Actions[action]; ok && matches(g, actor) {
			return true
		}
	}
	return false
}

// CanAt 能力表里有没有一条给 actor 的 action，并且不限于自己的帖子、频道范围包含 channels 之一（没限范围也算）。
// 用来判断「管理员」这类身份（比如子区清理里能管所有帖子的人）。
func (e *Engine) CanAt(actor Subject, action string, channels []string) bool {
	for _, g := range e.cfg.Grants {
		r, ok := g.Actions[action]
		if !ok || r.OwnThread || !matches(g, actor) {
			continue
		}
		if len(r.Scope) == 0 || anyIn(e.scopeOf(action, r), channels) {
			return true
		}
	}
	return false
}

// ReasonPresets 发起人做这个动作时可选的固定理由：能力表条目里限定的理由优先，
// 没有就用全局常用理由。第二个返回值为 true 表示理由只能从这些里选。
func (e *Engine) ReasonPresets(actor Subject, action string) ([]string, bool) {
	var out []string
	free := false
	for _, g := range e.cfg.Grants {
		r, ok := g.Actions[action]
		if !ok || !matches(g, actor) {
			continue
		}
		if len(r.Reasons) == 0 {
			free = true
			continue
		}
		for _, s := range r.Reasons {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	if free || len(out) == 0 {
		for _, s := range e.cfg.Reasons {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		return out, false
	}
	return out, true
}

// Limit 面板用：发起人在这些频道（含上级）里能不能做这个动作，能的话时长上限是多少（0＝不限）。
// 只看身份、范围（scope）、时长上限，不看对象、理由、依据、次数；真正执行前仍然走 Check。
// 多条条目都能用时取最宽的上限。channels 为空时不看范围（比如还不知道在哪个频道）。
func (e *Engine) Limit(actor Subject, action string, channels []string) (bool, time.Duration) {
	ok := false
	var max time.Duration
	for _, g := range e.cfg.Grants {
		r, has := g.Actions[action]
		if !has || !matches(g, actor) {
			continue
		}
		if len(r.Scope) > 0 && len(channels) > 0 && !anyIn(e.scopeOf(action, r), channels) {
			continue
		}
		if !ok {
			ok, max = true, r.Max.D()
			continue
		}
		if r.Max.D() == 0 || max == 0 {
			max = 0
		} else if r.Max.D() > max {
			max = r.Max.D()
		}
	}
	return ok, max
}
