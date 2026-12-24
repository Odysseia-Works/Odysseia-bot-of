package proposalgate

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func TestParseTicketNumber(t *testing.T) {
	for in, want := range map[string]int{"123": 123, " 工单-123 ": 123, "#12": 12, "ticket-7": 7} {
		if got, ok := parseTicketNumber(in); !ok || got != want {
			t.Errorf("%q → %d %v，应为 %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "abc", "12 34", "0", "1234567890"} {
		if _, ok := parseTicketNumber(in); ok {
			t.Errorf("%q 不该认", in)
		}
	}
}

func TestTicketNumberOfChannel(t *testing.T) {
	if n, ok := ticketNumberOfChannel("工单-123"); !ok || n != 123 {
		t.Errorf("工单-123 → %d %v", n, ok)
	}
	for _, s := range []string{"闲聊", "工单-", "工单-12-备注", "旧工单-12"} {
		if _, ok := ticketNumberOfChannel(s); ok {
			t.Errorf("%q 不是工单频道", s)
		}
	}
}

func TestWithGateKeepsOthers(t *testing.T) {
	allow, deny := int64(discordgo.PermissionSendMessages), int64(discordgo.PermissionViewChannel|discordgo.PermissionAddReactions)
	a, d := withGate(allow, deny)
	if a&gatePerms != gatePerms || a&discordgo.PermissionSendMessages == 0 {
		t.Errorf("allow %b", a)
	}
	if d&discordgo.PermissionViewChannel != 0 || d&discordgo.PermissionAddReactions == 0 {
		t.Errorf("deny %b", d)
	}
}

func TestCandidates(t *testing.T) {
	human := &discordgo.Message{Author: &discordgo.User{ID: "111111111111111111"}, Content: "我提议 <@222222222222222222> 来执行",
		Mentions: []*discordgo.User{{ID: "222222222222222222"}}}
	c := candidates(human, "")
	if !c["111111111111111111"] || c["222222222222222222"] {
		t.Errorf("真人自己发的只认发帖人：%v", c)
	}
	bot := &discordgo.Message{Author: &discordgo.User{ID: "999999999999999999", Bot: true},
		Embeds: []*discordgo.MessageEmbed{{Description: "提案人：<@333333333333333333>", Fields: []*discordgo.MessageEmbedField{{Name: "发起人ID", Value: "444444444444444444"}}}}}
	c = candidates(bot, "555555555555555555")
	for _, id := range []string{"333333333333333333", "444444444444444444", "555555555555555555"} {
		if !c[id] {
			t.Errorf("bot 代发应认出 %s：%v", id, c)
		}
	}
	if c["999999999999999999"] {
		t.Error("不该认 bot 自己")
	}
}

func TestInWatch(t *testing.T) {
	w := []string{"f"}
	if !inWatch(w, "f", "") || !inWatch(w, "th", "f") || inWatch(w, "x", "y") || inWatch(w, "x", "") {
		t.Error("inWatch 判断不对")
	}
}

func TestPermitLifecycle(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s, ctx := &permitStore{db: st.DB()}, context.Background()
	now := time.Unix(1_800_000_000, 0)
	p := &permit{GuildID: "g", TicketChannelID: "c", TicketNumber: 123, UserID: "u", GrantedBy: "a", Status: stIssued, CreatedAt: now}
	if err := s.insert(ctx, p); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.anyEntered(ctx); on {
		t.Fatal("还没人进入")
	}
	if err := s.markEntered(ctx, p.ID, now.Add(time.Minute), true, 5, 6); err != nil {
		t.Fatal(err)
	}
	if err := s.markEntered(ctx, p.ID, now, false, 0, 0); err != errChanged {
		t.Fatalf("同一张许可不能进两次：%v", err)
	}
	open, err := s.openOf(ctx, "u")
	if err != nil || len(open) != 1 || open[0].Status != stEntered || !open[0].HadPrev || open[0].PrevAllow != 5 || open[0].PrevDeny != 6 {
		t.Fatalf("进入后：%+v %v", open, err)
	}
	if on, _ := s.anyEntered(ctx); !on {
		t.Fatal("应有人进入")
	}
	if err := s.close(ctx, p.ID, stUsed, "", "link", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.close(ctx, p.ID, stRevoked, "a", "", now); err != errChanged {
		t.Fatalf("用掉的许可不能再关：%v", err)
	}
	if open, _ := s.openOf(ctx, "u"); len(open) != 0 {
		t.Fatalf("用掉后不该还开着：%+v", open)
	}
	// 工单表不存在（工单模块没开）时当作不知道开单人
	if ti, err := s.ticket(ctx, "c"); ti != nil || err != nil {
		t.Fatalf("没有工单表：%+v %v", ti, err)
	}
}

func TestHumanDur(t *testing.T) {
	if humanDur(24*time.Hour) != "1 天" || humanDur(3*time.Hour) != "3 小时" || humanDur(90*time.Minute) != "90 分钟" {
		t.Error("humanDur")
	}
}
