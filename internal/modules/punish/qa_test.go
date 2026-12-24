package punish

import (
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func TestQAActionsRegistered(t *testing.T) {
	for _, k := range QAActions() {
		if !config.KnownAction(k) {
			t.Errorf("%s 不在动作表里", k)
		}
		if _, ok := core.HandlerFor(k); !ok {
			t.Errorf("%s 没注册", k)
		}
		if !core.CardKinds[k] {
			t.Errorf("%s 执行后有留档卡片，应登记在 CardKinds", k)
		}
	}
}

// 指令的参数（与 Odysseia-Main 的同名指令一致）：成员、时长、原因、图片、警告天数，只有前两个必填。
func TestQACommandShape(t *testing.T) {
	c := qaCommand()
	want := []struct {
		name     string
		typ      discordgo.ApplicationCommandOptionType
		required bool
	}{
		{"成员", discordgo.ApplicationCommandOptionUser, true},
		{"时长", discordgo.ApplicationCommandOptionString, true},
		{"原因", discordgo.ApplicationCommandOptionString, false},
		{"图片", discordgo.ApplicationCommandOptionAttachment, false},
		{"警告天数", discordgo.ApplicationCommandOptionInteger, false},
	}
	if c.Name != "答疑组禁言" || len(c.Options) != len(want) {
		t.Fatalf("指令：%s，%d 个参数", c.Name, len(c.Options))
	}
	for i, w := range want {
		o := c.Options[i]
		if o.Name != w.name || o.Type != w.typ || o.Required != w.required {
			t.Errorf("第 %d 个参数：%s %v 必填=%v", i+1, o.Name, o.Type, o.Required)
		}
	}
}

func TestParseQATime(t *testing.T) {
	ok := map[string]time.Duration{"0": 0, "5m": 5 * time.Minute, "12h": 12 * time.Hour, "1d": day, " 2D ": 2 * day, "7d": 7 * day}
	for in, want := range ok {
		if got, good := parseQATime(in); !good || got != want {
			t.Errorf("%q：得到 %v %v，应为 %v", in, got, good, want)
		}
	}
	for _, in := range []string{"", "1", "30", "d", "1天", "1.5h", "-1d", "1w", "abc", "1d12h", "12345678d"} {
		if _, good := parseQATime(in); good {
			t.Errorf("%q 不该认", in)
		}
	}
}

func TestQAInputProblem(t *testing.T) {
	cases := []struct {
		mute time.Duration
		warn int64
		want string
	}{
		{day, 14, ""},
		{7 * day, 30, ""},
		{0, 7, ""},
		{day, 0, ""},
		{0, 0, "至少要有一个不是 0"},
		{7*day + time.Minute, 0, "禁言最长 7 天"},
		{day, 31, "警告最长 30 天"},
	}
	for _, c := range cases {
		got := qaInputProblem(c.mute, c.warn)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%v %d：得到 %q，应含 %q", c.mute, c.warn, got, c.want)
		}
	}
}

// 有禁言时长的是 qa_timeout（警告天数当附加警告），只有警告天数的是 qa_warn；执行时换回 timeout / warn 并标上答疑组。
func TestQAActionOf(t *testing.T) {
	a := qaActionOf("42", day, 14, "  二进宫 ")
	if a.Kind != KindQATimeout || a.Duration != day || a.Reason != "二进宫" || len(a.Targets) != 1 || a.Targets[0] != "42" {
		t.Fatalf("禁言：%+v", a)
	}
	in := qaAction{}.inner(a)
	if in.Kind != "timeout" || attachedWarn(in) != 14*day || !byQA(in) || byMid(in) {
		t.Fatalf("换回 /处罚 的种类：%+v", in)
	}
	if byQA(a) {
		t.Error("inner 不应该改原操作")
	}
	if a = qaActionOf("42", day, 0, ""); attachedWarn(qaAction{}.inner(a)) != 0 {
		t.Errorf("没填警告天数不应该有附加警告：%+v", a)
	}
	a = qaActionOf("42", 0, 7, "")
	if in = (qaAction{}).inner(a); a.Kind != KindQAWarn || a.Duration != 7*day || in.Kind != "warn" || !byQA(in) {
		t.Fatalf("只警告：%+v → %+v", a, in)
	}
	lines := strings.Join(qaAction{}.Describe(&core.Runtime{Cfg: &config.Config{}}, qaActionOf("42", 2*day, 30, "x")), "\n")
	for _, want := range []string{"答疑组", "禁言 2 天", "同时警告 30 天", "理由：x"} {
		if !strings.Contains(lines, want) {
			t.Errorf("确认卡应含 %q：\n%s", want, lines)
		}
	}
}

// 能力表：有 qa_* 的组才能用，max 管上限，没排位的答疑组动不了有职务的人。
func TestQAPolicy(t *testing.T) {
	cfg := &config.Config{
		Ranks: []config.Rank{{Roles: []string{"mgr"}}},
		Grants: []config.Grant{{Name: "答疑组禁言", Roles: []string{"qa"}, Actions: map[string]config.Rule{
			KindQATimeout: {Max: config.Duration(7 * day), Approval: policy.Direct},
			KindQAWarn:    {Max: config.Duration(30 * day), Approval: policy.Direct},
		}}},
	}
	e := policy.New(cfg)
	qa := policy.Subject{UserID: "1", RoleIDs: []string{"qa"}}
	user := policy.Subject{UserID: "2"}
	if d := e.Check(policy.Request{Action: KindQATimeout, Actor: qa, Targets: []policy.Subject{user}, Duration: day}); !d.Allowed || d.Approval != policy.Direct {
		t.Errorf("答疑组禁言 1 天应该直接执行：%+v", d)
	}
	if d := e.Check(policy.Request{Action: KindQATimeout, Actor: qa, Targets: []policy.Subject{user}, Duration: 8 * day}); d.Allowed {
		t.Error("超过 7 天不该放行")
	}
	if d := e.Check(policy.Request{Action: KindQAWarn, Actor: qa, Targets: []policy.Subject{user}, Duration: 31 * day}); d.Allowed {
		t.Error("警告超过 30 天不该放行")
	}
	if d := e.Check(policy.Request{Action: KindQATimeout, Actor: user, Targets: []policy.Subject{qa}, Duration: day}); d.Allowed {
		t.Error("不是答疑组不该能用")
	}
	if d := e.Check(policy.Request{Action: KindQATimeout, Actor: qa, Targets: []policy.Subject{{UserID: "3", RoleIDs: []string{"mgr"}}}, Duration: day}); d.Allowed {
		t.Error("答疑组不该能禁言管理组")
	}
	if e.Can(qa, "timeout") || e.Can(qa, "ban") {
		t.Error("答疑组不该有普通禁言、封禁")
	}
}

// 示例配置里答疑组禁言的条目写对了（动作名、上限、直接执行）。
func TestQAExampleConfig(t *testing.T) {
	cfg, err := config.Load("../../../config/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, g := range cfg.Grants {
		r, ok := g.Actions[KindQATimeout]
		if !ok {
			continue
		}
		found = true
		w := g.Actions[KindQAWarn]
		if r.Max.D() != qaMaxMute || r.Approval != policy.Direct || w.Max.D() != qaMaxWarnDays*day || w.Approval != policy.Direct {
			t.Errorf("示例配置的答疑组禁言：%+v %+v", r, w)
		}
	}
	if !found {
		t.Error("示例配置里没有 qa_timeout")
	}
}

// 公示：答疑组做的，「管理员」一栏写成「答疑组成员」。
func TestQAPublicEmbed(t *testing.T) {
	e := PublicEmbed(Announcement{Kind: "timeout", UserID: "2", ActorID: "1", Duration: day, WarnDuration: 14 * day, ByQA: true, PunishmentID: 9, WarnID: 10})
	names := map[string]string{}
	for _, f := range e.Fields {
		names[f.Name] = f.Value
	}
	if names["答疑组成员"] != "<@1>" || names["管理员"] != "" || names["警告时长"] != "14 天" || names["时长"] != "1 天" {
		t.Errorf("公示字段：%v", names)
	}
}

func TestQAImage(t *testing.T) {
	cdn := "https://cdn.discordapp.com/ephemeral-attachments/1/2/a.png?ex=1"
	cases := []struct {
		att  *discordgo.MessageAttachment
		want string
	}{
		{&discordgo.MessageAttachment{URL: cdn, Filename: "截图 1.PNG", ContentType: "image/png", Size: 1000}, ""},
		{&discordgo.MessageAttachment{URL: cdn, Filename: "a.jpg", Size: 1000}, ""},
		{nil, "没读到"},
		{&discordgo.MessageAttachment{URL: cdn, Filename: "a.mp4", ContentType: "video/mp4"}, "只能传"},
		{&discordgo.MessageAttachment{URL: cdn, Filename: "a.png", ContentType: "text/html"}, "只能传"},
		{&discordgo.MessageAttachment{URL: cdn, Filename: "a.png", Size: maxImageBytes + 1}, "太大"},
		{&discordgo.MessageAttachment{URL: "https://example.com/a.png", Filename: "a.png"}, "不是 Discord"},
		{&discordgo.MessageAttachment{URL: "http://cdn.discordapp.com/a.png", Filename: "a.png"}, "不是 Discord"},
	}
	for _, c := range cases {
		got := imageProblem(c.att)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%+v：得到 %q，应含 %q", c.att, got, c.want)
		}
	}
	if n := imageName("截图 1.PNG"); n != "evidence.png" {
		t.Errorf("文件名：%q", n)
	}
	// 没带图、地址不是 Discord 的：不下载
	if f := loadImage(t.Context(), nil, &core.Action{Extra: map[string]string{}}); f != nil {
		t.Error("没带图不该有文件")
	}
	if f := loadImage(t.Context(), nil, &core.Action{Extra: map[string]string{extraImageURL: "https://example.com/a.png", extraImageName: "evidence.png"}}); f != nil {
		t.Error("不是 Discord 的地址不该下载")
	}
}

// 原地改公示（改理由、改时长）时，卡片大图换回 attachment://，不然附件会在卡片外面再显示一遍。
func TestKeepAttachedImages(t *testing.T) {
	m := &discordgo.Message{
		Attachments: []*discordgo.MessageAttachment{{Filename: "evidence.png"}},
		Embeds: []*discordgo.MessageEmbed{
			{Image: &discordgo.MessageEmbedImage{URL: "https://cdn.discordapp.com/attachments/1/2/evidence.png?ex=1&is=2"}},
			{Image: &discordgo.MessageEmbedImage{URL: "https://example.com/other.png"}},
			{},
		},
	}
	keepAttachedImages(m)
	if m.Embeds[0].Image.URL != "attachment://evidence.png" || m.Embeds[1].Image.URL != "https://example.com/other.png" {
		t.Errorf("得到 %q %q", m.Embeds[0].Image.URL, m.Embeds[1].Image.URL)
	}
}

// /答疑组永封：一个参数；换回 ban、不删消息、理由固定；默认要本人确认（不是直接执行）；答疑组成员之间不能封。
func TestQABan(t *testing.T) {
	c := qaBanCommand()
	if c.Name != "答疑组永封" || len(c.Options) != 1 || c.Options[0].Name != "成员" || !c.Options[0].Required {
		t.Fatalf("指令：%+v", c)
	}
	a := &core.Action{Kind: KindQABan, Targets: []string{"2"}, Reason: QABanReason, Extra: map[string]string{"delete_days": "0"}}
	in := qaAction{}.inner(a)
	if in.Kind != "ban" || !byQA(in) || in.Reason != "有效答题处罚满 3 次" || escalateFree(in) != "0" {
		t.Fatalf("换回 /处罚 的种类：%+v", in)
	}
	cfg := &config.Config{
		Ranks:  []config.Rank{{Roles: []string{"mgr"}}},
		Grants: []config.Grant{{Name: "答疑组", Roles: []string{"qa"}, Actions: map[string]config.Rule{KindQATimeout: {}, KindQABan: {}}}},
	}
	e := policy.New(cfg)
	rt := &core.Runtime{Cfg: cfg, Policy: e}
	qa := policy.Subject{UserID: "1", RoleIDs: []string{"qa"}}
	d := e.Check(policy.Request{Action: KindQABan, Actor: qa, Targets: []policy.Subject{{UserID: "2"}}, Reason: QABanReason})
	if !d.Allowed || d.Approval != policy.Confirm {
		t.Errorf("答疑组永封应该要本人确认：%+v", d)
	}
	if d := e.Check(policy.Request{Action: KindQABan, Actor: qa, Targets: []policy.Subject{{UserID: "3", RoleIDs: []string{"mgr"}}}}); d.Allowed {
		t.Error("不该能封管理组")
	}
	if d := e.Check(policy.Request{Action: KindQABan, Actor: qa, Targets: []policy.Subject{{UserID: "4", IsBot: true}}}); d.Allowed {
		t.Error("不该能封机器人")
	}
	if d := e.Check(policy.Request{Action: KindQABan, Actor: qa, Targets: []policy.Subject{qa}}); d.Allowed {
		t.Error("不该能封自己")
	}
	if !isQAMember(rt, policy.Subject{UserID: "5", RoleIDs: []string{"qa"}}) || isQAMember(rt, policy.Subject{UserID: "2"}) {
		t.Error("答疑组成员判断不对")
	}
	if e.Can(qa, "ban") {
		t.Error("答疑组不该有普通封禁")
	}
	// 示例配置里 qa_ban 不能是直接执行
	ex, err := config.Load("../../../config/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, g := range ex.Grants {
		if r, ok := g.Actions[KindQABan]; ok {
			found = true
			if r.Approval == policy.Direct {
				t.Error("示例配置的 qa_ban 不该是 direct")
			}
		}
	}
	if !found {
		t.Error("示例配置里没有 qa_ban")
	}
}

func escalateFree(a *core.Action) string { return a.Extra["delete_days"] }
