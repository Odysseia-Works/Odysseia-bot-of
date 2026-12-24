package policy

import (
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

const testCfg = `
aliases:
  主服: "100000000000000001"
  卡区: "100000000000000002"
  admin: "200000000000000001"
  管理组: "200000000000000002"
  风纪委员: "200000000000000003"
  反商业化: "200000000000000004"
  答疑协管: "200000000000000005"
  答疑AI: "200000000000000006"
  已验证: "200000000000000007"
  社区建设者: "200000000000000008"
  答疑区: "300000000000000001"
  owner: "400000000000000001"
guilds:
  - key: main
    id: 主服
    primary: true
super_users: [owner]
ranks:
  - name: 超管
    users: [owner]
  - name: admin
    roles: [admin]
  - name: 管理组
    roles: [管理组]
  - name: 中层
    roles: [风纪委员, 反商业化, 答疑协管]
grants:
  - name: 管理组
    roles: [管理组, admin]
    actions:
      timeout: {max: 28d}
      ban: {approval: second}
      role_add: {roles: [风纪委员, 反商业化, 答疑协管]}
      history: {approval: direct}
  - name: 风纪委员
    roles: [风纪委员]
    actions:
      timeout: {max: 1d, require_ref: true}
  - name: 反商业化
    roles: [反商业化]
    actions:
      timeout: {max: 7d, reasons: [商业化]}
  - name: 答疑协管
    roles: [答疑协管]
    actions:
      timeout: {max: 1d, scope: [答疑区]}
  - name: 领取
    roles: [答疑AI]
    actions:
      role_claim: {roles: [答疑协管], approval: direct}
  - name: 帖主
    roles: [已验证]
    actions:
      thread_kick: {own_thread: true}
      selfmod_mute: {}
      selfmod_delete: {}
offices:
  exclusive:
    - [风纪委员, 反商业化]
  prerequisites:
    答疑协管: [答疑AI]
    反商业化: [社区建设者]
approval:
  approvers: [管理组, admin]
  per_hour:
    ban: 2
  daily_targets:
    ban: 5
`

const (
	rAdmin    = "200000000000000001"
	rMod      = "200000000000000002"
	rFengji   = "200000000000000003"
	rFanShang = "200000000000000004"
	rDayi     = "200000000000000005"
	rDayiAI   = "200000000000000006"
	rVerified = "200000000000000007"
	rJianshe  = "200000000000000008"
	chDayi    = "300000000000000001"
	owner     = "400000000000000001"
)

func engine(t *testing.T) *Engine {
	t.Helper()
	c, err := config.Parse([]byte(testCfg))
	if err != nil {
		t.Fatal(err)
	}
	return New(c)
}

func subj(id string, roles ...string) Subject { return Subject{UserID: id, RoleIDs: roles} }

func TestCheck(t *testing.T) {
	e := engine(t)
	member := subj("9001", rVerified)
	cases := []struct {
		name    string
		req     Request
		allow   bool
		approve string
		why     string
	}{
		{"普通人不能禁言", Request{Action: "timeout", Actor: member, Targets: []Subject{subj("9002")}, Duration: time.Hour}, false, "", "没有「禁言」的权限"},
		{"风纪委员禁言 1 天带依据", Request{Action: "timeout", Actor: subj("1", rFengji), Targets: []Subject{member}, Duration: 24 * time.Hour, Ref: "#123"}, true, Confirm, ""},
		{"风纪委员不填依据", Request{Action: "timeout", Actor: subj("1", rFengji), Targets: []Subject{member}, Duration: time.Hour}, false, "", "工单号"},
		{"风纪委员超过上限", Request{Action: "timeout", Actor: subj("1", rFengji), Targets: []Subject{member}, Duration: 48 * time.Hour, Ref: "#5"}, false, "", "最多只能给 1 天"},
		{"风纪委员不能禁言同级", Request{Action: "timeout", Actor: subj("1", rFengji), Targets: []Subject{subj("2", rDayi)}, Duration: time.Hour, Ref: "#5"}, false, "", "不比你低"},
		{"风纪委员不能禁言管理", Request{Action: "timeout", Actor: subj("1", rFengji), Targets: []Subject{subj("2", rMod)}, Duration: time.Hour, Ref: "#5"}, false, "", "不比你低"},
		{"不能对自己", Request{Action: "timeout", Actor: subj("1", rMod), Targets: []Subject{subj("1", rMod)}, Duration: time.Hour}, false, "", "不能对自己"},
		{"不能对 bot", Request{Action: "timeout", Actor: subj("1", rMod), Targets: []Subject{{UserID: "7", IsBot: true}}, Duration: time.Hour}, false, "", "bot"},
		{"反商业化理由不对", Request{Action: "timeout", Actor: subj("1", rFanShang), Targets: []Subject{member}, Duration: time.Hour, Reason: "刷屏"}, false, "", "理由只能选"},
		{"反商业化理由对", Request{Action: "timeout", Actor: subj("1", rFanShang), Targets: []Subject{member}, Duration: time.Hour, Reason: "商业化"}, true, Confirm, ""},
		{"答疑协管在答疑区", Request{Action: "timeout", Actor: subj("1", rDayi), Targets: []Subject{member}, Duration: time.Hour, Channels: []string{"5", chDayi}}, true, Confirm, ""},
		{"答疑协管不在答疑区", Request{Action: "timeout", Actor: subj("1", rDayi), Targets: []Subject{member}, Duration: time.Hour, Channels: []string{"5", "6"}}, false, "", "指定的频道"},
		{"兼任时取能通过的那条", Request{Action: "timeout", Actor: subj("1", rDayi, rFengji), Targets: []Subject{member}, Duration: time.Hour, Ref: "#1", Channels: []string{"6"}}, true, Confirm, ""},
		{"封禁要第二人", Request{Action: "ban", Actor: subj("1", rMod), Targets: []Subject{member}}, true, Second, ""},
		{"封禁限频", Request{Action: "ban", Actor: subj("1", rMod), Targets: []Subject{member}, RecentCount: 2}, false, "", "每小时最多 2 次"},
		{"管理组不能动 admin", Request{Action: "timeout", Actor: subj("1", rMod), Targets: []Subject{subj("2", rAdmin)}, Duration: time.Hour}, false, "", "不比你低"},
		{"超管没写进能力表也不能用", Request{Action: "history", Actor: Subject{UserID: owner}, Targets: []Subject{subj("2", rAdmin)}}, false, "", "没有「查处罚记录」的权限"},
		{"不在服务器的人可以被封", Request{Action: "ban", Actor: subj("1", rMod), Targets: []Subject{{UserID: "8"}}}, true, Second, ""},
		{"帖主在自己的帖子", Request{Action: "thread_kick", Actor: member, Targets: []Subject{subj("9002")}, ThreadOwnerID: "9001"}, true, Confirm, ""},
		{"帖主在别人的帖子", Request{Action: "thread_kick", Actor: member, Targets: []Subject{subj("9002")}, ThreadOwnerID: "9003"}, false, "", "自己开的帖子"},
		// 娱乐、自助性质的不比排位
		{"帖主自助可以移出风纪委员", Request{Action: "thread_kick", Actor: member, Targets: []Subject{subj("9002", rFengji)}, ThreadOwnerID: "9001"}, true, Confirm, ""},
		{"帖主自助可以移出管理组", Request{Action: "thread_kick", Actor: member, Targets: []Subject{subj("9002", rMod)}, ThreadOwnerID: "9001"}, true, Confirm, ""},
		{"别人帖子里仍然不行", Request{Action: "thread_kick", Actor: member, Targets: []Subject{subj("9002", rMod)}, ThreadOwnerID: "9003"}, false, "", "自己开的帖子"},
		{"搬石公投可以投管理组", Request{Action: "selfmod_mute", Actor: member, Targets: []Subject{subj("9002", rMod)}}, true, Confirm, ""},
		{"搬石公投可以投同级", Request{Action: "selfmod_delete", Actor: subj("1", rVerified, rFengji), Targets: []Subject{subj("2", rVerified, rDayi)}}, true, Confirm, ""},
		{"搬石公投仍不能投 bot", Request{Action: "selfmod_mute", Actor: member, Targets: []Subject{{UserID: "9002", IsBot: true}}}, false, "", "不能对 bot"},
		{"搬石公投仍不能投自己", Request{Action: "selfmod_mute", Actor: member, Targets: []Subject{subj("9001", rVerified)}}, false, "", "不能对自己"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := e.Check(c.req)
			if d.Allowed != c.allow {
				t.Fatalf("allowed=%v want %v (reason %q)", d.Allowed, c.allow, d.Reason)
			}
			if c.allow && d.Approval != c.approve {
				t.Errorf("approval=%q want %q", d.Approval, c.approve)
			}
			if !c.allow && !strings.Contains(d.Reason, c.why) {
				t.Errorf("reason=%q want contains %q", d.Reason, c.why)
			}
		})
	}
}

func TestRoles(t *testing.T) {
	e := engine(t)
	mod := subj("1", rMod)
	// 管理组给有前置的人发答疑协管
	d := e.Check(Request{Action: "role_add", Actor: mod, Targets: []Subject{subj("2", rDayiAI)}, RoleID: rDayi})
	if !d.Allowed {
		t.Fatal(d.Reason)
	}
	// 没有前置组
	d = e.Check(Request{Action: "role_add", Actor: mod, Targets: []Subject{subj("2")}, RoleID: rDayi})
	if d.Allowed || !strings.Contains(d.Reason, "前置") {
		t.Fatalf("应该因为前置组拒绝：%+v", d)
	}
	// 风纪委员不能兼反商业化
	d = e.Check(Request{Action: "role_add", Actor: mod, Targets: []Subject{subj("2", rJianshe, rFengji)}, RoleID: rFanShang})
	if d.Allowed || !strings.Contains(d.Reason, "不能兼任") {
		t.Fatalf("应该因为兼任拒绝：%+v", d)
	}
	// 管理组不能发管理组
	d = e.Check(Request{Action: "role_add", Actor: mod, Targets: []Subject{subj("2")}, RoleID: rMod})
	if d.Allowed {
		t.Fatal("管理组不能发管理组")
	}
	// 自己领取答疑协管
	me := subj("3", rDayiAI)
	d = e.Check(Request{Action: "role_claim", Actor: me, Targets: []Subject{me}, RoleID: rDayi})
	if !d.Allowed || d.Approval != Direct {
		t.Fatalf("应该能直接领：%+v", d)
	}
	// 已经是中层的人也能领
	me2 := subj("5", rDayiAI, rFengji)
	if d = e.Check(Request{Action: "role_claim", Actor: me2, Targets: []Subject{me2}, RoleID: rDayi}); !d.Allowed {
		t.Fatalf("中层也应该能领：%+v", d)
	}
	// 没有答疑AI 不能领
	d = e.Check(Request{Action: "role_claim", Actor: subj("4", rVerified), Targets: []Subject{subj("4", rVerified)}, RoleID: rDayi})
	if d.Allowed {
		t.Fatal("没有前置组不能领")
	}
	// 前置组没了，自动收回
	if got := e.Orphaned([]string{rDayi, rVerified}); len(got) != 1 || got[0] != rDayi {
		t.Fatalf("Orphaned=%v", got)
	}
	if got := e.Orphaned([]string{rDayi, rDayiAI}); len(got) != 0 {
		t.Fatalf("Orphaned=%v", got)
	}
}

func TestApprove(t *testing.T) {
	e := engine(t)
	d := e.Check(Request{Action: "ban", Actor: subj("1", rMod), Targets: []Subject{subj("9")}})
	if why := e.CanApprove(subj("1", rMod), "1", d); why == "" {
		t.Fatal("发起人不能批准自己")
	}
	if why := e.CanApprove(subj("2", rFengji), "1", d); why == "" {
		t.Fatal("风纪委员不能批准封禁")
	}
	if why := e.CanApprove(subj("2", rMod), "1", d); why != "" {
		t.Fatal(why)
	}
}

func TestValidRef(t *testing.T) {
	for _, s := range []string{"123", "#45", "工单 78", "https://discord.com/channels/1/2/3"} {
		if !ValidRef(s) {
			t.Errorf("%q 应该有效", s)
		}
	}
	for _, s := range []string{"", "随便", "https://evil.com/channels/1/2/3"} {
		if ValidRef(s) {
			t.Errorf("%q 应该无效", s)
		}
	}
}

// 有启用中的领取规则的组：自助领取不看能力表条目的 roles 白名单，其他动作照旧看。
func TestRuleManagedClaim(t *testing.T) {
	e := engine(t)
	me := subj("3", rDayiAI)
	d := e.Check(Request{Action: "role_claim", Actor: me, Targets: []Subject{me}, RoleID: rJianshe})
	if d.Allowed {
		t.Fatal("白名单外、没有领取规则的组不能领")
	}
	d = e.Check(Request{Action: "role_claim", Actor: me, Targets: []Subject{me}, RoleID: rJianshe, RuleManaged: true})
	if !d.Allowed {
		t.Fatalf("有领取规则的组应能领：%+v", d)
	}
	// 任职规则照样查（不能兼任）
	me2 := subj("5", rFengji)
	d = e.Check(Request{Action: "role_claim", Actor: me2, Targets: []Subject{me2}, RoleID: rFanShang, RuleManaged: true})
	if d.Allowed {
		t.Fatal("不能兼任仍要拦")
	}
	// 别的动作不受影响
	mod := subj("1", rMod)
	d = e.Check(Request{Action: "role_add", Actor: mod, Targets: []Subject{subj("2")}, RoleID: rMod, RuleManaged: true})
	if d.Allowed {
		t.Fatal("role_add 不受 RuleManaged 影响")
	}
}

func TestDailyTargets(t *testing.T) {
	e := engine(t)
	actor := subj("1", rMod)
	member := subj("9001", rVerified)
	base := Request{Action: "ban", Actor: actor, Targets: []Subject{member}}
	r := base
	r.RecentTargets, r.BatchSize = 3, 2
	if d := e.Check(r); !d.Allowed {
		t.Fatalf("3+2=5 应该允许：%s", d.Reason)
	}
	r.BatchSize = 3
	if d := e.Check(r); d.Allowed || !strings.Contains(d.Reason, "累计最多 5 人") || !strings.Contains(d.Reason, "超管") {
		t.Fatalf("3+3>5 应该拒绝：%+v", d)
	}
	r.NoDailyCap = true
	if d := e.Check(r); !d.Allowed {
		t.Fatalf("超管不受累计上限：%s", d.Reason)
	}
	r = base
	r.RecentTargets = 5 // 没填 BatchSize 按 Targets 算 1 人
	if d := e.Check(r); d.Allowed {
		t.Fatal("5+1>5 应该拒绝")
	}
}

func TestApprovalUnknownAction(t *testing.T) {
	bad := strings.Replace(testCfg, "    ban: 2\n", "    ban: 2\n    ban_bach: 1\n", 1)
	if _, err := config.Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "ban_bach") {
		t.Fatalf("写错的动作名应该报错：%v", err)
	}
}

func TestCanAt(t *testing.T) {
	e := engine(t)
	if e.CanAt(subj("1", rVerified), "thread_kick", nil) {
		t.Fatal("只限自己帖子的条目不算")
	}
	if !e.CanAt(subj("1", rMod), "timeout", []string{"x"}) {
		t.Fatal("管理组禁言不限范围")
	}
	if e.CanAt(subj("1", rDayi), "timeout", []string{"x"}) || !e.CanAt(subj("1", rDayi), "timeout", []string{"x", chDayi}) {
		t.Fatal("答疑协管只在答疑区")
	}
}
