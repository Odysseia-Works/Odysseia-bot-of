package config

import "testing"

// 归档实例的示例配置（主服 7 天 + 900，分服 7 天 + 800）。线上配置的检查在 private/livetest（如果有）。
func TestArchiveExampleConfig(t *testing.T) {
	c, err := Load("../../config/archive.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := c.Archive.ArchiveFor("main")
	if m.InactiveOff || m.InactiveAfter.D().Hours() != 168 || m.MaxActive != 900 || len(m.Protected) != 0 || len(m.Priority) != 0 ||
		m.ReportChannel != c.Guilds[0].Channels["log"] {
		t.Fatalf("主服设置不对：%+v", m)
	}
	cd := c.Archive.ArchiveFor("card")
	if cd.InactiveOff || cd.MaxActive != 800 || cd.ReportChannel != c.Guilds[1].Channels["log"] {
		t.Fatalf("卡区设置不对：%+v", cd)
	}
	for _, s := range []ArchiveSettings{m, cd} {
		pm := s.PinnedModeration
		if !pm.Enabled || len(pm.Roles) != 1 || len(pm.Users) != 3 {
			t.Fatalf("置顶帖发言管理不对：%+v", pm)
		}
	}
	if c.Archive.TopLink || !c.Archive.DryRun {
		t.Fatal("示例不发回顶消息，并且默认只出报告（dry_run）")
	}
}

func TestArchiveGuildKeyChecked(t *testing.T) {
	c := &Config{Guilds: []Guild{{Key: "main", ID: "1", Primary: true}}}
	c.Archive.Guilds = map[string]ArchiveGuild{"typo": {}}
	var errs []string
	c.resolveArchiveExtra(&errs)
	if len(errs) != 1 {
		t.Fatalf("写错的服务器 key 应报错：%v", errs)
	}
}
