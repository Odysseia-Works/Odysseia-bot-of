package config

import (
	"strings"
	"testing"
	"time"
)

const applyBase = `
aliases:
  服: "100000000000000001"
  审核频道: "100000000000000002"
  答疑协管: "100000000000000003"
  管理组: "100000000000000004"
  闲聊: "100000000000000005"
guilds:
  - key: main
    id: 服
    primary: true
`

func TestRoleApplyParse(t *testing.T) {
	c, err := Parse([]byte(applyBase + `
role_apply:
  答疑协管:
    need_reason: true
    approval: vote
    review_channel: 审核频道
    voters: [管理组, "100000000000000099"]
    approve_votes: 3
    reject_votes: 2
  闲聊: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	r := c.ApplyRule("100000000000000003")
	if r == nil {
		t.Fatal("别名没换成 ID")
	}
	if !r.NeedReason || r.Approval != ApplyVote || r.ReviewChannel != "100000000000000002" ||
		r.ApproveVotes != 3 || r.RejectVotes != 2 || r.Expire.D() != 7*24*time.Hour {
		t.Fatalf("解析不对：%+v", r)
	}
	if len(r.Voters) != 2 || r.Voters[0] != "100000000000000004" {
		t.Fatalf("投票人不对：%v", r.Voters)
	}
	if d := c.ApplyRule("100000000000000005"); d == nil || d.Approval != ApplyDirect || d.Expire != DefaultApplyExpire {
		t.Fatalf("默认值不对：%+v", d)
	}
	if c.ApplyRule("100000000000000004") != nil {
		t.Fatal("没配的组应该返回 nil")
	}
}

func TestRoleApplyErrors(t *testing.T) {
	cases := map[string]string{
		"未知身份组": `
role_apply:
  不存在: {}
`,
		"未知投票人": `
role_apply:
  答疑协管: {approval: vote, review_channel: 审核频道, voters: [谁], approve_votes: 1, reject_votes: 1}
`,
		"vote 缺审核频道": `
role_apply:
  答疑协管: {approval: vote, voters: [管理组], approve_votes: 1, reject_votes: 1}
`,
		"vote 缺投票人": `
role_apply:
  答疑协管: {approval: vote, review_channel: 审核频道, approve_votes: 1, reject_votes: 1}
`,
		"vote 票数为 0": `
role_apply:
  答疑协管: {approval: vote, review_channel: 审核频道, voters: [管理组], approve_votes: 0, reject_votes: 1}
`,
		"approval 拼错": `
role_apply:
  答疑协管: {approval: second}
`,
		"不认识的字段": `
role_apply:
  答疑协管: {need_reasons: true}
`,
		"同一个组写两次": `
role_apply:
  答疑协管: {}
  "100000000000000003": {}
`,
	}
	for name, yml := range cases {
		if _, err := Parse([]byte(applyBase + yml)); err == nil {
			t.Errorf("%s：应该报错", name)
		} else if testing.Verbose() {
			t.Logf("%s：%v", name, strings.ReplaceAll(err.Error(), "\n", " "))
		}
	}
}
