// Package rolesync 主服和分服的身份组同步监控、修复。
//
// 平时的同步由别的 bot 按事件做（有人加减身份组就跟着改另一边）。按事件做的同步会漏：bot 掉线、接口失败、
// 到期自动摘除没带上另一边，漏了就一直对不上。本模块定时把两边成员列一遍，按配置里的每一对身份组对照：
//   - 对不上的发到监控频道（bot_monitor）；
//   - /身份组同步 修复 由管理确认后改分服；
//   - /身份组同步 自动修复 按组打开后，定时对照完自动改（一次超过 auto_limit 人就不动，只报告）。
//
// 一律以主服为准，只改分服。每个人动手前两边都实时再查；身份组不存在、名单没列全时不出结果。
// 权限：对照、查人看 role_sync_view，修复和开关看 role_sync_fix；另外按主服那个组比排位，荣誉组只有 admin 能动。
package rolesync

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	cmdName    = "身份组同步"
	actView    = "role_sync_view"
	autoKey    = "rolesync:auto"
	firstDelay = 10 * time.Minute // 启动后过一会再跑第一次，错开启动时的其他扫描
	checkPace  = 200 * time.Millisecond
	// staleAfter 对照结果超过这么久就不拿来修复，要重新对照。
	staleAfter = 24 * time.Hour
)

// state 整个进程共用：同一时间只跑一个对照或批量修复，留着最近一次对照结果给修复用。
var state jobState

type jobState struct {
	mu   sync.Mutex
	busy bool
	last *result
	bg   context.Context // 模块的 ctx：后台任务跟着 bot 一起停
}

func (s *jobState) start() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy {
		return false
	}
	s.busy = true
	return true
}
func (s *jobState) finish() { s.mu.Lock(); s.busy = false; s.mu.Unlock() }
func (s *jobState) snapshot() (*result, context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last, s.bg
}
func (s *jobState) setLast(r *result)              { s.mu.Lock(); s.last = r; s.mu.Unlock() }
func (s *jobState) setContext(ctx context.Context) { s.mu.Lock(); s.bg = ctx; s.mu.Unlock() }

type Module struct {
	core.Base
	on bool
}

func New(cfg *config.Config) *Module { return &Module{on: cfg != nil && cfg.RoleSync.Enabled} }

func (*Module) Name() string { return "rolesync" }

func pairOf(rt *core.Runtime, target string) (config.RoleSyncPair, bool) {
	for _, p := range rt.Cfg.RoleSync.Pairs {
		if p.Target == target || p.Name == target {
			return p, true
		}
	}
	return config.RoleSyncPair{}, false
}

// ---- 自动修复开关：存库，默认全关 ----

func autoPairs(ctx context.Context, rt *core.Runtime) ([]string, error) {
	v, err := rt.Store.Get(ctx, autoKey)
	if err != nil || v == "" {
		return nil, err
	}
	var ids []string
	err = json.Unmarshal([]byte(v), &ids)
	return ids, err
}

func setAuto(ctx context.Context, rt *core.Runtime, target string, on bool) error {
	ids, err := autoPairs(ctx, rt)
	if err != nil {
		return err
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == target })
	if on {
		ids = append(ids, target)
	}
	b, _ := json.Marshal(ids)
	return rt.Store.Set(ctx, autoKey, string(b))
}

// ---- 定时对照 ----

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if !m.on {
		return
	}
	state.setContext(ctx)
	every := rt.Cfg.RoleSync.Interval.D()
	if every <= 0 {
		return
	}
	t := time.NewTimer(firstDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !rt.Paused(ctx) && state.start() {
			func() {
				defer rt.Recover("rolesync:定时对照")
				defer state.finish()
				runScan(ctx, rt, false)
			}()
		}
		t.Reset(every)
	}
}

// runScan 对照一遍、报告、按开关自动修复。调用前要先 state.start()。
func runScan(ctx context.Context, rt *core.Runtime, manual bool) {
	mainID, target := rt.Cfg.PrimaryGuild().ID, rt.Cfg.RoleSync.Target
	a := liveAPI{rt}
	paused := func() bool { return rt.Paused(ctx) }
	res, err := scan(ctx, a, mainID, target, rt.Cfg.RoleSync.Pairs, paused, pagePace, time.Now())
	if err != nil {
		rt.Log.Warn("身份组对照没跑完", "err", err)
		if ctx.Err() == nil {
			rt.Audit(mainID, "⚠️ **主服和分服身份组对照没跑完**："+err.Error())
		}
		return
	}
	recheck(ctx, a, mainID, target, res, checkPace)
	state.setLast(res)
	counts := map[string][4]int{}
	for i := range res.Diffs {
		d := &res.Diffs[i]
		counts[d.Pair.Name] = [4]int{len(d.Add), len(d.Remove), len(d.Left), len(d.Rejoin)}
	}
	rt.Log.Info("身份组对照结束", "main", res.Main, "target", res.Target, "took", res.Took, "counts", counts)
	_ = rt.Store.Log(context.WithoutCancel(ctx), core.NewID(), "", "role_sync_scan", map[string]any{
		"main": res.Main, "target": res.Target, "seconds": int(res.Took.Seconds()), "add_remove_left_rejoin": counts})
	if manual || res.hasDrift() {
		lines := reportLines(res)
		if res.hasDrift() {
			lines = append(lines, "修复用 /身份组同步 修复，看某个人用 /身份组同步 查人。")
		}
		for _, msg := range chunk(lines, msgBytes) {
			rt.Audit(mainID, msg)
		}
	}
	autoFix(ctx, rt, res)
}

// autoFix 打开了自动修复的组，把补发和摘除做掉。人数超过上限的不动。
func autoFix(ctx context.Context, rt *core.Runtime, res *result) {
	on, err := autoPairs(ctx, rt)
	if err != nil {
		rt.Log.Warn("读自动修复开关失败，这次不自动修复", "err", err)
		return
	}
	mainID := rt.Cfg.PrimaryGuild().ID
	for i := range res.Diffs {
		d := &res.Diffs[i]
		if d.Missing != "" || !slices.Contains(on, d.Pair.Target) {
			continue
		}
		todo := autoPlan(d)
		n := 0
		for _, dir := range todo {
			n += len(d.list(dir))
		}
		if n == 0 {
			continue
		}
		if limit := rt.Cfg.RoleSync.AutoLimitOrDefault(); n > limit {
			rt.Audit(mainID, fmt.Sprintf("⚠️ 「%s」要改%d人，超过自动修复上限%d人，没有动。确认没问题请用 /身份组同步 修复。", d.Pair.Name, n, limit))
			continue
		}
		for _, dir := range todo {
			id := core.NewID()
			t := newFixer(rt, id, d.Pair, dir).run(ctx, d.Pair, dir, d.list(dir), "身份组同步自动修复（以主服为准） 编号 "+id)
			rt.Audit(mainID, fmt.Sprintf("🔧 **身份组自动修复** · %s · %s · %s · 编号 `%s`", d.Pair.Name, dirLabel[dir], t, id))
		}
	}
}

// autoPlan 自动修复要做哪几个方向：允许的、有人要动的。已退出主服的不自动动。
func autoPlan(d *pairDiff) []string {
	var out []string
	for _, dir := range []string{dirAdd, dirRemove} {
		if len(d.list(dir)) > 0 && dirAllowed(d.Pair, dir) == "" {
			out = append(out, dir)
		}
	}
	return out
}

// ---- 指令 ----

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	if !m.on {
		return nil
	}
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	pair := func() *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "身份组", Description: "从列表里选", Required: true, Autocomplete: true}
	}
	return []*discordgo.ApplicationCommand{{
		Name: cmdName, Description: "主服和分服的身份组同步：对照、查人、修复（以主服为准，只改分服）",
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageRoles),
		Options: []*discordgo.ApplicationCommandOption{
			sub("对照", "把两边成员列一遍，看哪些身份组对不上（要跑十几分钟，结果发到监控频道）"),
			sub("查人", "看一个人在两边的身份组对不对得上",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: "成员", Description: "要查的人（不在本服的填用户 ID）", Required: true}),
			sub("修复", "按主服的身份组改分服（先出确认卡）", pair(),
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "方向", Description: "补发还是摘除", Required: true,
					Choices: []*discordgo.ApplicationCommandOptionChoice{
						{Name: "补发：主服有、分服没有", Value: dirAdd},
						{Name: "摘除：分服有、主服没有", Value: dirRemove},
						{Name: "摘除：分服有、人已退出主服", Value: dirLeft},
					}},
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: "成员", Description: "只改这一个人；不填＝最近一次对照里的全部"}),
			sub("自动修复", "打开后每次定时对照完自动修复这个组", pair(),
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: "打开", Description: "是＝打开，否＝关闭", Required: true}),
		},
	}}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.ApplicationCommandData().Name != cmdName {
		return false
	}
	allowed := m.on && i.Member != nil && i.Member.User != nil &&
		(rt.Policy.Can(core.SubjectOf(i.Member), actView) || rt.Policy.Can(core.SubjectOf(i.Member), kindFix))
	sub, o := core.Options(i)
	if i.Type == discordgo.InteractionApplicationCommandAutocomplete {
		choices := []*discordgo.ApplicationCommandOptionChoice{}
		if allowed {
			choices = pairChoices(rt.Cfg.RoleSync.Pairs, o.String("身份组"))
		}
		if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionApplicationCommandAutocompleteResult,
			Data: &discordgo.InteractionResponseData{Choices: choices}}); err != nil {
			rt.Log.Warn("回应身份组补全失败", "err", core.ExplainError(err))
		}
		return true
	}
	if !allowed {
		rt.ReplyEphemeral(i, "❌ 你没有「"+config.ActionLabel(actView)+"」的权限")
		return true
	}
	switch sub {
	case "对照":
		m.onScan(rt, i)
	case "查人":
		onCheck(ctx, rt, i, o.ID("成员"))
	case "修复":
		onFix(ctx, rt, i, o.String("身份组"), o.String("方向"), o.ID("成员"))
	case "自动修复":
		on := "0"
		if o.Bool("打开") {
			on = "1"
		}
		p, ok := pairOf(rt, o.String("身份组"))
		if !ok {
			rt.ReplyEphemeral(i, "❌ 没有这个身份组，请从列表里选。")
			return true
		}
		if on == "1" && rt.Cfg.RoleSync.Interval <= 0 {
			rt.ReplyEphemeral(i, "❌ 没有开定时对照（role_sync.interval），自动修复不会跑。")
			return true
		}
		rt.Propose(ctx, i, &core.Action{Kind: kindFix, Extra: map[string]string{"op": "auto", "pair": p.Target, "on": on}})
	}
	return true
}

func pairChoices(pairs []config.RoleSyncPair, typed string) []*discordgo.ApplicationCommandOptionChoice {
	typed = strings.ToLower(strings.TrimSpace(typed))
	out := []*discordgo.ApplicationCommandOptionChoice{}
	for _, p := range pairs {
		if len(out) == 25 {
			break
		}
		if !strings.Contains(strings.ToLower(p.Name), typed) {
			continue
		}
		name := p.Name
		if p.Fix == config.RoleSyncNone {
			name += "（只报告）"
		}
		out = append(out, &discordgo.ApplicationCommandOptionChoice{Name: name, Value: p.Target})
	}
	return out
}

func (m *Module) onScan(rt *core.Runtime, i *discordgo.InteractionCreate) {
	_, bg := state.snapshot()
	switch {
	case bg == nil:
		rt.ReplyEphemeral(i, "bot 刚启动，请稍后再试。")
		return
	case rt.Paused(bg):
		rt.ReplyEphemeral(i, "bot 已暂停。")
		return
	case !state.start():
		rt.ReplyEphemeral(i, "已经在对照或修复了，结果会发到监控频道。")
		return
	}
	rt.Go("rolesync:手动对照", func() {
		defer state.finish()
		runScan(bg, rt, true)
	})
	rt.ReplyEphemeral(i, "开始对照，大概要十几分钟，结果发到监控频道。")
}

func onCheck(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, uid string) {
	rt.Defer(i)
	mm, err := rt.Member(ctx, rt.Cfg.PrimaryGuild().ID, uid)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 查主服成员失败："+core.ExplainError(err))
		return
	}
	tm, err := rt.Member(ctx, rt.Cfg.RoleSync.Target, uid)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 查分服成员失败："+core.ExplainError(err))
		return
	}
	rt.ReplyEphemeral(i, checkText(rt.Cfg.RoleSync.Pairs, uid, mm, tm))
}

// checkText 一个人在两边的对照。
func checkText(pairs []config.RoleSyncPair, uid string, mm, tm *discordgo.Member) string {
	who := "<@" + uid + ">"
	switch {
	case mm == nil && tm == nil:
		return who + " 两边都不在。"
	case tm == nil:
		return who + " 不在分服，不用同步。"
	}
	var same, add, extra []string
	for _, p := range pairs {
		inMain := mm != nil && slices.Contains(mm.Roles, p.Main)
		inTarget := slices.Contains(tm.Roles, p.Target)
		switch {
		case inMain && inTarget:
			same = append(same, p.Name)
		case inMain:
			add = append(add, p.Name)
		case inTarget:
			extra = append(extra, p.Name)
		}
	}
	lines := []string{who}
	if mm == nil {
		lines[0] += "（已不在主服）"
	}
	line := func(label string, names []string) {
		if len(names) > 0 {
			lines = append(lines, label+"："+strings.Join(names, "、"))
		}
	}
	line("⚠️ 主服有、分服没有", add)
	line("⚠️ 分服有、主服没有", extra)
	line("两边都有", same)
	if len(add)+len(extra) == 0 {
		lines = append(lines, "✅ 没有对不上的。")
	}
	return strings.Join(lines, "\n")
}

func onFix(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, pair, dir, uid string) {
	p, ok := pairOf(rt, pair)
	if !ok {
		rt.ReplyEphemeral(i, "❌ 没有这个身份组，请从列表里选。")
		return
	}
	x := map[string]string{"op": "fix", "pair": p.Target, "dir": dir, "user": uid}
	if uid == "" {
		res, _ := state.snapshot()
		if res == nil || time.Since(res.At) > staleAfter {
			rt.ReplyEphemeral(i, "❌ 还没有最近24小时内的对照结果，先用 /身份组同步 对照。")
			return
		}
		n := 0
		for k := range res.Diffs {
			if res.Diffs[k].Pair.Target == p.Target {
				n = len(res.Diffs[k].list(dir))
			}
		}
		if n == 0 {
			rt.ReplyEphemeral(i, fmt.Sprintf("最近一次对照里，「%s」没有要%s的人。", p.Name, dirLabel[dir]))
			return
		}
		x["count"] = strconv.Itoa(n)
		x["scan"] = res.At.UTC().Format(time.RFC3339)
		x["at"] = fmt.Sprintf("<t:%d:t>", res.At.Unix())
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindFix, Extra: x})
}
