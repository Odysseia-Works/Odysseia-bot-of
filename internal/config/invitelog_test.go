package config

import (
	"strings"
	"testing"
)

const inviteLogBase = `
aliases: {主服: "200000000000000004", 进服: "200000000000000061", 退服: "200000000000000062"}
guilds:
  - {key: main, id: 主服, primary: true}
`

func TestInviteLogConfig(t *testing.T) {
	c, err := Parse([]byte(inviteLogBase))
	if err != nil {
		t.Fatal(err)
	}
	if c.InviteLog.Enabled() {
		t.Error("没写 invite_log 就不开")
	}
	c, err = Parse([]byte(inviteLogBase + `
invite_log:
  guilds:
    - {guild: 主服, join_channel: 进服, leave_channel: 退服}
`))
	if err != nil {
		t.Fatal(err)
	}
	g := c.InviteLog.Guild("200000000000000004")
	if !c.InviteLog.Enabled() || g == nil || g.JoinChannel != "200000000000000061" || g.LeaveChannel != "200000000000000062" || g.Silent {
		t.Fatalf("解析不对：%+v", c.InviteLog)
	}
	if c.InviteLog.Guild("200000000000000099") != nil {
		t.Error("没配置的服务器应该找不到")
	}
}

func TestInviteLogConfigProblems(t *testing.T) {
	cases := map[string]string{
		"- {guild: \"200000000000000099\", join_channel: 进服}":                   "要是 guilds 里的服务器",
		"- {guild: 主服, join_channel: 进服}\n    - {guild: 主服, leave_channel: 退服}": "同一个服务器写了两次",
		"- {guild: 主服}": "至少写一个",
	}
	for body, want := range cases {
		_, err := Parse([]byte(inviteLogBase + "\ninvite_log:\n  guilds:\n    " + body + "\n"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\n应该报「%s」，实际：%v", body, want, err)
		}
	}
	// 只记录不播报可以不写频道
	if _, err := Parse([]byte(inviteLogBase + "\ninvite_log:\n  guilds:\n    - {guild: 主服, silent: true}\n")); err != nil {
		t.Errorf("silent 不写频道应该能过：%v", err)
	}
}
