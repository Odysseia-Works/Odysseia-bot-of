package modules

import (
	"strings"
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

func names(t *testing.T, cfg *config.Config) []string {
	t.Helper()
	ms, err := Select(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range ms {
		out = append(out, m.Name())
	}
	return out
}

func TestSelect(t *testing.T) {
	all := names(t, &config.Config{})
	if len(all) != len(All(&config.Config{})) {
		t.Fatalf("不写 modules 应该全部：%v", all)
	}
	got := names(t, &config.Config{Modules: []string{"archive"}})
	if strings.Join(got, ",") != "system,archive" {
		t.Fatalf("got %v", got)
	}
	if _, err := Select(&config.Config{Modules: []string{"不存在"}}); err == nil {
		t.Fatal("不存在的模块应该报错")
	}
	// summary 写在配置里就跑
	got = names(t, &config.Config{Modules: []string{"summary", "autodelete"}})
	if strings.Join(got, ",") != "system,summary,autodelete" {
		t.Fatalf("summary：%v", got)
	}
}

func TestAcquireConflict(t *testing.T) {
	dir := t.TempDir()
	ms, _ := Select(&config.Config{Modules: []string{"punish"}})
	a, err := Acquire(dir, "manage", ms)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(dir, "archive", ms); err == nil || !strings.Contains(err.Error(), "manage") {
		t.Fatalf("应该因为 manage 占着而失败：%v", err)
	}
	// 不同模块不冲突
	other, _ := Select(&config.Config{Modules: []string{"archive"}})
	b, err := Acquire(dir, "archive", other)
	if err != nil {
		t.Fatal(err)
	}
	b.Release()
	a.Release()
	if c, err := Acquire(dir, "archive", ms); err != nil {
		t.Fatalf("放掉以后应该能占：%v", err)
	} else {
		c.Release()
	}
}
