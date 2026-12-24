package manage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// 任务状态
const (
	jobQueued    = "queued"
	jobRunning   = "running"
	jobCompleted = "completed"
	jobStopped   = "stopped"   // 安全停止：发起人没权限了、身份组不能动了、Discord 拒绝
	jobCancelled = "cancelled" // 发起人取消
)

// 每个成员的状态
const (
	rowPending = "pending"
	rowSuccess = "success"
	rowAlready = "already" // 本来就是目标状态
	rowAbsent  = "absent"  // 不在服务器
	rowFailed  = "failed"
)

var errActiveJob = errors.New("此服务器已有进行中的批量身份组任务，请等待它结束或先取消。")

type bulkJob struct {
	ID, GuildID, ChannelID, ActorID, RoleID, Action, Status, Reason, ParentID string
	CreatedAt, UpdatedAt, FinishedAt, NextAt                                  time.Time
	CancelRequested                                                           bool
}

func (j *bulkJob) active() bool { return j.Status == jobQueued || j.Status == jobRunning }

type bulkRow struct {
	UserID, Status, Reason string
	Attempts, Failures     int
}

func ts(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

const jobCols = `id,guild_id,channel_id,actor_id,role_id,action,status,reason,parent_id,created_at,updated_at,finished_at,next_at,cancel_requested`

func scanJob(sc interface{ Scan(...any) error }) (*bulkJob, error) {
	var j bulkJob
	var c, u, f, n int64
	var cancel int
	if err := sc.Scan(&j.ID, &j.GuildID, &j.ChannelID, &j.ActorID, &j.RoleID, &j.Action, &j.Status, &j.Reason, &j.ParentID, &c, &u, &f, &n, &cancel); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	j.CreatedAt, j.UpdatedAt, j.FinishedAt, j.NextAt, j.CancelRequested = ts(c), ts(u), ts(f), ts(n), cancel != 0
	return &j, nil
}

// createJob 建任务和成员清单（一个事务）。同一个服务器已有进行中的任务时返回 errActiveJob。
func createJob(ctx context.Context, db *sql.DB, j bulkJob, ids []string, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO manage_bulk_jobs(id,guild_id,channel_id,actor_id,role_id,action,status,parent_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		j.ID, j.GuildID, j.ChannelID, j.ActorID, j.RoleID, j.Action, jobQueued, j.ParentID, now.Unix(), now.Unix()); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") || strings.Contains(err.Error(), "constraint") {
			return errActiveJob
		}
		return err
	}
	for n, id := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO manage_bulk_members(job_id,user_id,ordinal) VALUES(?,?,?)`, j.ID, id, n); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func getJob(ctx context.Context, db *sql.DB, id string) (*bulkJob, error) {
	return scanJob(db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM manage_bulk_jobs WHERE id=?`, id))
}

// latestJob 这个人在这个服务器最近的一个任务。
func latestJob(ctx context.Context, db *sql.DB, guildID, actorID string) (*bulkJob, error) {
	return scanJob(db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM manage_bulk_jobs WHERE guild_id=? AND actor_id=? ORDER BY created_at DESC, rowid DESC LIMIT 1`, guildID, actorID))
}

// nextJob 下一个该跑的任务：进行中的（含重启前没跑完的）优先，然后按创建顺序。
func nextJob(ctx context.Context, db *sql.DB, now time.Time) (*bulkJob, error) {
	return scanJob(db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM manage_bulk_jobs WHERE status IN ('queued','running') AND next_at<=? ORDER BY status='running' DESC, created_at, rowid LIMIT 1`, now.Unix()))
}

func jobRows(ctx context.Context, db *sql.DB, jobID string) ([]bulkRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT user_id,status,reason,attempts,failures FROM manage_bulk_members WHERE job_id=? ORDER BY ordinal`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []bulkRow
	for rows.Next() {
		var r bulkRow
		if err := rows.Scan(&r.UserID, &r.Status, &r.Reason, &r.Attempts, &r.Failures); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func touchJob(ctx context.Context, db *sql.DB, jobID string, now time.Time) {
	_, _ = db.ExecContext(ctx, `UPDATE manage_bulk_jobs SET updated_at=? WHERE id=?`, now.Unix(), jobID)
}

func setRunning(ctx context.Context, db *sql.DB, jobID string, now time.Time) error {
	_, err := db.ExecContext(ctx, `UPDATE manage_bulk_jobs SET status='running', next_at=0, updated_at=? WHERE id=? AND status IN ('queued','running')`, now.Unix(), jobID)
	return err
}

// settleRow 记下一个成员的最终结果。
func settleRow(ctx context.Context, db *sql.DB, jobID, userID, status, reason string, now time.Time) error {
	_, err := db.ExecContext(ctx, `UPDATE manage_bulk_members SET status=?, reason=? WHERE job_id=? AND user_id=?`, status, reason, jobID, userID)
	touchJob(ctx, db, jobID, now)
	return err
}

func bumpAttempt(ctx context.Context, db *sql.DB, jobID, userID string) error {
	_, err := db.ExecContext(ctx, `UPDATE manage_bulk_members SET attempts=attempts+1 WHERE job_id=? AND user_id=?`, jobID, userID)
	return err
}

// postpone 临时性错误：记一次失败，任务过一会儿再接着跑（等待时间存在库里，重启不丢）。
func postpone(ctx context.Context, db *sql.DB, jobID, userID, reason string, next, now time.Time) error {
	if userID != "" {
		if _, err := db.ExecContext(ctx, `UPDATE manage_bulk_members SET failures=failures+1, reason=? WHERE job_id=? AND user_id=?`, reason, jobID, userID); err != nil {
			return err
		}
	}
	_, err := db.ExecContext(ctx, `UPDATE manage_bulk_jobs SET next_at=?, updated_at=? WHERE id=?`, next.Unix(), now.Unix(), jobID)
	return err
}

// finishJob 结束任务。只有进行中的任务能结束，保证只结束一次。
func finishJob(ctx context.Context, db *sql.DB, jobID, status, reason string, now time.Time) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE manage_bulk_jobs SET status=?, reason=?, next_at=0, finished_at=?, updated_at=? WHERE id=? AND status IN ('queued','running')`,
		status, reason, now.Unix(), now.Unix(), jobID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// requestCancel 请求取消。任务已经结束返回 false。
func requestCancel(ctx context.Context, db *sql.DB, jobID string, now time.Time) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE manage_bulk_jobs SET cancel_requested=1, next_at=0, updated_at=? WHERE id=? AND status IN ('queued','running')`, now.Unix(), jobID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
