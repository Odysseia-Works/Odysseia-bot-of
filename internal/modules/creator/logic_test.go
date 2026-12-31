package creator

import (
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestParseLink(t *testing.T) {
	cases := []struct {
		in   string
		want postLink
		ok   bool
	}{
		{"https://discord.com/channels/1000000000000000001/1000000000000000002", postLink{GuildID: "1000000000000000001", ChannelID: "1000000000000000002"}, true},
		{" https://discord.com/channels/1/2/3 ", postLink{GuildID: "1", ChannelID: "2", MessageID: "3"}, true},
		{"https://discordapp.com/channels/1/2/3", postLink{GuildID: "1", ChannelID: "2", MessageID: "3"}, true},
		// 链接前后带别的内容不认（整段必须就是链接）
		{"看这个 https://discord.com/channels/1/2/3 谢谢", postLink{}, false},
		{"https://discord.com/channels/1/2/3> [点此复核](https://example.com) <x", postLink{}, false},
		{"https://discord.com/channels/1/2> [点此复核](https://example.com) <x", postLink{}, false},
		{"https://discord.com/channels/1/2/3/4", postLink{}, false},
		{"https://discord.com/channels/1/2/3?x=1", postLink{}, false},
		{"https://discord.com/channels/1/2\nhttps://example.com", postLink{}, false},
		{"x https://discord.com/channels/1/2", postLink{}, false},
		{"https://discord.com/channels/1/2/", postLink{}, false},
		{"https://discord.com/channels/1", postLink{}, false},
		{"https://example.com/channels/1/2", postLink{}, false},
		{"http://discord.com/channels/1/2", postLink{}, false},
		{"", postLink{}, false},
	}
	for _, c := range cases {
		got, ok := parseLink(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("parseLink(%q) = %+v %v，应该是 %+v %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestAgeAndUnique(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	min := 72 * time.Hour
	if ageOK(now.Add(-71*time.Hour-59*time.Minute), now, min) {
		t.Error("不满 72 小时不该通过")
	}
	if !ageOK(now.Add(-72*time.Hour), now, min) {
		t.Error("刚好 72 小时应该通过")
	}
	if n := countUnique([][]string{{"a", "b"}, {"b", "c"}, nil, {"a"}}); n != 3 {
		t.Errorf("不重复人数应该是 3，得到 %d", n)
	}
	if n := countUnique(nil); n != 0 {
		t.Errorf("没有反应应该是 0，得到 %d", n)
	}
}

func TestTexts(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	p := post{GuildName: "类脑", ForumName: "角色卡", Name: "我的帖子", Link: "https://discord.com/channels/1/2", CreatedAt: now.Add(-70*time.Hour - 30*time.Minute)}

	got := msgTooNew(p, 72*time.Hour, now)
	for _, want := range []string{"**审核未通过 — 帖子发布时间不足**", "发布满 **72 小时**后", "距离可提交还需：**1 小时 30 分钟**", "• 帖子：我的帖子", "[点击查看](https://discord.com/channels/1/2)"} {
		if !strings.Contains(got, want) {
			t.Errorf("发布时间不足的提示缺少 %q：\n%s", want, got)
		}
	}
	got = msgNotEnough(p, 3, 5)
	if !strings.Contains(got, "当前有 **3** 个独特用户的反应，需要达到 **5** 个独特用户的反应") {
		t.Errorf("反应不够的提示：\n%s", got)
	}
	got = passedText(p, 7, 5)
	for _, want := range []string{"**作品审核通过！**", "已获得 **7** 个独特用户的反应", "• 不重复反应用户数：7/5", "• 服务器：类脑"} {
		if !strings.Contains(got, want) {
			t.Errorf("通过的提示缺少 %q：\n%s", want, got)
		}
	}
	if got := msgForumDenied(p); !strings.Contains(got, "• 论坛：角色卡") {
		t.Errorf("论坛不在范围的提示：\n%s", got)
	}
	if got := entryText(5, "99"); !strings.Contains(got, "作品需要达到 **5** 个反应") || !strings.Contains(got, "将获得 <@&99> 身份组") {
		t.Errorf("入口消息：\n%s", got)
	}
	if got := entryDone("10", 5, "99", "777"); !strings.Contains(got, "**当前频道：** <#10>") || !strings.Contains(got, "`777`") {
		t.Errorf("入口设置完成的回复：\n%s", got)
	}
}

func TestIsEntry(t *testing.T) {
	entry := &discordgo.Message{Components: []discordgo.MessageComponent{
		&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.Button{CustomID: btnOpen}}},
	}}
	if !isEntry(entry) {
		t.Error("带提交审核按钮的应该认成入口")
	}
	other := &discordgo.Message{Components: []discordgo.MessageComponent{
		&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.Button{CustomID: "rp:a"}}},
	}}
	if isEntry(other) || isEntry(&discordgo.Message{}) {
		t.Error("别的消息不该认成入口")
	}
	// 沿用 TPB 的 custom_id，旧入口消息才不用重发
	if btnOpen != "open_review_form" {
		t.Error("custom_id 要和 TPB 一致")
	}
}

// 存下来、显示出来的链接是用解析出的 ID 重新拼的规范形式，不是成员填的原文。
func TestPostLinkURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  https://discord.com/channels/1/2\n", "https://discord.com/channels/1/2"},
		{"https://discordapp.com/channels/1/2", "https://discord.com/channels/1/2"},
		{"https://discord.com/channels/1/2/3", "https://discord.com/channels/1/2/3"},
		{"\thttps://discordapp.com/channels/1/2/2 ", "https://discord.com/channels/1/2/2"},
	}
	for _, c := range cases {
		pl, ok := parseLink(c.in)
		if !ok {
			t.Errorf("parseLink(%q) 应该认得", c.in)
			continue
		}
		if got := pl.URL(); got != c.want {
			t.Errorf("parseLink(%q).URL() = %q，应该是 %q", c.in, got, c.want)
		}
	}
}
