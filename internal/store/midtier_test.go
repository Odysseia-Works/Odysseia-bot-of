package store

import (
	"context"
	"path/filepath"
	"testing"
)

// 初始值只在没存过时写；改过的不会被初始值覆盖。
func TestMidTierStore(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const g = "1000000000000000001"
	if m, err := s.MidTier(ctx, g); err != nil || m != nil {
		t.Fatalf("没存过应为 nil：%v %v", m, err)
	}
	init := MidTier{AllowedRoles: []string{"1"}, MaxTimeoutS: 60, MaxWarnS: 120, Source: MidTierFromConfig}
	if wrote, err := s.InitMidTier(ctx, g, init); err != nil || !wrote {
		t.Fatalf("第一次应写入：%v %v", wrote, err)
	}
	edited := MidTier{MaxTimeoutS: 3600, MaxWarnS: 7200, Source: MidTierEdited}
	if err := s.SaveMidTier(ctx, g, edited); err != nil {
		t.Fatal(err)
	}
	if wrote, _ := s.InitMidTier(ctx, g, init); wrote {
		t.Fatal("已经有了不该再写初始值")
	}
	m, err := s.MidTier(ctx, g)
	if err != nil || m == nil || m.Source != MidTierEdited || m.MaxTimeout().Hours() != 1 || m.AllowedRoles == nil || len(m.AllowedRoles) != 0 {
		t.Fatalf("读回来不对：%+v %v", m, err)
	}
}
