package config

import (
	"strings"
	"testing"
)

// 能力表给了会删消息的动作、approval.escalate 却没写时要有提醒；写全了（写 0 也算）、没给这些动作时没有。
func TestEscalateGaps(t *testing.T) {
	grants := func(actions ...string) []Grant {
		m := map[string]Rule{}
		for _, a := range actions {
			m[a] = Rule{}
		}
		return []Grant{{Name: "管理", Roles: []string{"1"}, Actions: m}}
	}
	// 开发服以前的样子：给了 kick，没有 escalate
	c := &Config{Grants: grants("kick", "timeout", "unban")}
	got := c.EscalateGaps()
	if len(got) != 1 || !strings.Contains(got[0], "kick_delete_messages") || !strings.Contains(got[0], "踢出并删消息") {
		t.Fatalf("只该提醒 kick_delete_messages：%v", got)
	}
	// 四种情形都缺：每种一句，同一情形的几个动作合在一句里
	c = &Config{Grants: append(grants("ban", "ban_batch", "purge"), grants("kick", "ban")...)}
	got = c.EscalateGaps()
	if len(got) != 4 {
		t.Fatalf("应该 4 句：%v", got)
	}
	if !strings.Contains(got[0], "ban_batch_delete_messages") || !strings.Contains(got[1], "ban_delete_messages") {
		t.Errorf("%v", got)
	}
	// 写 0 是有意不加人，不提醒；批量永封没单独写时跟着 ban_delete_messages
	c.Approval.Escalate = map[string]int{"ban_delete_messages": 0, "purge_all_guild": 1}
	got = c.EscalateGaps()
	if len(got) != 1 || !strings.Contains(got[0], "kick_delete_messages") {
		t.Fatalf("只剩 kick_delete_messages：%v", got)
	}
	c.Approval.Escalate["kick_delete_messages"] = 3
	if got := c.EscalateGaps(); len(got) != 0 {
		t.Fatalf("写全了不该提醒：%v", got)
	}
	// 能力表没给这些动作，不写 escalate 也不提醒
	if got := (&Config{Grants: grants("timeout", "warn", "forum_retag")}).EscalateGaps(); len(got) != 0 {
		t.Fatalf("没给会删消息的动作不该提醒：%v", got)
	}
}

// 批量永封没单独写时沿用 ban_delete_messages（旧配置效果不变），写了就各算各的。
func TestEscalateNeedBatchFallback(t *testing.T) {
	a := Approval{Escalate: map[string]int{"ban_delete_messages": 3}}
	if n, ok := a.EscalateNeed("ban_batch_delete_messages"); n != 3 || !ok {
		t.Errorf("没单独写应沿用 3：%d %v", n, ok)
	}
	a.Escalate = map[string]int{"ban_delete_messages": 0, "ban_batch_delete_messages": 3}
	if n, ok := a.EscalateNeed("ban_delete_messages"); n != 0 || !ok {
		t.Errorf("单个封禁：%d %v", n, ok)
	}
	if n, _ := a.EscalateNeed("ban_batch_delete_messages"); n != 3 {
		t.Errorf("批量永封：%d", n)
	}
	if _, ok := a.EscalateNeed("kick_delete_messages"); ok {
		t.Error("没写的不该算写了")
	}
}

// 仓库里的示例配置不能有这种漏写。
func TestExampleHasNoEscalateGaps(t *testing.T) {
	t.Setenv("BOT_ALLOW_PLACEHOLDER_IDS", "1")
	c, err := Load("../../config/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.EscalateGaps(); len(got) != 0 {
		t.Fatalf("示例配置：%v", got)
	}
}
