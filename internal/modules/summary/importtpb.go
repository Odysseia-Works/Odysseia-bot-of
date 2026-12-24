package summary

// 把 TPB 的总结预设离线导进本 bot 的数据库（cmd/tpbimport-summary 调用）。
//
//	data/channelSummaryPresets.sqlite     presets（个人/公开预设）→ summary_presets
//	data/discussionSummaryPresets.sqlite  discussion_summary_presets → summary_discussion_presets
//
// 只读名称、时间、模型、额外提示词、公开与否、创建人和时间这些列。api_base_url、api_key 两列一律不读
// （SELECT 里不写它们）；只用 SQL 数一下有多少个预设原来填了自己的接口地址，报出来提醒服主。
// summary_authorized_roles（授权身份组）不导：授权现在写在配置文件的 grants 里，只报条数。
// 可以重复跑：已经有的同名预设不覆盖（INSERT OR IGNORE），以本 bot 里的为准。

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	_ "modernc.org/sqlite"
)

// ImportReport 一次导入的结果。
type ImportReport struct {
	Presets, PresetsNew       int // TPB 里有几个 / 这次新写入几个
	Discussion, DiscussionNew int
	CustomEndpoint            int // 原来填了自己接口地址的预设个数（导入后改走 bot 统一配置的接口）
	AuthorizedRoles           int
	Models                    map[string]int
	Notes                     []string
}

func (r ImportReport) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "个人/公开预设：TPB 里 %d 个，新导入 %d 个\n", r.Presets, r.PresetsNew)
	fmt.Fprintf(&b, "讨论专用预设：TPB 里 %d 个，新导入 %d 个\n", r.Discussion, r.DiscussionNew)
	if r.CustomEndpoint > 0 {
		fmt.Fprintf(&b, "其中 %d 个预设原来填了自己的接口地址和密钥：没有导入地址和密钥，以后都走配置 summary.base_url 和环境变量 %s\n", r.CustomEndpoint, EnvKey)
	}
	if len(r.Models) > 0 {
		var ms []string
		for k, v := range r.Models {
			ms = append(ms, fmt.Sprintf("%s ×%d", k, v))
		}
		sort.Strings(ms)
		fmt.Fprintf(&b, "预设里用到的模型：%s（要在配置 summary.models 里，或接口支持）\n", strings.Join(ms, "、"))
	}
	if r.AuthorizedRoles > 0 {
		fmt.Fprintf(&b, "授权身份组 %d 个：不导入，现在写在配置 grants 的 summary_run 里\n", r.AuthorizedRoles)
	}
	for _, n := range r.Notes {
		b.WriteString("注意：" + n + "\n")
	}
	return b.String()
}

func openRO(path string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
}

func hasTable(ctx context.Context, db *sql.DB, name string) bool {
	var n int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return n > 0
}

// ImportTPB 从 TPB 的 data 目录导入到 dst。dryRun 时在事务里做完再回滚，只报条数。
func ImportTPB(ctx context.Context, tpbDir string, dst *sql.DB, dryRun bool) (ImportReport, error) {
	rep := ImportReport{Models: map[string]int{}}
	tx, err := dst.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()
	// 建表也在事务里：试运行回滚后连表都不留
	if err := EnsureTables(ctx, tx); err != nil {
		return rep, fmt.Errorf("建表失败：%w", err)
	}

	// 个人/公开预设
	if p := filepath.Join(tpbDir, "channelSummaryPresets.sqlite"); fileExists(p) {
		src, err := openRO(p)
		if err != nil {
			return rep, err
		}
		defer src.Close()
		if hasTable(ctx, src, "presets") {
			rows, err := src.QueryContext(ctx, `SELECT guild_id, user_id, name, COALESCE(start_time,''), COALESCE(end_time,''), COALESCE(model,''),
				COALESCE(extra_prompt,''), COALESCE(is_public,0), created_at, updated_at FROM presets ORDER BY guild_id, user_id, name`)
			if err != nil {
				return rep, fmt.Errorf("读 TPB 预设失败：%w", err)
			}
			for rows.Next() {
				var p preset
				var pub int
				if err := rows.Scan(&p.GuildID, &p.OwnerID, &p.Name, &p.StartTime, &p.EndTime, &p.Model, &p.ExtraPrompt, &pub, &p.CreatedAt, &p.UpdatedAt); err != nil {
					rows.Close()
					return rep, err
				}
				rep.Presets++
				if p.Model != "" {
					rep.Models[p.Model]++
				}
				res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO summary_presets(`+presetCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)`,
					p.GuildID, p.OwnerID, p.Name, p.StartTime, p.EndTime, p.Model, p.ExtraPrompt, pub, p.CreatedAt, p.UpdatedAt)
				if err != nil {
					rows.Close()
					return rep, err
				}
				if n, _ := res.RowsAffected(); n > 0 {
					rep.PresetsNew++
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return rep, err
			}
			var n int
			_ = src.QueryRowContext(ctx, `SELECT COUNT(*) FROM presets WHERE COALESCE(api_base_url,'') <> ''`).Scan(&n)
			rep.CustomEndpoint += n
		}
		if hasTable(ctx, src, "summary_authorized_roles") {
			_ = src.QueryRowContext(ctx, `SELECT COUNT(*) FROM summary_authorized_roles`).Scan(&rep.AuthorizedRoles)
		}
	} else {
		rep.Notes = append(rep.Notes, "没有 channelSummaryPresets.sqlite，跳过个人/公开预设")
	}

	// 讨论专用预设
	if p := filepath.Join(tpbDir, "discussionSummaryPresets.sqlite"); fileExists(p) {
		src, err := openRO(p)
		if err != nil {
			return rep, err
		}
		defer src.Close()
		if hasTable(ctx, src, "discussion_summary_presets") {
			rows, err := src.QueryContext(ctx, `SELECT guild_id, name, COALESCE(start_time,''), COALESCE(end_time,''), COALESCE(model,''),
				COALESCE(extra_prompt,''), created_at, updated_at, created_by, updated_by FROM discussion_summary_presets ORDER BY guild_id, name`)
			if err != nil {
				return rep, fmt.Errorf("读 TPB 讨论预设失败：%w", err)
			}
			for rows.Next() {
				var p preset
				var updBy string
				if err := rows.Scan(&p.GuildID, &p.Name, &p.StartTime, &p.EndTime, &p.Model, &p.ExtraPrompt, &p.CreatedAt, &p.UpdatedAt, &p.OwnerID, &updBy); err != nil {
					rows.Close()
					return rep, err
				}
				rep.Discussion++
				if p.Model != "" {
					rep.Models[p.Model]++
				}
				res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO summary_discussion_presets
					(guild_id, name, start_time, end_time, model, extra_prompt, created_at, updated_at, created_by, updated_by)
					VALUES (?,?,?,?,?,?,?,?,?,?)`,
					p.GuildID, p.Name, p.StartTime, p.EndTime, p.Model, p.ExtraPrompt, p.CreatedAt, p.UpdatedAt, p.OwnerID, updBy)
				if err != nil {
					rows.Close()
					return rep, err
				}
				if n, _ := res.RowsAffected(); n > 0 {
					rep.DiscussionNew++
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return rep, err
			}
			var n int
			_ = src.QueryRowContext(ctx, `SELECT COUNT(*) FROM discussion_summary_presets WHERE COALESCE(api_base_url,'') <> ''`).Scan(&n)
			rep.CustomEndpoint += n
		}
	} else {
		rep.Notes = append(rep.Notes, "没有 discussionSummaryPresets.sqlite，跳过讨论专用预设")
	}

	if dryRun {
		return rep, nil // defer 回滚
	}
	return rep, tx.Commit()
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
