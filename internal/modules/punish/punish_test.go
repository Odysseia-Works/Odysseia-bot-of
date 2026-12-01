package punish

import (
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func TestFormatHistory(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	list := []*store.Punishment{
		{ID: 3, Kind: "timeout", ActorID: "m", Reason: "刷屏", CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(23 * time.Hour)},
		{ID: 2, Kind: "warn", ActorID: "m", Reason: "人身攻击", CreatedAt: now.Add(-10 * 24 * time.Hour), ExpiresAt: now.Add(-3 * 24 * time.Hour)},
		{ID: 1, Kind: "ban", ActorID: "m", CreatedAt: now.Add(-100 * 24 * time.Hour), RevokedAt: now, RevokedBy: "a", Source: "tpb"},
	}
	s := FormatHistory("u", list, now)
	for _, want := range []string{"`3`", "禁言 1 天", "`2`", "已到期", "已撤销", "〔tpb〕"} {
		if !strings.Contains(s, want) {
			t.Errorf("缺少 %q：\n%s", want, s)
		}
	}
	h := FormatHistory("u", []*store.Punishment{
		{ID: 5, Kind: "ban", CreatedAt: now.Add(-400 * 24 * time.Hour), Source: store.HistorySourcePrefix + "Odysseia-Main"},
		{ID: 4, Kind: "timeout", ActorID: "m", CreatedAt: now.Add(-300 * 24 * time.Hour), Source: store.HistorySourcePrefix + "旧 bot"},
	}, now)
	for _, want := range []string{"〔Odysseia-Main〕", "〔旧 bot〕", "执行人不明", "执行人 <@m>"} {
		if !strings.Contains(h, want) {
			t.Errorf("历史记录缺少 %q：\n%s", want, h)
		}
	}
	if strings.Contains(h, "history:") || strings.Contains(h, "<@>") {
		t.Errorf("历史记录显示不对：\n%s", h)
	}
	if !strings.Contains(FormatHistory("u", nil, now), "没有处罚记录") {
		t.Error("空记录")
	}
}

func fieldNames(fs []*discordgo.MessageEmbedField) string {
	var names []string
	for _, f := range fs {
		names = append(names, f.Name)
	}
	return strings.Join(names, ",")
}

func TestPublicEmbed(t *testing.T) {
	base := Announcement{UserID: "u", ActorID: "m", Reason: "刷屏", Scope: []string{"主服", "卡区"}}
	cases := []struct {
		kind, title, fields string
		color               int
		mod                 func(*Announcement)
	}{
		{"timeout", "🔇 禁言通告", "时长,成员,管理员,原因,警告时长,处罚范围,批准人,处罚编号", 0xF39C12,
			func(n *Announcement) {
				n.Duration, n.WarnDuration, n.Ref, n.ApproverID, n.PunishmentID, n.WarnID = time.Hour, 7*24*time.Hour, "#12", "a", 5, 6
			}},
		{"warn", "⚠️ 警告通告", "时长,成员,管理员,原因,处罚范围,处罚编号", 0xF39C12,
			func(n *Announcement) { n.Duration, n.PunishmentID = 7*24*time.Hour, 5 }},
		{"ban", "⛔ 永久封禁通告", "成员,管理员,\u200b,原因,处罚范围,批准人", 0xED4245,
			func(n *Announcement) { n.ApproverID = "a" }},
		{"ban_request", "⛔ 永久封禁通告", "成员,管理员,\u200b,原因,处罚范围", 0xED4245, nil},
		{"kick", "👋 踢出通告", "成员,管理员,\u200b,原因,处罚范围", 0xF39C12,
			func(n *Announcement) { n.Ref = "#3" }},
		{"untimeout", "🔓 禁言已解除", "成员,管理员,\u200b,原因,处罚类型,原处罚ID,撤销范围", 0xD56CFF,
			func(n *Announcement) { n.OrigKind, n.OrigID = "timeout", 4 }},
		{"unban", "🔓 封禁已解除", "成员,管理员,\u200b,原因,处罚类型,原处罚ID,撤销范围", 0xD56CFF, nil},
		{"revoke", "🔓 处罚已撤销", "成员,管理员,\u200b,原因,处罚类型,原处罚ID,撤销范围", 0xD56CFF,
			func(n *Announcement) { n.OrigKind, n.OrigID = "warn", 9 }},
	}
	for _, c := range cases {
		n := base
		n.Kind = c.kind
		if c.mod != nil {
			c.mod(&n)
		}
		e := PublicEmbed(n)
		if e.Title != c.title || e.Color != c.color {
			t.Errorf("%s：标题 %q 颜色 %x", c.kind, e.Title, e.Color)
		}
		if got := fieldNames(e.Fields); got != c.fields {
			t.Errorf("%s 字段顺序：\n got %s\nwant %s", c.kind, got, c.fields)
		}
	}

	n := base
	n.Kind, n.Duration, n.WarnDuration, n.PunishmentID, n.WarnID = "timeout", time.Hour, 7*24*time.Hour, 5, 6
	e := PublicEmbed(n)
	want := map[string]string{"时长": "1 小时", "警告时长": "7 天", "处罚范围": "主服、卡区", "处罚编号": "5（附加警告 6）", "成员": "<@u>（u）"}
	for _, f := range e.Fields {
		if w, ok := want[f.Name]; ok && f.Value != w {
			t.Errorf("%s = %q，应为 %q", f.Name, f.Value, w)
		}
	}
	// 没附加警告时写「无」；没有范围写「当前服务器」；没有理由写「未说明」
	n = Announcement{Kind: "timeout", UserID: "u", ActorID: "m", Duration: time.Hour}
	for _, f := range PublicEmbed(n).Fields {
		switch f.Name {
		case "警告时长":
			if f.Value != "无" {
				t.Error(f.Value)
			}
		case "处罚范围":
			if f.Value != "当前服务器" {
				t.Error(f.Value)
			}
		case "原因":
			if f.Value != "未说明" {
				t.Error(f.Value)
			}
		}
	}
	n = Announcement{Kind: "unban", UserID: "u", ActorID: "m"}
	for _, f := range PublicEmbed(n).Fields {
		if f.Name == "原处罚ID" && !strings.Contains(f.Value, "未找到") {
			t.Error(f.Value)
		}
	}
}

func TestChannelNotice(t *testing.T) {
	cases := []struct {
		kind, reason string
		d, warn      time.Duration
		want         string
	}{
		{"timeout", "", time.Hour, 0, "🔇 <@u> 被禁言 1 小时。"},
		{"timeout", "刷屏", time.Hour, 7 * 24 * time.Hour, "🔇 <@u> 因「刷屏」被禁言 1 小时，并警告 7 天。"},
		{"warn", "引战", 3 * 24 * time.Hour, 0, "⚠️ <@u> 因「引战」被警告 3 天。"},
		{"kick", "商业化", 0, 0, "👋 <@u> 因「商业化」被踢出服务器。"},
		{"ban", "商业化", 0, 0, "⛔ <@u> 因「商业化」被永久封禁。"},
		{"ban_request", "商业化", 0, 0, ""},
		{"untimeout", "误封", 0, 0, ""},
		{"unban", "误封", 0, 0, ""},
	}
	for _, c := range cases {
		if got := ChannelNotice(c.kind, "u", c.reason, c.d, c.warn); got != c.want {
			t.Errorf("%s：\n got %q\nwant %q", c.kind, got, c.want)
		}
	}
}

func TestChannelNoticeSwitch(t *testing.T) {
	off, on := false, true
	if !(config.Punish{}).ChannelNoticeOn() || !(config.Punish{ChannelNotice: &on}).ChannelNoticeOn() || (config.Punish{ChannelNotice: &off}).ChannelNoticeOn() {
		t.Fatal("channel_notice 默认开，写 false 才关")
	}
}

func TestDMText(t *testing.T) {
	s := DMText("timeout", "类脑", "刷屏", time.Hour, 7*24*time.Hour, 5, 6)
	for _, w := range []string{"🔇 你被禁言了", "由于 **刷屏**，你在 **类脑** 被禁言 1 小时，同时警告 7 天。", "处罚编号：5（附加警告 6）", "申诉"} {
		if !strings.Contains(s, w) {
			t.Errorf("缺少 %q：%s", w, s)
		}
	}
	if s := DMText("ban", "类脑", "", 0, 0, 0, 0); !strings.Contains(s, "由于 **未说明**，你已被 **类脑** 永久封禁。") || !strings.Contains(s, "联系管理组") {
		t.Error(s)
	}
	if DMText("revoke", "类脑", "", 0, 0, 1, 0) != "" {
		t.Error("撤销不走这里")
	}
}

func TestAttachedWarn(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, " ": 0, "0": 0, "无": 0, "不警告": 0, "7d": 7 * 24 * time.Hour, "12h": 12 * time.Hour, "3天": 3 * 24 * time.Hour} {
		got, err := parseWarnDuration(in)
		if err != nil || got != want {
			t.Errorf("%q → %v %v，应为 %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"abc", "7x", "-1d"} {
		if _, err := parseWarnDuration(bad); err == nil {
			t.Errorf("%q 应该报错", bad)
		}
	}

	a := &core.Action{Kind: "timeout", Duration: time.Hour, Reason: "刷屏", Extra: map[string]string{"approver": "x"}}
	setAttachedWarn(a, 7*24*time.Hour)
	if attachedWarn(a) != 7*24*time.Hour {
		t.Fatal(a.Extra)
	}
	wa := warnActionOf(a, attachedWarn(a))
	if wa.Kind != "warn" || wa.Duration != 7*24*time.Hour || wa.Reason != "刷屏" || wa.Extra["approver"] != "x" || attachedWarn(wa) != 0 {
		t.Fatalf("%+v", wa)
	}
	if a.Kind != "timeout" || a.Duration != time.Hour || attachedWarn(a) == 0 {
		t.Fatal("派生警告不能改到原操作")
	}
	setAttachedWarn(a, 0)
	if attachedWarn(a) != 0 {
		t.Fatal(a.Extra)
	}
	// 只有禁言才带附加警告
	b := &core.Action{Kind: "warn", Extra: map[string]string{extraWarn: "60"}}
	if attachedWarn(b) != 0 {
		t.Fatal("非禁言不该有附加警告")
	}
}

// 留痕区的留档卡片：公示内容加上不公开的依据、额外说明、发起频道、操作编号；空的不写。
func TestLogEmbed(t *testing.T) {
	n := Announcement{Kind: "timeout", UserID: "u", ActorID: "a", Reason: "刷屏", Duration: time.Hour, PunishmentID: 7,
		Ref: "工单-1", Detail: "连发 30 条", ChannelID: "c1", ActionID: "op1"}
	e := LogEmbed(n)
	pub := PublicEmbed(n)
	if e.Title != pub.Title || len(e.Fields) != len(pub.Fields)+4 {
		t.Fatalf("留档卡片：%d 个字段，公示 %d 个", len(e.Fields), len(pub.Fields))
	}
	names := []string{}
	for _, f := range e.Fields[len(pub.Fields):] {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "依据（不公开）,额外说明（不公开）,发起频道,操作编号" {
		t.Errorf("多出的字段：%v", names)
	}
	for _, f := range pub.Fields {
		if strings.Contains(f.Value, "工单-1") || strings.Contains(f.Value, "连发") {
			t.Error("公示里不能有依据、额外说明")
		}
	}
	n.Ref, n.Detail, n.ChannelID, n.ActionID = "", "", "", ""
	if got := LogEmbed(n); len(got.Fields) != len(pub.Fields) {
		t.Errorf("没有内部信息时不加字段：%d", len(got.Fields))
	}
}
