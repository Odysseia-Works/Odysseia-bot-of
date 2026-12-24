package contest

import (
	"context"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestRecentComponentsPlatformButton(t *testing.T) {
	plain := recentComponents("42", "")[0].(discordgo.ActionsRow).Components
	if len(plain) != 2 {
		t.Fatalf("没有平台书单时只有两个按钮：%d", len(plain))
	}
	cs := recentComponents("42", "https://example.com/booklists/7")[0].(discordgo.ActionsRow).Components
	if len(cs) != 3 {
		t.Fatalf("有平台书单时三个按钮：%d", len(cs))
	}
	b := cs[2].(discordgo.Button)
	if b.Style != discordgo.LinkButton || b.URL != "https://example.com/booklists/7" || b.CustomID != "" || b.Label != "📚 平台书单" {
		t.Errorf("平台书单按钮：%+v", b)
	}
	if cs[0].(discordgo.Button).CustomID != idRefresh+"42" || cs[1].(discordgo.Button).CustomID != idViewAll+"42" {
		t.Error("原来的两个按钮 ID 要照旧")
	}
}

func TestStorePlatformLinks(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if id, err := s.PlatformLink(ctx, "c1"); err != nil || id != 0 {
		t.Fatalf("没有对应关系：%d %v", id, err)
	}
	if ok, err := s.SetPlatformLink(ctx, "c1", 10, "t"); err != nil || !ok {
		t.Fatalf("新写：%v %v", ok, err)
	}
	if ok, _ := s.SetPlatformLink(ctx, "c1", 10, "t"); ok {
		t.Error("一样的不算改")
	}
	pending, _ := s.PendingPlatformLinks(ctx)
	if len(pending) != 1 || pending[0] != "c1" {
		t.Fatalf("新写的待重画：%v", pending)
	}
	if err := s.MarkPlatformLinkShown(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	if pending, _ = s.PendingPlatformLinks(ctx); len(pending) != 0 {
		t.Errorf("画过了：%v", pending)
	}
	if ok, _ := s.SetPlatformLink(ctx, "c1", 11, "t"); !ok {
		t.Error("书单变了算改")
	}
	if pending, _ = s.PendingPlatformLinks(ctx); len(pending) != 1 {
		t.Error("改了要重画")
	}
	if id, _ := s.PlatformLink(ctx, "c1"); id != 11 {
		t.Errorf("书单 ID：%d", id)
	}
	if ok, _ := s.SetPlatformLink(ctx, "c1", 0, "t"); !ok {
		t.Error("0 删掉")
	}
	if id, _ := s.PlatformLink(ctx, "c1"); id != 0 {
		t.Error("删掉了")
	}
}

const linksCSV = "\xef\xbb\xbfapplication_id,channel_id,guild_id,contest_title,booklist_id,booklist_title,status,platform_url,archive_url,owner_before,owner_after\n" +
	"5,100,9,第一届,7,第一届书单,matched,https://x/booklists/7,,,\n" +
	"6,200,9,第二届,8,第二届书单,matched,https://x/booklists/8,,,\n" +
	"7,300,9,第三届,,,no_booklist,,,,\n" +
	",,,,9,别的服,no_contest,https://x/booklists/9,,,\n" +
	"8,400,9,撞了,10,a,matched,,,,\n" +
	"8,400,9,撞了,11,b,matched,,,,\n"

func TestApplyPlatformLinks(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.SaveChannel(ctx, &Channel{ChannelID: "100", GuildID: "9", Submissions: []int64{}}); err != nil {
		t.Fatal(err)
	}
	rep, err := ApplyPlatformLinks(ctx, s, strings.NewReader(linksCSV), false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rows != 2 || rep.Skipped != 2 || rep.Added != 2 || len(rep.Conflicts) != 1 || rep.Conflicts[0] != "400" ||
		len(rep.Unknown) != 1 || rep.Unknown[0] != "200" {
		t.Fatalf("dry-run 报告：%+v", rep)
	}
	if id, _ := s.PlatformLink(ctx, "100"); id != 0 {
		t.Fatal("dry-run 不写")
	}
	if _, err := ApplyPlatformLinks(ctx, s, strings.NewReader(linksCSV), true); err != nil {
		t.Fatal(err)
	}
	if id, _ := s.PlatformLink(ctx, "100"); id != 7 {
		t.Errorf("写进去了：%d", id)
	}
	if id, _ := s.PlatformLink(ctx, "400"); id != 0 {
		t.Error("撞了的不写")
	}
	rep, _ = ApplyPlatformLinks(ctx, s, strings.NewReader(linksCSV), true)
	if rep.Unchanged != 2 || rep.Added != 0 {
		t.Errorf("重复跑原样：%+v", rep)
	}
	if !strings.Contains(rep.String(), "原样 2") {
		t.Errorf("报告文字：%s", rep)
	}
	if _, err := ApplyPlatformLinks(ctx, s, strings.NewReader("a,b\n1,2\n"), true); err == nil {
		t.Error("缺列要报错")
	}
}
