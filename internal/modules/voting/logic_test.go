package voting

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/cmdperm"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const testVoteID = "vote_mbuoia09_5d90e04b"

func TestParseButtonIDs(t *testing.T) {
	// 和 TPB 一样的 custom_id：vote_<投票ID>_<序号>、vote_result_<投票ID>
	id, n, ok := parseOptionID("vote_" + testVoteID + "_3")
	if !ok || id != testVoteID || n != 3 {
		t.Fatalf("选项按钮解析错：%q %d %v", id, n, ok)
	}
	for _, bad := range []string{
		"vote_setup", "vote_setup_modal", "vote_result_" + testVoteID, "vote_" + testVoteID + "_x",
		"vote_" + testVoteID + "_-1", "vote_abc_1", "votes_" + testVoteID + "_1", "vote__1",
	} {
		if _, _, ok := parseOptionID(bad); ok {
			t.Errorf("%q 不该当成选项按钮", bad)
		}
	}
	if id, ok := parseResultID("vote_result_" + testVoteID); !ok || id != testVoteID {
		t.Fatalf("结果按钮解析错：%q %v", id, ok)
	}
	if _, ok := parseResultID("vote_result_nope"); ok {
		t.Fatal("不合格的投票 ID 不该接受")
	}
	if _, ok := parseResultID("vote_" + testVoteID + "_1"); ok {
		t.Fatal("选项按钮不该当成结果按钮")
	}
}

func TestNewVoteIDMatchesPattern(t *testing.T) {
	for range 20 {
		id := newVoteID(time.Now())
		if !voteIDPattern.MatchString(id) {
			t.Fatalf("新投票 ID %q 不符合 TPB 的格式", id)
		}
	}
}

func TestPanelButtonsRoundTrip(t *testing.T) {
	v := &Vote{ID: newVoteID(time.Now()), Title: "t", Options: []string{"a", "b", "c", "d", "e", "f", "g"}, RealTime: false}
	rows := panelComponents(v)
	// 7 个选项：5+2 两行，加「查看当前结果」一行
	if len(rows) != 3 {
		t.Fatalf("应为 3 行，实际 %d", len(rows))
	}
	seen := 0
	for _, r := range rows {
		for _, c := range r.(discordgo.ActionsRow).Components {
			b := c.(discordgo.Button)
			if len(b.CustomID) > 100 {
				t.Fatalf("custom_id 超过 100：%q", b.CustomID)
			}
			if vid, n, ok := parseOptionID(b.CustomID); ok {
				if vid != v.ID || n != seen {
					t.Fatalf("按钮 %q 解析回 %q %d", b.CustomID, vid, n)
				}
				seen++
			} else if vid, ok := parseResultID(b.CustomID); !ok || vid != v.ID {
				t.Fatalf("认不出按钮 %q", b.CustomID)
			}
		}
	}
	if seen != len(v.Options) {
		t.Fatalf("选项按钮数 %d", seen)
	}
	v.RealTime = true
	if rows := panelComponents(v); len(rows) != 2 {
		t.Fatalf("实时显示不该有「查看当前结果」，行数 %d", len(rows))
	}
}

func TestParseOptions(t *testing.T) {
	got, err := parseOptions(" 赞成 , 反对,, 弃权 ")
	if err != nil || strings.Join(got, "|") != "赞成|反对|弃权" {
		t.Fatalf("got %v %v", got, err)
	}
	cases := map[string]string{
		"":                             "投票选项不能为空",
		"  ":                           "投票选项不能为空",
		"只有一个":                         "至少需要两个投票选项",
		"a,b,a":                        "投票选项不能重复",
		"1,2,3,4,5,6,7,8,9,10,11":      "投票选项不能超过10个",
		"a," + strings.Repeat("长", 51): "单个选项长度不能超过50个字符",
	}
	for in, want := range cases {
		if _, err := parseOptions(in); err == nil || err.Error() != want {
			t.Errorf("%q：想要 %q，实际 %v", in, want, err)
		}
	}
	if _, err := parseOptions("a," + strings.Repeat("长", 50)); err != nil {
		t.Errorf("50 个字应该可以：%v", err)
	}
}

func TestParseEndTime(t *testing.T) {
	ok := map[string]int{
		"6d4h27m":        6*24*60 + 4*60 + 27,
		"72h":            72 * 60,
		"30min":          30,
		"1d":             24 * 60,
		"2h30m":          150,
		"60":             60,
		"5days2hours":    5*24*60 + 120,
		"1hour30minutes": 90,
		"90min":          90,
		"2D12H":          2*24*60 + 12*60,
		"24hours":        24 * 60,
		" 10080 ":        10080,
		"7d":             10080,
	}
	for in, want := range ok {
		got, err := parseEndTime(in)
		if err != nil || got != want {
			t.Errorf("%q：想要 %d，实际 %d %v", in, want, got, err)
		}
	}
	bad := map[string]string{
		"":                     "结束时间不能为空",
		"0":                    "结束时间必须大于0",
		"0m":                   "结束时间必须大于0",
		"10081":                "结束时间不能超过7天",
		"8d":                   "结束时间不能超过7天",
		"6d24h1m":              "结束时间不能超过7天",
		"明天":                   "时间格式错误",
		"99999999999999999999": "结束时间不能超过7天",
	}
	for in, want := range bad {
		if _, err := parseEndTime(in); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%q：想要 %q，实际 %v", in, want, err)
		}
	}
}

func TestParseSettings(t *testing.T) {
	cases := []struct {
		in         string
		anon, real bool
	}{
		{"", false, true},
		{"匿名:是,实时显示:否", true, false},
		{"匿名：是，实时显示：否", true, false}, // 中文标点也认
		{"匿名投票:true", true, true},
		{"实时:否", false, false},
		{"匿名:随便", false, true},
		{"乱写", false, true},
	}
	for _, c := range cases {
		a, r := parseSettings(c.in)
		if a != c.anon || r != c.real {
			t.Errorf("%q：想要 %v/%v，实际 %v/%v", c.in, c.anon, c.real, a, r)
		}
	}
}

func TestResolveRoles(t *testing.T) {
	roles := []*discordgo.Role{
		{ID: "111111111111111111", Name: "Member"},
		{ID: "222222222222222222", Name: "赛博议员"},
	}
	got, err := resolveRoles("member, 赛博议员, <@&222222222222222222>, 111111111111111111,", roles)
	if err != nil || strings.Join(got, ",") != "111111111111111111,222222222222222222" {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := resolveRoles("赛博议员,不存在,333333333333333333", roles); err == nil || err.Error() != "找不到以下身份组: 不存在, 333333333333333333" {
		t.Fatalf("err = %v", err)
	}
}

func TestCanVote(t *testing.T) {
	v := &Vote{}
	if !canVote(v, nil) {
		t.Fatal("没限制身份组时谁都能投")
	}
	v.Roles = []string{"r1", "r2"}
	if canVote(v, []string{"x"}) || !canVote(v, []string{"x", "r2"}) {
		t.Fatal("身份组限制不对")
	}
}

func TestProgressAndPercent(t *testing.T) {
	cases := []struct {
		n, total, length int
		want             string
	}{
		{0, 0, 10, "▱▱▱▱▱▱▱▱▱▱"},
		{1, 3, 10, "▰▰▰▱▱▱▱▱▱▱"},
		{1, 2, 10, "▰▰▰▰▰▱▱▱▱▱"},
		{1, 4, 10, "▰▰▰▱▱▱▱▱▱▱"}, // 2.5 四舍五入成 3，和 JS 的 Math.round 一样
		{3, 3, 15, strings.Repeat("▰", 15)},
	}
	for _, c := range cases {
		if got := progressBar(c.n, c.total, c.length); got != c.want {
			t.Errorf("%d/%d：%s", c.n, c.total, got)
		}
	}
	if percent(0, 0) != "0" || percent(1, 3) != "33.3" || percent(2, 3) != "66.7" || percent(3, 3) != "100.0" {
		t.Fatal("百分比格式不对")
	}
}

func testVote() *Vote {
	return &Vote{ID: testVoteID, Title: "午饭", Options: []string{"面", "饭", "粥"}, RealTime: true,
		EndAt: time.Unix(1_800_000_000, 0)}
}

func TestPanelEmbed(t *testing.T) {
	v := testVote()
	now := time.Unix(1_799_990_000, 0)
	e := panelEmbed(v, make(tally, 3), now)
	if e.Title != "📊 午饭" || !strings.Contains(e.Description, "**投票选项：**\n1️⃣ 面\n2️⃣ 饭\n3️⃣ 粥\n\n⏰") {
		t.Fatalf("没人投时：%q", e.Description)
	}
	if e.Footer.Text != "投票ID: "+testVoteID+" | 实名投票" {
		t.Fatalf("页脚：%q", e.Footer.Text)
	}
	if !strings.Contains(e.Description, "<t:1800000000:F>") || !strings.Contains(e.Description, "<t:1800000000:R>") {
		t.Fatal("没有截止时间")
	}

	tl := tally{{"u1", "u2"}, {"u3"}, nil}
	e = panelEmbed(v, tl, now)
	if !strings.Contains(e.Description, "1️⃣ 面: 2票 (66.7%)\n▰▰▰▰▰▰▰▱▱▱\n\n") || !strings.Contains(e.Description, "总票数: 3\n\n") {
		t.Fatalf("实时显示：%q", e.Description)
	}

	v.RealTime, v.Anonymous = false, true
	e = panelEmbed(v, tl, now)
	if strings.Contains(e.Description, "票 (") || !strings.Contains(e.Description, "总参与人数: 3") {
		t.Fatalf("不实时显示不该有票数：%q", e.Description)
	}
	if !strings.HasSuffix(e.Footer.Text, "匿名投票") {
		t.Fatal("匿名页脚不对")
	}
}

func TestResultEmbed(t *testing.T) {
	v := testVote()
	tl := tally{{"u1"}, {"u2", "u3"}, nil}
	e := resultEmbed(v, tl, false, time.Now())
	if e.Title != "📊 午饭 - 投票结果" || e.Color != colorResult {
		t.Fatalf("标题/颜色：%q %x", e.Title, e.Color)
	}
	d := e.Description
	// 按票数从高到低，同票保持原顺序
	iFan, iMian, iZhou := strings.Index(d, "🥇 **饭**"), strings.Index(d, "🥈 **面**"), strings.Index(d, "🥉 **粥**")
	if iFan < 0 || iMian < iFan || iZhou < iMian {
		t.Fatalf("排序不对：%q", d)
	}
	if !strings.Contains(d, "👥 <@u2>, <@u3>\n") || !strings.HasSuffix(d, "🗳️ 总票数: 3") {
		t.Fatalf("实名应列出投票人：%q", d)
	}

	v.Anonymous = true
	e = resultEmbed(v, tl, true, time.Now())
	if strings.Contains(e.Description, "<@") {
		t.Fatal("匿名投票不该列出投票人")
	}
	if e.Title != "🔒 午饭 - 投票已结束" || e.Color != colorEnded {
		t.Fatalf("结束后的标题/颜色：%q %x", e.Title, e.Color)
	}

	// 第 4 名以后用数字
	v.Options = []string{"a", "b", "c", "d"}
	e = resultEmbed(v, make(tally, 4), false, time.Now())
	if !strings.Contains(e.Description, "4️⃣ **d**") {
		t.Fatalf("第 4 名：%q", e.Description)
	}
}

func TestResultEmbedManyVoters(t *testing.T) {
	// 实名投票人很多时不能超过嵌入描述 4096 字的上限
	v := testVote()
	tl := make(tally, 3)
	for i := range 3000 {
		uid := fmt.Sprintf("%018d", i)
		tl[i%3] = append(tl[i%3], uid)
	}
	e := resultEmbed(v, tl, true, time.Now())
	if n := utf8.RuneCountInString(e.Description); n > 4096 {
		t.Fatalf("描述 %d 字，超过上限", n)
	}
	if !strings.Contains(e.Description, "等 1000 人") || !strings.Contains(e.Description, "总票数: 3000") {
		t.Fatalf("应显示总人数：%q", e.Description[len(e.Description)-200:])
	}
}

func TestSpecRoundTrip(t *testing.T) {
	a := &core.Action{GuildID: "g", ChannelID: "c", ActorID: "u", Duration: 90 * time.Minute,
		Extra: encodeSpec("标题", []string{"a", "b"}, nil, true, false)}
	v, err := decodeSpec(a)
	if err != nil {
		t.Fatal(err)
	}
	if v.Title != "标题" || len(v.Options) != 2 || len(v.Roles) != 0 || !v.Anonymous || v.RealTime || v.CreatedBy != "u" || v.ChannelID != "c" {
		t.Fatalf("%+v", v)
	}
	if lines := (createHandler{}).Describe(nil, a); len(lines) != 4 || !strings.Contains(lines[3], "90 分钟 · 匿名 · 结束后才公布票数") || lines[2] != "允许投票：所有人" {
		t.Fatalf("确认卡：%v", lines)
	}
	bad := []*core.Action{
		{Duration: time.Hour, Extra: encodeSpec("", []string{"a", "b"}, nil, false, true)},
		{Duration: time.Hour, Extra: encodeSpec("t", []string{"a"}, nil, false, true)},
		{Duration: 0, Extra: encodeSpec("t", []string{"a", "b"}, nil, false, true)},
		{Duration: 8 * 24 * time.Hour, Extra: encodeSpec("t", []string{"a", "b"}, nil, false, true)},
		{Duration: time.Hour, Extra: map[string]string{"title": "t", "options": "坏"}},
	}
	for i, b := range bad {
		if _, err := decodeSpec(b); err == nil {
			t.Errorf("第 %d 个应该报错", i)
		}
	}
}

func TestNotifyDiff(t *testing.T) {
	cfg := []config.NotifyRole{{Role: "a"}, {Role: "b"}, {Role: "c"}}
	add, remove := notifyDiff(cfg, []string{"a", "b", "other"}, []string{"b", "c", "other2"})
	if strings.Join(add, ",") != "c" || strings.Join(remove, ",") != "a" {
		t.Fatalf("add %v remove %v", add, remove)
	}
	// 不在配置里的组不碰
	add, remove = notifyDiff(cfg, []string{"other"}, nil)
	if len(add) != 0 || len(remove) != 0 {
		t.Fatalf("add %v remove %v", add, remove)
	}
}

func TestTruncate(t *testing.T) {
	if truncate("abc", 3) != "abc" || truncate("abcd", 3) != "ab…" || truncate("一二三四", 2) != "一…" {
		t.Fatal("truncate 不对")
	}
}

// 新指令都登记在 cmdperm 里，不会全员可见。
func TestCommandsRegistered(t *testing.T) {
	cfg := &config.Config{Grants: []config.Grant{{Name: "管理组", Roles: []string{"2"},
		Actions: map[string]config.Rule{kindCreate: {}, kindNotifyPanel: {}}}}}
	for _, p := range cmdperm.Build(cfg, "1", map[string]bool{"2": true}, New().Commands()) {
		if p.Public {
			t.Errorf("指令 %q 会全员可见：%s", p.Name, p.Note)
		}
	}
}

// /投票-开启投票 和 /投票-设置通知身份组 合成一条 /投票。
func TestVoteCommandMerged(t *testing.T) {
	cmds := New().Commands()
	if len(cmds) != 1 || cmds[0].Name != "投票" {
		t.Fatalf("应该只有一条 /投票：%+v", cmds)
	}
	var subs []string
	for _, o := range cmds[0].Options {
		subs = append(subs, o.Name)
	}
	if strings.Join(subs, ",") != "开启,通知身份组入口,查看通知配置" {
		t.Fatalf("子指令不对：%v", subs)
	}
}

// 单个组的专用面板：只讲这一个组，按钮带组 ID；点一下领取，已经有了再点是取消。
func TestNotifySinglePanel(t *testing.T) {
	const role, other = "100000000000000077", "100000000000000088"
	cfg := &config.Config{NotifyRoles: []config.NotifyRole{{Role: other, Description: "别的通知"}, {Role: role, Description: "发公告时会 @ 这个组"}}}
	if notifyRoleOf(cfg, "100000000000000099") != nil {
		t.Fatal("不在 notify_roles 里的组不能发面板")
	}
	send := singlePanel("公告通知", notifyRoleOf(cfg, role))
	e := send.Embeds[0]
	if !strings.Contains(e.Title, "公告通知") || !strings.Contains(e.Description, "发公告时会 @ 这个组") || strings.Contains(e.Description, "别的通知") {
		t.Fatalf("面板内容不对：%+v", e)
	}
	btns := send.Components[0].(discordgo.ActionsRow).Components
	if len(btns) != 1 || btns[0].(discordgo.Button).CustomID != btnNotifyToggle+role {
		t.Fatalf("按钮不对：%+v", btns)
	}
	if a := toggleAction("1", role, []string{other}); a.Extra["add"] != role || a.Extra["remove"] != "" || a.Targets[0] != "1" {
		t.Fatalf("没有这个组时应该是领取：%+v", a)
	}
	if a := toggleAction("1", role, []string{other, role}); a.Extra["remove"] != role || a.Extra["add"] != "" {
		t.Fatalf("已经有了应该是取消：%+v", a)
	}
}
