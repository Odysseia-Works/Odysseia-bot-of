// Package tpbimport 把旧 bot（The Parliament BOT，TPB）的数据离线导进本仓库的数据库。
// 只读 TPB 的 SQLite 文件，不连 Discord。可以重复执行：导过的记录记在 tpb_import 表里，不会再导一遍。
package tpbimport

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Source 写进 punishments.source，查记录时显示成〔TPB〕。
const Source = "TPB"

const importSchema = `
CREATE TABLE IF NOT EXISTS tpb_import (
  kind          TEXT NOT NULL,              -- 哪类数据，现在只有 punishment
  tpb_id        INTEGER NOT NULL,           -- TPB 那边的编号
  local_id      INTEGER NOT NULL DEFAULT 0, -- 导成了本库的哪一条（解除类是被标成已解除的那条；没对上是 0）
  note          TEXT NOT NULL DEFAULT '',
  imported_at   INTEGER NOT NULL,
  PRIMARY KEY (kind, tpb_id)
);`

// Record 是 TPB punishment_records 的一行。
type Record struct {
	ID        int64
	GuildID   string
	UserID    string
	ActorID   string
	Type      string // ban / mute / warn_role / unban / unmute
	Reason    string
	ExpiresAt time.Time
	Status    string // active / expired / completed
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Result 是一次导入的统计。
type Result struct {
	Total       int            // TPB 里一共几条
	Already     int            // 以前导过，这次跳过
	Inserted    map[string]int // 新写入的处罚，按本库的 kind（timeout/warn/ban）
	Lifted      map[string]int // 解除禁言、解封：对上了原处罚并标成「已解除」，按原处罚的 kind
	Unmatched   int            // 解除禁言、解封：找不到对应的原处罚，只记了一笔没写处罚表
	Skipped     []string       // 没法导的行和原因
	Guilds      map[string]int // 新写入的处罚按服务器
	ActiveWarns int            // 新写入的、还没到期的警告（导入后由 bot 到期自动摘身份组）
}

func (r *Result) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "TPB 处罚记录共 %d 条，以前导过 %d 条。\n", r.Total, r.Already)
	fmt.Fprintf(&b, "这次写入：禁言 %d、警告 %d、封禁 %d。\n", r.Inserted["timeout"], r.Inserted["warn"], r.Inserted["ban"])
	fmt.Fprintf(&b, "解除记录：把 %d 条禁言、%d 条封禁标成「已解除」；%d 条找不到对应的原处罚（只登记，不写处罚表）。\n",
		r.Lifted["timeout"], r.Lifted["ban"], r.Unmatched)
	if r.ActiveWarns > 0 {
		fmt.Fprintf(&b, "其中 %d 条警告还没到期，到期后 bot 会自动摘掉警告身份组。\n", r.ActiveWarns)
	}
	gids := make([]string, 0, len(r.Guilds))
	for g := range r.Guilds {
		gids = append(gids, g)
	}
	sort.Strings(gids)
	for _, g := range gids {
		fmt.Fprintf(&b, "  服务器 %s：%d 条\n", g, r.Guilds[g])
	}
	for _, s := range r.Skipped {
		fmt.Fprintf(&b, "  跳过：%s\n", s)
	}
	return b.String()
}

// kindOf 把 TPB 的类型换成本库的 kind。lift 为真表示这是一条「解除」记录，kind 是它解除的那种处罚。
func kindOf(tpbType string) (kind string, lift, ok bool) {
	switch tpbType {
	case "mute":
		return "timeout", false, true
	case "warn_role":
		return "warn", false, true
	case "ban":
		return "ban", false, true
	case "unmute":
		return "timeout", true, true
	case "unban":
		return "ban", true, true
	}
	return "", false, false
}

func parseTime(s sql.NullString) (time.Time, error) {
	if !s.Valid || strings.TrimSpace(s.String) == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, strings.TrimSpace(s.String))
}

// ReadRecords 只读打开 TPB 的 punishment.sqlite，按编号顺序读出全部处罚记录。
// 格式不对的行不返回，原因放在 bad 里。
func ReadRecords(ctx context.Context, path string) (recs []Record, bad []string, err error) {
	src, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, nil, err
	}
	defer src.Close()
	rows, err := src.QueryContext(ctx, `SELECT id,guild_id,target_user_id,executor_id,type,reason,expires_at,status,created_at,updated_at FROM punishment_records ORDER BY id`)
	if err != nil {
		return nil, nil, fmt.Errorf("读 TPB 处罚记录失败（要的是 TPB data 目录里的 punishment.sqlite）：%w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r Record
		var reason, exp, created, updated sql.NullString
		if err := rows.Scan(&r.ID, &r.GuildID, &r.UserID, &r.ActorID, &r.Type, &reason, &exp, &r.Status, &created, &updated); err != nil {
			return nil, nil, err
		}
		r.Reason = reason.String
		var e1, e2, e3 error
		r.CreatedAt, e1 = parseTime(created)
		r.UpdatedAt, e2 = parseTime(updated)
		r.ExpiresAt, e3 = parseTime(exp)
		switch {
		case e1 != nil || e2 != nil || e3 != nil:
			bad = append(bad, fmt.Sprintf("TPB #%d：时间格式不认识", r.ID))
			continue
		case r.CreatedAt.IsZero():
			bad = append(bad, fmt.Sprintf("TPB #%d：没有创建时间", r.ID))
			continue
		case r.GuildID == "" || r.UserID == "":
			bad = append(bad, fmt.Sprintf("TPB #%d：缺服务器或对象", r.ID))
			continue
		}
		recs = append(recs, r)
	}
	return recs, bad, rows.Err()
}

// ImportPunishments 把 TPB 的处罚记录导进本库的 punishments 表。db 是本仓库的数据库（store.Store.DB()）。
// 整个导入在一个事务里，出错就全部不写。dryRun 为真时只统计不写。
//
// 对应关系：
//
//	mute      → timeout（到期时间照搬）
//	warn_role → warn（TPB 标了 expired 的，按它的更新时间记成已解除；还 active 的留给 bot 到期自动摘组）
//	ban       → ban
//	unmute / unban → 不单独成行，把同一个人在它之前最近的一条还有效的禁言 / 封禁标成「已解除」
func ImportPunishments(ctx context.Context, db *sql.DB, tpbPath string, dryRun bool) (*Result, error) {
	recs, bad, err := ReadRecords(ctx, tpbPath)
	if err != nil {
		return nil, err
	}
	res, err := importRecords(ctx, db, recs, dryRun, time.Now())
	if err != nil {
		return nil, err
	}
	res.Total += len(bad)
	res.Skipped = append(bad, res.Skipped...)
	return res, nil
}

func importRecords(ctx context.Context, db *sql.DB, recs []Record, dryRun bool, now time.Time) (*Result, error) {
	res := &Result{Total: len(recs), Inserted: map[string]int{}, Lifted: map[string]int{}, Guilds: map[string]int{}}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, importSchema); err != nil {
		return nil, err
	}
	mark := func(r Record, localID int64, note string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO tpb_import(kind,tpb_id,local_id,note,imported_at) VALUES('punishment',?,?,?,?)`, r.ID, localID, note, now.Unix())
		return err
	}
	for _, r := range recs {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tpb_import WHERE kind='punishment' AND tpb_id=?`, r.ID).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			res.Already++
			continue
		}
		kind, lift, ok := kindOf(r.Type)
		if !ok {
			// 不登记：以后认识这种类型了还能再导
			res.Skipped = append(res.Skipped, fmt.Sprintf("TPB #%d：不认识的类型 %q", r.ID, r.Type))
			continue
		}
		if lift {
			id, err := findLiftTarget(ctx, tx, r, kind)
			if err != nil {
				return nil, err
			}
			if id == 0 {
				res.Unmatched++
				if err := mark(r, 0, r.Type+" 找不到原处罚"); err != nil {
					return nil, err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE punishments SET lifted_at=? WHERE id=?`, r.CreatedAt.Unix(), id); err != nil {
				return nil, err
			}
			res.Lifted[kind]++
			if err := mark(r, id, r.Type); err != nil {
				return nil, err
			}
			continue
		}
		var exp, lifted int64
		if !r.ExpiresAt.IsZero() {
			exp = r.ExpiresAt.Unix()
		}
		if kind == "warn" && r.Status == "expired" {
			// TPB 已经摘过警告身份组了。不标的话 bot 启动后会把这几百条当成「到期没摘」再去摘一遍。
			lifted = r.UpdatedAt.Unix()
			if r.UpdatedAt.IsZero() {
				lifted = now.Unix()
			}
		}
		out, err := tx.ExecContext(ctx, `INSERT INTO punishments(action_id,guild_id,user_id,kind,reason,ref,actor_id,created_at,expires_at,lifted_at,source) VALUES(?,?,?,?,?,'',?,?,?,?,?)`,
			fmt.Sprintf("tpb-%d", r.ID), r.GuildID, r.UserID, kind, r.Reason, r.ActorID, r.CreatedAt.Unix(), exp, lifted, Source)
		if err != nil {
			return nil, err
		}
		id, _ := out.LastInsertId()
		res.Inserted[kind]++
		res.Guilds[r.GuildID]++
		if kind == "warn" && lifted == 0 && (exp == 0 || exp > now.Unix()) {
			res.ActiveWarns++
		}
		if err := mark(r, id, r.Type); err != nil {
			return nil, err
		}
	}
	if dryRun {
		return res, nil // defer 里回滚
	}
	return res, tx.Commit()
}

// findLiftTarget 找一条解除记录对应的原处罚：同一个人、在它之前、没被解除也没被撤销、
// 当时还没到期的最近一条。先在同一个服务器里找，找不到再不限服务器（TPB 的处罚会跨服同步）。
// 只在 TPB 导进来的记录里找，不碰本 bot 自己写的。
func findLiftTarget(ctx context.Context, tx *sql.Tx, r Record, kind string) (int64, error) {
	at := r.CreatedAt.Unix()
	const q = `SELECT id FROM punishments WHERE source=? AND user_id=? AND kind=? AND created_at<=? AND lifted_at=0 AND revoked_at=0
	  AND (expires_at=0 OR expires_at>?) AND (?='' OR guild_id=?) ORDER BY created_at DESC, id DESC LIMIT 1`
	for _, gid := range []string{r.GuildID, ""} {
		var id int64
		err := tx.QueryRowContext(ctx, q, Source, r.UserID, kind, at, at, gid, gid).Scan(&id)
		if err == nil {
			return id, nil
		}
		if err != sql.ErrNoRows {
			return 0, err
		}
	}
	return 0, nil
}
