package core

import (
	"context"
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func TestHonorDenied(t *testing.T) {
	resetHonorCache()
	defer resetHonorCache()
	cfg := &config.Config{
		HonorRoles: []string{"900"},
		SuperUsers: []string{"1"},
		Grants: []config.Grant{
			{Name: "荣誉身份组", Roles: []string{"admin"}, Actions: map[string]config.Rule{ActHonor: {}}},
			{Name: "管理组", Roles: []string{"mod", "admin"}, Actions: map[string]config.Rule{"role_bulk": {}}},
		},
	}
	rt := &Runtime{Cfg: cfg, Policy: policy.New(cfg)}
	ctx := context.Background()
	mod := policy.Subject{UserID: "2", RoleIDs: []string{"mod"}}
	admin := policy.Subject{UserID: "3", RoleIDs: []string{"admin"}}
	super := policy.Subject{UserID: "1"}
	if !rt.IsHonor(ctx, "900") || rt.IsHonor(ctx, "901") || rt.IsHonor(ctx, "") {
		t.Fatal("名单读配置")
	}
	if rt.HonorDenied(ctx, mod, "900") == "" {
		t.Fatal("管理组不能动荣誉组")
	}
	if rt.HonorDenied(ctx, mod, "901") != "" {
		t.Fatal("不是荣誉组照常")
	}
	if rt.HonorDenied(ctx, admin, "900") != "" || rt.HonorDenied(ctx, super, "900") != "" {
		t.Fatal("admin、超管能动荣誉组")
	}
}
