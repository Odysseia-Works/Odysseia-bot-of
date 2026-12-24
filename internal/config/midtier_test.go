package config

import (
	"strings"
	"testing"
	"time"
)

const midBase = `
aliases: {主服: "200000000000000004", 风纪委员: "200000000000000111", 反商业化委员会: "200000000000000117", 管理组: "200000000000000030"}
guilds:
  - {key: main, id: 主服, primary: true}
grants:
  - name: 管理组
    roles: [管理组]
    actions: {ban: {}, mid_config: {}}
  - name: 中层
    roles: [风纪委员]
    actions: {mid_timeout: {approval: second}, mid_warn: {}, mid_untimeout: {}}
`

func TestMidTierConfig(t *testing.T) {
	c, err := Parse([]byte(midBase))
	if err != nil {
		t.Fatal(err)
	}
	if c.MidTier.MidTimeout() != 28*24*time.Hour || c.MidTier.MidWarn() != 28*24*time.Hour || len(c.MidTier.AllowedRoles) != 0 {
		t.Fatalf("没写 mid_tier 时默认值应和 TPB 一样（28 天）：%+v", c.MidTier)
	}
	c, err = Parse([]byte(midBase + "mid_tier: {allowed_roles: [风纪委员, 反商业化委员会], max_timeout: 28d, max_warn: 60d}\n"))
	if err != nil {
		t.Fatal(err)
	}
	m := c.MidTier
	if len(m.AllowedRoles) != 2 || m.AllowedRoles[0] != "200000000000000111" || m.MidWarn() != 60*24*time.Hour {
		t.Fatalf("解析不对：%+v", m)
	}
	if !c.MidPunishRole("200000000000000111") || c.MidPunishRole("200000000000000117") {
		t.Error("MidPunishRole 不对：风纪委员有中层动作，反商业化委员会没有")
	}
	if !c.AdminGrantRole("200000000000000030") || c.AdminGrantRole("200000000000000111") {
		t.Error("AdminGrantRole 不对")
	}
	for bad, want := range map[string]string{
		"mid_tier: {allowed_roles: [不存在]}":        "既不是 ID 也不在 aliases 里",
		"mid_tier: {allowed_roles: [管理组]}":        "管理类组",
		"mid_tier: {allowed_roles: [主服]}":         "@everyone",
		"mid_tier: {max_timeout: 366d}":           "禁言上限不能超过 365 天",
		"mid_tier: {max_warn: 400d}":              "365 天",
		"mid_tier: {allowed_roles: [风纪委员, 风纪委员]}": "写了两次",
		"mid_tier: {unknown: 1}":                  "unknown",
	} {
		_, err := Parse([]byte(midBase + bad + "\n"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s：应报「%s」，得到 %v", bad, want, err)
		}
	}
	if MidLimitProblem(28*24*time.Hour, 60*24*time.Hour) != "" || MidLimitProblem(0, time.Hour) == "" ||
		MidLimitProblem(90*24*time.Hour, time.Hour) != "" || MidLimitProblem(365*24*time.Hour, time.Hour) != "" {
		t.Error("MidLimitProblem 不对")
	}
}
