package botmsg

import (
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	gid = "1000000000000000001"
	cid = "1000000000000000002"
	mid = "1400000000000000001"
)

func TestParseMessageRef(t *testing.T) {
	cases := []struct {
		in, fallback string
		want         msgRef
		ok           bool
	}{
		{"https://discord.com/channels/" + gid + "/" + cid + "/" + mid, "", msgRef{gid, cid, mid}, true},
		{"  https://ptb.discordapp.com/channels/" + gid + "/" + cid + "/" + mid + "  ", "", msgRef{gid, cid, mid}, true},
		{"discord.com/channels/@me/" + cid + "/" + mid, "", msgRef{"", cid, mid}, true},
		{cid + "-" + mid, "", msgRef{"", cid, mid}, true},
		{cid + "_" + mid, "", msgRef{"", cid, mid}, true},
		{mid, "999999999999999999", msgRef{"", "999999999999999999", mid}, true},
		{mid, "", msgRef{}, false},
		{"", "x", msgRef{}, false},
		{"随便写写", "999999999999999999", msgRef{}, false},
		{"https://discord.com/channels/" + gid + "/" + cid, "", msgRef{}, false}, // 频道链接不是消息
	}
	for _, c := range cases {
		got, ok := parseMessageRef(c.in, c.fallback)
		if ok != c.ok || got != c.want {
			t.Errorf("%q：%+v %v", c.in, got, ok)
		}
	}
}

func TestParseChannelRef(t *testing.T) {
	cases := []struct {
		in, g, ch string
		ok        bool
	}{
		{"https://discord.com/channels/" + gid + "/" + cid, gid, cid, true},
		{"https://discord.com/channels/" + gid + "/" + cid + "/" + mid, gid, cid, true},
		{"<#" + cid + ">", "", cid, true},
		{" " + cid + " ", "", cid, true},
		{"#闲聊", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		g, ch, ok := parseChannelRef(c.in)
		if g != c.g || ch != c.ch || ok != c.ok {
			t.Errorf("%q：%q %q %v", c.in, g, ch, ok)
		}
	}
}

func TestParseColor(t *testing.T) {
	ok := map[string]int{"#5865F2": 0x5865F2, "5865f2": 0x5865F2, "#fff": 0xFFFFFF, "abc": 0xAABBCC, "16777215": 0xFFFFFF, "123": 0x112233}
	for in, want := range ok {
		got, set, err := parseColor(in)
		if err != nil || !set || got != want {
			t.Errorf("%q：%x %v %v", in, got, set, err)
		}
	}
	if _, set, err := parseColor("  "); set || err != nil {
		t.Fatal("留空应该是不设颜色")
	}
	for _, in := range []string{"red", "#12345", "16777216", "#gggggg"} {
		if _, _, err := parseColor(in); err == nil {
			t.Errorf("%q 应该报错", in)
		}
	}
	if colorToHex(0x5865F2) != "#5865F2" || colorToHex(0) != "" || colorToHex(0xFF) != "#0000FF" {
		t.Fatal("colorToHex 不对")
	}
}

func TestRichEmbeds(t *testing.T) {
	in := []*discordgo.MessageEmbed{
		{Type: discordgo.EmbedTypeRich, Title: "规则", Image: &discordgo.MessageEmbedImage{URL: "https://a/b.png", ProxyURL: "https://proxy", Width: 10},
			Footer: &discordgo.MessageEmbedFooter{Text: "f", ProxyIconURL: "https://p"}, Provider: &discordgo.MessageEmbedProvider{Name: "x"}},
		{Type: discordgo.EmbedTypeLink, Title: "链接预览"},
		{Type: discordgo.EmbedTypeImage},
		{Title: "没写 type 的当成自己的卡片"},
		nil,
	}
	got := richEmbeds(in)
	if len(got) != 2 || got[0].Title != "规则" || got[1].Title != "没写 type 的当成自己的卡片" {
		t.Fatalf("%+v", got)
	}
	e := got[0]
	if e.Type != "" || e.Provider != nil || e.Image.ProxyURL != "" || e.Image.Width != 0 || e.Image.URL != "https://a/b.png" || e.Footer.ProxyIconURL != "" {
		t.Fatalf("只读内容没去掉：%+v", e)
	}
	if in[0].Image.ProxyURL == "" {
		t.Fatal("不能改原来的卡片")
	}
	if richEmbeds(nil) == nil {
		t.Fatal("空也要返回空切片（编辑时写回 [] 才会清空）")
	}
}

func TestSnapshotText(t *testing.T) {
	s := snapshotOf(&discordgo.Message{Content: "正文", Embeds: []*discordgo.MessageEmbed{
		{Title: "T", Description: "D", Footer: &discordgo.MessageEmbedFooter{Text: "F"}},
		{Type: discordgo.EmbedTypeVideo, Title: "预览"},
	}})
	if s.text() != "正文\n\n[嵌入卡片 #1]\n标题：T\nD\n页脚：F" {
		t.Fatalf("%q", s.text())
	}
	if s.empty() || !(snapshot{}).empty() {
		t.Fatal("empty 不对")
	}
}

func TestEmbedForm(t *testing.T) {
	if _, err := (embedForm{}).build(); err == nil {
		t.Fatal("全空的卡片应该报错")
	}
	if _, err := (embedForm{Title: "t", Image: "ftp://x"}).build(); err == nil || !strings.Contains(err.Error(), "图片链接") {
		t.Fatalf("图片链接：%v", err)
	}
	if _, err := (embedForm{Title: "t", Color: "red"}).build(); err == nil {
		t.Fatal("颜色错应报错")
	}
	if _, err := (embedForm{Description: strings.Repeat("字", limitEmbedDesc+1)}).build(); err == nil {
		t.Fatal("描述超长应报错")
	}
	e, err := embedForm{Title: "t", Description: "d", Color: "#010203", Footer: "f", Image: "https://x/y.png"}.build()
	if err != nil || e.Title != "t" || e.Color != 0x010203 || e.Footer.Text != "f" || e.Image.URL != "https://x/y.png" {
		t.Fatalf("%+v %v", e, err)
	}

	// 编辑时保留表单管不到的部分
	old := &discordgo.MessageEmbed{Title: "旧", Fields: []*discordgo.MessageEmbedField{{Name: "n", Value: "v"}},
		Footer: &discordgo.MessageEmbedFooter{Text: "旧页脚", IconURL: "https://icon"}, Image: &discordgo.MessageEmbedImage{URL: "https://old"}}
	ne := embedForm{Title: "新", Footer: "新页脚"}.apply(old, 7)
	if ne.Title != "新" || ne.Color != 7 || len(ne.Fields) != 1 || ne.Footer.Text != "新页脚" || ne.Footer.IconURL != "https://icon" || ne.Image != nil {
		t.Fatalf("%+v", ne)
	}
	if old.Title != "旧" {
		t.Fatal("不能改原来的卡片")
	}
	if ne := (embedForm{Title: "x"}).apply(old, 0); ne.Footer != nil {
		t.Fatal("页脚留空应去掉页脚")
	}

	if !(embedForm{}).wouldBeEmpty(nil) || !(embedForm{}).wouldBeEmpty(&discordgo.MessageEmbed{Title: "x"}) {
		t.Fatal("全空应算删除卡片")
	}
	if (embedForm{}).wouldBeEmpty(old) {
		t.Fatal("原卡片有字段栏，不算空")
	}
	if (embedForm{Footer: "f"}).wouldBeEmpty(nil) {
		t.Fatal("有页脚不算空")
	}
}

func TestResolveTags(t *testing.T) {
	forum := &discordgo.Channel{ID: "f", AvailableTags: []discordgo.ForumTag{
		{ID: "1", Name: "公告"}, {ID: "2", Name: "规则"}, {ID: "3", Name: "Q&A"}, {ID: "4", Name: "d"}, {ID: "5", Name: "e"}, {ID: "6", Name: "f"},
	}}
	got, err := resolveTags(forum, "公告， q&a, 2, 公告")
	if err != nil || strings.Join(got, ",") != "1,3,2" {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := resolveTags(forum, " "); err != nil || got != nil {
		t.Fatalf("不要求标签时可以不填：%v %v", got, err)
	}
	if _, err := resolveTags(forum, "公告,没有"); err == nil || !strings.Contains(err.Error(), "找不到标签：`没有`") || !strings.Contains(err.Error(), "`规则`") {
		t.Fatalf("未知标签：%v", err)
	}
	if _, err := resolveTags(forum, "1,2,3,4,5,6"); err == nil || !strings.Contains(err.Error(), "最多只能有 5 个") {
		t.Fatalf("超过 5 个：%v", err)
	}
	forum.Flags = discordgo.ChannelFlagRequireTag
	if _, err := resolveTags(forum, ""); err == nil || !strings.Contains(err.Error(), "要求每个帖子至少有一个标签") {
		t.Fatalf("必须选标签：%v", err)
	}
}

func TestCanView(t *testing.T) {
	g := &discordgo.Guild{ID: "g", OwnerID: "owner", Roles: []*discordgo.Role{
		{ID: "g", Permissions: discordgo.PermissionViewChannel},
		{ID: "admin", Permissions: discordgo.PermissionAdministrator},
		{ID: "staff"},
		{ID: "muted"},
	}}
	secret := &discordgo.Channel{PermissionOverwrites: []*discordgo.PermissionOverwrite{
		{ID: "g", Type: discordgo.PermissionOverwriteTypeRole, Deny: discordgo.PermissionViewChannel},
		{ID: "staff", Type: discordgo.PermissionOverwriteTypeRole, Allow: discordgo.PermissionViewChannel},
		{ID: "muted", Type: discordgo.PermissionOverwriteTypeRole, Deny: discordgo.PermissionViewChannel},
		{ID: "kicked", Type: discordgo.PermissionOverwriteTypeMember, Deny: discordgo.PermissionViewChannel},
	}}
	cases := []struct {
		user  string
		roles []string
		want  bool
	}{
		{"owner", nil, true},
		{"u", []string{"admin"}, true},
		{"u", nil, false},
		{"u", []string{"staff"}, true},
		{"u", []string{"staff", "muted"}, true}, // 身份组之间允许优先于拒绝
		{"kicked", []string{"staff"}, false},    // 对个人的覆盖最后算
	}
	for _, c := range cases {
		if got := core.CanView(g, secret, c.user, c.roles); got != c.want {
			t.Errorf("%s %v：%v", c.user, c.roles, got)
		}
	}
	if !core.CanView(g, &discordgo.Channel{}, "u", nil) {
		t.Fatal("公开频道谁都看得到")
	}
}
