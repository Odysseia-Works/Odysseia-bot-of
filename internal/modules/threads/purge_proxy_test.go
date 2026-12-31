package threads

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 过期的备份删掉；没过期的、不是备份的目录和文件不动。
func TestPruneBackups(t *testing.T) {
	dir := t.TempDir()
	put := func(name string, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := put("a1/messages.jsonl", 48*time.Hour)
	keep := []string{put("a2/messages.jsonl", time.Hour), put("other/x.txt", 48*time.Hour), put("messages.jsonl", 48*time.Hour)}
	if n, err := PruneBackups(dir, time.Now().Add(-24*time.Hour)); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("过期的没删")
	}
	for _, p := range keep {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := PruneBackups(filepath.Join(dir, "none"), time.Now()); n != 0 || err != nil {
		t.Fatal("目录还没有时不算错", err)
	}
}

// 标着要先备份、却没有备份设置的（比如重启后），一条都不删。
func TestProxyPurgeNeedsBackup(t *testing.T) {
	a := ProxyPurge{GuildID: "g", ChannelID: "c", Users: []string{"u", "b", "me"}, Bots: []string{"b"}, AllGuild: true, After: time.Now().Add(-time.Hour), Max: 5}.Action("me", "")
	if len(a.Targets) != 1 || a.Targets[0] != "u" || a.Extra[core.ExtraWidePurge] != "" {
		t.Fatalf("%+v", a)
	}
	if _, err := startPanelPurge(&core.Runtime{}, a); err == nil {
		t.Fatal("没有备份就不能删")
	}
}
