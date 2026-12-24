package config

import (
	"strings"
	"testing"
	"time"
)

func TestRoleRotationConfig(t *testing.T) {
	c, err := Parse([]byte(statsBase))
	if err != nil {
		t.Fatal(err)
	}
	r := c.RoleRotation
	if r.FrogRole != "" || r.FrogCooldownOrDefault() != 60*time.Second || r.TickOrDefault() != 30*time.Second || r.ResyncOrDefault() != 24*time.Hour {
		t.Fatalf("默认值不对：%+v", r)
	}
	c, err = Parse([]byte(statsBase + `aliases: {蛙人: "1300000000000000001", 化粪池闲聊: "1300000000000000002"}
role_rotation: {frog_role: 蛙人, frog_cooldown: 90s, frog_blocked_channels: [化粪池闲聊], tick: 10s, resync_every: 12h}
`))
	if err != nil {
		t.Fatal(err)
	}
	r = c.RoleRotation
	if r.FrogRole != "1300000000000000001" || r.FrogCooldownOrDefault() != 90*time.Second || len(r.FrogBlockedChannels) != 1 ||
		r.FrogBlockedChannels[0] != "1300000000000000002" || r.TickOrDefault() != 10*time.Second || r.ResyncOrDefault() != 12*time.Hour {
		t.Fatalf("解析不对：%+v", r)
	}
	for body, want := range map[string]string{
		"role_rotation: {frog_cooldown: 2d}":            "frog_cooldown",
		"role_rotation: {tick: 1s}":                     "role_rotation.tick",
		"role_rotation: {resync_every: 10m}":            "resync_every",
		"role_rotation: {frog_blocked_channels: [不存在]}": "role_rotation.frog_blocked_channels",
	} {
		if _, err := Parse([]byte(statsBase + body + "\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s：应报错含 %q，得到 %v", body, want, err)
		}
	}
}
