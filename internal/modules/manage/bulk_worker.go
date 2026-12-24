package manage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bwmarrin/discordgo"
)

// bulkEnv 是后台任务要用到的外部能力，测试时换成假的。
type bulkEnv interface {
	// Paused bot 是否被暂停。暂停时任务原地等着，不做任何修改。
	Paused(ctx context.Context) bool
	// Authorize 发起人现在是否还有权限、身份组现在是否还能动。返回的 error 会让任务安全停止。
	Authorize(ctx context.Context, j *bulkJob) error
	// Member 实时查一个成员，不在服务器返回 nil, nil。
	Member(ctx context.Context, guildID, userID string) (*discordgo.Member, error)
	// Eligible 这个成员能不能动（排位、任职规则）。不能动返回原因。
	Eligible(ctx context.Context, j *bulkJob, m *discordgo.Member) string
	// Change 真正加或减身份组。
	Change(ctx context.Context, j *bulkJob, userID string) error
	// Wait 两次操作之间的间隔。
	Wait(ctx context.Context, d time.Duration)
}

const (
	bulkPace        = 250 * time.Millisecond
	reauthorizeEach = 25 // 每处理这么多人重新查一次发起人的权限
	maxAttempts     = 4
	maxFailures     = 3
	pausedRecheck   = 30 * time.Second
)

// classify 把 Discord 的错误分类（读成员 / 改身份组 × 权限、网络、服务端、限流、其他）。
func classify(err error) string {
	var re *discordgo.RESTError
	if errors.As(err, &re) {
		code, status := 0, 0
		if re.Message != nil {
			code = re.Message.Code
		}
		if re.Response != nil {
			status = re.Response.StatusCode
		}
		switch {
		case code == 10007:
			return "absent"
		case code == 10011:
			return "role_deleted"
		case status == 403 || code == 50013 || code == 50001:
			return "forbidden"
		case status == 429:
			return "rate_limit"
		case status >= 500 && status < 600:
			return "server"
		}
		return "api_error"
	}
	var rl *discordgo.RateLimitError
	if errors.As(err, &rl) {
		return "rate_limit"
	}
	return "network"
}

// retryDelay 第 failures 次失败后等多久再试：1 秒起翻倍，最多 30 秒。
func retryDelay(failures int) time.Duration {
	d := time.Second << min(failures, 5)
	return min(d, 30*time.Second)
}

// runJob 跑一个任务，直到跑完、被取消、被安全停止，或者需要过一会儿再来（临时错误、bot 暂停、进程退出）。
// 每个人处理前都重新查他现在的身份组，所以中断后接着跑不会重复加减。
// 返回 true 表示任务已经结束。
func runJob(ctx context.Context, db *sql.DB, env bulkEnv, j *bulkJob, now func() time.Time) (bool, error) {
	// 数据库的写入不跟着 ctx 取消：进程退出时，已经改了的人也要记下来
	dctx := context.WithoutCancel(ctx)
	if err := setRunning(dctx, db, j.ID, now()); err != nil {
		return false, err
	}
	stop := func(reason string) (bool, error) { return finishJob(dctx, db, j.ID, jobStopped, reason, now()) }
	if env.Paused(ctx) {
		return false, postpone(dctx, db, j.ID, "", "", now().Add(pausedRecheck), now())
	}
	if err := env.Authorize(ctx, j); err != nil {
		return stop(err.Error())
	}
	rows, err := jobRows(dctx, db, j.ID)
	if err != nil {
		return false, err
	}
	done := 0
	for _, row := range rows {
		if row.Status != rowPending {
			continue
		}
		if ctx.Err() != nil {
			return false, nil // 进程要退出了，任务留着，下次启动接着跑
		}
		cur, err := getJob(dctx, db, j.ID)
		if err != nil || cur == nil {
			return false, err
		}
		if cur.CancelRequested {
			return finishJob(dctx, db, j.ID, jobCancelled, "操作者取消；已完成的修改不撤销。", now())
		}
		if env.Paused(ctx) {
			return false, postpone(dctx, db, j.ID, "", "", now().Add(pausedRecheck), now())
		}
		if done > 0 && done%reauthorizeEach == 0 {
			if err := env.Authorize(ctx, j); err != nil {
				return stop(err.Error())
			}
		}
		done++
		env.Wait(ctx, bulkPace)

		// fail 处理一次错误。返回 true 表示这一轮到此为止。
		fail := func(err error, phase string) (bool, bool, error) {
			kind := classify(err)
			reason := phase + "_" + kind
			if kind == "absent" {
				return false, false, settleRow(dctx, db, j.ID, row.UserID, rowAbsent, "absent", now())
			}
			if (kind == "rate_limit" || kind == "server" || kind == "network") && row.Failures < maxFailures {
				return true, false, postpone(dctx, db, j.ID, row.UserID, reason, now().Add(retryDelay(row.Failures)), now())
			}
			if err := settleRow(dctx, db, j.ID, row.UserID, rowFailed, reason, now()); err != nil {
				return true, false, err
			}
			if kind == "forbidden" || kind == "role_deleted" {
				fin, err := stop(reason)
				return true, fin, err
			}
			return false, false, nil
		}

		m, err := env.Member(ctx, j.GuildID, row.UserID)
		if err != nil {
			if halt, fin, err := fail(err, "read"); halt || err != nil {
				return fin, err
			}
			continue
		}
		if m == nil {
			if err := settleRow(dctx, db, j.ID, row.UserID, rowAbsent, "absent", now()); err != nil {
				return false, err
			}
			continue
		}
		if slices.Contains(m.Roles, j.RoleID) == (j.Action == opAdd) {
			if err := settleRow(dctx, db, j.ID, row.UserID, rowAlready, "", now()); err != nil {
				return false, err
			}
			continue
		}
		if why := env.Eligible(ctx, j, m); why != "" {
			if err := settleRow(dctx, db, j.ID, row.UserID, rowFailed, "not_allowed:"+why, now()); err != nil {
				return false, err
			}
			continue
		}
		if row.Attempts >= maxAttempts {
			if err := settleRow(dctx, db, j.ID, row.UserID, rowFailed, "retry_exhausted", now()); err != nil {
				return false, err
			}
			continue
		}
		// 先记下「试过一次」再调 Discord：记不下来就不动手
		if err := bumpAttempt(dctx, db, j.ID, row.UserID); err != nil {
			return false, err
		}
		if err := env.Change(ctx, j, row.UserID); err != nil {
			if halt, fin, err := fail(err, "write"); halt || err != nil {
				return fin, err
			}
			continue
		}
		if err := settleRow(dctx, db, j.ID, row.UserID, rowSuccess, "", now()); err != nil {
			return false, err
		}
	}
	if ctx.Err() != nil {
		return false, nil
	}
	if cur, _ := getJob(dctx, db, j.ID); cur != nil && cur.CancelRequested {
		return finishJob(dctx, db, j.ID, jobCancelled, "操作者取消；已完成的修改不撤销。", now())
	}
	return finishJob(dctx, db, j.ID, jobCompleted, "", now())
}

// drain 把现在能跑的任务都跑一遍。onDone 在每个任务结束时调用。
func drain(ctx context.Context, db *sql.DB, env bulkEnv, now func() time.Time, onDone func(*bulkJob)) error {
	for ctx.Err() == nil {
		j, err := nextJob(ctx, db, now())
		if err != nil || j == nil {
			return err
		}
		finished, err := runJob(ctx, db, env, j, now)
		if err != nil {
			// 数据库或别的意外：过一会儿再试，不要原地打转
			_ = postpone(ctx, db, j.ID, "", "", now().Add(pausedRecheck), now())
			return fmt.Errorf("任务 %s：%w", j.ID, err)
		}
		if finished && onDone != nil {
			if cur, _ := getJob(ctx, db, j.ID); cur != nil {
				onDone(cur)
			}
		}
	}
	return nil
}
