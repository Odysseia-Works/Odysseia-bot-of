package config

import (
	"strings"
	"testing"
)

func TestThreadCleanConfig(t *testing.T) {
	c, err := Parse([]byte(statsBase))
	if err != nil {
		t.Fatal(err)
	}
	tc := c.ThreadClean
	if tc.Enabled || tc.Auto || tc.TriggerOrDefault() != 999 || tc.TargetOrDefault() != 950 {
		t.Fatalf("默认值不对：%+v", tc)
	}
	c, err = Parse([]byte(statsBase + `aliases: {清理日志: "1300000000000000001", 管理组: "1300000000000000002"}
thread_clean: {enabled: true, auto: true, trigger: 990, target: 900, log_channel: 清理日志, dry_run: true, admins: [管理组]}
`))
	if err != nil {
		t.Fatal(err)
	}
	tc = c.ThreadClean
	if !tc.Enabled || !tc.Auto || !tc.DryRun || tc.TriggerOrDefault() != 990 || tc.TargetOrDefault() != 900 ||
		tc.LogChannel != "1300000000000000001" || len(tc.Admins) != 1 || tc.Admins[0] != "1300000000000000002" {
		t.Fatalf("解析不对：%+v", tc)
	}
	for body, want := range map[string]string{
		"thread_clean: {trigger: 900, target: 950}": "要小于",
		"thread_clean: {trigger: 1200}":             "不能超过 1000",
		"thread_clean: {log_channel: 不存在}":          "thread_clean.log_channel",
	} {
		if _, err := Parse([]byte(statsBase + body + "\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s：应报错含 %q，得到 %v", body, want, err)
		}
	}
}
