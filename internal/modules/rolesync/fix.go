package rolesync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	dirAdd    = "add"    // 主服有、分服没有：在分服补发
	dirRemove = "remove" // 分服有、主服没有：在分服摘除
	dirLeft   = "left"   // 分服有、人已经不在主服：在分服摘除

	fixPace = 300 * time.Millisecond
	// failStop 连着失败这么多个就停：多半是 bot 没权限或 Discord 出问题，再试也一样。
	failStop = 5
)

var dirLabel = map[string]string{dirAdd: "补发", dirRemove: "摘除多余的", dirLeft: "摘除已退出主服的"}

// dirAllowed 这一对允不允许这个方向。返回空串＝允许。
func dirAllowed(p config.RoleSyncPair, dir string) string {
	switch {
	case p.Fix == config.RoleSyncNone:
		return "「" + p.Name + "」设置成只报告，bot 不会动，请手动调整"
	case dir == dirAdd && !p.CanAdd(), dir != dirAdd && !p.CanRemove():
		return "「" + p.Name + "」不允许" + dirLabel[dir]
	case dir == dirLeft && p.Warn:
		return "警告组不摘已退出主服的人（警告可能还没到期）"
	}
	return ""
}

type tally struct {
	Done, Skipped, Failed, Rest int
	Stop, LastErr               string
}

func (t tally) String() string {
	s := fmt.Sprintf("改了%d人", t.Done)
	if t.Skipped > 0 {
		s += fmt.Sprintf("，再查时已不用改%d人", t.Skipped)
	}
	if t.Failed > 0 {
		s += fmt.Sprintf("，失败%d人（%s）", t.Failed, t.LastErr)
	}
	if t.Stop != "" {
		s += fmt.Sprintf("。⚠️ %s，停下了，还剩%d人没处理", t.Stop, t.Rest)
	}
	return s
}

// fixer 逐个修复。每个人动手前两边都实时再查一次。
type fixer struct {
	api            api
	mainID, target string
	paused         func() bool
	activeWarn     func(ctx context.Context, uid string) (bool, error) // 我们自己的记录里还有没有有效警告
	log            func(uid string, err error)
	pace           time.Duration
}

func (f fixer) run(ctx context.Context, p config.RoleSyncPair, dir string, ids []string, reason string) tally {
	var t tally
	stop := func(n int, why string) tally { t.Stop, t.Rest = why, len(ids)-n; return t }
	if why := dirAllowed(p, dir); why != "" {
		return stop(0, why)
	}
	// 对照之后身份组可能被删：主服的组没了时每个人都「没有」，不能照着摘
	mainRoles, err := f.api.Roles(ctx, f.mainID)
	if err != nil {
		return stop(0, "查主服身份组失败："+core.ExplainError(err))
	}
	targetRoles, err := f.api.Roles(ctx, f.target)
	if err != nil {
		return stop(0, "查分服身份组失败："+core.ExplainError(err))
	}
	if why := rolesMissing(p, mainRoles, targetRoles); why != "" {
		return stop(0, why)
	}
	streak := 0
	for n, uid := range ids {
		if n > 0 && !core.Sleep(ctx, f.pace) || ctx.Err() != nil {
			return stop(n, "bot 关闭")
		}
		if f.paused() {
			return stop(n, "bot 被暂停")
		}
		skipped, err := f.one(ctx, p, dir, uid, reason)
		switch {
		case err != nil:
			t.Failed++
			t.LastErr = core.ExplainError(err)
			f.log(uid, err)
			if streak++; streak >= failStop {
				return stop(n+1, fmt.Sprintf("连着失败%d个", failStop))
			}
		case skipped:
			t.Skipped++
			streak = 0
		default:
			t.Done++
			f.log(uid, nil)
			streak = 0
		}
	}
	return t
}

func (f fixer) one(ctx context.Context, p config.RoleSyncPair, dir, uid, reason string) (skipped bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	why, err := need(ctx, f.api, f.mainID, f.target, p, dir, uid, time.Now())
	if err != nil {
		return false, err
	}
	if why != "" {
		return true, nil
	}
	if dir == dirAdd {
		return false, f.api.Add(ctx, f.target, uid, p.Target, reason)
	}
	if p.Warn {
		if active, err := f.activeWarn(ctx, uid); err != nil || active {
			return active, err
		}
	}
	return false, f.api.Remove(ctx, f.target, uid, p.Target, reason)
}

// ---- 确认流程 ----

const kindFix = "role_sync_fix"

func init() { core.Register(kindFix, fixHandler{}) }

// fixHandler Extra：op=fix（dir、user 可空、count）或 op=auto（on）；pair＝分服身份组 ID。
type fixHandler struct{}

func (fixHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	p, ok := pairOf(rt, a.Extra["pair"])
	if !ok {
		return policy.Request{}, errors.New("配置里没有这一对身份组")
	}
	if a.Extra["op"] == "fix" {
		if why := dirAllowed(p, a.Extra["dir"]); why != "" {
			return policy.Request{}, errors.New(why)
		}
	} else if p.Fix == config.RoleSyncNone && a.Extra["on"] == "1" {
		return policy.Request{}, errors.New(dirAllowed(p, dirAdd))
	}
	if why := rt.HonorDenied(ctx, actor, p.Main); why != "" {
		return policy.Request{}, errors.New(why)
	}
	// 按主服那个组比排位：不能用同步来发、收不比自己低的职务
	return policy.Request{RoleID: p.Main}, nil
}

func (fixHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	p, _ := pairOf(rt, a.Extra["pair"])
	if a.Extra["op"] == "auto" {
		if a.Extra["on"] != "1" {
			return []string{fmt.Sprintf("关闭「%s」的自动修复，以后只报告。", p.Name)}
		}
		return []string{
			fmt.Sprintf("打开「%s」的自动修复", p.Name),
			"每次定时对照后，以主服为准自动改分服（已退出主服的人不动）。",
			fmt.Sprintf("一次要改超过%d人时不动手，只报告。", rt.Cfg.RoleSync.AutoLimitOrDefault()),
		}
	}
	who := "对象：" + a.Extra["count"] + "人（" + a.Extra["at"] + "的对照结果）"
	if u := a.Extra["user"]; u != "" {
		who = "对象：<@" + u + ">"
	}
	return []string{
		fmt.Sprintf("**%s**：在分服%s", p.Name, dirLabel[a.Extra["dir"]]),
		who,
		"只改分服，不动主服。每个人动手前会再查一次两边现在的身份组，已经对上的跳过。",
	}
}

func (fixHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	p, ok := pairOf(rt, a.Extra["pair"])
	if !ok {
		return "", errors.New("配置里没有这一对身份组")
	}
	if a.Extra["op"] == "auto" {
		on := a.Extra["on"] == "1"
		if err := setAuto(ctx, rt, p.Target, on); err != nil {
			return "", err
		}
		if on {
			return "「" + p.Name + "」自动修复已打开", nil
		}
		return "「" + p.Name + "」自动修复已关闭", nil
	}
	dir := a.Extra["dir"]
	reason := fmt.Sprintf("身份组同步修复（以主服为准） 操作 %s 发起人 %s", a.ID, a.ActorID)
	if u := a.Extra["user"]; u != "" {
		t := newFixer(rt, a.ID, p, dir).run(ctx, p, dir, []string{u}, reason)
		if t.Failed > 0 || t.Stop != "" {
			return "", errors.New(t.String())
		}
		return fmt.Sprintf("「%s」%s <@%s>：%s", p.Name, dirLabel[dir], u, t), nil
	}
	res, bg := state.snapshot()
	if res == nil || bg == nil || res.At.UTC().Format(time.RFC3339) != a.Extra["scan"] {
		return "", errors.New("对照结果已经更新或 bot 重启过，请重新用 /身份组同步 修复")
	}
	var ids []string
	for i := range res.Diffs {
		if res.Diffs[i].Pair.Target == p.Target {
			ids = res.Diffs[i].list(dir)
		}
	}
	if !state.start() {
		return "", errors.New("正在对照或修复，等它跑完再来（结果会发到监控频道）")
	}
	guildID := a.GuildID
	rt.Go("rolesync:修复", func() {
		defer state.finish()
		t := newFixer(rt, a.ID, p, dir).run(bg, p, dir, ids, reason)
		_ = rt.Store.Log(context.WithoutCancel(bg), a.ID, a.ActorID, "role_sync_fix", map[string]any{"pair": p.Name, "dir": dir, "tally": t})
		rt.Audit(guildID, fmt.Sprintf("🔧 **身份组同步修复完成** · %s · %s · %s · 编号 `%s`", p.Name, dirLabel[dir], t, a.ID))
	})
	return fmt.Sprintf("「%s」%s：%d人，已开始，跑完把结果发到监控频道", p.Name, dirLabel[dir], len(ids)), nil
}

func newFixer(rt *core.Runtime, actionID string, p config.RoleSyncPair, dir string) fixer {
	mainID, target := rt.Cfg.PrimaryGuild().ID, rt.Cfg.RoleSync.Target
	return fixer{
		api: liveAPI{rt}, mainID: mainID, target: target, pace: fixPace,
		paused: func() bool { return rt.Paused(context.Background()) },
		activeWarn: func(ctx context.Context, uid string) (bool, error) {
			for _, g := range []string{mainID, target} {
				if on, err := rt.Store.ActiveWarning(ctx, g, uid, 0, time.Now()); err != nil || on {
					return on, err
				}
			}
			return false, nil
		},
		log: func(uid string, err error) {
			d := map[string]any{"guild_id": target, "user_id": uid, "role_id": p.Target, "pair": p.Name, "dir": dir}
			event := "role_sync_changed"
			if err != nil {
				event, d["error"] = "role_sync_failed", err.Error()
			}
			_ = rt.Store.Log(context.Background(), actionID, "", event, d)
		},
	}
}
