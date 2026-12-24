package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const sweepBase = applyBase + `
offices:
  prerequisites:
    深渊之钥: [已验证]
    老八: [已验证]
    答疑协管: [管理组]
`

func sweepCfg(extra string) string {
	return strings.Replace(sweepBase, "  闲聊: \"100000000000000005\"\n",
		"  闲聊: \"100000000000000005\"\n  深渊之钥: \"100000000000000011\"\n  老八: \"100000000000000012\"\n  已验证: \"100000000000000013\"\n", 1) + extra
}

func TestPrerequisiteSweepParse(t *testing.T) {
	c, err := Parse([]byte(sweepCfg(`  prerequisite_sweep:
    interval: 24h
    dry_run: false
    roles: [深渊之钥, "100000000000000012"]
    quiet: false
`)))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Offices.PrerequisiteSweep
	if !s.Enabled() || s.Interval.D() != 24*time.Hour || s.DryRunOn() || s.QuietOn() {
		t.Fatalf("%+v", s)
	}
	// 名字要换成 ID，和 prerequisites 的键一致
	if got := c.Offices.SweepRoles(); !slices.Equal(got, []string{"100000000000000011", "100000000000000012"}) {
		t.Fatalf("roles 没换成 ID：%v", got)
	}
	if pre := c.Offices.Prerequisites["100000000000000011"]; !slices.Equal(pre, []string{"100000000000000013"}) {
		t.Fatalf("prerequisites：%v", pre)
	}
}

func TestPrerequisiteSweepDefaults(t *testing.T) {
	// 不写＝不扫；dry_run、quiet 不写都当 true（安全起见）
	c, err := Parse([]byte(sweepCfg("")))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Offices.PrerequisiteSweep
	if s.Enabled() || !s.DryRunOn() || !s.QuietOn() {
		t.Fatalf("默认值不对：%+v", s)
	}
	// roles 不写＝prerequisites 里全部（排好序）
	want := []string{"100000000000000003", "100000000000000011", "100000000000000012"}
	if got := c.Offices.SweepRoles(); !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}

	c, err = Parse([]byte(sweepCfg("  prerequisite_sweep: {interval: 1d}\n")))
	if err != nil {
		t.Fatal(err)
	}
	if s := c.Offices.PrerequisiteSweep; !s.Enabled() || !s.DryRunOn() || !s.QuietOn() {
		t.Fatalf("只写 interval 时应该是演练 + 安静：%+v", s)
	}
}

func TestPrerequisiteSweepErrors(t *testing.T) {
	cases := map[string]string{
		"太频繁":              "  prerequisite_sweep: {interval: 10m}\n",
		"不在 prerequisites": "  prerequisite_sweep: {interval: 24h, roles: [闲聊]}\n",
		"写了两次":             "  prerequisite_sweep: {interval: 24h, roles: [老八, 老八]}\n",
		"不认识的名字":           "  prerequisite_sweep: {interval: 24h, roles: [不存在]}\n",
		"不认识的字段":           "  prerequisite_sweep: {interval: 24h, dryrun: true}\n",
	}
	for name, extra := range cases {
		if _, err := Parse([]byte(sweepCfg(extra))); err == nil {
			t.Errorf("%s：应该报错", name)
		}
	}
	// prerequisites 是空的却开了补扫
	if _, err := Parse([]byte(applyBase + "offices:\n  prerequisite_sweep: {interval: 24h}\n")); err == nil || !strings.Contains(err.Error(), "没有可扫的组") {
		t.Fatalf("应该报 prerequisites 为空：%v", err)
	}
}
