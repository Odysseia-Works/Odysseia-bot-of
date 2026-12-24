package summary

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

const secret = "sk-TPB-SECRET-should-never-move"

// fakeTPB 照 TPB 的建表语句造两个数据文件，预设里填上接口地址和密钥。
func fakeTPB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mk := func(name, ddl string, rows ...string) {
		db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, q := range append([]string{ddl}, rows...) {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(q, err)
			}
		}
	}
	mk("channelSummaryPresets.sqlite", `
CREATE TABLE presets (guild_id TEXT NOT NULL, user_id TEXT NOT NULL, name TEXT NOT NULL, start_time TEXT DEFAULT '', end_time TEXT DEFAULT '',
  model TEXT DEFAULT '', api_base_url TEXT DEFAULT '', api_key TEXT DEFAULT '', extra_prompt TEXT DEFAULT '', is_public INTEGER DEFAULT 0,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL, allowed_role_id TEXT DEFAULT '', PRIMARY KEY (guild_id, user_id, name));
CREATE TABLE summary_authorized_roles (role_id TEXT PRIMARY KEY);`,
		`INSERT INTO presets VALUES ('1','10','v4f','','','deepseek-v4-flash','https://proxy.example/v1','`+secret+`','',0,'2026-10-01T00:00:00.000Z','2026-10-01T00:00:00.000Z','')`,
		`INSERT INTO presets VALUES ('1','11','公开','2026-10-07 17:00','2026-10-07 18:00','glm-5.3','','','只列结论',1,'2026-10-02T00:00:00.000Z','2026-10-03T00:00:00.000Z','')`,
		`INSERT INTO summary_authorized_roles VALUES ('100'),('200')`)
	mk("discussionSummaryPresets.sqlite", `
CREATE TABLE discussion_summary_presets (guild_id TEXT NOT NULL, name TEXT NOT NULL, start_time TEXT DEFAULT '', end_time TEXT DEFAULT '',
  model TEXT DEFAULT '', api_base_url TEXT DEFAULT '', api_key TEXT DEFAULT '', extra_prompt TEXT DEFAULT '',
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL, created_by TEXT NOT NULL, updated_by TEXT NOT NULL, PRIMARY KEY (guild_id, name));`,
		`INSERT INTO discussion_summary_presets VALUES ('1','gpt（无时间版）','','','gpt-5.6','https://proxy.example/v1','`+secret+`','','2026-09-13T00:00:00.000Z','2026-09-13T00:00:00.000Z','10','10')`)
	return dir
}

func TestImportTPB(t *testing.T) {
	ctx := context.Background()
	dir := fakeTPB(t)
	dst := openStore(t)

	rep, err := ImportTPB(ctx, dir, dst, true)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Presets != 2 || rep.PresetsNew != 2 || rep.Discussion != 1 || rep.DiscussionNew != 1 || rep.CustomEndpoint != 2 || rep.AuthorizedRoles != 2 {
		t.Fatalf("试运行条数不对：%+v", rep)
	}
	var n int
	if err := dst.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='summary_presets'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("试运行不该留下任何东西：%d %v", n, err)
	}

	rep, err = ImportTPB(ctx, dir, dst, false)
	if err != nil || rep.PresetsNew != 2 || rep.DiscussionNew != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	s := storeFor(dst)
	p, _ := s.get(ctx, "1", "99", "公开")
	if p == nil || !p.IsPublic || p.ExtraPrompt != "只列结论" || p.StartTime != "2026-10-07 17:00" || p.UpdatedAt != "2026-10-03T00:00:00.000Z" {
		t.Fatalf("%+v", p)
	}
	if d, _ := s.discussion(ctx, "1", "gpt（无时间版）"); d == nil || d.Model != "gpt-5.6" || d.OwnerID != "10" {
		t.Fatalf("%+v", d)
	}

	// 再跑一次不重复写
	rep, err = ImportTPB(ctx, dir, dst, false)
	if err != nil || rep.PresetsNew != 0 || rep.DiscussionNew != 0 || rep.Presets != 2 {
		t.Fatalf("重复导入：%+v %v", rep, err)
	}

	// 密钥和接口地址绝不能出现在本 bot 的库里或报告里
	if strings.Contains(rep.String(), secret) || strings.Contains(rep.String(), "proxy.example") {
		t.Fatal("报告里出现了密钥或地址")
	}
	for _, tbl := range []string{"summary_presets", "summary_discussion_presets"} {
		rows, err := dst.Query(`SELECT * FROM ` + tbl)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for _, c := range cols {
			if strings.Contains(c, "api") {
				t.Fatalf("%s 不该有 %s 列", tbl, c)
			}
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for k := range vals {
				ptrs[k] = &vals[k]
			}
			_ = rows.Scan(ptrs...)
			for _, v := range vals {
				if s, ok := v.(string); ok && (strings.Contains(s, secret) || strings.Contains(s, "proxy.example")) {
					t.Fatalf("%s 里出现了密钥或地址", tbl)
				}
			}
		}
		rows.Close()
	}
}

func TestImportMissingFiles(t *testing.T) {
	rep, err := ImportTPB(context.Background(), t.TempDir(), openStore(t), false)
	if err != nil || len(rep.Notes) != 2 || rep.Presets != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
}
