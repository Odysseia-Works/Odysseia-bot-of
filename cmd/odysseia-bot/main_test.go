package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCredential(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	t.Setenv("X_TOKEN", "from-env")
	if got := credential("tok", "X_TOKEN"); got != "from-env" {
		t.Fatalf("没有凭据文件时应读环境变量，got %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "tok"), []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := credential("tok", "X_TOKEN"); got != "from-file" {
		t.Fatalf("凭据文件优先，got %q", got)
	}
}
