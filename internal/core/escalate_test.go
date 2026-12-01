package core

import (
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func TestEscalate(t *testing.T) {
	cfg := &config.Config{Approval: config.Approval{Approvers: []string{"m"},
		Escalate: map[string]int{"ban_delete_messages": 3, "purge_all_guild": 3}}}
	cases := []struct {
		a    *Action
		need int
	}{
		{&Action{Kind: "ban", Extra: map[string]string{"delete_days": "1"}}, 3},
		{&Action{Kind: "ban_batch", Extra: map[string]string{"delete_days": "7"}}, 3},
		{&Action{Kind: "ban", Extra: map[string]string{"delete_days": "0"}}, 0},
		{&Action{Kind: "ban"}, 0},
		{&Action{Kind: "purge", Extra: map[string]string{"all_guild": "1"}}, 3},
		{&Action{Kind: "purge", Extra: map[string]string{}}, 0},
		{&Action{Kind: "timeout", Extra: map[string]string{"delete_days": "1"}}, 0},
	}
	for _, c := range cases {
		d := policy.Decision{Allowed: true, Approval: policy.Confirm}
		escalate(cfg, c.a, &d)
		if c.need == 0 {
			if d.Approval != policy.Confirm {
				t.Errorf("%s %v 不该加人：%+v", c.a.Kind, c.a.Extra, d)
			}
			continue
		}
		if d.Approval != policy.Second || d.Rule.Approvals != c.need || len(d.Approvers) != 1 {
			t.Errorf("%s %v：%+v", c.a.Kind, c.a.Extra, d)
		}
	}
	// 能力表本来要的人更多就照能力表
	d := policy.Decision{Allowed: true, Approval: policy.Second}
	d.Rule.Approvals = 5
	escalate(cfg, &Action{Kind: "purge", Extra: map[string]string{"all_guild": "1"}}, &d)
	if d.Rule.Approvals != 5 {
		t.Errorf("被改小了：%d", d.Rule.Approvals)
	}
}
