package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRefusePlaceholderIDs(t *testing.T) {
	t.Setenv("BOT_ALLOW_PLACEHOLDER_IDS", "")
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	example := write("example.yaml", "a: \"100000000000000001\"\nb: \"100000000000000002\"\n")
	if refusePlaceholderIDs(example) == nil {
		t.Fatal("全是占位 ID 的配置应该被拒绝")
	}
	live := write("live.yaml", "a: \"111111111111111111\"\nb: \"222222222222222222\"\nc: \"100000000000000202\"\n")
	if err := refusePlaceholderIDs(live); err != nil {
		t.Fatalf("个别占位不该拒绝：%v", err)
	}
	t.Setenv("BOT_ALLOW_PLACEHOLDER_IDS", "1")
	if err := refusePlaceholderIDs(example); err != nil {
		t.Fatalf("设了 BOT_ALLOW_PLACEHOLDER_IDS=1 应该放行：%v", err)
	}
}
