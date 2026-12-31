package cmdperm

import (
	"os"
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// 配置里的确认方式：删帖、删首楼要 3 位管理同意，能撤回的小操作直接执行。
// 示例配置一定检查；private/config/config.yaml 存在时也检查，ID 都按别名取。
func TestLiveApprovalLevels(t *testing.T) {
	// 封禁、批量永封、踢出时删消息，冲水删到一个月以前：示例配置要 3 位，我们线上的本人确认即执行
	for path, deleteNeed := range map[string]int{"../../config/config.example.yaml": 3, "../../private/config/config.yaml": 0} {
		t.Run(path, func(t *testing.T) { checkApprovalLevels(t, path, deleteNeed) })
	}
}

func checkApprovalLevels(t *testing.T, path string, deleteNeed int) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Skip("没有这个文件")
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	e := policy.New(cfg)
	mgr := policy.Subject{UserID: "1", RoleIDs: []string{cfg.Aliases["管理组"]}}
	target := []policy.Subject{{UserID: "2"}}
	cases := []struct {
		kind, approval string
		need           int
	}{
		{"thread_delete", policy.Second, 3},
		{"delete_first_post", policy.Second, 3},
		{"delete_message", policy.Direct, 0},
		{"untimeout", policy.Direct, 0},
		{"thread_lock", policy.Direct, 0},
		{"timeout", policy.Confirm, 0},
		{"ban", policy.Confirm, 0},
		{"purge", policy.Confirm, 0},
	}
	for _, c := range cases {
		req := policy.Request{Action: c.kind, Actor: mgr, Duration: 3600e9, Reason: "测试"}
		switch c.kind {
		case "delete_message", "untimeout", "timeout", "ban":
			req.Targets = target
		}
		d := e.Check(req)
		if !d.Allowed {
			t.Errorf("%s 管理组应该能用：%s", c.kind, d.Reason)
			continue
		}
		if d.Approval != c.approval || (c.need > 0 && d.Rule.Approvals != c.need) {
			t.Errorf("%s：%s/%d，应为 %s/%d", c.kind, d.Approval, d.Rule.Approvals, c.approval, c.need)
		}
	}
	for key, want := range map[string]int{"ban_delete_messages": deleteNeed, "ban_batch_delete_messages": deleteNeed, "kick_delete_messages": deleteNeed, "purge_all_guild": deleteNeed} {
		if n, written := cfg.Approval.EscalateNeed(key); !written || n != want {
			t.Errorf("escalate %s：%d（写了没有：%v），应为 %d", key, n, written, want)
		}
	}
}
