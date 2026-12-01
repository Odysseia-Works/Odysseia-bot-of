package config

import (
	"strings"
	"testing"
	"time"
)

const inviteBase = `
aliases: {主服: "200000000000000004", 卡区: "200000000000000051", 邀请码频道: "200000000000000052", 日志: "200000000000000097"}
guilds:
  - {key: main, id: 主服, primary: true}
  - {key: card, id: 卡区}
`

func TestControlledInviteConfig(t *testing.T) {
	c, err := Parse([]byte(inviteBase))
	if err != nil {
		t.Fatal(err)
	}
	if c.ControlledInvite.Enabled() {
		t.Error("没写 controlled_invite 就不开")
	}
	c, err = Parse([]byte(inviteBase + `
controlled_invite:
  main_guild: 主服
  subs:
    - {guild: 卡区, invite_channel: 邀请码频道, log_channel: 日志}
`))
	if err != nil {
		t.Fatal(err)
	}
	ci := c.ControlledInvite
	s := ci.Sub("200000000000000051")
	if !ci.Enabled() || ci.MainGuild != "200000000000000004" || s == nil || s.InviteChannel != "200000000000000052" || s.LogChannel != "200000000000000097" {
		t.Fatalf("解析不对：%+v", ci)
	}
	// 默认值和 TPB 一样
	if s.InviteMaxAge.D() != 15*time.Minute || s.Cooldown.D() != 3*time.Hour || !s.BanUnknown() || !s.BlacklistOnMisuse() {
		t.Errorf("默认值不对：%+v", s)
	}
	if ci.Sub("200000000000000004") != nil {
		t.Error("主服不是分服")
	}
	c, err = Parse([]byte(inviteBase + `
controlled_invite:
  main_guild: 主服
  subs:
    - {guild: 卡区, invite_channel: 邀请码频道, invite_max_age: 30m, cooldown: 1d, ban_unknown_join: false, blacklist_owner_on_misuse: false}
`))
	if err != nil {
		t.Fatal(err)
	}
	s = &c.ControlledInvite.Subs[0]
	if s.InviteMaxAge.D() != 30*time.Minute || s.Cooldown.D() != 24*time.Hour || s.BanUnknown() || s.BlacklistOnMisuse() {
		t.Errorf("显式设置不对：%+v", s)
	}

	bad := map[string]string{
		"controlled_invite: {subs: [{guild: 卡区, invite_channel: 邀请码频道}]}":                                                     "没写 main_guild",
		"controlled_invite: {main_guild: 主服}":                                                                                 "至少写一个分服",
		"controlled_invite: {main_guild: 卡区x, subs: [{guild: 卡区, invite_channel: 邀请码频道}]}":                                    "既不是 ID 也不在 aliases 里",
		"controlled_invite: {main_guild: \"1111111111111111111\", subs: [{guild: 卡区, invite_channel: 邀请码频道}]}":                "要是 guilds 里的服务器",
		"controlled_invite: {main_guild: 主服, subs: [{guild: 主服, invite_channel: 邀请码频道}]}":                                     "分服不能是主服",
		"controlled_invite: {main_guild: 主服, subs: [{guild: 卡区}]}":                                                            "要填 invite_channel",
		"controlled_invite: {main_guild: 主服, subs: [{guild: 卡区, invite_channel: 邀请码频道}, {guild: 卡区, invite_channel: 邀请码频道}]}": "写了两次",
		"controlled_invite: {main_guild: 主服, subs: [{guild: 卡区, invite_channel: 邀请码频道, invite_max_age: 8d}]}":                 "不超过 7 天",
		"controlled_invite: {main_guild: 主服, subs: [{guild: 卡区, invite_channel: 邀请码频道, enabled: true}]}":                      "格式错误",
	}
	for y, want := range bad {
		if _, err := Parse([]byte(inviteBase + y)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\n  得到 %v，应含 %q", y, err, want)
		}
	}
}

func TestInviteActionsKnown(t *testing.T) {
	for _, k := range []string{"invite_request", "invite_view", "invite_toggle", "invite_entry", "invite_revoke", "invite_blacklist"} {
		if !KnownAction(k) {
			t.Errorf("动作 %s 没登记", k)
		}
	}
}
