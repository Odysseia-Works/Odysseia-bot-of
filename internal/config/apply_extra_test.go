package config

import (
	"strings"
	"testing"
	"time"
)

var extraBase = strings.Replace(applyBase, "guilds:", `  创作者: "100000000000000006"
  秘书组: "100000000000000007"
  论坛A: "100000000000000008"
  卡区: "100000000000000009"
guilds:`, 1)

func TestRoleApplyExtraParse(t *testing.T) {
	c, err := Parse([]byte(extraBase + `
role_apply:
  答疑协管:
    label: 答疑协管
    description: 说明
    reason: optional
    approval: vote
    review_channel: 审核频道
    voters: [管理组]
    approve_votes: 1
    reject_votes: 1
    prerequisite: [创作者]
    max_members: 10
    cooldown: 3d
    bundle: [秘书组]
    activity: {channel: 闲聊, messages: 500, mentioned: 100, daily_messages: 50, active_days: 3}
    dm_approved: "恭喜 {roleLabel}"
  管理组: {need_reason: true}
  闲聊: {reason: off}
`))
	if err != nil {
		t.Fatal(err)
	}
	r := c.ApplyRule("100000000000000003")
	if r.ReasonMode() != ReasonOptional || r.MaxMembers != 10 || r.Cooldown.D() != 72*time.Hour || r.Label != "答疑协管" ||
		r.DMApproved != "恭喜 {roleLabel}" || r.Description != "说明" {
		t.Fatalf("解析不对：%+v", r)
	}
	if len(r.Prerequisite) != 1 || r.Prerequisite[0] != "100000000000000006" || len(r.Bundle) != 1 || r.Bundle[0] != "100000000000000007" {
		t.Fatalf("前置组、配套组没换成 ID：%v %v", r.Prerequisite, r.Bundle)
	}
	a := r.Activity
	if a == nil || a.Channel != "100000000000000005" || a.Messages != 500 || a.Mentioned != 100 || a.DailyMessages != 50 || a.ActiveDays != 3 {
		t.Fatalf("活跃度不对：%+v", a)
	}
	if got := c.ActivityChannels(); len(got) != 1 || got[0] != "100000000000000005" {
		t.Fatalf("要统计的频道：%v", got)
	}
	if m := c.ApplyRule("100000000000000004").ReasonMode(); m != ReasonRequired {
		t.Fatalf("need_reason: true 应等于 required，得到 %q", m)
	}
	if m := c.ApplyRule("100000000000000005").ReasonMode(); m != ReasonOff {
		t.Fatalf("reason: off 应等于不问，得到 %q", m)
	}
	var nilRule *RoleApply
	if nilRule.ReasonMode() != ReasonOff {
		t.Fatal("没配的组不问理由")
	}
}

func TestRoleApplyExtraErrors(t *testing.T) {
	cases := map[string]string{
		"理由模式拼错":     `{reason: must}`,
		"理由矛盾":       `{need_reason: true, reason: optional}`,
		"名额负数":       `{max_members: -1}`,
		"冷却负数":       `{cooldown: -1h}`,
		"未知前置组":      `{prerequisite: [谁]}`,
		"未知配套组":      `{bundle: [谁]}`,
		"活跃度没写频道":    `{activity: {messages: 1}}`,
		"活跃度频道不认识":   `{activity: {channel: 谁, messages: 1}}`,
		"活跃度负数":      `{activity: {channel: 闲聊, messages: -1}}`,
		"活跃天数只写一半":   `{activity: {channel: 闲聊, active_days: 3}}`,
		"活跃度字段拼错":    `{activity: {channel: 闲聊, message: 3}}`,
		"不认识的申请字段":   `{max_member: 3}`,
		"每日条数只写一半":   `{activity: {channel: 闲聊, daily_messages: 3}}`,
		"前置组写成单个字符串": `{prerequisite: 创作者x}`,
	}
	for name, rule := range cases {
		if _, err := Parse([]byte(extraBase + "role_apply:\n  答疑协管: " + rule + "\n")); err == nil {
			t.Errorf("%s：应该报错", name)
		}
	}
}

func TestCreatorReview(t *testing.T) {
	c, err := Parse([]byte(extraBase + `
creator_review:
  reward_role: 创作者
  required_reactions: 5
  sources:
    - guild: 服
      forums: [论坛A, "100000000000000010"]
    - guild: 卡区
      forums: []
`))
	if err != nil {
		t.Fatal(err)
	}
	cr := c.CreatorReview
	if !cr.Enabled() || cr.RewardRole != "100000000000000006" || cr.RequiredReactions != 5 || cr.MinPostAge != DefaultCreatorPostAge {
		t.Fatalf("解析不对：%+v", cr)
	}
	if !cr.GuildAllowed("100000000000000001") || !cr.GuildAllowed("100000000000000009") || cr.GuildAllowed("100000000000000002") {
		t.Fatal("GuildAllowed 不对")
	}
	if !cr.ForumAllowed("100000000000000001", "100000000000000008") || !cr.ForumAllowed("100000000000000001", "100000000000000010") {
		t.Fatal("白名单里的论坛应该允许")
	}
	// 卡区写了但没有论坛：服务器允许，论坛都不允许（TPB 也是这样分两步报错）
	if cr.ForumAllowed("100000000000000009", "100000000000000008") || cr.ForumAllowed("100000000000000002", "100000000000000008") {
		t.Fatal("别的服务器的论坛不该允许")
	}

	// 不写就是不开
	c, err = Parse([]byte(extraBase))
	if err != nil || c.CreatorReview.Enabled() {
		t.Fatalf("没写 creator_review 应该是关着的：%v", err)
	}

	cases := map[string]string{
		"有条件没奖励组": "creator_review: {required_reactions: 5}\n",
		"反应数为 0":  "creator_review: {reward_role: 创作者, sources: [{guild: 服, forums: [论坛A]}]}\n",
		"没有来源":    "creator_review: {reward_role: 创作者, required_reactions: 1}\n",
		"服务器写两次":  "creator_review: {reward_role: 创作者, required_reactions: 1, sources: [{guild: 服}, {guild: 服}]}\n",
		"未知奖励组":   "creator_review: {reward_role: 谁, required_reactions: 1, sources: [{guild: 服}]}\n",
		"未知论坛":    "creator_review: {reward_role: 创作者, required_reactions: 1, sources: [{guild: 服, forums: [谁]}]}\n",
		"时长负数":    "creator_review: {reward_role: 创作者, required_reactions: 1, min_post_age: -1h, sources: [{guild: 服}]}\n",
		"字段拼错":    "creator_review: {reward_roles: 创作者}\n",
	}
	for name, yml := range cases {
		if _, err := Parse([]byte(extraBase + yml)); err == nil {
			t.Errorf("%s：应该报错", name)
		} else if testing.Verbose() {
			t.Logf("%s：%v", name, strings.ReplaceAll(err.Error(), "\n", " "))
		}
	}
}

// 示例配置里的身份组申请和创作者审核设置要能读出来（ID 是占位，和示例配置里的别名对应）。
// 线上配置的同类检查在 private/livetest（如果有）。
func TestExampleConfigSelfRole(t *testing.T) {
	c, err := Load("../../config/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.RoleApply) != 12 {
		t.Errorf("示例配置应有 12 个可申请组，得到 %d", len(c.RoleApply))
	}
	// 受限区查看组由别的渠道分发：bot 不发、不自动摘、/搬石公投 归档查看权限 不能领
	const eight = "200000000000000043"
	if c.ApplyRule(eight) != nil || c.Offices.Prerequisites[eight] != nil || c.SelfMod.ArchiveViewRole != "" {
		t.Errorf("受限区查看组不该在 bot 的领取规则、前置组、归档查看权限里")
	}
	// 进阶区通行组：要先有已验证，直接发、不公示；丢了已验证自动收回，补扫先演练
	const verified = "200000000000000024"
	for _, id := range []string{"200000000000000031"} {
		r := c.ApplyRule(id)
		if r == nil || r.Approval != ApplyDirect || r.Announce != AnnounceOff || r.CategoryOf() != "分区" ||
			len(r.Prerequisite) != 1 || r.Prerequisite[0] != verified || len([]rune(r.Description)) > 100 {
			t.Errorf("%s：%+v", id, r)
		}
		if pre := c.Offices.Prerequisites[id]; len(pre) != 1 || pre[0] != verified {
			t.Errorf("%s 的 offices.prerequisites：%v", id, pre)
		}
	}
	if sw := c.Offices.PrerequisiteSweep; !sw.Enabled() || !sw.DryRunOn() || !sw.QuietOn() || len(c.Offices.SweepRoles()) != 1 {
		t.Errorf("示例配置的补扫应是演练 + 安静、只扫进阶区通行组：%+v", sw)
	}
	// 中层：3 支持 / 3 反对，30 天问留任、60 天轮换
	if r := c.ApplyRule("200000000000000026"); r == nil || r.MaxMembers != 0 || r.ApproveVotes != 3 || r.RejectVotes != 3 ||
		r.CategoryOf() != "中层" || r.Term == nil || r.Term.AskEvery.D() != 30*24*time.Hour || r.Term.Max.D() != 60*24*time.Hour ||
		len(r.Bundle) != 1 || r.Bundle[0] != "200000000000000067" || r.Prerequisite[0] != "200000000000000056" {
		t.Errorf("记者：%+v", r)
	}
	if r := c.ApplyRule("200000000000000058"); r == nil || r.Activity == nil || r.Activity.Channel != "200000000000000029" || r.Activity.Messages != 500 || r.Activity.ActiveDays != 3 {
		t.Errorf("答疑区志愿者：%+v", r)
	}
	// 创作者：作品条件 5 个反应，发布时长、白名单用 creator_review 的
	if r := c.ApplyRule("200000000000000005"); r == nil || r.Creator == nil || r.Creator.Reactions != 5 || r.Creator.MinPostAge.D() != 72*time.Hour ||
		len(r.Creator.Sources) != 2 || r.CategoryOf() != "创作者" || r.Approval != ApplyDirect {
		t.Errorf("创作者：%+v", r)
	}
	if r := c.ApplyRule("200000000000000070"); r == nil || !r.Paused || r.Term != nil {
		t.Errorf("蛙人应暂停招募、不设任期（分管轮替负责留任问询）：%+v", r)
	}
	if r := c.ApplyRule("200000000000000110"); r == nil || r.ExpireAfter.D() != 7*24*time.Hour || r.Approval != ApplyDirect {
		t.Errorf("临时答疑区通行：%+v", r)
	}
	if r := c.ApplyRule("200000000000000106"); r == nil || len(r.Prerequisite) != 1 || r.Prerequisite[0] != "200000000000000032" || r.Approval != ApplyDirect || r.Activity != nil {
		t.Errorf("答疑协管：%+v", r)
	}
	// 五个中层组互不兼任
	found := false
	for _, grp := range c.Offices.Exclusive {
		if len(grp) == 5 {
			found = true
		}
	}
	if !found {
		t.Error("offices.exclusive 里应有五个中层组的一组")
	}
	cr := c.CreatorReview
	if cr.RewardRole != "200000000000000005" || cr.RequiredReactions != 5 || cr.MinPostAge.D() != 72*time.Hour || len(cr.Sources) != 2 {
		t.Errorf("创作者审核：%+v", cr)
	}
	n := 0
	for _, s := range cr.Sources {
		n += len(s.Forums)
	}
	if n != 35 {
		t.Errorf("白名单一共 35 个论坛，得到 %d", n)
	}
}

// 统一领取新加的条件：解析、换 ID、默认值、和旧写法（activity.channel 单值）兼容。
func TestRoleApplyUnifiedFields(t *testing.T) {
	c, err := Parse([]byte(extraBase + `
creator_review:
  reward_role: 创作者
  required_reactions: 5
  min_post_age: 48h
  sources:
    - guild: 卡区
      forums: [论坛A]
role_apply:
  答疑协管:
    category: 答疑
    join_days: 30
    account_days: 90
    forbid: [秘书组]
    no_punish_days: 14
    paused: true
    expire_after: 7d
    activity: {channel: 闲聊, channels: [审核频道, 闲聊], messages: 10}
  管理组:
    term: {ask_every: 30d, max: 60d}
    activity: {channels: [闲聊]}
  创作者:
    creator: {reactions: 3}
`))
	if err != nil {
		t.Fatal(err)
	}
	r := c.ApplyRule("100000000000000003")
	if r.CategoryOf() != "答疑" || r.JoinDays != 30 || r.AccountDays != 90 || r.NoPunishDays != 14 || !r.Paused ||
		r.ExpireAfter.D() != 7*24*time.Hour || len(r.Forbid) != 1 || r.Forbid[0] != "100000000000000007" {
		t.Fatalf("解析不对：%+v", r)
	}
	// channel 和 channels 合并去重，channel 排第一个
	if a := r.Activity; len(a.Channels) != 2 || a.Channels[0] != "100000000000000005" || a.Channels[1] != "100000000000000002" || a.Channel != a.Channels[0] {
		t.Fatalf("活跃度频道：%+v", a)
	}
	m := c.ApplyRule("100000000000000004")
	if m.Term == nil || m.Term.AskEvery.D() != 30*24*time.Hour || m.Term.Max.D() != 60*24*time.Hour || m.CategoryOf() != "其他" {
		t.Fatalf("任期：%+v", m)
	}
	if m.Activity.Channel != "100000000000000005" {
		t.Fatalf("只写 channels 也要填上 channel：%+v", m.Activity)
	}
	cr := c.ApplyRule("100000000000000006").Creator
	if cr == nil || cr.Reactions != 3 || cr.MinPostAge.D() != 48*time.Hour || len(cr.Sources) != 1 || cr.Sources[0].Guild != "100000000000000009" || cr.Source != WorkSourceForum {
		t.Fatalf("作品条件没用上 creator_review 的默认值：%+v", cr)
	}
	if !cr.ForumAllowed("100000000000000009", "100000000000000008") || cr.ForumAllowed("100000000000000009", "1") {
		t.Fatal("白名单判断不对")
	}
	if got := c.ActivityChannels(); len(got) != 2 {
		t.Fatalf("要统计的频道：%v", got)
	}
}

func TestRoleApplyUnifiedErrors(t *testing.T) {
	cases := map[string]string{
		"term: {ask_every: 60d, max: 30d}":       "ask_every 要比 max 短",
		"term: {}":                               "ask_every、max 至少写一个",
		"expire_after: 7d\n    term: {max: 30d}": "只能写一个",
		"forbid: [答疑协管]":                         "不能写它自己",
		"forbid: [秘书组]\n    prerequisite: [秘书组]": "既是前置组又是排斥组",
		"join_days: -1":                          "不能是负数",
		"creator: {reactions: 0}":                "reactions 至少是 1",
		"creator: {reactions: 2}":                "要写 sources",
		"creator: {reactions: 2, source: web, sources: [{guild: 卡区, forums: [论坛A]}]}": "只能是 discord_forum",
		"activity: {messages: 3}": "要填 channels",
		"category: 一二三四五六七八九十一二三四五六七八九十一": "最多 20 个字",
	}
	for body, want := range cases {
		body = strings.ReplaceAll(body, "\\n", "\n")
		_, err := Parse([]byte(extraBase + "role_apply:\n  答疑协管:\n    " + body + "\n"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s：应该报「%s」，得到 %v", body, want, err)
		}
	}
}
