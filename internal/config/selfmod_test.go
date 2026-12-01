package config

import (
	"strings"
	"testing"
	"time"
)

func TestSelfModParse(t *testing.T) {
	c, err := Parse([]byte(applyBase + `
self_moderation:
  guild: 服
  archive_channel: 审核频道
  archive_view_role: "100000000000000077"
  message_max_age: 24h
  cooldowns: {delete: 5m, mute: 30m, serious_mute: 30m}
`))
	if err != nil {
		t.Fatal(err)
	}
	s := c.SelfMod
	if !s.Enabled() || s.Guild != "100000000000000001" || s.ArchiveChannel != "100000000000000002" || s.ArchiveViewRole != "100000000000000077" {
		t.Fatalf("%+v", s)
	}
	if s.MessageMaxAge.D() != 24*time.Hour || s.Cooldowns.Delete.D() != 5*time.Minute || s.Cooldowns.SeriousMute.D() != 30*time.Minute || s.Test != nil {
		t.Fatalf("%+v", s)
	}

	if c, err := Parse([]byte(applyBase)); err != nil || c.SelfMod.Enabled() {
		t.Fatal("不写＝不启用")
	}

	_, err = Parse([]byte(applyBase + `
self_moderation:
  guild: "100000000000000099"
  archive_channel: 不存在的频道
  cooldowns: {mute: 30m}
  test: {threshold: 0}
`))
	if err == nil {
		t.Fatal("应该报错")
	}
	if !strings.Contains(err.Error(), "self_moderation.archive_channel") {
		t.Errorf("名字对不上要报错：%v", err)
	}
	_, err = Parse([]byte(applyBase + `
self_moderation:
  guild: "100000000000000099"
  test: {threshold: 0}
`))
	for _, want := range []string{"self_moderation.guild 不在 guilds 里", "self_moderation.test.threshold"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("错误里没有 %q：%v", want, err)
		}
	}
	if _, err := Parse([]byte(applyBase + "self_moderation:\n  message_max_age: 1h\n")); err == nil || !strings.Contains(err.Error(), "没写 guild") {
		t.Errorf("没写 guild 要报错：%v", err)
	}
	if _, err := Parse([]byte(applyBase + "self_moderation:\n  guild: 服\n  unknown: 1\n")); err == nil {
		t.Error("不认识的字段要报错")
	}
	if !KnownAction("selfmod_delete") || !KnownAction("selfmod_mute") || !KnownAction("selfmod_archive_view") || !KnownAction("selfmod_config") {
		t.Error("搬石公投的动作要登记")
	}
}
