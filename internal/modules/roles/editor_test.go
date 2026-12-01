package roles

import (
	"reflect"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func TestParseIDs(t *testing.T) {
	aliases := map[string]string{"管理组": "100000000000000001", "坏": "abc"}
	got, err := parseIDs("<@&200000000000000002>， 管理组、<#300000000000000003>\n200000000000000002", aliases)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"200000000000000002", "100000000000000001", "300000000000000003"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	for _, s := range []string{"不存在", "坏", "12ab"} {
		if _, err := parseIDs(s, aliases); err == nil {
			t.Errorf("%q 应报错", s)
		}
	}
	if got, err := parseIDs("  ", aliases); err != nil || len(got) != 0 {
		t.Fatalf("空：%v %v", got, err)
	}
}

func TestParseScalars(t *testing.T) {
	if a, b, err := parsePair("3／2", "票"); err != nil || a != 3 || b != 2 {
		t.Fatalf("pair：%d %d %v", a, b, err)
	}
	if a, b, err := parsePair("", "票"); err != nil || a != 0 || b != 0 {
		t.Fatal("空 pair 应为 0/0")
	}
	for _, s := range []string{"3", "a/1", "-1/2"} {
		if _, _, err := parsePair(s, "票"); err == nil {
			t.Errorf("pair %q 应报错", s)
		}
	}
	if n, err := parseInt("不限", "x"); err != nil || n != 0 {
		t.Fatal("不限 = 0")
	}
	if _, err := parseInt("-3", "x"); err == nil {
		t.Fatal("负数应报错")
	}
	if d, err := parseDur("7d", "x"); err != nil || d.D().Hours() != 168 {
		t.Fatalf("7d：%v %v", d, err)
	}
	if _, err := parseDur("七天", "x"); err == nil {
		t.Fatal("坏时长应报错")
	}
	if v, err := yes("是"); err != nil || !v {
		t.Fatal("是")
	}
	if v, err := yes(""); err != nil || v {
		t.Fatal("空＝否")
	}
	if _, err := yes("也许"); err == nil {
		t.Fatal("也许应报错")
	}
}

func TestApplySectionEachSection(t *testing.T) {
	al := map[string]string{"审核": "400000000000000004", "管理组": "100000000000000001", "主服": "900000000000000009"}
	defSrc := []config.CreatorSource{{Guild: "900000000000000009", Forums: []string{"800000000000000008"}}}
	r := newRuleTemplate()
	steps := []struct {
		sec string
		v   map[string]string
	}{
		{"basic", map[string]string{"label": " 测试 ", "category": "中层", "reason": "必填", "paused": "否"}},
		{"review", map[string]string{"approval": "投票", "review_channel": "审核", "voters": "管理组", "votes": "3/3", "expire": "7d"}},
		{"roles", map[string]string{"prerequisite": "100000000000000001", "forbid": "<@&200000000000000002>", "max_members": "5", "cooldown": "3d"}},
		{"act", map[string]string{"channels": "300000000000000003 300000000000000013", "messages": "10", "daily": "50/3"}},
		{"acct", map[string]string{"join_days": "30", "account_days": "90", "no_punish_days": "14"}},
		{"time", map[string]string{"ask_every": "30d", "term_max": "60d"}},
		{"work", map[string]string{"reactions": "5", "min_post_age": "72h"}},
		{"dm", map[string]string{"dm_approved": " 恭喜 "}},
	}
	for _, s := range steps {
		if err := applySection(s.sec, &r, s.v, al, defSrc); err != nil {
			t.Fatalf("%s：%v", s.sec, err)
		}
	}
	if r.Label != "测试" || r.Category != "中层" || r.Reason != config.ReasonRequired || r.Paused {
		t.Fatalf("basic：%+v", r)
	}
	if r.Approval != config.ApplyVote || r.ReviewChannel != "400000000000000004" || r.ApproveVotes != 3 || r.RejectVotes != 3 || r.Voters[0] != "100000000000000001" {
		t.Fatalf("review：%+v", r)
	}
	if r.MaxMembers != 5 || r.Forbid[0] != "200000000000000002" || r.Cooldown.D().Hours() != 72 {
		t.Fatalf("roles：%+v", r)
	}
	if a := r.Activity; a == nil || len(a.Channels) != 2 || a.Channel != a.Channels[0] || a.DailyMessages != 50 || a.ActiveDays != 3 {
		t.Fatalf("act：%+v", r.Activity)
	}
	if r.JoinDays != 30 || r.AccountDays != 90 || r.NoPunishDays != 14 {
		t.Fatal("acct")
	}
	if r.Term == nil || r.Term.Max.D().Hours() != 60*24 {
		t.Fatal("time")
	}
	if c := r.Creator; c == nil || c.Reactions != 5 || !reflect.DeepEqual(c.Sources, defSrc) {
		t.Fatalf("work：%+v", r.Creator)
	}
	if r.DMApproved != "恭喜" {
		t.Fatal("dm")
	}
	// 存库前的校验也要过
	cp := r
	if probs := config.NormalizeRule("1", &cp, "规则"); len(probs) > 0 {
		t.Fatalf("normalize：%v", probs)
	}

	// 往返：表单里显示的值原样提交，规则不变
	for _, sec := range []string{"basic", "review", "roles", "act", "acct", "time", "work", "dm"} {
		_, fields := sectionFields(sec, &r)
		v := map[string]string{}
		for _, f := range fields {
			v[f.ID] = f.Value
		}
		before := r
		if err := applySection(sec, &r, v, al, defSrc); err != nil {
			t.Fatalf("往返 %s：%v", sec, err)
		}
		if d := ruleDiff(&before, &r); len(d) > 0 {
			t.Fatalf("往返 %s 改了东西：%v", sec, d)
		}
	}

	// 清空：活跃度、作品、任期
	_ = applySection("act", &r, map[string]string{}, al, defSrc)
	_ = applySection("work", &r, map[string]string{"reactions": ""}, al, defSrc)
	_ = applySection("time", &r, map[string]string{}, al, defSrc)
	if r.Activity != nil || r.Creator != nil || r.Term != nil {
		t.Fatal("清空没生效")
	}
}

func TestApplySectionErrorsKeepRule(t *testing.T) {
	r := newRuleTemplate()
	r.Label = "原样"
	before := r
	cases := []struct {
		sec string
		v   map[string]string
	}{
		{"basic", map[string]string{"label": "新", "reason": "随便"}},
		{"basic", map[string]string{"paused": "也许"}},
		{"review", map[string]string{"approval": "抽签"}},
		{"review", map[string]string{"review_channel": "400000000000000004 400000000000000005"}},
		{"review", map[string]string{"votes": "3"}},
		{"roles", map[string]string{"max_members": "-1"}},
		{"roles", map[string]string{"bundle": "没这个别名"}},
		{"act", map[string]string{"messages": "10"}},
		{"time", map[string]string{"expire_after": "很久"}},
		{"work", map[string]string{"reactions": "3", "sources": "没冒号的一行"}},
		{"dm", map[string]string{"style": "随便"}},
		{"nope", map[string]string{}},
	}
	for _, c := range cases {
		if err := applySection(c.sec, &r, c.v, nil, nil); err == nil {
			t.Errorf("%s %v 应报错", c.sec, c.v)
		}
		if !reflect.DeepEqual(r, before) {
			t.Fatalf("%s 出错后规则被改了", c.sec)
		}
	}
}

func TestRuleDiff(t *testing.T) {
	a := config.RoleApply{Approval: config.ApplyDirect, MaxMembers: 3}
	b := a
	b.MaxMembers = 5
	b.Paused = true
	d := ruleDiff(&a, &b)
	if len(d) != 2 || !strings.Contains(strings.Join(d, "\n"), "名额：3 人 → 5 人") {
		t.Fatalf("diff：%v", d)
	}
	if len(ruleDiff(&a, &a)) != 0 {
		t.Fatal("相同规则不该有差异")
	}
	if len(ruleDiff(nil, &a)) != len(ruleFields(&a)) {
		t.Fatal("新增要列出全部项")
	}
}

func TestRuleSafety(t *testing.T) {
	const guild = "1"
	roles := map[string]roleInfo{
		"10": {Exists: true, Position: 5},
		"11": {Exists: true, Position: 5, Perms: discordgo.PermissionBanMembers},
		"12": {Exists: true, Position: 20},
		"13": {Exists: true, Position: 30},
		"14": {Exists: true, Position: 3, Managed: true},
		"15": {Exists: true, Position: 4},
	}
	info := func(id string) roleInfo { return roles[id] }
	ranked := func(id string) bool { return id == "15" }
	direct := &config.RoleApply{Approval: config.ApplyDirect}
	vote := &config.RoleApply{Approval: config.ApplyVote}
	const actorTop, botTop = 20, 25
	check := func(name, role string, rule *config.RoleApply, disabling, super bool, wantProblem bool) {
		t.Helper()
		got := ruleSafety(guild, role, rule, disabling, info, actorTop, botTop, super, ranked)
		if (len(got) > 0) != wantProblem {
			t.Errorf("%s：%v", name, got)
		}
	}
	check("普通组 direct", "10", direct, false, false, false)
	check("危险权限 direct", "11", direct, false, false, true)
	check("危险权限 vote", "11", vote, false, false, false)
	check("职务组 direct", "15", direct, false, false, true)
	check("职务组 vote", "15", vote, false, false, false)
	check("和操作者一样高", "12", vote, false, false, true)
	check("超管可以设高位组", "12", vote, false, true, false)
	check("高过 bot", "13", vote, false, true, true)
	check("集成组", "14", vote, false, false, true)
	check("不存在", "99", vote, false, false, true)
	check("@everyone", guild, vote, false, false, true)
	check("停用危险组只看排位", "11", direct, true, false, false)
	check("停用高位组也拦", "12", nil, true, false, true)
	check("配套组带危险权限", "10", &config.RoleApply{Approval: config.ApplyDirect, Bundle: []string{"11"}}, false, false, true)
	check("配套组高过 bot", "10", &config.RoleApply{Approval: config.ApplyVote, Bundle: []string{"13"}}, false, true, true)
}

func TestStatusLinesAndActivityLine(t *testing.T) {
	name := func(id string) string { return "组" + id }
	list := []roleStatus{
		{RoleID: "1", Category: "中层", Rule: &config.RoleApply{Approval: config.ApplyVote, MaxMembers: 3}, Holders: 1, Pending: 1},
		{RoleID: "2", Category: "中层", Rule: &config.RoleApply{Approval: config.ApplyDirect, Paused: true}, Holders: 2},
		{RoleID: "3", Category: "其他", Rule: &config.RoleApply{Approval: config.ApplyDirect}},
	}
	s := statusLines(list, name)
	for _, want := range []string{"**【中层】**", "**【其他】**", "上限 **3**，空缺 **1**，待审核 **1**", "暂停招募", "上限 **∞**"} {
		if !strings.Contains(s, want) {
			t.Errorf("缺少 %q：\n%s", want, s)
		}
	}
	if strings.Count(s, "【中层】") != 1 {
		t.Error("同一分类只出一个标题")
	}
	if statusLines(nil, name) == "" {
		t.Error("空列表要有提示")
	}
	a := &config.ApplyActivity{Channels: []string{"7"}, Messages: 100, DailyMessages: 20, ActiveDays: 3}
	line := activityLine("答疑", a, store.Activity{Messages: 40}, 2)
	if !strings.Contains(line, "发言 40/100") || !strings.Contains(line, "天数 2/3") {
		t.Fatalf("activityLine：%s", line)
	}
}

func TestToggleStyle(t *testing.T) {
	r := newRuleTemplate()
	if err := applySection("dm", &r, map[string]string{"style": "开关"}, nil, nil); err != nil || !r.Toggle {
		t.Fatalf("开关没生效：%v %v", err, r.Toggle)
	}
	if _, fs := sectionFields("dm", &r); fs[len(fs)-1].Value != "开关" {
		t.Fatalf("表单回填：%+v", fs)
	}
	if err := applySection("dm", &r, map[string]string{"style": "岗位"}, nil, nil); err != nil || r.Toggle {
		t.Fatal("改回岗位没生效")
	}
	name := func(id string) string { return "组" + id }
	s := statusLines([]roleStatus{
		{RoleID: "1", Category: "分区", Rule: &config.RoleApply{Approval: config.ApplyDirect, Toggle: true}, Holders: 0},
		{RoleID: "2", Category: "分区", Rule: &config.RoleApply{Approval: config.ApplyDirect, Toggle: true, Paused: true}},
	}, name)
	if strings.Contains(s, "现任") || !strings.Contains(s, "直接领取，可随时退出") || !strings.Contains(s, "暂停领取") {
		t.Fatalf("开关型不该显示名额：\n%s", s)
	}
	btn := toggleButtons([]string{"1"}, "领取 / 退出", name)[0].(discordgo.ActionsRow).Components
	if len(btn) != 1 || btn[0].(discordgo.Button).CustomID != togglePrefix+"1" || btn[0].(discordgo.Button).Label != "领取 / 退出" {
		t.Fatalf("单组按钮：%+v", btn)
	}
	btn = toggleButtons([]string{"1", "2"}, "忽略", name)[0].(discordgo.ActionsRow).Components
	if len(btn) != 2 || btn[1].(discordgo.Button).Label != "组2" {
		t.Fatalf("多组按钮：%+v", btn)
	}
}

func TestParseReasonMinLen(t *testing.T) {
	cases := []struct {
		in   string
		mode string
		min  int
		bad  bool
	}{
		{"必填", config.ReasonRequired, 0, false},
		{"必填 100", config.ReasonRequired, 100, false},
		{"必填，至少100字", config.ReasonRequired, 100, false},
		{"必填 2", config.ReasonRequired, 0, false},
		{"可选", config.ReasonOptional, 0, false},
		{"", config.ReasonOff, 0, false},
		{"可选 100", "", 0, true},
		{"必填 501", "", 0, true},
		{"随便", "", 0, true},
	}
	for _, c := range cases {
		mode, min, err := parseReason(c.in)
		if (err != nil) != c.bad || (!c.bad && (mode != c.mode || min != c.min)) {
			t.Fatalf("%q → %q %d %v", c.in, mode, min, err)
		}
	}
	r := config.RoleApply{Reason: config.ReasonRequired, ReasonMinLen: 100}
	if r.ReasonTooShort("要写小作文啊") != 100 || r.ReasonTooShort(strings.Repeat("字", 100)) != 0 {
		t.Fatal("字数下限按字符算")
	}
	if r.ReasonText() != "必填（至少 100 字）" {
		t.Fatal(r.ReasonText())
	}
	if (&config.RoleApply{Reason: config.ReasonOptional, ReasonMinLen: 100}).ReasonTooShort("") != 0 {
		t.Fatal("可选时不看字数")
	}
}
