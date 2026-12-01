package core

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

func mem(id string, joined time.Time, roles ...string) *discordgo.Member {
	return &discordgo.Member{User: &discordgo.User{ID: id}, JoinedAt: joined, Roles: roles}
}

func TestVoterOK(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	old := now.Add(-8 * 24 * time.Hour)
	fresh := now.Add(-6 * 24 * time.Hour)
	cases := []struct {
		name string
		m    *discordgo.Member
		ver  string
		days int
		want bool
	}{
		{"已验证且满 7 天", mem("1", old, "v"), "v", 7, true},
		{"没有已验证", mem("1", old), "v", 7, false},
		{"入服不满 7 天", mem("1", fresh, "v"), "v", 7, false},
		{"入服时间未知", mem("1", time.Time{}, "v"), "v", 7, false},
		{"不看入服天数", mem("1", fresh, "v"), "v", 0, true},
		{"服务器没配已验证", mem("1", old), "", 7, true},
		{"不在服务器", nil, "v", 7, false},
		{"bot", &discordgo.Member{User: &discordgo.User{ID: "b", Bot: true}, JoinedAt: old, Roles: []string{"v"}}, "v", 7, false},
	}
	for _, c := range cases {
		if got := VoterOK(c.m, c.ver, c.days, now); got != c.want {
			t.Errorf("%s：got %v want %v", c.name, got, c.want)
		}
	}
}

func TestFilterVotersUsesCache(t *testing.T) {
	cfg := &config.Config{Guilds: []config.Guild{{Key: "main", ID: "g", Roles: map[string]string{"verified": "v"}}}}
	rt := &Runtime{Cfg: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), members: map[string]memberCacheEntry{}}
	now := time.Now()
	old := now.Add(-30 * 24 * time.Hour)
	put := func(id string, m *discordgo.Member) { rt.members["g:"+id] = memberCacheEntry{m: m, at: now} }
	put("ok1", mem("ok1", old, "v"))
	put("ok2", mem("ok2", old, "v"))
	put("author", mem("author", old, "v"))
	put("new", mem("new", now.Add(-time.Hour), "v"))
	put("unverified", mem("unverified", old))
	put("left", nil) // 已经不在服务器
	users := map[string]bool{"ok1": true, "ok2": true, "author": true, "new": true, "unverified": true, "left": true}
	if n := rt.FilterVoters(context.Background(), "g", users, "author"); n != 2 || !users["ok1"] || !users["ok2"] {
		t.Fatalf("n=%d users=%v，想要只剩 ok1、ok2", n, users)
	}
	// 缓存过期前不会去查 Discord（rt.S 是 nil，查了会 panic）
	if m, err := rt.CachedMember(context.Background(), "g", "ok1"); err != nil || m == nil {
		t.Fatalf("缓存命中失败：%v %v", m, err)
	}
}

func TestVoteJoinDays(t *testing.T) {
	c := &config.Config{}
	if c.VoteJoinDays() != config.DefaultVoteJoinDays {
		t.Fatal("不写应该是默认 7 天")
	}
	zero := 0
	c.VoteEligibility.JoinDays = &zero
	if c.VoteJoinDays() != 0 {
		t.Fatal("写 0 应该不看入服天数")
	}
}
