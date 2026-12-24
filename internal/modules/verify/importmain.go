package verify

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// 从 Odysseia-Main 的 data/verify/verify.db 导入答题记录（可选，切换当天跑一次，可以重复跑）。
// 导：verify_users（最后通过时间、答题冷却、旧的答题禁言）、verify_attempts（每次交卷）、
// verify_guild_settings（自动升级开关，本库已经设过的不覆盖）。不导 verify_question_cache（进行中的题）。
// 最后通过时间在 recent 以内的人标成「待升级」，后台会实时查他们还有没有缓冲区再决定升不升。

// ImportReport 导入结果。
type ImportReport struct {
	Users, Attempts, Settings int
	Pending                   int // 标成待升级的人
	SkippedGuild              int // 不在 guilds 里的服务器的行
	BadTime                   int // 时间解析不了的字段（当没有）
}

func (r ImportReport) String() string {
	return fmt.Sprintf("成员 %d 人（其中待升级 %d 人）、交卷记录 %d 条、自动升级开关 %d 个；跳过不在配置里的服务器 %d 行；时间解析失败 %d 处\n",
		r.Users, r.Pending, r.Attempts, r.Settings, r.SkippedGuild, r.BadTime)
}

// parseMainTime 解析 Main 写的时间（Python 的 isoformat，一般带 +00:00；没时区的按 UTC）。空返回零值。
func parseMainTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, true
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999"} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func hasTable(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return n > 0, err
}

// ImportMain 把 src（Main 的 verify.db，只读打开）导进 dst（本 bot 的数据库）。只导 guilds 里的服务器。
// 整个导入在一个事务里，失败就什么都不写。
func ImportMain(ctx context.Context, src, dst *sql.DB, guilds map[string]bool, now time.Time, recent time.Duration) (ImportReport, error) {
	var rep ImportReport
	if err := EnsureSchema(ctx, dst); err != nil {
		return rep, err
	}
	if ok, err := hasTable(ctx, src, "verify_users"); err != nil || !ok {
		return rep, fmt.Errorf("这不是 Main 的 verify.db（没有 verify_users 表）：%v", err)
	}
	tx, err := dst.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()

	tm := func(s sql.NullString) int64 {
		t, ok := parseMainTime(s.String)
		if !ok {
			rep.BadTime++
		}
		return ms(t)
	}

	rows, err := src.QueryContext(ctx, `SELECT CAST(guild_id AS TEXT), CAST(user_id AS TEXT), last_success, timeout_until, quiz_cooldown_until FROM verify_users`)
	if err != nil {
		return rep, err
	}
	upUser, err := tx.PrepareContext(ctx, `INSERT INTO verify_users(guild_id,user_id,last_success,timeout_until,cooldown_until,pending_upgrade) VALUES(?,?,?,?,?,?)
ON CONFLICT(guild_id,user_id) DO UPDATE SET
  last_success=MAX(last_success, excluded.last_success),
  timeout_until=MAX(timeout_until, excluded.timeout_until),
  cooldown_until=MAX(cooldown_until, excluded.cooldown_until),
  pending_upgrade=MAX(pending_upgrade, excluded.pending_upgrade)`)
	if err != nil {
		rows.Close()
		return rep, err
	}
	for rows.Next() {
		var g, u string
		var last, to, cd sql.NullString
		if err := rows.Scan(&g, &u, &last, &to, &cd); err != nil {
			rows.Close()
			return rep, err
		}
		if !guilds[g] {
			rep.SkippedGuild++
			continue
		}
		l := tm(last)
		pending := 0
		if l != 0 && now.Sub(fromMs(l)) <= recent {
			pending = 1
			rep.Pending++
		}
		if _, err := upUser.ExecContext(ctx, g, u, l, tm(to), tm(cd), pending); err != nil {
			rows.Close()
			return rep, err
		}
		rep.Users++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}

	if ok, _ := hasTable(ctx, src, "verify_attempts"); ok {
		rows, err := src.QueryContext(ctx, `SELECT CAST(guild_id AS TEXT), CAST(user_id AS TEXT), timestamp, success FROM verify_attempts`)
		if err != nil {
			return rep, err
		}
		ins, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO verify_attempts(guild_id,user_id,ts,success) VALUES(?,?,?,?)`)
		if err != nil {
			rows.Close()
			return rep, err
		}
		for rows.Next() {
			var g, u string
			var ts sql.NullString
			var ok int
			if err := rows.Scan(&g, &u, &ts, &ok); err != nil {
				rows.Close()
				return rep, err
			}
			if !guilds[g] {
				rep.SkippedGuild++
				continue
			}
			t := tm(ts)
			if t == 0 {
				continue
			}
			res, err := ins.ExecContext(ctx, g, u, t, min(max(ok, 0), 1))
			if err != nil {
				rows.Close()
				return rep, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				rep.Attempts++
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return rep, err
		}
	}

	if ok, _ := hasTable(ctx, src, "verify_guild_settings"); ok {
		rows, err := src.QueryContext(ctx, `SELECT CAST(guild_id AS TEXT), auto_upgrade_enabled FROM verify_guild_settings`)
		if err != nil {
			return rep, err
		}
		for rows.Next() {
			var g string
			var on int
			if err := rows.Scan(&g, &on); err != nil {
				rows.Close()
				return rep, err
			}
			if !guilds[g] {
				rep.SkippedGuild++
				continue
			}
			res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO verify_guild_settings(guild_id, auto_upgrade) VALUES(?,?)`, g, min(max(on, 0), 1))
			if err != nil {
				rows.Close()
				return rep, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				rep.Settings++
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return rep, err
		}
	}
	return rep, tx.Commit()
}
