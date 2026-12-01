package tpbimport

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const tpbSchema = `CREATE TABLE punishment_records (
  id INTEGER PRIMARY KEY AUTOINCREMENT, guild_id TEXT NOT NULL, target_user_id TEXT NOT NULL, executor_id TEXT NOT NULL,
  type TEXT NOT NULL, reason TEXT, duration_ms INTEGER, expires_at TEXT, status TEXT NOT NULL DEFAULT 'active',
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`

func makeTPB(t *testing.T, rows [][]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "punishment.sqlite")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(tpbSchema); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO punishment_records(guild_id,target_user_id,executor_id,type,reason,expires_at,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`, r...); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestImportPunishments(t *testing.T) {
	ctx := context.Background()
	const g1, g2 = "111111111111111111", "222222222222222222"
	tpb := makeTPB(t, [][]any{
		// 1 禁言 3 天，第二天被解除（第 4 行）
		{g1, "u1", "mod", "mute", "刷屏", "2026-03-07T01:00:00.000Z", "active", "2026-03-04T01:00:00.000Z", "2026-03-04T01:00:00.000Z"},
		// 2 已到期的警告（TPB 已摘组）
		{g1, "u1", "mod", "warn_role", nil, "2026-04-04T01:00:00.000Z", "expired", "2026-03-04T01:00:01.000Z", "2026-04-04T01:05:00.000Z"},
		// 3 封禁，后来在另一个服务器被解封（第 6 行）
		{g1, "u2", "mod", "ban", "广告", nil, "active", "2026-03-05T00:00:00.000Z", "2026-03-05T00:00:00.000Z"},
		{g1, "u1", "mod2", "unmute", "误判", nil, "completed", "2026-03-05T01:00:00.000Z", "2026-03-05T01:00:00.000Z"},
		// 5 找不到原处罚的解除禁言
		{g1, "u3", "mod", "unmute", "", nil, "completed", "2026-03-06T00:00:00.000Z", "2026-03-06T00:00:00.000Z"},
		{g2, "u2", "mod", "unban", "申诉通过", nil, "completed", "2026-03-09T00:00:00.000Z", "2026-03-09T00:00:00.000Z"},
		// 7 还没到期的警告
		{g2, "u4", "mod", "warn_role", "引战", "2099-01-01T00:00:00.000Z", "active", "2026-11-17T00:00:00.000Z", "2026-11-17T00:00:00.000Z"},
		// 8 禁言已自然到期后才来的解除（第 9 行）：不该标已解除
		{g1, "u5", "mod", "mute", "", "2026-03-02T00:00:00.000Z", "active", "2026-03-01T00:00:00.000Z", "2026-03-01T00:00:00.000Z"},
		{g1, "u5", "mod", "unmute", "", nil, "completed", "2026-03-10T00:00:00.000Z", "2026-03-10T00:00:00.000Z"},
		// 10 不认识的类型、11 坏时间
		{g1, "u6", "mod", "softban", "", nil, "active", "2026-03-10T00:00:00.000Z", "2026-03-10T00:00:00.000Z"},
		{g1, "u6", "mod", "mute", "", nil, "active", "昨天", "昨天"},
	})
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// 本 bot 自己已有一条记录，导入不能动它
	own, _ := st.InsertPunishment(ctx, store.Punishment{GuildID: g1, UserID: "u1", Kind: "timeout", ActorID: "x", CreatedAt: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ExpiresAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)})

	count := func() (n int) {
		_ = st.DB().QueryRow(`SELECT COUNT(*) FROM punishments`).Scan(&n)
		return
	}

	// 试运行不写
	res, err := ImportPunishments(ctx, st.DB(), tpb, true)
	if err != nil {
		t.Fatal(err)
	}
	if count() != 1 || res.Inserted["timeout"] != 2 {
		t.Fatalf("试运行写了数据库或统计不对：%d 行，%+v", count(), res)
	}

	res, err = ImportPunishments(ctx, st.DB(), tpb, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 11 || res.Already != 0 || res.Inserted["timeout"] != 2 || res.Inserted["warn"] != 2 || res.Inserted["ban"] != 1 ||
		res.Lifted["timeout"] != 1 || res.Lifted["ban"] != 1 || res.Unmatched != 2 || len(res.Skipped) != 2 || res.ActiveWarns != 1 ||
		res.Guilds[g1] != 4 || res.Guilds[g2] != 1 {
		t.Fatalf("统计不对：%+v", res)
	}
	if count() != 6 {
		t.Fatalf("应有 6 行，实际 %d", count())
	}

	list, _ := st.ListPunishments(ctx, "u1", 20)
	if len(list) != 3 {
		t.Fatalf("u1 应有 3 条，实际 %d", len(list))
	}
	for _, p := range list {
		switch {
		case p.ID == own:
			if !p.LiftedAt.IsZero() || p.Source != "bot" {
				t.Errorf("本 bot 自己的记录被动了：%+v", p)
			}
		case p.Kind == "timeout":
			if p.Source != Source || p.Reason != "刷屏" || p.ActorID != "mod" || p.ActionID != "tpb-1" ||
				!p.CreatedAt.Equal(time.Date(2026, 3, 4, 1, 0, 0, 0, time.UTC)) || !p.ExpiresAt.Equal(time.Date(2026, 3, 7, 1, 0, 0, 0, time.UTC)) ||
				!p.LiftedAt.Equal(time.Date(2026, 3, 5, 1, 0, 0, 0, time.UTC)) {
				t.Errorf("禁言导得不对：%+v", p)
			}
		case p.Kind == "warn":
			if !p.LiftedAt.Equal(time.Date(2026, 4, 4, 1, 5, 0, 0, time.UTC)) || p.Reason != "" {
				t.Errorf("已到期的警告应标成已解除：%+v", p)
			}
		}
	}
	if l, _ := st.ListPunishments(ctx, "u2", 20); len(l) != 1 || l[0].Kind != "ban" || l[0].LiftedAt.IsZero() || !l[0].ExpiresAt.IsZero() {
		t.Errorf("封禁应被跨服的解封标成已解除：%+v", l)
	}
	if l, _ := st.ListPunishments(ctx, "u5", 20); len(l) != 1 || !l[0].LiftedAt.IsZero() {
		t.Errorf("已到期的禁言不该被后来的解除记录标记：%+v", l)
	}
	// 已到期的警告不能再被「到期摘组」循环捞出来；没到期的那条到期后要能捞到
	if due, _ := st.DueWarnings(ctx, time.Now()); len(due) != 0 {
		t.Errorf("导入的过期警告不该再待摘组：%d 条", len(due))
	}
	if due, _ := st.DueWarnings(ctx, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)); len(due) != 1 || due[0].UserID != "u4" {
		t.Errorf("没到期的警告到期后应由 bot 摘组：%+v", due)
	}

	// 再跑一遍：什么都不新增
	res, err = ImportPunishments(ctx, st.DB(), tpb, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Already != 9 || len(res.Inserted) != 0 || len(res.Lifted) != 0 || res.Unmatched != 0 || count() != 6 {
		t.Fatalf("重复导入不该有新增：%+v，%d 行", res, count())
	}

	// TPB 又多了一条，再导只进这一条
	db, _ := sql.Open("sqlite", "file:"+tpb)
	_, _ = db.Exec(`INSERT INTO punishment_records(guild_id,target_user_id,executor_id,type,reason,expires_at,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		g1, "u7", "mod", "ban", "", nil, "active", "2026-11-18T00:00:00.000Z", "2026-11-18T00:00:00.000Z")
	db.Close()
	res, _ = ImportPunishments(ctx, st.DB(), tpb, false)
	if res.Inserted["ban"] != 1 || count() != 7 {
		t.Fatalf("增量导入不对：%+v", res)
	}
}

func TestKindOf(t *testing.T) {
	for in, want := range map[string]string{"mute": "timeout", "warn_role": "warn", "ban": "ban", "unmute": "timeout+", "unban": "ban+", "kick": "?"} {
		k, lift, ok := kindOf(in)
		got := k
		if lift {
			got += "+"
		}
		if !ok {
			got = "?"
		}
		if got != want {
			t.Errorf("%s → %s，应为 %s", in, got, want)
		}
	}
}
