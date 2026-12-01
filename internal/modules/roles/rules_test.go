package roles

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func testRuntime(t *testing.T, rules map[string]config.RoleApply) *core.Runtime {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close(); registry = &ruleSet{} })
	return &core.Runtime{Cfg: &config.Config{RoleApply: rules}, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestLoadRulesSeedAndNoOverride(t *testing.T) {
	ctx := context.Background()
	rt := testRuntime(t, map[string]config.RoleApply{
		"111": {Label: "甲", Approval: config.ApplyDirect},
		"222": {Label: "乙", Approval: config.ApplyDirect},
	})
	if err := loadRules(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if r := ruleOf(rt, "111"); r == nil || r.Label != "甲" {
		t.Fatalf("种子没导入：%+v", r)
	}

	// 管理改了 222，又停用了 111
	edited, _ := json.Marshal(config.RoleApply{Label: "乙改", Approval: config.ApplyDirect})
	if err := rt.Store.SaveRoleRule(ctx, "222", edited, false, "u1", time.Now()); err != nil {
		t.Fatal(err)
	}
	old, _ := json.Marshal(config.RoleApply{Label: "甲", Approval: config.ApplyDirect})
	if err := rt.Store.SaveRoleRule(ctx, "111", old, true, "u1", time.Now()); err != nil {
		t.Fatal(err)
	}

	// 配置文件改了两个组、又加了一个：改过的不覆盖，新的导入
	rt.Cfg.RoleApply = map[string]config.RoleApply{
		"111": {Label: "甲2", Approval: config.ApplyDirect},
		"222": {Label: "乙2", Approval: config.ApplyDirect},
		"333": {Label: "丙", Approval: config.ApplyDirect},
	}
	rep, err := rt.Store.SeedRoleRules(ctx, seedJSON(rt.Cfg.RoleApply), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Added) != 1 || rep.Added[0] != "333" || len(rep.Updated) != 0 || len(rep.Diverged) != 2 {
		t.Fatalf("seed report：%+v", rep)
	}
	if err := reloadRules(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if r := ruleOf(rt, "111"); r != nil {
		t.Fatal("停用的组不该生效")
	}
	if r := ruleOf(rt, "222"); r == nil || r.Label != "乙改" {
		t.Fatalf("管理改过的被配置覆盖了：%+v", r)
	}
	if r := ruleOf(rt, "333"); r == nil || r.Label != "丙" {
		t.Fatalf("新组没导入：%+v", r)
	}
	if got := ruleIDs(rt); len(got) != 2 {
		t.Fatalf("ruleIDs：%v", got)
	}
}

func TestLoadRulesFollowsConfigWhenUntouched(t *testing.T) {
	ctx := context.Background()
	rt := testRuntime(t, map[string]config.RoleApply{"111": {Label: "甲", Approval: config.ApplyDirect}})
	if err := loadRules(ctx, rt); err != nil {
		t.Fatal(err)
	}
	rt.Cfg.RoleApply = map[string]config.RoleApply{"111": {Label: "甲新", Approval: config.ApplyDirect}}
	if err := loadRules(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if r := ruleOf(rt, "111"); r == nil || r.Label != "甲新" {
		t.Fatalf("没人改过的组应跟着配置变：%+v", r)
	}
}

func TestReloadSkipsBadRule(t *testing.T) {
	ctx := context.Background()
	rt := testRuntime(t, nil)
	bad, _ := json.Marshal(config.RoleApply{Approval: config.ApplyVote}) // vote 没审核频道
	if err := rt.Store.SaveRoleRule(ctx, "444", bad, false, "u", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := rt.Store.SaveRoleRule(ctx, "555", []byte("{坏"), false, "u", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := reloadRules(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if ruleOf(rt, "444") != nil || ruleOf(rt, "555") != nil {
		t.Fatal("有问题的规则不该生效")
	}
}

func TestRulesFallbackToConfig(t *testing.T) {
	registry = &ruleSet{}
	rt := &core.Runtime{Cfg: &config.Config{RoleApply: map[string]config.RoleApply{"9": {Label: "x"}}}}
	if r := ruleOf(rt, "9"); r == nil || r.Label != "x" {
		t.Fatalf("没载入时应退回配置：%+v", r)
	}
}
