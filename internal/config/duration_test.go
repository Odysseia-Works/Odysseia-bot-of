package config

import (
	"testing"
	"time"
)

func TestParseDuration(t *testing.T) {
	ok := map[string]time.Duration{
		"30m": 30 * time.Minute, "3h": 3 * time.Hour, "1d": 24 * time.Hour, "7天": 7 * 24 * time.Hour,
		"2小时": 2 * time.Hour, "10分钟": 10 * time.Minute, "1d12h": 36 * time.Hour, "1w": 7 * 24 * time.Hour, "90": 90 * time.Minute,
	}
	for s, want := range ok {
		got, err := ParseDuration(s)
		if err != nil || got != want {
			t.Errorf("%q = %v, %v; want %v", s, got, err, want)
		}
	}
	for _, s := range []string{"", "abc", "1x", "0d", "天"} {
		if _, err := ParseDuration(s); err == nil {
			t.Errorf("%q 应该报错", s)
		}
	}
	if HumanDuration(26*time.Hour+5*time.Minute) != "1 天 2 小时 5 分钟" {
		t.Error(HumanDuration(26*time.Hour + 5*time.Minute))
	}
}

func TestConfigErrors(t *testing.T) {
	_, err := Parse([]byte(`
guilds:
  - key: main
    id: 不存在的名字
    primary: true
grants:
  - name: x
    roles: ["200000000000000001"]
    actions:
      飞天: {}
`))
	if err == nil {
		t.Fatal("应该报错")
	}
}

func TestParsePunishDuration(t *testing.T) {
	cases := map[string]time.Duration{"1": 24 * time.Hour, " 14 ": 14 * 24 * time.Hour, "1.5": 36 * time.Hour, "30m": 30 * time.Minute, "2h": 2 * time.Hour, "7天": 7 * 24 * time.Hour}
	for in, want := range cases {
		if got, err := ParsePunishDuration(in); err != nil || got != want {
			t.Fatalf("%q → %v %v，要 %v", in, got, err, want)
		}
	}
	if _, err := ParsePunishDuration(""); err == nil {
		t.Fatal("空的要报错")
	}
}
