package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestTransitionOnce(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if err := s.InsertAction(ctx, ActionRow{ID: "a1", GuildID: "g", ActorID: "u", Kind: "ban", Payload: []byte("{}"), Status: StatusPending, ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(ctx, "a1", StatusPending, StatusRunning, "", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	// 第二次点确认必须失败
	if err := s.Transition(ctx, "a1", StatusPending, StatusRunning, "", "", time.Time{}); err != ErrStale {
		t.Fatalf("want ErrStale, got %v", err)
	}
	n, _ := s.CountRecent(ctx, "u", "ban", time.Now().Add(-time.Hour))
	if n != 1 {
		t.Fatalf("CountRecent=%d", n)
	}
}

func TestExpire(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	_ = s.InsertAction(ctx, ActionRow{ID: "old", GuildID: "g", ActorID: "u", Kind: "x", Payload: []byte("{}"), Status: StatusPending, ExpiresAt: time.Now().Add(-time.Minute)})
	_ = s.InsertAction(ctx, ActionRow{ID: "new", GuildID: "g", ActorID: "u", Kind: "x", Payload: []byte("{}"), Status: StatusPending, ExpiresAt: time.Now().Add(time.Minute)})
	got, err := s.ExpireStale(ctx, time.Now())
	if err != nil || len(got) != 1 || got[0].ID != "old" {
		t.Fatalf("%v %v", got, err)
	}
}

func TestOplogAppendOnly(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if err := s.Log(ctx, "a", "u", "done", map[string]int{"x": 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`DELETE FROM oplog`); err == nil {
		t.Fatal("oplog 不应该能删")
	}
	if _, err := s.DB().Exec(`UPDATE oplog SET detail='改了'`); err == nil {
		t.Fatal("oplog 不应该能改")
	}
}

func TestPunishments(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	id1, _ := s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "warn", ActorID: "m", ExpiresAt: now.Add(-time.Minute)})
	id2, _ := s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "warn", ActorID: "m", ExpiresAt: now.Add(time.Hour)})
	due, _ := s.DueWarnings(ctx, now)
	if len(due) != 1 || due[0].ID != id1 {
		t.Fatalf("due=%v", due)
	}
	if other, _ := s.ActiveWarning(ctx, "g", "u", id1, now); !other {
		t.Fatal("应该还有另一条有效警告")
	}
	if err := s.RevokePunishment(ctx, id2, "m2", "误判"); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokePunishment(ctx, id2, "m2", "误判"); err != ErrStale {
		t.Fatal("不能撤销两次")
	}
	if other, _ := s.ActiveWarning(ctx, "g", "u", id1, now); other {
		t.Fatal("撤销后不应再算有效")
	}
	list, _ := s.ListPunishments(ctx, "u", 10)
	if len(list) != 2 {
		t.Fatalf("list=%d", len(list))
	}
}

func TestApprovals(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	got, err := s.AddApproval(ctx, "a1", "u1")
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if _, err := s.AddApproval(ctx, "a1", "u1"); err != ErrAlreadyApproved {
		t.Fatal("重复批准应该报 ErrDuplicate", err)
	}
	got, _ = s.AddApproval(ctx, "a1", "u2")
	if len(got) != 2 || got[0] != "u1" {
		t.Fatal(got)
	}
	if other, _ := s.Approvals(ctx, "a2"); len(other) != 0 {
		t.Fatal(other)
	}
	// 卸任的批准人那一票作废
	if err := s.RemoveApproval(ctx, "a1", "u1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Approvals(ctx, "a1"); len(got) != 1 || got[0] != "u2" {
		t.Fatal(got)
	}
}

// /查记录：按服务器、人、种类筛，分页，总条数。
func TestSearchPunishments(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 12; i++ {
		kind := "timeout"
		if i%3 == 0 {
			kind = "ban"
		}
		g, u := "g", "u1"
		if i%4 == 0 {
			u = "u2"
		}
		if i == 11 {
			g = "other"
		}
		if _, err := s.InsertPunishment(ctx, Punishment{GuildID: g, UserID: u, Kind: kind, ActorID: "m", CreatedAt: base.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	list, total, err := s.SearchPunishments(ctx, PunishFilter{GuildID: "g"}, 0, 5)
	if err != nil || total != 11 || len(list) != 5 || !list[0].CreatedAt.After(list[1].CreatedAt) {
		t.Fatalf("本服：%d 条，这页 %d，%v", total, len(list), err)
	}
	if _, total, _ = s.SearchPunishments(ctx, PunishFilter{UserID: "u2"}, 0, 5); total != 3 {
		t.Errorf("u2 应 3 条，得到 %d", total)
	}
	if _, total, _ = s.SearchPunishments(ctx, PunishFilter{UserID: "u1", Kind: "ban"}, 0, 5); total != 3 {
		t.Errorf("u1 的封禁应 3 条（第 3、6、9 条），得到 %d", total)
	}
	if list, _, _ = s.SearchPunishments(ctx, PunishFilter{GuildID: "g"}, 10, 5); len(list) != 1 {
		t.Errorf("第 3 页应剩 1 条，得到 %d", len(list))
	}
}

func TestSumTargetsRecent(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	add := func(id, actor, status string, targets string) {
		t.Helper()
		if err := s.InsertAction(ctx, ActionRow{ID: id, GuildID: "g", ActorID: actor, Kind: "ban_batch",
			Payload: []byte(`{"targets":` + targets + `}`), Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	add("a", "u", StatusDone, `["1","2","3"]`)
	add("b", "u", StatusRunning, `["4","5"]`)
	add("c", "u", StatusPending, `["6"]`) // 还没确认的不算
	add("d", "v", StatusDone, `["7"]`)    // 别人的不算
	n, err := s.SumTargetsRecent(ctx, "u", "ban_batch", time.Now().Add(-24*time.Hour), "")
	if err != nil || n != 5 {
		t.Fatalf("n=%d err=%v，想要 5", n, err)
	}
	if n, _ := s.SumTargetsRecent(ctx, "u", "ban_batch", time.Now().Add(-24*time.Hour), "b"); n != 3 {
		t.Fatalf("排除 b 后 n=%d，想要 3", n)
	}
	if n, _ := s.SumTargetsRecent(ctx, "u", "ban_batch", time.Now().Add(time.Hour), ""); n != 0 {
		t.Fatalf("时间窗外 n=%d", n)
	}
}

// 长禁言（超过 28 天）：只找还有效、时长超过 minSpan 的禁言，不算撤销、解除、到期、导入的。
func TestLongTimeouts(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	day := 24 * time.Hour
	long, _ := s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(90 * day)})
	_, _ = s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(28 * day)})
	_, _ = s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "warn", ActorID: "m", ExpiresAt: now.Add(90 * day)})
	revoked, _ := s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "v", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(60 * day)})
	lifted, _ := s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "w", Kind: "timeout", ActorID: "m", ExpiresAt: now.Add(60 * day)})
	_, _ = s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "x", Kind: "timeout", ActorID: "m", Source: HistorySourcePrefix + "TPB", ExpiresAt: now.Add(60 * day)})
	_, _ = s.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "y", Kind: "timeout", ActorID: "m", CreatedAt: now.Add(-60 * day), ExpiresAt: now.Add(-day)})
	_ = s.RevokePunishment(ctx, revoked, "m", "误判")
	_ = s.MarkLifted(ctx, lifted)
	got, err := s.LongTimeouts(ctx, now, 28*day)
	if err != nil || len(got) != 1 || got[0].ID != long {
		t.Fatalf("got=%v err=%v", got, err)
	}
}
