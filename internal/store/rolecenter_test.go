package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// 旧库（role_grants 没有 source、last_ask_at）打开后自动补列，旧数据还在。
func TestMigrateOldGrants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE role_grants (
  id INTEGER PRIMARY KEY AUTOINCREMENT, guild_id TEXT NOT NULL, user_id TEXT NOT NULL, role_id TEXT NOT NULL,
  bundle TEXT NOT NULL DEFAULT '[]', app_id TEXT NOT NULL DEFAULT '', granted_at INTEGER NOT NULL,
  status TEXT NOT NULL DEFAULT 'active', ended_at INTEGER NOT NULL DEFAULT 0, ended_reason TEXT NOT NULL DEFAULT '');
INSERT INTO role_grants(guild_id,user_id,role_id,granted_at) VALUES('g','u','r',1000);`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	list, err := s.ActiveGrants(context.Background(), "g", "r")
	if err != nil || len(list) != 1 || list[0].Source != "bot" || !list[0].LastAskAt.IsZero() || list[0].GrantedAt.Unix() != 1000 {
		t.Fatalf("迁移后：%+v %v", list, err)
	}
}

func TestGrantLifecycleStore(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	_ = s.AddGrant(ctx, RoleGrant{GuildID: "g", UserID: "u1", RoleID: "r", Source: "tpb", GrantedAt: time.Unix(500, 0)})
	_ = s.AddGrant(ctx, RoleGrant{GuildID: "g", UserID: "u2", RoleID: "x"})
	list, _ := s.GrantsOfRoles(ctx, "g", []string{"r", "x"})
	if len(list) != 2 || list[0].Source != "tpb" {
		t.Fatalf("%+v", list)
	}
	id := list[0].ID
	if ok, _ := s.MarkAsked(ctx, id, time.Unix(900, 0)); !ok {
		t.Fatal("应该记下")
	}
	g, active, err := s.GetGrant(ctx, id)
	if err != nil || !active || g.LastAskAt.Unix() != 900 {
		t.Fatalf("%+v %v %v", g, active, err)
	}
	if ok, _ := s.EndGrantByID(ctx, id, "term_max", time.Now()); !ok {
		t.Fatal("应该结束")
	}
	if ok, _ := s.EndGrantByID(ctx, id, "term_max", time.Now()); ok {
		t.Fatal("不能结束两次")
	}
	if ok, _ := s.MarkAsked(ctx, id, time.Now()); ok {
		t.Fatal("结束了的不该再记")
	}
	if l, _ := s.UserGrants(ctx, "g", "u1"); len(l) != 0 {
		t.Fatal("u1 应该没有现任了")
	}
}

func TestActivitySumAndPunish(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	_ = s.AddActivity(ctx, "2026-01-01", map[ActivityKey]Activity{
		{GuildID: "g", ChannelID: "c1", UserID: "u"}: {Messages: 30, Mentioned: 1},
		{GuildID: "g", ChannelID: "c2", UserID: "u"}: {Messages: 25, Mentioning: 2},
		{GuildID: "g", ChannelID: "c3", UserID: "u"}: {Messages: 100},
	})
	_ = s.AddActivity(ctx, "2026-01-02", map[ActivityKey]Activity{{GuildID: "g", ChannelID: "c1", UserID: "u"}: {Messages: 49}})
	a, err := s.ActivitySum(ctx, "g", "u", []string{"c1", "c2"})
	if err != nil || a.Messages != 104 || a.Mentioned != 1 || a.Mentioning != 2 {
		t.Fatalf("%+v %v", a, err)
	}
	// 1 号两个频道合起来 55 条，2 号 49 条：阈值 50 只算 1 天
	if n, _ := s.ActiveDaysSum(ctx, "g", "u", []string{"c1", "c2"}, 50); n != 1 {
		t.Fatalf("活跃天数 %d", n)
	}
	if n, _ := s.ActiveDaysSum(ctx, "g", "u", []string{"c1"}, 50); n != 0 {
		t.Fatalf("单频道活跃天数 %d", n)
	}

	now := time.Now()
	_, _ = s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "warn", ActorID: "a", CreatedAt: now.Add(-40 * 24 * time.Hour)})
	id, _ := s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "timeout", ActorID: "a", CreatedAt: now.Add(-2 * 24 * time.Hour)})
	_, _ = s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "kick", ActorID: "a", CreatedAt: now.Add(-time.Hour)})
	_, _ = s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "warn", ActorID: "a", CreatedAt: now.Add(-time.Hour), Source: "tpb"})
	at, _ := s.LastPunishment(ctx, "u", now.Add(-30*24*time.Hour))
	if at.Unix() != now.Add(-time.Hour).Unix() {
		t.Fatalf("最近一次处罚 %v", at)
	}
	// 撤销后不算
	list, _ := s.ListPunishments(ctx, "u", 10)
	for _, p := range list {
		if p.Kind == "warn" && p.Source == "tpb" {
			_ = s.RevokePunishment(ctx, p.ID, "a", "错了")
		}
	}
	at, _ = s.LastPunishment(ctx, "u", now.Add(-30*24*time.Hour))
	if p, _ := s.GetPunishment(ctx, id); at.Unix() != p.CreatedAt.Unix() {
		t.Fatalf("撤销后最近一次应该是禁言 %v", at)
	}
	if at, _ := s.LastPunishment(ctx, "u", now.Add(-time.Minute)); !at.IsZero() {
		t.Fatal("最近 1 分钟没有处罚")
	}
}

func TestSeedRoleRules(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	rep, err := s.SeedRoleRules(ctx, map[string][]byte{"a": []byte(`{"x":1}`), "b": []byte(`{"x":2}`)}, now)
	if err != nil || len(rep.Added) != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
	// 管理改了 b；配置里 a、b 都变了：a 跟着配置，b 不覆盖、报差异
	if err := s.SaveRoleRule(ctx, "b", []byte(`{"x":20}`), false, "admin", now); err != nil {
		t.Fatal(err)
	}
	rep, _ = s.SeedRoleRules(ctx, map[string][]byte{"a": []byte(`{"x":10}`), "b": []byte(`{"x":3}`)}, now)
	if len(rep.Updated) != 1 || rep.Updated[0] != "a" || len(rep.Diverged) != 1 || rep.Diverged[0] != "b" || len(rep.Added) != 0 {
		t.Fatalf("%+v", rep)
	}
	b, _ := s.RoleRuleOf(ctx, "b")
	if string(b.Rule) != `{"x":20}` || b.Source != RuleEdited || b.UpdatedBy != "admin" {
		t.Fatalf("b 被覆盖了：%+v", b)
	}
	// 停用的也不会被配置复活
	_ = s.SaveRoleRule(ctx, "a", []byte(`{"x":10}`), true, "admin", now)
	rep, _ = s.SeedRoleRules(ctx, map[string][]byte{"a": []byte(`{"x":10}`)}, now)
	if len(rep.Diverged) != 1 {
		t.Fatalf("%+v", rep)
	}
	if a, _ := s.RoleRuleOf(ctx, "a"); !a.Disabled {
		t.Fatal("a 应该还是停用")
	}
	// 管理新加的组（配置里没有）保留
	_ = s.SaveRoleRule(ctx, "c", []byte(`{}`), false, "admin", now)
	_, _ = s.SeedRoleRules(ctx, map[string][]byte{}, now)
	if list, _ := s.RoleRules(ctx); len(list) != 3 {
		t.Fatalf("%+v", list)
	}
}

func TestRenewGrant(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	at := time.Unix(1_700_000_000, 0)
	for _, u := range []string{"u1", "u2"} {
		if err := s.AddGrant(ctx, RoleGrant{GuildID: "g", UserID: u, RoleID: "r", GrantedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := s.GrantsOfRoles(ctx, "g", []string{"r"})
	a, b := list[0], list[1]
	// 之前点过留任、只记在日志里的：再次启动时补成续期时间
	_ = s.Log(ctx, "", a.UserID, "term_keep", map[string]any{"grant": a.ID, "role_id": "r"})
	if err := s.migrateRoleCenter(); err != nil {
		t.Fatal(err)
	}
	a, _, _ = s.GetGrant(ctx, a.ID)
	b, _, _ = s.GetGrant(ctx, b.ID)
	if a.RenewedAt.IsZero() || !a.TermStart().Equal(a.RenewedAt) || !b.RenewedAt.IsZero() || !b.TermStart().Equal(at) {
		t.Fatalf("%+v %+v", a, b)
	}
	when := a.RenewedAt.Add(time.Hour)
	if ok, err := s.RenewGrant(ctx, a.ID, when); !ok || err != nil {
		t.Fatal(ok, err)
	}
	_ = s.migrateRoleCenter() // 再启动不能把新的续期时间改回去
	if a, _, _ = s.GetGrant(ctx, a.ID); !a.RenewedAt.Equal(when) {
		t.Fatalf("%+v", a)
	}
	_, _ = s.EndGrantByID(ctx, a.ID, "resigned", when)
	if ok, _ := s.RenewGrant(ctx, a.ID, when); ok {
		t.Fatal("结束了的不能续")
	}
}
