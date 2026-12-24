package roles

import (
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func voteRule() config.RoleApply {
	return config.RoleApply{Approval: config.ApplyVote, NeedReason: true, ReviewChannel: "c", Voters: []string{"admins", "u9"}, ApproveVotes: 2, RejectVotes: 2}
}

func TestDecide(t *testing.T) {
	r := voteRule()
	yes, no := store.VoteYes, store.VoteNo
	cases := []struct {
		votes []store.Vote
		want  string
	}{
		{nil, store.AppPending},
		{[]store.Vote{{VoterID: "a", Vote: yes}}, store.AppPending},
		{[]store.Vote{{VoterID: "a", Vote: yes}, {VoterID: "b", Vote: yes}}, store.AppApproved},
		{[]store.Vote{{VoterID: "a", Vote: no}, {VoterID: "b", Vote: no}}, store.AppRejected},
		{[]store.Vote{{VoterID: "a", Vote: yes}, {VoterID: "b", Vote: no}}, store.AppPending},
		// 两边同时够票时通过优先（和 TPB 一样）
		{[]store.Vote{{VoterID: "a", Vote: yes}, {VoterID: "b", Vote: yes}, {VoterID: "c", Vote: no}, {VoterID: "d", Vote: no}}, store.AppApproved},
	}
	for i, c := range cases {
		if got := decide(countVotes(c.votes), r); got != c.want {
			t.Errorf("case %d：want %s got %s", i, c.want, got)
		}
	}
	// 1 票就够（开发服配置）
	r.ApproveVotes, r.RejectVotes = 1, 1
	if decide(countVotes([]store.Vote{{VoterID: "a", Vote: no}}), r) != store.AppRejected {
		t.Error("1 票反对应该拒绝")
	}
}

func TestCountVotesReasons(t *testing.T) {
	tl := countVotes([]store.Vote{
		{VoterID: "a", Vote: store.VoteNo, Reason: "不活跃"},
		{VoterID: "b", Vote: store.VoteNo, Reason: " 不活跃 "},
		{VoterID: "c", Vote: store.VoteNo},
		{VoterID: "d", Vote: store.VoteYes},
	})
	if len(tl.No) != 3 || len(tl.Yes) != 1 || len(tl.Reasons) != 1 {
		t.Fatalf("计票不对：%+v", tl)
	}
	dm := dmRejectedText(nil, "答疑协管", "", "u1", tl.Reasons)
	if !strings.Contains(dm, "没有通过社区审核") || !strings.Contains(dm, "反对理由（匿名）") || strings.Contains(dm, "<@a>") {
		t.Fatalf("拒绝私信：%s", dm)
	}
}

func TestVoterProblem(t *testing.T) {
	r := voteRule()
	if why := voterProblem(&r, policy.Subject{UserID: "x", RoleIDs: []string{"admins"}}, "app"); why != "" {
		t.Fatalf("有投票身份组应该能投：%s", why)
	}
	if why := voterProblem(&r, policy.Subject{UserID: "u9"}, "app"); why != "" {
		t.Fatalf("列了用户 ID 应该能投：%s", why)
	}
	if why := voterProblem(&r, policy.Subject{UserID: "x", RoleIDs: []string{"other"}}, "app"); !strings.Contains(why, "投票人范围") {
		t.Fatalf("没有投票身份组：%s", why)
	}
	if why := voterProblem(&r, policy.Subject{UserID: "app", RoleIDs: []string{"admins"}}, "app"); !strings.Contains(why, "自己") {
		t.Fatalf("申请人不能给自己投：%s", why)
	}
	direct := config.RoleApply{Approval: config.ApplyDirect}
	if voterProblem(&direct, policy.Subject{UserID: "x", RoleIDs: []string{"admins"}}, "app") == "" {
		t.Fatal("不是投票审核的组不能投")
	}
	if voterProblem(nil, policy.Subject{UserID: "x"}, "app") == "" {
		t.Fatal("配置删掉了不能投")
	}
}

func TestApplyGuard(t *testing.T) {
	r := voteRule()
	if applyGuard(nil, &core.Action{}) != "" {
		t.Fatal("没配 role_apply 的组照旧直接领取")
	}
	if applyGuard(&r, &core.Action{Reason: "x"}) == "" {
		t.Fatal("不走申请流程不能领")
	}
	if applyGuard(&r, &core.Action{Extra: map[string]string{"apply": "id"}}) == "" {
		t.Fatal("要理由的组没理由不能领")
	}
	if why := applyGuard(&r, &core.Action{Reason: "x", Extra: map[string]string{"apply": "id"}}); why != "" {
		t.Fatal(why)
	}
}

func TestReviewEmbed(t *testing.T) {
	app := &store.RoleApplication{ID: "app1", UserID: "u1", RoleID: "r1", Reason: "想帮忙", Status: store.AppPending,
		CreatedAt: time.Unix(1700000000, 0), ExpiresAt: time.Unix(1700600000, 0)}
	rv := review{App: app, RoleName: "答疑协管", Rule: voteRule(), T: tally{Yes: []string{"v1"}}}
	e := rv.embed()
	if !strings.Contains(e.Title, "答疑协管") || e.Footer.Text != "申请编号 app1" {
		t.Fatalf("标题：%+v", e)
	}
	if !hasField(e.Fields, "状态", "投票中") || !hasField(e.Fields, "支持票数", "1 / 2") || !hasField(e.Fields, "反对票数", "0 / 2") ||
		!hasField(e.Fields, "申请理由", "想帮忙") || !hasField(e.Fields, "过期时间", "1700600000") {
		t.Fatalf("字段：%+v", e.Fields)
	}
	if hasField(e.Fields, "✅ 支持者", "") {
		t.Fatal("投票中不列投票人")
	}
	app.Status = store.AppRejected
	rv.T = tally{No: []string{"v2"}, Reasons: []string{"不活跃"}}
	e = rv.embed()
	if !hasField(e.Fields, "状态", "已拒绝") || !hasField(e.Fields, "❌ 反对者", "<@v2>") || !hasField(e.Fields, "📝 反对理由（可选）", "不活跃") {
		t.Fatalf("结束后：%+v", e.Fields)
	}
	if len(reviewButtons("app1")) != 1 {
		t.Fatal("按钮")
	}
}

func TestChoiceOptions(t *testing.T) {
	vote, direct := voteRule(), config.RoleApply{Approval: config.ApplyDirect, NeedReason: true}
	opts := choiceOptions([]applyChoice{
		{RoleID: "1", Name: "甲", Has: true, Rule: &vote},
		{RoleID: "2", Name: "乙", Pending: true, Rule: &vote},
		{RoleID: "3", Name: "丙", Rule: &vote},
		{RoleID: "4", Name: "丁", Rule: &direct},
		{RoleID: "5"},
	})
	want := []string{"选它就是退出", "撤回", "社区审核", "要写理由", "直接领取"}
	for i, w := range want {
		if !strings.Contains(opts[i].Description, w) {
			t.Errorf("选项 %d：%q 里没有 %q", i, opts[i].Description, w)
		}
	}
	if !strings.HasPrefix(opts[0].Label, "✅") || !strings.HasPrefix(opts[1].Label, "⏳") || opts[4].Label != "身份组 5" {
		t.Errorf("标签：%+v", opts)
	}
}

func TestNoticeApplied(t *testing.T) {
	n := notice{Kind: noticeApplied, UserID: "1", RoleID: "2", RoleName: "答疑协管", GuildName: "类脑", ActionID: "x"}
	if e := n.embed(); e.Title != "任命公示" || !strings.Contains(e.Description, "通过社区审核") {
		t.Fatalf("公示：%+v", e)
	}
	if dm := n.dm(); !strings.Contains(dm, "恭喜") || !strings.Contains(dm, "答疑协管") {
		t.Fatalf("私信：%s", dm)
	}
	if s := cleanReason("a" + string(rune(0x200B)) + " b\n\n  c"); s != "a b c" {
		t.Fatalf("清理理由：%q", s)
	}
}

func TestApplyGuardPausedAndCreator(t *testing.T) {
	ex := func(kv ...string) *core.Action {
		m := map[string]string{"apply": "id"}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return &core.Action{Extra: m}
	}
	paused := config.RoleApply{Paused: true}
	if applyGuard(&paused, ex()) == "" {
		t.Fatal("暂停招募应拦")
	}
	if why := applyGuard(&paused, ex("voted", "1")); why != "" {
		t.Fatalf("投票通过的不看暂停：%s", why)
	}
	cr := config.RoleApply{Approval: config.ApplyDirect, Creator: &config.ApplyCreator{Reactions: 5}}
	if applyGuard(&cr, ex()) == "" {
		t.Fatal("没作品链接应拦")
	}
	if why := applyGuard(&cr, ex("work_link", "https://discord.com/channels/1/2/3")); why != "" {
		t.Fatal(why)
	}
	cr.Approval = config.ApplyVote
	if why := applyGuard(&cr, ex()); why != "" {
		t.Fatalf("投票审核的作品链接在理由里：%s", why)
	}
}
