package config

import (
	"strings"
	"testing"
	"time"
)

func TestPunishPresetProblems(t *testing.T) {
	day := Duration(24 * time.Hour)
	cases := []struct {
		p    PunishPreset
		want string
	}{
		{PunishPreset{Name: "寻求付费服务", Mute: 2 * day, Warn: 14 * day}, ""},
		{PunishPreset{Name: "只警告", Warn: day}, ""},
		{PunishPreset{Name: "aff", Type: PresetAff}, ""},
		{PunishPreset{Name: "四字", Type: PresetFourWord}, ""},
		{PunishPreset{Name: "", Warn: day}, "要写 name"},
		{PunishPreset{Name: "空的"}, "至少写一个"},
		{PunishPreset{Name: "超过 28 天可以", Mute: 90 * day}, ""},
		{PunishPreset{Name: "太长", Mute: 366 * day}, "365 天"},
		{PunishPreset{Name: "aff 带时长", Type: PresetAff, Warn: day}, "不要写 mute、warn"},
		{PunishPreset{Name: "乱写", Type: "xx", Warn: day}, "type 只能是"},
	}
	for _, c := range cases {
		cfg := &Config{}
		cfg.Punish.Presets = []PunishPreset{c.p}
		got := strings.Join(cfg.validatePunishPresets(), "；")
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%+v：得到 %q，应含 %q", c.p, got, c.want)
		}
	}
	cfg := &Config{}
	cfg.Punish.Presets = []PunishPreset{{Name: "a", Warn: day}, {Name: "a", Warn: day}}
	if !strings.Contains(strings.Join(cfg.validatePunishPresets(), ""), "写了两次") {
		t.Error("重名应报错")
	}
	if s := (PunishPreset{Mute: 2 * day, Warn: 14 * day}).Summary(); s != "禁言 2 天 + 警告期 14 天" {
		t.Errorf("Summary：%q", s)
	}
	if !(PunishPreset{}).VisibleTo(nil) || (PunishPreset{Roles: []string{"1"}}).VisibleTo([]string{"2"}) {
		t.Error("VisibleTo 不对")
	}
}
