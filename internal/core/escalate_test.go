package core

import (
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func TestEscalate(t *testing.T) {
	cfg := &config.Config{Approval: config.Approval{Approvers: []string{"m"},
		Escalate: map[string]int{"ban_delete_messages": 3, "kick_delete_messages": 3, "purge_all_guild": 3}}}
	if k := escalateKey(&Action{Kind: "kick", Extra: map[string]string{"delete_days": "1"}}); k != "kick_delete_messages" {
		t.Errorf("踢出并删消息的情形：%q", k)
	}
	if k := escalateKey(&Action{Kind: "kick"}); k != "" {
		t.Errorf("普通踢出不算特殊情形：%q", k)
	}
	cases := []struct {
		a    *Action
		need int
	}{
		{&Action{Kind: "ban", Extra: map[string]string{"delete_days": "1"}}, 3},
		{&Action{Kind: "ban_batch", Extra: map[string]string{"delete_days": "7"}}, 3},
		{&Action{Kind: "ban", Extra: map[string]string{"delete_days": "0"}}, 0},
		{&Action{Kind: "ban"}, 0},
		{&Action{Kind: "purge", Extra: map[string]string{"all_guild": "1"}}, 0},
		{&Action{Kind: "purge", Extra: map[string]string{ExtraWidePurge: "1"}}, 3},
		{&Action{Kind: "purge", Extra: map[string]string{}}, 0},
		{&Action{Kind: "timeout", Extra: map[string]string{"delete_days": "1"}}, 0},
		{&Action{Kind: "kick", Extra: map[string]string{"delete_days": "1"}}, 3},
		{&Action{Kind: "kick"}, 0},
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
	escalate(cfg, &Action{Kind: "purge", Extra: map[string]string{ExtraWidePurge: "1"}}, &d)
	if d.Rule.Approvals != 5 {
		t.Errorf("被改小了：%d", d.Rule.Approvals)
	}
}

// 单个封禁写 0：删消息也只要本人确认；批量永封单独写了 3 就照旧要 3 位。
func TestEscalateBanFreeBatchKept(t *testing.T) {
	cfg := &config.Config{Approval: config.Approval{Approvers: []string{"m"},
		Escalate: map[string]int{"ban_delete_messages": 0, "ban_batch_delete_messages": 3}}}
	del := map[string]string{"delete_days": "7"}
	d := policy.Decision{Allowed: true, Approval: policy.Confirm}
	escalate(cfg, &Action{Kind: "ban", Extra: del}, &d)
	if d.Approval != policy.Confirm || d.Rule.Approvals != 0 {
		t.Errorf("单个封禁不该加人：%+v", d)
	}
	d = policy.Decision{Allowed: true, Approval: policy.Confirm}
	escalate(cfg, &Action{Kind: "ban_batch", Extra: del}, &d)
	if d.Approval != policy.Second || d.Rule.Approvals != 3 {
		t.Errorf("批量永封应要 3 位：%+v", d)
	}
}

// 三种处罚都写 0：批量永封、踢出时删消息也只要本人确认。
func TestEscalatePunishDeleteFree(t *testing.T) {
	cfg := &config.Config{Approval: config.Approval{Approvers: []string{"m"},
		Escalate: map[string]int{"ban_delete_messages": 0, "ban_batch_delete_messages": 0, "kick_delete_messages": 0}}}
	for _, kind := range []string{"ban", "ban_batch", "kick"} {
		for _, days := range []string{"1", "7"} {
			d := policy.Decision{Allowed: true, Approval: policy.Confirm}
			escalate(cfg, &Action{Kind: kind, Extra: map[string]string{"delete_days": days}}, &d)
			if d.Approval != policy.Confirm || d.Rule.Approvals != 0 {
				t.Errorf("%s 删 %s 天不该加人：%+v", kind, days, d)
			}
		}
	}
}

// 冲水写 0：删到一个月以前（含全服）也只要本人确认。
func TestEscalatePurgeFree(t *testing.T) {
	cfg := &config.Config{Approval: config.Approval{Approvers: []string{"1"}, Escalate: map[string]int{"purge_all_guild": 0}}}
	for _, extra := range []map[string]string{{ExtraWidePurge: "1"}, {ExtraWidePurge: "1", "all_guild": "1"}} {
		d := policy.Decision{Allowed: true, Approval: policy.Confirm}
		escalate(cfg, &Action{Kind: "purge", Extra: extra}, &d)
		if d.Approval != policy.Confirm || d.Rule.Approvals != 0 {
			t.Errorf("%v 本人确认就行：%+v", extra, d)
		}
	}
}

// config.EscalateActions（启动时用来提醒 approval.escalate 漏写）里的每个动作，在触发条件下都要落进表里写的情形；
// 没选删消息、冲水没删到一个月以前时不算。
func TestEscalateActionsMatch(t *testing.T) {
	trigger := map[string]string{"delete_days": "1", ExtraWidePurge: "1"}
	for kind, want := range config.EscalateActions {
		if _, ok := config.EscalateKeys[want]; !ok {
			t.Errorf("%s 对应的情形 %q 不在 config.EscalateKeys 里", kind, want)
		}
		if !config.KnownAction(kind) {
			t.Errorf("%s 不在 config 的动作表里", kind)
		}
		if k := escalateKey(&Action{Kind: kind, Extra: trigger}); k != want {
			t.Errorf("%s：escalateKey 给的是 %q，config.EscalateActions 写的是 %q", kind, k, want)
		}
		if k := escalateKey(&Action{Kind: kind, Extra: map[string]string{"delete_days": "0"}}); k != "" {
			t.Errorf("%s 没触发条件也落进了 %q", kind, k)
		}
	}
	if len(config.EscalateActions) != 5 {
		t.Errorf("动作数变了（%d）：加了新动作要在 escalateKey 里写它的触发条件", len(config.EscalateActions))
	}
}
