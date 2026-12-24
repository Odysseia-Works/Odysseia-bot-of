package config

import (
	"strings"
	"testing"
)

// 能力表给了会删消息的动作、approval.escalate 却没写（或写 0）时要有提醒；写全了、没给这些动作时没有。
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
	// 三种情形都缺：每种一句，同一情形的几个动作合在一句里
	c = &Config{Grants: append(grants("ban", "ban_batch", "purge"), grants("kick", "ban")...)}
	got = c.EscalateGaps()
	if len(got) != 3 {
		t.Fatalf("应该 3 句：%v", got)
	}
	if !strings.Contains(got[0], "ban_delete_messages") || !strings.Contains(got[0], "ban、ban_batch") || strings.Count(got[0], "ban_batch") != 1 {
		t.Errorf("%s", got[0])
	}
	// 写 0 和不写一样要提醒；写了正数就不提醒
	c.Approval.Escalate = map[string]int{"ban_delete_messages": 3, "kick_delete_messages": 0, "purge_all_guild": 1}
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
