package tpbimport

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func TestParseDiscipline(t *testing.T) {
	// TPB 里一份典型的设置
	m, err := parseDiscipline(`["1000000000000000001","1000000000000000002"]`,
		`{"maxMuteMs":2419200000,"maxMuteLabel":"28天","maxWarnMs":5184000000,"maxWarnLabel":"60天"}`)
	if err != nil || len(m.AllowedRoles) != 2 || m.MaxTimeout() != 28*24*time.Hour || m.MaxWarn() != 60*24*time.Hour || m.Source != store.MidTierFromTPB {
		t.Fatalf("解析不对：%+v %v", m, err)
	}
	// 没设：TPB 默认 28 天、名单为空；只设了一项：另一项用默认
	m, _ = parseDiscipline("", `{"maxWarnMs":3600000}`)
	if len(m.AllowedRoles) != 0 || m.MaxTimeout() != 28*24*time.Hour || m.MaxWarn() != time.Hour {
		t.Fatalf("默认值不对：%+v", m)
	}
	if _, err := parseDiscipline("坏", ""); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
}

func TestImportMidTier(t *testing.T) {
	ctx := context.Background()
	const g1, g2 = "111111111111111111", "222222222222222222"
	path := filepath.Join(t.TempDir(), "punishment.sqlite")
	src, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec(`CREATE TABLE punishment_settings (guild_id TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (guild_id, key));
INSERT INTO punishment_settings VALUES('` + g1 + `','discipline_allowed_roles','["3","4"]','x'),('` + g1 + `','discipline_limits','{"maxMuteMs":3600000,"maxWarnMs":7200000}','x'),
('` + g2 + `','discipline_allowed_roles','["5"]','x'),('` + g2 + `','warn_role','9','x');`); err != nil {
		t.Fatal(err)
	}
	src.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// g2 已经被管理在 /中层配置 改过：不覆盖
	if err := st.SaveMidTier(ctx, g2, store.MidTier{AllowedRoles: []string{"6"}, MaxTimeoutS: 60, MaxWarnS: 60, Source: store.MidTierEdited}); err != nil {
		t.Fatal(err)
	}
	if res, err := ImportMidTier(ctx, st.DB(), path, true); err != nil || len(res.Imported) != 1 {
		t.Fatalf("试运行：%+v %v", res, err)
	}
	if m, _ := st.MidTier(ctx, g1); m != nil {
		t.Fatal("试运行不该写")
	}
	for range 2 { // 可以重复执行
		res, err := ImportMidTier(ctx, st.DB(), path, false)
		if err != nil || len(res.Imported) != 1 || len(res.Kept) != 1 || res.Kept[0] != g2 || res.String() == "" {
			t.Fatalf("导入结果不对：%+v %v", res, err)
		}
	}
	m, _ := st.MidTier(ctx, g1)
	if m == nil || len(m.AllowedRoles) != 2 || m.MaxTimeout() != time.Hour || m.MaxWarn() != 2*time.Hour || m.Source != store.MidTierFromTPB {
		t.Fatalf("g1 不对：%+v", m)
	}
	if m, _ := st.MidTier(ctx, g2); m == nil || m.AllowedRoles[0] != "6" {
		t.Fatalf("g2 被覆盖了：%+v", m)
	}
}
