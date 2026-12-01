package roles

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	roleQA     = "200000000000000106" // 答疑协管
	roleQAAI   = "200000000000000032" // 答疑AI
	roleSec    = "200000000000000067" // 秘书组
	roleSecPre = "200000000000000056" // 能工智人
	roleOther  = "100000000000000999"
)

func testEngine() *policy.Engine {
	return policy.New(&config.Config{Offices: config.Offices{Prerequisites: map[string][]string{
		roleQA:  {roleQAAI},
		roleSec: {roleSecPre},
	}}})
}

func TestNoticeEmbed(t *testing.T) {
	n := notice{Kind: noticeAppoint, UserID: "1", RoleID: "2", ActorID: "3", Reason: "表现好", ActionID: "abc"}
	e := n.embed()
	if e.Title != "任命公示" || !strings.Contains(e.Description, "<@1>") || !strings.Contains(e.Description, "<@&2>") {
		t.Fatalf("任命公示不对：%+v", e)
	}
	if e.Footer == nil || e.Footer.Text != "操作编号 abc" {
		t.Fatalf("缺操作编号：%+v", e.Footer)
	}
	if !hasField(e.Fields, "操作人", "<@3>") || !hasField(e.Fields, "理由", "表现好") {
		t.Fatalf("字段不对：%+v", e.Fields)
	}

	n.Kind = noticeDismiss
	if e := n.embed(); e.Title != "卸任公示" || !strings.Contains(e.Description, "卸任") {
		t.Fatalf("卸任公示不对：%+v", e)
	}

	n = notice{Kind: noticeClaim, UserID: "1", RoleID: "2", ActionID: "x"}
	if e := n.embed(); e.Title != "任命公示" || !strings.Contains(e.Description, "自助领取") {
		t.Fatalf("领取公示不对：%+v", e)
	}
}

func TestNoticeAuto(t *testing.T) {
	n := notice{Kind: noticeAuto, UserID: "1", RoleID: roleQA, ActionID: "x", Prereqs: []string{roleQAAI}, RoleName: "答疑协管"}
	e := n.embed()
	if e.Title != "卸任公示" {
		t.Fatalf("标题不对：%s", e.Title)
	}
	if !hasField(e.Fields, "原因", "前置身份组失效，自动收回") || !hasField(e.Fields, "原因", "<@&"+roleQAAI+">") {
		t.Fatalf("没注明自动收回原因：%+v", e.Fields)
	}
	if !hasField(e.Fields, "操作人", "系统自动") {
		t.Fatalf("操作人不对：%+v", e.Fields)
	}
	dm := n.dm()
	if !strings.Contains(dm, "答疑协管") || !strings.Contains(dm, "前置身份组失效") || !strings.Contains(dm, "x") {
		t.Fatalf("私信不对：%s", dm)
	}
}

func TestNoticeDM(t *testing.T) {
	n := notice{Kind: noticeAppoint, RoleID: "2", RoleName: "风纪委员", GuildName: "本服", Reason: "r", ActionID: "id1"}
	if got := n.dm(); got != "你在「本服」被任命为「风纪委员」。理由：r。操作编号 id1。" {
		t.Fatalf("私信：%s", got)
	}
	n = notice{Kind: noticeDismiss, RoleID: "2", ActionID: "id2"}
	if got := n.dm(); got != "你已卸任「2」。操作编号 id2。" {
		t.Fatalf("没有组名时应退回 ID：%s", got)
	}
}

func TestAuditReason(t *testing.T) {
	got := auditReason("abc", "123", "理由 有空格")
	dec, err := url.PathUnescape(got)
	if err != nil {
		t.Fatal(err)
	}
	if dec != "操作编号 abc 发起人 123 理由：理由 有空格" {
		t.Fatalf("解码后：%q", dec)
	}
	// 请求头里不能有非 ASCII 和空格
	if regexp.MustCompile(`[^\x21-\x7e]`).MatchString(got) {
		t.Fatalf("没编码干净：%q", got)
	}
	long := auditReason("abc", "123", strings.Repeat("长", 1000))
	dec, _ = url.PathUnescape(long)
	if utf8.RuneCountInString(dec) != 512 {
		t.Fatalf("应截到 512 字，实际 %d", utf8.RuneCountInString(dec))
	}
}

func TestCascadeAfterRemove(t *testing.T) {
	e := testEngine()
	// 摘掉 答疑AI → 答疑协管 连带收回
	got := cascadeAfterRemove(e.Orphaned, []string{roleQAAI, roleQA, roleOther}, roleQAAI)
	if !slices.Equal(got, []string{roleQA}) {
		t.Fatalf("应连带收回答疑协管，得到 %v", got)
	}
	// 摘掉无关的组 → 不连带
	if got := cascadeAfterRemove(e.Orphaned, []string{roleQAAI, roleQA, roleOther}, roleOther); len(got) != 0 {
		t.Fatalf("不应连带：%v", got)
	}
	// 本来就是孤儿的组（秘书组没有前置组）不算连带
	if got := cascadeAfterRemove(e.Orphaned, []string{roleQAAI, roleQA, roleSec}, roleQAAI); !slices.Equal(got, []string{roleQA}) {
		t.Fatalf("得到 %v", got)
	}
	// 不改原切片
	cur := []string{roleQAAI, roleQA}
	_ = cascadeAfterRemove(e.Orphaned, cur, roleQAAI)
	if !slices.Equal(cur, []string{roleQAAI, roleQA}) {
		t.Fatalf("原切片被改了：%v", cur)
	}
}

func TestInflight(t *testing.T) {
	f := newInflight()
	k := inflightKey("g", "u", "r")
	if !f.start(k) {
		t.Fatal("第一次应该拿到")
	}
	if f.start(k) {
		t.Fatal("处理中不应再拿到")
	}
	if !f.start(inflightKey("g", "u", "r2")) {
		t.Fatal("别的组不受影响")
	}
	f.done(k)
	if !f.start(k) {
		t.Fatal("处理完应能再拿到")
	}
}

func TestAutoAuditLine(t *testing.T) {
	ok := autoAuditLine("id", "1", roleQA, []string{roleQAAI}, nil)
	if !strings.Contains(ok, "自动收回身份组") || !strings.Contains(ok, "前置身份组失效") || !strings.Contains(ok, "`id`") {
		t.Fatalf("日志：%s", ok)
	}
	bad := autoAuditLine("id", "1", roleQA, nil, errors.New("403"))
	if !strings.Contains(bad, "失败") || !strings.Contains(bad, "403") {
		t.Fatalf("失败日志：%s", bad)
	}
}

func TestRegistered(t *testing.T) {
	for _, k := range []string{kindAdd, kindRemove, kindClaim} {
		if _, ok := core.HandlerFor(k); !ok {
			t.Fatalf("%s 没注册", k)
		}
		if !config.KnownAction(k) {
			t.Fatalf("%s 不在配置的动作表里", k)
		}
	}
}

// Discord 对命令名、描述有格式要求，写错了注册命令时整批失败。
func TestCommandsValid(t *testing.T) {
	name := regexp.MustCompile(`^[-_\p{L}\p{N}]{1,32}$`)
	cmds := New().Commands()
	if len(cmds) != 3 {
		t.Fatalf("应有 3 个命令，得到 %d", len(cmds))
	}
	var check func(n, d string)
	check = func(n, d string) {
		if !name.MatchString(n) || strings.ToLower(n) != n {
			t.Errorf("名字不合法：%q", n)
		}
		if l := utf8.RuneCountInString(d); l < 1 || l > 100 {
			t.Errorf("%q 的描述长度不对：%d", n, l)
		}
	}
	for _, c := range cmds {
		check(c.Name, c.Description)
		for _, o := range c.Options {
			check(o.Name, o.Description)
			for _, oo := range o.Options {
				check(oo.Name, oo.Description)
			}
		}
	}
	if cmds[0].DefaultMemberPermissions == nil {
		t.Error("/职务 应该对普通成员隐藏")
	}
	if cmds[1].DefaultMemberPermissions == nil {
		t.Error("/领取面板 应该对普通成员隐藏")
	}
}

// 用示例配置确认：本模块组出的请求形状，policy 能按预期判断（领取要有前置组、只能领白名单里的组）。
func TestClaimWithExampleConfig(t *testing.T) {
	cfg, err := config.Load("../../../config/config.example.yaml")
	if err != nil {
		t.Skip("示例配置读不了：", err)
	}
	e := policy.New(cfg)
	me := policy.Subject{UserID: "1", RoleIDs: []string{roleQAAI}}
	req := policy.Request{Action: kindClaim, Actor: me, Targets: []policy.Subject{me}, RoleID: roleQA}
	if d := e.Check(req); !d.Allowed || d.Approval != policy.Direct {
		t.Fatalf("有前置组应能直接领取：%+v", d)
	}
	req.RoleID = roleSec
	if d := e.Check(req); d.Allowed {
		t.Fatal("白名单外的组不应能领")
	}
	none := policy.Subject{UserID: "2"}
	req = policy.Request{Action: kindClaim, Actor: none, Targets: []policy.Subject{none}, RoleID: roleQA}
	if d := e.Check(req); d.Allowed {
		t.Fatal("没有前置组不应能领")
	}
	// 自动收回：前置组没了，答疑协管就是孤儿
	if got := e.Orphaned([]string{roleQA}); !slices.Equal(got, []string{roleQA}) {
		t.Fatalf("Orphaned：%v", got)
	}
}

func hasField(fs []*discordgo.MessageEmbedField, name, sub string) bool {
	for _, f := range fs {
		if f.Name == name && strings.Contains(f.Value, sub) {
			return true
		}
	}
	return false
}

// 按频道查活跃度的显示：累计三项、今天、活跃天数段只在有天数要求时出现。
func TestActivityChannelBlock(t *testing.T) {
	total := store.Activity{Messages: 3143, Mentioned: 1589, Mentioning: 2129}
	got := activityChannelBlock("123", total, store.Activity{Messages: 5, Mentioning: 1}, "2026-11-25", "2026-11-16", "2026-11-25",
		[]string{"答疑 AI：每日发言≥100，需 7 天；当前 8 天"})
	for _, want := range []string{"<#123>", "总发言数：3143", "总被提及数：1589", "总主动提及数：2129",
		"今日已发送（UTC 日 2026-11-25）：发言 5 | 被提及 0 | 主动提及 1", "日表覆盖范围：2026-11-16 至 2026-11-25", "· 答疑 AI：每日发言≥100，需 7 天；当前 8 天"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺 %q：\n%s", want, got)
		}
	}
	got = activityChannelBlock("123", store.Activity{}, store.Activity{}, "2026-11-25", "", "", nil)
	if !strings.Contains(got, "今日（UTC 日 2026-11-25）：暂无数据") || strings.Contains(got, "活跃天数") {
		t.Errorf("没数据、没天数要求：\n%s", got)
	}
}

// 给成员看的频道列表去掉别的服务器的频道；全被去掉时照原样列；管理看的全列。
func TestChannelListHidesOtherGuilds(t *testing.T) {
	defer func() { shownChannel = nil }()
	shownChannel = func(id string) bool { return id != "test" }
	if got := channelList([]string{"test", "qa"}); got != "<#qa>" {
		t.Errorf("要去掉测试频道：%s", got)
	}
	if got := channelList([]string{"test"}); got != "<#test>" {
		t.Errorf("全去掉时照原样：%s", got)
	}
	if got := channelListAll([]string{"test", "qa"}); got != "<#test>+<#qa>（合计）" {
		t.Errorf("管理看的全列：%s", got)
	}
}

// 查询活跃度的频道补全只列统计的频道，按名字或 ID 过滤，最多 25 个。
func TestActivityChoices(t *testing.T) {
	names := map[string]string{"1": "看完再问：新手答疑", "2": "闲聊"}
	name := func(id string) string { return names[id] }
	got := activityChoices([]string{"1", "2"}, name, "")
	if len(got) != 2 || got[0].Name != "#看完再问：新手答疑" || got[0].Value != "1" {
		t.Fatalf("全部：%+v", got)
	}
	if got := activityChoices([]string{"1", "2"}, name, "答疑"); len(got) != 1 || got[0].Value != "1" {
		t.Errorf("按名字过滤：%+v", got)
	}
	if got := activityChoices([]string{"1", "2"}, name, "2"); len(got) != 1 || got[0].Value != "2" {
		t.Errorf("按 ID 过滤：%+v", got)
	}
	many := make([]string, 30)
	for k := range many {
		many[k] = string(rune('a' + k))
	}
	if got := activityChoices(many, func(id string) string { return id }, ""); len(got) != 25 {
		t.Errorf("最多 25 个：%d", len(got))
	}
}
