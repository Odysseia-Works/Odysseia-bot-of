package punish

// 禁言时同时附加警告（TPB 的「警告时长」参数）。
//
// 附加的警告放在禁言操作的 Extra["warn_seconds"] 里，和禁言共用一张确认卡、一个操作编号。
// 权限：core 只按禁言查能力表，所以在 memberAction.Request 里再按 warn 的规则查一遍
// （每次查权限，包括点确认、点批准时，都会走到 Request），不满足就报错，整个操作不执行。

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const extraWarn = "warn_seconds"

// parseWarnDuration 解析「同时警告」的时长。空、0、「无」「不警告」表示不附加警告。
func parseWarnDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	switch s {
	case "", "0", "无", "不警告", "-":
		return 0, nil
	}
	return config.ParsePunishDuration(s)
}

func setAttachedWarn(a *core.Action, d time.Duration) {
	if a.Extra == nil {
		a.Extra = map[string]string{}
	}
	if d <= 0 {
		delete(a.Extra, extraWarn)
		return
	}
	a.Extra[extraWarn] = strconv.FormatInt(int64(d/time.Second), 10)
}

// attachedWarn 返回禁言时附加的警告时长，没有返回 0。
func attachedWarn(a *core.Action) time.Duration {
	if a.Kind != "timeout" {
		return 0
	}
	n, err := strconv.ParseInt(a.Extra[extraWarn], 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// warnActionOf 由禁言操作派生出附加的警告操作（同一个操作编号、理由、依据）。
func warnActionOf(a *core.Action, w time.Duration) *core.Action {
	wa := *a
	wa.Kind = "warn"
	wa.Duration = w
	wa.Extra = map[string]string{}
	for k, v := range a.Extra {
		if k != extraWarn {
			wa.Extra[k] = v
		}
	}
	return &wa
}

func approvalLevel(s string) int {
	switch s {
	case policy.Direct:
		return 0
	case policy.Second:
		return 2
	default:
		return 1
	}
}

// checkAttachedWarn 附加警告要同时满足能力表里 warn 的规则（有没有警告权限、时长上限、
// 必填依据、限定理由、频道范围、每小时次数），而且 warn 要求的确认方式不能比禁言更严，
// 否则禁言的确认流程会绕过警告该有的第二人批准。base 是禁言的权限请求。
func checkAttachedWarn(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject, base policy.Request) error {
	return checkAttachedWarnAs(ctx, rt, attachedWarn(a), actor, base, "timeout", "warn")
}

// checkAttachedWarnAs 同 checkAttachedWarn，动作名可换（中层面板用 mid_timeout、mid_warn）。w 是附加警告的时长。
func checkAttachedWarnAs(ctx context.Context, rt *core.Runtime, w time.Duration, actor policy.Subject, base policy.Request, timeoutKind, warnKind string) error {
	if w <= 0 {
		return nil
	}
	since := time.Now().Add(-time.Hour)
	wreq := base
	wreq.Action, wreq.Actor, wreq.Duration = warnKind, actor, w
	n, err := rt.Store.CountRecent(ctx, actor.UserID, warnKind, since)
	if err != nil {
		return err
	}
	wreq.RecentCount = n
	wd := rt.Policy.Check(wreq)
	if !wd.Allowed {
		return fmt.Errorf("同时警告不行：%s", wd.Reason)
	}

	treq := base
	treq.Action, treq.Actor = timeoutKind, actor
	if n, err = rt.Store.CountRecent(ctx, actor.UserID, timeoutKind, since); err != nil {
		return err
	}
	treq.RecentCount = n
	if td := rt.Policy.Check(treq); td.Allowed && approvalLevel(wd.Approval) > approvalLevel(td.Approval) {
		return fmt.Errorf("你的警告需要比禁言更严格的确认，不能和禁言一起提交，请禁言后单独发起警告")
	}
	return nil
}
