package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestHonorRecords(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	if ok, err := s.RecordHonor(ctx, "g", "u", "r", "event", now); err != nil || !ok {
		t.Fatal("第一次记", ok, err)
	}
	if ok, _ := s.RecordHonor(ctx, "g", "u", "r", "scan", now.Add(time.Hour)); ok {
		t.Fatal("已有记录不重复记")
	}
	r, _ := s.HonorRecordOf(ctx, "g", "u", "r")
	if r == nil || r.Source != "event" || !r.FirstAt.Equal(now) || r.Revoked() {
		t.Fatalf("%+v", r)
	}
	if err := s.SetHonorRevoked(ctx, "g", "u", "r", true, "admin1", now); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.RecordHonor(ctx, "g", "u", "r", "event", now); ok {
		t.Fatal("撤销后再看到也不会自动恢复")
	}
	if r, _ := s.HonorRecordOf(ctx, "g", "u", "r"); !r.Revoked() || r.RevokedBy != "admin1" {
		t.Fatalf("撤销：%+v", r)
	}
	if n, _ := s.CountHonors(ctx, "g", "r"); n != 0 {
		t.Fatal("撤销的不算")
	}
	_ = s.SetHonorRevoked(ctx, "g", "u", "r", false, "admin1", now)
	if list, _ := s.UserHonors(ctx, "g", "u"); len(list) != 1 || list[0].Revoked() {
		t.Fatalf("恢复：%+v", list)
	}
	if n, _ := s.CountHonors(ctx, "g", "r"); n != 1 {
		t.Fatal("恢复后算 1 人")
	}
}
