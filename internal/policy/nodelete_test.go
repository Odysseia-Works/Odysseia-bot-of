package policy

import (
	"strings"
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// 禁删频道：删帖、删首楼谁都不行；别的动作、别的频道照旧。
func TestNoDelete(t *testing.T) {
	cfg := strings.Replace(testCfg, "      history: {approval: direct}\n",
		"      history: {approval: direct}\n      thread_delete: {approval: second, approvals: 3}\n      delete_first_post: {approval: second, approvals: 3}\n      delete_message: {approval: direct}\n", 1)
	cfg = strings.Replace(cfg, "      thread_kick: {own_thread: true}\n",
		"      thread_kick: {own_thread: true}\n      thread_delete: {own_thread: true}\n", 1)
	cfg += "no_delete: [\"300000000000000009\"]\n"
	c, err := config.Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	e := New(c)
	const cat = "300000000000000009"
	inProposal := []string{"7001", "7000", cat} // 帖子 → 论坛 → 类别
	elsewhere := []string{"8001", "8000", "8999"}
	cases := []struct {
		name  string
		req   Request
		allow bool
	}{
		{"管理在提案区删帖", Request{Action: "thread_delete", Actor: subj("1", rMod), Channels: inProposal}, false},
		{"admin 在提案区删首楼", Request{Action: "delete_first_post", Actor: subj("1", rAdmin), Channels: inProposal}, false},
		{"帖主在提案区删自己的帖", Request{Action: "thread_delete", Actor: subj("9001", rVerified), Channels: inProposal, ThreadOwnerID: "9001"}, false},
		{"提案区删普通楼层照旧", Request{Action: "delete_message", Actor: subj("1", rMod), Channels: inProposal}, true},
		{"别的区管理删帖照旧", Request{Action: "thread_delete", Actor: subj("1", rMod), Channels: elsewhere}, true},
		{"别的区帖主删帖照旧", Request{Action: "thread_delete", Actor: subj("9001", rVerified), Channels: elsewhere, ThreadOwnerID: "9001"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := e.Check(tc.req)
			if d.Allowed != tc.allow {
				t.Fatalf("allowed=%v want %v (reason %q)", d.Allowed, tc.allow, d.Reason)
			}
			if !tc.allow && !strings.Contains(d.Reason, "留档") {
				t.Errorf("reason=%q", d.Reason)
			}
		})
	}
}
