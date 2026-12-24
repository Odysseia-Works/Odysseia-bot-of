package config

import (
	"strings"
	"testing"
	"time"
)

const fourWordBase = `
aliases: {主服: "200000000000000004", 小黑屋: "200000000000000061", 已验证: "200000000000000024", BANNED: "200000000000000060", 被警告者: "200000000000000015"}
guilds:
  - {key: main, id: 主服, primary: true, roles: {warned: 被警告者}}
grants:
  - name: 四字
    roles: [已验证]
    actions: {fourword_punish: {approval: direct}, fourword_restore: {}, invites_pause: {}, invites_resume: {}, role_bulk: {max_targets: 200}}
`

func TestFourWordConfig(t *testing.T) {
	c, err := Parse([]byte(fourWordBase))
	if err != nil {
		t.Fatal(err)
	}
	if c.FourWord.Enabled() {
		t.Error("没写 four_word 就不启用")
	}
	c, err = Parse([]byte(fourWordBase + `
four_word:
  public_channel: 小黑屋
  normal_role: 已验证
  penalty_role: BANNED
  message: "你好，请修改你的服务器标签，修改后将会恢复已验证身份组。"
  mute: 3d
  warn: 14d
`))
	if err != nil {
		t.Fatal(err)
	}
	f := c.FourWord
	if !f.Enabled() || f.PublicChannel != "200000000000000061" || f.NormalRole != "200000000000000024" || f.PenaltyRole != "200000000000000060" ||
		f.Mute.D() != 72*time.Hour || f.Warn.D() != 14*24*time.Hour {
		t.Errorf("解析不对：%+v", f)
	}
	bad := map[string]string{
		"four_word: {public_channel: 小黑屋, normal_role: 已验证, penalty_role: 没这个组, message: x, mute: 3d, warn: 14d}":             "既不是 ID 也不在 aliases 里",
		"four_word: {public_channel: 小黑屋, normal_role: 已验证, penalty_role: 已验证, message: x, mute: 3d, warn: 14d}":              "不能相同",
		"four_word: {public_channel: 小黑屋, normal_role: 已验证, penalty_role: 被警告者, message: x, mute: 3d, warn: 14d}":             "不能和被警告者身份组相同",
		"four_word: {public_channel: 小黑屋, normal_role: 已验证, penalty_role: BANNED, message: x, mute: 366d, warn: 14d}":         "不超过 365 天",
		"four_word: {public_channel: 小黑屋, normal_role: 已验证, penalty_role: BANNED, message: x, mute: 3d}":                      "警告时长要大于 0",
		"four_word: {public_channel: 小黑屋, normal_role: 已验证, penalty_role: BANNED, mute: 3d, warn: 14d}":                       "固定话术",
		"four_word: {normal_role: 已验证, penalty_role: BANNED, message: x, mute: 3d, warn: 14d}":                                "公示频道",
		"four_word: {public_channel: 小黑屋, normal_role: 已验证, message: x, mute: 3d, warn: 14d}":                                 "都要填",
		"four_word: {public_channel: 小黑屋, normal_role: 已验证, penalty_role: BANNED, message: x, mute: 3d, warn: 14d, extra: 1}": "格式错误",
	}
	for y, want := range bad {
		if _, err := Parse([]byte(fourWordBase + y)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\n  得到 %v，应含 %q", y, err, want)
		}
	}
}
