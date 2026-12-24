package config

import (
	"strings"
	"testing"
)

func TestIssueSyncProblems(t *testing.T) {
	c := IssueSync{Guild: "1", Forum: "2", Targets: []IssueTarget{{Key: "Web!", Repo: "nope"}}, BackfillDays: 100}
	got := strings.Join(c.problems(), "\n")
	for _, want := range []string{".key", ".repo", ".name", "backfill_days"} {
		if !strings.Contains(got, want) {
			t.Errorf("没报 %s：%s", want, got)
		}
	}
	if p := (IssueSync{}).problems(); len(p) != 0 {
		t.Errorf("不写不该报错：%v", p)
	}
	ok := IssueSync{Guild: "1", Forum: "2", Targets: []IssueTarget{{Key: "web", Repo: "example-org/web", Name: "前端"}}, AssetsRepo: "example-org/issue-assets"}
	if p := ok.problems(); len(p) != 0 {
		t.Errorf("正确配置不该报错：%v", p)
	}
	if ok.LabelName() != "dc-bug" || ok.Pin() != "📌" || ok.PollEvery().Minutes() != 2 || ok.TargetByRepo("example-org/WEB") == nil {
		t.Error("默认值不对")
	}
}
