package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestPunishmentQuiet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	// 旧库：punishments 没有 quiet 列，里面已有一条记录
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`CREATE TABLE punishments (id INTEGER PRIMARY KEY AUTOINCREMENT, action_id TEXT NOT NULL DEFAULT '', guild_id TEXT NOT NULL, user_id TEXT NOT NULL, kind TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', ref TEXT NOT NULL DEFAULT '', actor_id TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0, revoked_by TEXT NOT NULL DEFAULT '', revoke_reason TEXT NOT NULL DEFAULT '', lifted_at INTEGER NOT NULL DEFAULT 0, source TEXT NOT NULL DEFAULT 'bot');
INSERT INTO punishments(guild_id,user_id,kind,actor_id,created_at) VALUES('g','u0','ban','a',1);`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s2, err := Open(path) // 再开一次：补列重复执行没事
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
	ctx := context.Background()
	p0, err := s.GetPunishment(ctx, 1)
	if err != nil || p0.Quiet {
		t.Fatalf("旧记录应当是公示的：%+v %v", p0, err)
	}
	id, err := s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u1", Kind: "ban", ActorID: "a", Quiet: true})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.GetPunishment(ctx, id)
	if err != nil || !p.Quiet || p.ActorID != "a" {
		t.Fatalf("%+v %v", p, err)
	}
}
