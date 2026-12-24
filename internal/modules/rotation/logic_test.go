package rotation

import (
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestNextMonthlyRun(t *testing.T) {
	sh := mustZone(t, "Asia/Shanghai")
	cases := []struct {
		after time.Time
		want  time.Time
	}{
		// 本月 15 日还没到：本月
		{time.Date(2026, 11, 10, 12, 0, 0, 0, sh), time.Date(2026, 11, 15, 9, 0, 0, 0, sh)},
		// 正好在那一刻：严格晚于，所以是下个月
		{time.Date(2026, 11, 15, 9, 0, 0, 0, sh), time.Date(2026, 12, 15, 9, 0, 0, 0, sh)},
		// 已过：下个月；12 月跨年
		{time.Date(2026, 12, 20, 0, 0, 0, 0, sh), time.Date(2027, 1, 15, 9, 0, 0, 0, sh)},
	}
	for _, c := range cases {
		got, err := nextMonthlyRun(15, "09:00", "Asia/Shanghai", c.after)
		if err != nil || !got.Equal(c.want) {
			t.Errorf("after %v：得到 %v %v，应为 %v", c.after, got, err, c.want)
		}
	}
	// 按配置时区算：UTC 时间 11-15 00:30 在上海已经是 08:30，当天 09:00 还没到
	got, _ := nextMonthlyRun(15, "09:00", "Asia/Shanghai", time.Date(2026, 11, 15, 0, 30, 0, 0, time.UTC))
	if want := time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("时区换算：得到 %v，应为 %v", got, want)
	}
	for _, bad := range []struct {
		day         int
		clock, zone string
	}{{0, "09:00", "Asia/Shanghai"}, {29, "09:00", "Asia/Shanghai"}, {15, "9:00", "Asia/Shanghai"}, {15, "24:00", "Asia/Shanghai"}, {15, "09:00", "Mars/Base"}} {
		if _, err := nextMonthlyRun(bad.day, bad.clock, bad.zone, time.Now()); err == nil {
			t.Errorf("%+v 应该报错", bad)
		}
	}
}

func TestCycleKey(t *testing.T) {
	// UTC 10-31 20:00 在上海已经是 11-01
	if got := cycleKey(time.Date(2026, 10, 31, 20, 0, 0, 0, time.UTC), "Asia/Shanghai"); got != "2026-11" {
		t.Errorf("得到 %s", got)
	}
}

func TestParseChannelID(t *testing.T) {
	for in, want := range map[string]string{
		"1000000000000000001":      "1000000000000000001",
		" <#1000000000000000001> ": "1000000000000000001",
		"#频道":                      "",
		"123":                      "",
		"<#abc>":                   "",
	} {
		if got := parseChannelID(in); got != want {
			t.Errorf("%q：得到 %q，应为 %q", in, got, want)
		}
	}
}

func TestCheckApplicant(t *testing.T) {
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	c := &Config{RoleID: "frog", Capacity: 3, MinTenureDays: 30, ConflictRoles: []string{"x", "y"}}
	ok := applicant{InGuild: true, JoinedAt: now.Add(-40 * 24 * time.Hour), Current: 2, BotCanAdd: true}
	if why := checkApplicant(c, ok, now); why != "" {
		t.Fatalf("应该可以申请：%s", why)
	}
	cases := []struct {
		name string
		edit func(a *applicant)
		want string
	}{
		{"不在服务器", func(a *applicant) { a.InGuild = false }, "没能读到"},
		{"Bot", func(a *applicant) { a.IsBot = true }, "Bot 账号"},
		{"已有身份组", func(a *applicant) { a.Roles = []string{"frog"} }, "已经有这个身份组"},
		{"本轮申请过", func(a *applicant) { a.Applied = true }, "这一轮已经申请成功"},
		{"没有入服时间", func(a *applicant) { a.JoinedAt = time.Time{} }, "查不到你的入服时间"},
		{"入服天数不够", func(a *applicant) { a.JoinedAt = now.Add(-10 * 24 * time.Hour) }, "不满 30 天"},
		{"冲突身份组", func(a *applicant) { a.Roles = []string{"y"} }, "<@&y>"},
		{"满了", func(a *applicant) { a.Current = 3 }, msgFull},
		{"bot 发不了", func(a *applicant) { a.BotCanAdd = false }, "bot 现在发不了"},
	}
	for _, cs := range cases {
		a := ok
		cs.edit(&a)
		if why := checkApplicant(c, a, now); !strings.Contains(why, cs.want) {
			t.Errorf("%s：得到 %q，应包含 %q", cs.name, why, cs.want)
		}
	}
	// 0 天＝不限制
	c.MinTenureDays = 0
	a := ok
	a.JoinedAt = now
	if why := checkApplicant(c, a, now); why != "" {
		t.Errorf("0 天不限制：%s", why)
	}
}

func buttonsOf(m *discordgo.MessageSend) []discordgo.Button {
	var out []discordgo.Button
	for _, row := range m.Components {
		for _, c := range row.(discordgo.ActionsRow).Components {
			out = append(out, c.(discordgo.Button))
		}
	}
	return out
}

func TestInquiryMessage(t *testing.T) {
	c := &Config{RoleID: "frog"}
	r := &Round{ID: 7, InquiryDeadline: time.Unix(1_800_000_000, 0)}
	open := inquiryMessage(c, r, 12, nil)
	if open.Content != "<@&frog>" || len(open.AllowedMentions.Roles) != 1 {
		t.Errorf("问询面板要提及目标身份组：%+v", open)
	}
	bs := buttonsOf(open)
	if len(bs) != 2 || bs[0].CustomID != "rotation:keep:7" || bs[1].CustomID != "rotation:leave:7" || bs[0].Disabled {
		t.Errorf("按钮不对：%+v", bs)
	}
	if !strings.Contains(open.Embeds[0].Description, "<t:1800000000:f>") || open.Embeds[0].Fields[0].Value != "12" {
		t.Errorf("面板内容不对：%+v", open.Embeds[0])
	}
	closed := inquiryMessage(c, r, 12, &settleTally{Kept: 9, Removed: 2, Failed: 1})
	if closed.Content != "" || len(closed.AllowedMentions.Roles) != 0 || !buttonsOf(closed)[0].Disabled {
		t.Errorf("结算后不再提及、按钮变灰：%+v", closed)
	}
	if !strings.Contains(closed.Embeds[0].Description, "保留：**9** 人｜卸任：**2** 人｜处理失败：**1** 人") {
		t.Errorf("结算内容：%s", closed.Embeds[0].Description)
	}
}

func TestRecruitMessage(t *testing.T) {
	c := &Config{RoleID: "frog", Capacity: 5}
	r := &Round{ID: 3}
	m := recruitMessage(c, r, 3, "", []string{"a`b", "老八"})
	d := m.Embeds[0].Description
	if !strings.Contains(d, "**3/5**｜还剩名额：**2**") || !strings.Contains(d, "`aˋb`、`老八`") || !strings.Contains(d, "（不限制）") {
		t.Errorf("招募内容：%s", d)
	}
	if len(m.AllowedMentions.Parse) != 0 || m.Content != "" {
		t.Errorf("招募面板本身不提及任何人")
	}
	if b := buttonsOf(m)[0]; b.CustomID != "rotation:apply:3" || b.Disabled {
		t.Errorf("按钮：%+v", b)
	}
	full := recruitMessage(c, r, 5, "", nil)
	if b := buttonsOf(full)[0]; !b.Disabled || b.Label != "招募已结束" || !strings.Contains(full.Embeds[0].Description, "这轮招募结束了：名额已满。") {
		t.Errorf("招满关闭：%+v %s", b, full.Embeds[0].Description)
	}
	manual := recruitMessage(c, r, 1, "管理员手动结束", nil)
	if !buttonsOf(manual)[0].Disabled || !strings.Contains(manual.Embeds[0].Description, "管理员手动结束") {
		t.Errorf("手动结束：%s", manual.Embeds[0].Description)
	}
}

func TestReadRoundID(t *testing.T) {
	if readRoundID("rotation:apply:42", idApply) != 42 || readRoundID("rotation:apply:x", idApply) != 0 ||
		readRoundID("rotation:keep:42", idApply) != 0 || readRoundID("rotation:apply:-1", idApply) != 0 {
		t.Error("解析场次编号不对")
	}
}

func TestFrogHelpers(t *testing.T) {
	if !frogBlocked([]string{"pool"}, []string{"thread", "pool"}) || frogBlocked([]string{"pool"}, []string{"other"}) || frogBlocked(nil, []string{"pool"}) {
		t.Error("禁用频道判断不对")
	}
	now := time.Unix(100, 0)
	if frogWait(now.Add(1500*time.Millisecond), now) != 2 || frogWait(now, now) != 1 || frogWait(now.Add(60*time.Second), now) != 60 {
		t.Error("剩余秒数不对")
	}
}

func TestReadableDM(t *testing.T) {
	got := readableDM("<@&1> <@2> <@!3> <#4>", func(id string) string {
		if id == "1" {
			return "蛙人"
		}
		return ""
	}, func(string) string { return "" }, func(id string) string { return "闲聊区" })
	if got != "@蛙人 @2 @3 #闲聊区" {
		t.Errorf("得到 %q", got)
	}
}

func TestListEdit(t *testing.T) {
	l, ch := addUnique([]string{"a"}, "a")
	if ch || len(l) != 1 {
		t.Error("重复添加不该变")
	}
	l, ch = addUnique(l, "b")
	if !ch || len(l) != 2 {
		t.Error("添加")
	}
	l, ch = removeItem(l, "a")
	if !ch || len(l) != 1 || l[0] != "b" {
		t.Error("移除")
	}
	if _, ch = removeItem(l, "zz"); ch {
		t.Error("移除不存在的不该变")
	}
}
