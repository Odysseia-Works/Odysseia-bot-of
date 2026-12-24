package selfmod

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

func settingsCfg(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(`
aliases: {服: "100000000000000001", 甲: "300000000000000001", 乙: "300000000000000002", 组: "200000000000000001"}
guilds: [{key: m, id: 服, primary: true}]
grants:
  - name: 删除
    roles: [组]
    actions:
      selfmod_delete: {approval: direct, scope: [甲, 乙]}
  - name: 禁言
    roles: [组]
    actions:
      selfmod_mute: {approval: direct, scope: [乙]}
self_moderation:
  guild: 服
  message_max_age: 24h
  cooldowns: {delete: 5m, mute: 30m, serious_mute: 1h}
`))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestSettingsFromConfig(t *testing.T) {
	s := settingsFromConfig(settingsCfg(t))
	if !slices.Equal(s.Channels, []string{"300000000000000001", "300000000000000002"}) {
		t.Errorf("频道：%v", s.Channels)
	}
	if s.Delete != 300 || s.Mute != 1800 || s.Serious != 3600 || s.MaxAge != 86400 || s.Source != fromConfig {
		t.Errorf("时长：%+v", s)
	}
}

func TestSeedSettings(t *testing.T) {
	s, ctx := openDB(t), context.Background()
	seed := Settings{Channels: []string{"a"}, Delete: 60, Source: fromConfig}
	cur, what, err := s.seedSettings(ctx, "g", seed)
	if err != nil || what == "" || !slices.Equal(cur.Channels, []string{"a"}) {
		t.Fatalf("第一次写入：%v %q %v", cur, what, err)
	}
	// 配置文件改了、还没在 Discord 里改过：跟着配置文件
	seed2 := Settings{Channels: []string{"a", "b"}, Delete: 60, Source: fromConfig}
	if cur, what, _ = s.seedSettings(ctx, "g", seed2); what == "" || len(cur.Channels) != 2 {
		t.Errorf("按配置文件刷新：%v %q", cur, what)
	}
	if _, what, _ = s.seedSettings(ctx, "g", seed2); what != "" {
		t.Errorf("没变就不写：%q", what)
	}
	// 在 Discord 里改过：以数据库为准
	edited := Settings{Channels: []string{"c"}, Delete: 120, Source: fromEdited, UpdatedBy: "u"}
	if err := s.saveSettings(ctx, "g", edited); err != nil {
		t.Fatal(err)
	}
	cur, what, _ = s.seedSettings(ctx, "g", seed2)
	if what != "" || !slices.Equal(cur.Channels, []string{"c"}) || cur.Delete != 120 {
		t.Errorf("改过的不动：%v %q", cur, what)
	}
	if v, ok := s.cached("g"); !ok || v.UpdatedBy != "u" {
		t.Errorf("内存：%v %v", v, ok)
	}
	got, err := s.loadSettings(ctx, "g")
	if err != nil || got == nil || got.Source != fromEdited {
		t.Errorf("读回：%v %v", got, err)
	}
}

func TestWithChannels(t *testing.T) {
	cur := Settings{Channels: []string{"a", "b"}}
	after, changed, err := withChannels(cur, []string{"b", "c"}, true)
	if err != nil || !slices.Equal(after.Channels, []string{"a", "b", "c"}) || !slices.Equal(changed, []string{"c"}) {
		t.Errorf("加：%v %v %v", after.Channels, changed, err)
	}
	if !slices.Equal(cur.Channels, []string{"a", "b"}) {
		t.Error("不能改到原来的")
	}
	after, changed, _ = withChannels(cur, []string{"a", "x"}, false)
	if !slices.Equal(after.Channels, []string{"b"}) || !slices.Equal(changed, []string{"a"}) {
		t.Errorf("移除：%v %v", after.Channels, changed)
	}
	var many []string
	for n := range maxChannels {
		many = append(many, strings.Repeat("1", n+1))
	}
	if _, _, err := withChannels(cur, many, true); err == nil {
		t.Error("超过上限要报错")
	}
}

func TestWithTimes(t *testing.T) {
	cur := Settings{Delete: 300, Mute: 1800, Serious: 1800, MaxAge: 86400}
	after, err := withTimes(cur, map[string]string{fDelete: "10m", fMute: "0", fSerious: "1h", fMaxAge: "3d"})
	if err != nil || after.Delete != 600 || after.Mute != 0 || after.Serious != 3600 || after.MaxAge != 3*86400 {
		t.Errorf("%+v %v", after, err)
	}
	for _, bad := range []map[string]string{{fDelete: "abc"}, {fDelete: "8d"}, {fMaxAge: "31d"}, {fDelete: "10s"}} {
		if _, err := withTimes(cur, bad); err == nil {
			t.Errorf("应该报错：%v", bad)
		}
	}
	d := settingsDiff(Settings{Channels: []string{"a"}, Delete: 300}, Settings{Channels: []string{"b"}, Delete: 0})
	if len(d) != 3 || !strings.Contains(d[0], "<#b>") || !strings.Contains(d[1], "<#a>") || d[2] != "删除冷却：5 分钟 → 无" {
		t.Errorf("对比：%v", d)
	}
	if compact(86400) != "1d" || compact(1800) != "30m" || compact(0) != "0" || compact(7200) != "2h" {
		t.Error("预填格式")
	}
}

func TestConfigTextChannels(t *testing.T) {
	cfg := settingsCfg(t)
	set := settingsFromConfig(cfg)
	set.Channels = []string{"300000000000000009"}
	set.Source, set.UpdatedBy, set.UpdatedAt = fromEdited, "42", 1
	s := configText(cfg, set, day)
	for _, want := range []string{"频道（1 个）", "<#300000000000000009>", "管理在 Discord 里改过", "<@42>"} {
		if !strings.Contains(s, want) {
			t.Errorf("没有 %q：\n%s", want, s)
		}
	}
	set.Channels = nil
	if !strings.Contains(configText(cfg, set, day), "名单是空的") {
		t.Error("空名单要提示")
	}
}
