package roles

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func names(id string) string {
	return map[string]string{"pre": "创作者"}[id]
}

func TestMsgNotEligible(t *testing.T) {
	if got := msgNotEligible("答疑区志愿者", []string{"a", "b"}); got != "❌ **答疑区志愿者**：现在还不能申请，因为：a； b" {
		t.Fatal(got)
	}
}

func TestVacancyAndTexts(t *testing.T) {
	if vacancy(0, 100, 5) != -1 {
		t.Fatal("不限名额应该是 -1")
	}
	if vacancy(10, 8, 1) != 1 || vacancy(10, 8, 2) != 0 || vacancy(10, 12, 0) != 0 {
		t.Fatal("名额算错")
	}
	if got := msgFull("类脑记者", 8, 10, 2); got != "❌ **类脑记者**：人满了（现任 8/10，待审核 2），等有空位再来吧。" {
		t.Fatal(got)
	}
	cases := map[time.Duration]string{
		30 * time.Second:               "不到1分钟",
		90 * time.Minute:               "1小时30分钟",
		49*time.Hour + 5*time.Minute:   "2天1小时5分钟",
		3 * 24 * time.Hour:             "3天",
		-time.Hour:                     "不到1分钟",
		24*time.Hour + 59*time.Second:  "1天",
		23*time.Hour + 59*time.Minute:  "23小时59分钟",
		7*24*time.Hour + 1*time.Minute: "7天1分钟",
	}
	for d, want := range cases {
		if got := remainText(d); got != want {
			t.Errorf("remainText(%v)=%q，应该是 %q", d, got, want)
		}
	}
	if got := msgCooldown("蛙人", 49*time.Hour); !strings.Contains(got, "现在在冷却期，还有 2天1小时 结束") {
		t.Fatal(got)
	}
}

func TestDMTemplates(t *testing.T) {
	// 默认模板
	if got := dmApprovedText(nil, "风纪委员", "", "u1"); got != "🎉 好消息！你申请的 **风纪委员** 身份组审核通过了。" {
		t.Fatal(got)
	}
	// 自定义模板 + 变量
	rule := &config.RoleApply{DMApproved: "欢迎 {applicantMention} 加入 {roleLabel}（{roleName}）", Cooldown: config.Duration(3 * 24 * time.Hour)}
	if got := dmApprovedText(rule, "赛事委员", "赛事委员会", "u1"); got != "欢迎 <@u1> 加入 赛事委员（赛事委员会）" {
		t.Fatal(got)
	}
	// 被拒：默认模板 + 匿名理由 + 冷却提示
	got := dmRejectedText(rule, "赛事委员", "", "u1", []string{"不活跃"})
	for _, want := range []string{"抱歉，你申请的 **赛事委员** 身份组这次没有通过社区审核。", "反对理由（匿名）：\n• 不活跃", "提醒：接下来 **3** 天是冷却期，这段时间不能再申请这个身份组。"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q：%s", want, got)
		}
	}
	// 模板里自己写了冷却，就不再重复加提示
	rule.DMRejected = "没过，{cooldownDays} 天后再来。"
	if got := dmRejectedText(rule, "赛事委员", "", "u1", nil); got != "没过，3 天后再来。" {
		t.Fatal(got)
	}
	// 不足一天的冷却（开发服测试用）照实写时长
	if got := cooldownNotice(10 * time.Minute); !strings.Contains(got, "冷却期") || strings.Contains(got, "0** 天") {
		t.Fatal(got)
	}
	// 没配冷却：不提冷却
	if got := dmRejectedText(&config.RoleApply{}, "x", "", "u", nil); strings.Contains(got, "冷却") {
		t.Fatal(got)
	}
}

func TestApplyGuardReasonModes(t *testing.T) {
	apply := &core.Action{Extra: map[string]string{"apply": "direct"}}
	if why := applyGuard(&config.RoleApply{Reason: config.ReasonOptional}, apply); why != "" {
		t.Fatalf("理由可选时不填也能领：%s", why)
	}
	if why := applyGuard(&config.RoleApply{Reason: config.ReasonRequired}, apply); why == "" {
		t.Fatal("理由必填时不填不能领")
	}
	if why := applyGuard(&config.RoleApply{}, &core.Action{}); why == "" {
		t.Fatal("配了 role_apply 的组不能绕过申请流程")
	}
}

func TestChoiceVacancyAndDescription(t *testing.T) {
	long := strings.Repeat("说明", 60)
	opts := choiceOptions([]applyChoice{
		{RoleID: "1", Name: "类脑记者", Rule: &config.RoleApply{Description: "发布\n新闻"}, Vacancy: 2},
		{RoleID: "2", Name: "长说明", Rule: &config.RoleApply{Description: long}, Vacancy: 12},
		{RoleID: "3", Name: "不限", Rule: &config.RoleApply{Approval: config.ApplyVote}, Vacancy: -1},
	})
	if opts[0].Description != "发布 新闻（空缺2）" {
		t.Fatalf("说明：%q", opts[0].Description)
	}
	if n := len([]rune(opts[1].Description)); n > 100 || !strings.HasSuffix(opts[1].Description, "（空缺12）") {
		t.Fatalf("长说明要截到 100 字以内并保留名额：%d %q", n, opts[1].Description)
	}
	if opts[2].Description != "要经社区审核" {
		t.Fatalf("没写说明用默认提示：%q", opts[2].Description)
	}
}

func TestReviewEmbedCapacity(t *testing.T) {
	app := &store.RoleApplication{ID: "a1", UserID: "u", RoleID: "r", Status: store.AppPending, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	rule := config.RoleApply{Approval: config.ApplyVote, ApproveVotes: 3, RejectVotes: 1, MaxMembers: 10, Bundle: []string{"b1"}}
	e := review{App: app, RoleName: "类脑记者", Rule: rule, Holders: 8, Waiting: 1}.embed()
	fields := map[string]string{}
	for _, f := range e.Fields {
		fields[f.Name] = f.Value
	}
	if fields["现任/上限"] != "8 / 10" || fields["空缺"] != "1" || fields["待审核"] != "1" || fields["配套身份组"] != "<@&b1>" {
		t.Fatalf("名额字段不对：%v", fields)
	}
	// 不限名额
	rule.MaxMembers = 0
	e = review{App: app, Rule: rule, Holders: 3}.embed()
	for _, f := range e.Fields {
		if f.Name == "现任/上限" && f.Value != "3 / ∞" {
			t.Fatalf("不限名额：%s", f.Value)
		}
	}
	// 结束后不再显示名额
	done := *app
	done.Status = store.AppApproved
	for _, f := range (review{App: &done, Rule: rule}).embed().Fields {
		if f.Name == "空缺" {
			t.Fatal("结束后不该显示空缺")
		}
	}
}

func TestParseTPBVote(t *testing.T) {
	role, user := "1000000000000000003", "100000000000000002"
	cases := []struct {
		id, kind string
		ok       bool
	}{
		{"self_role_approve_" + role + "_" + user, "yes", true},
		{"self_role_reject_" + role + "_" + user, "no", true},
		{"self_role_reason_reject_" + role + "_" + user, "reason", true},
		{"self_role_reason_reject_modal_" + role + "_" + user + "_100000000000000001", "modal", true},
		{"self_role_reason_reject_modal_" + role + "_" + user, "", false},
		{"self_role_approve_" + role, "", false},
		{"self_role_approve_abc_def", "", false},
		{"rp:a", "", false},
	}
	for _, c := range cases {
		kind, r, u, ok := parseTPBVote(c.id)
		if ok != c.ok || kind != c.kind || (ok && (r != role || u != user)) {
			t.Errorf("%s → %q %q %q %v", c.id, kind, r, u, ok)
		}
	}
	for _, id := range []string{"sr2_apply_button", "self_role_apply_button", "self_role_approve_1_2", "self_role_reason_reject_modal_1_2_3"} {
		if !isTPBID(id) {
			t.Errorf("%s 应该认成 TPB 的按钮", id)
		}
	}
	if isTPBID("self_role_select_menu") || isTPBID("rp:a") {
		t.Error("不该认成 TPB 的按钮")
	}
}

func msg(author string, bot bool, ref bool, roles int, mentions ...*discordgo.User) *discordgo.Message {
	m := &discordgo.Message{GuildID: "g", ChannelID: "c", Author: &discordgo.User{ID: author, Bot: bot}, Mentions: mentions}
	if ref {
		m.MessageReference = &discordgo.MessageReference{MessageID: "1"}
	}
	for n := 0; n < roles; n++ {
		m.MentionRoles = append(m.MentionRoles, "r")
	}
	return m
}

func TestTrackerRecordAndFlush(t *testing.T) {
	tr := newTracker()
	mon := func(ch string) bool { return ch == "c" }
	u := func(id string, bot bool) *discordgo.User { return &discordgo.User{ID: id, Bot: bot} }

	tr.record(mon, msg("a", false, false, 0))                                              // 普通发言
	tr.record(mon, msg("a", false, true, 0))                                               // 回复（没 @）算主动提及
	tr.record(mon, msg("a", false, false, 0, u("b", false), u("b", false), u("a", false))) // @b（重复只算一次）、@自己不算
	tr.record(mon, msg("a", false, false, 1))                                              // @身份组算主动提及
	tr.record(mon, msg("a", false, false, 0, u("bot", true)))                              // @bot：算主动提及，bot 不记被提及
	tr.record(mon, msg("x", true, false, 0, u("b", false)))                                // bot 发的不算
	other := msg("a", false, false, 0)
	other.ChannelID = "other"
	tr.record(mon, other) // 不统计的频道
	dm := msg("a", false, false, 0)
	dm.GuildID = ""
	tr.record(mon, dm) // 私信

	ka := store.ActivityKey{GuildID: "g", ChannelID: "c", UserID: "a"}
	kb := store.ActivityKey{GuildID: "g", ChannelID: "c", UserID: "b"}
	if got := tr.pending[ka]; got != (store.Activity{Messages: 5, Mentioning: 4}) {
		t.Fatalf("a：%+v", got)
	}
	if got := tr.pending[kb]; got != (store.Activity{Mentioned: 1}) {
		t.Fatalf("b：%+v", got)
	}
	if _, ok := tr.pending[store.ActivityKey{GuildID: "g", ChannelID: "c", UserID: "bot"}]; ok {
		t.Fatal("bot 不该有记录")
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	day1 := time.Date(2026, 11, 20, 23, 59, 0, 0, time.UTC)
	if err := tr.flushTo(ctx, st, day1); err != nil {
		t.Fatal(err)
	}
	if len(tr.pending) != 0 {
		t.Fatal("落库后内存应该清空")
	}
	// 第二天再发 3 条
	for n := 0; n < 3; n++ {
		tr.record(mon, msg("a", false, false, 0))
	}
	if err := tr.flushTo(ctx, st, day1.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.ActivityOf(ctx, ka); got != (store.Activity{Messages: 8, Mentioning: 4}) {
		t.Fatalf("累计：%+v", got)
	}
	if n, _ := st.ActiveDays(ctx, ka, 3); n != 2 {
		t.Fatalf("每天 3 条以上的天数应该是 2，得到 %d", n)
	}
	if n, _ := st.ActiveDays(ctx, ka, 5); n != 1 {
		t.Fatalf("每天 5 条以上的天数应该是 1，得到 %d", n)
	}
	// 空的再落一次没有影响
	if err := tr.flushTo(ctx, st, day1); err != nil {
		t.Fatal(err)
	}
}

func TestTrackerPutBack(t *testing.T) {
	tr := newTracker()
	mon := func(string) bool { return true }
	tr.record(mon, msg("a", false, false, 0))
	batch := tr.take()
	tr.record(mon, msg("a", false, true, 0))
	tr.putBack(batch)
	k := store.ActivityKey{GuildID: "g", ChannelID: "c", UserID: "a"}
	if got := tr.pending[k]; got != (store.Activity{Messages: 2, Mentioning: 1}) {
		t.Fatalf("并回去之后：%+v", got)
	}
}
