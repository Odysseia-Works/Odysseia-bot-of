package config

import (
	"strings"
	"testing"
	"time"
)

const statsBase = `
guilds:
  - key: dev
    id: "200000000000000009"
    primary: true
`

func TestStatsConfig(t *testing.T) {
	c, err := Parse([]byte(statsBase))
	if err != nil {
		t.Fatal(err)
	}
	if c.Stats.Enabled || c.Stats.RetentionOrDefault() != 400*24*time.Hour {
		t.Fatalf("默认值不对：%+v", c.Stats)
	}
	c, err = Parse([]byte(statsBase + "stats: {enabled: true, retention: 30d}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Stats.Enabled || c.Stats.RetentionOrDefault() != 30*24*time.Hour {
		t.Fatalf("解析不对：%+v", c.Stats)
	}
	if _, err := Parse([]byte(statsBase + "stats: {enabled: true, retention: 2h}\n")); err == nil || !strings.Contains(err.Error(), "至少 1 天") {
		t.Fatalf("保留期太短应该报错：%v", err)
	}
	if _, err := Parse([]byte(statsBase + "stats: {enable: true}\n")); err == nil {
		t.Fatal("拼错的字段应该报错")
	}
}
