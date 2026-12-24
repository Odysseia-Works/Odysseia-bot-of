package stats

import (
	"strconv"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

// snow 造一个指定时间的 Discord ID。
func snow(t time.Time) string {
	ms := t.UnixMilli() - 1420070400000
	return strconv.FormatInt(ms<<22, 10)
}

func TestPickActive(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-7 * 24 * time.Hour)
	old := now.Add(-30 * 24 * time.Hour)
	th := []*discordgo.Channel{
		{ID: snow(old), ParentID: "f", OwnerID: "u1", Name: "老帖新回复", LastMessageID: snow(now.Add(-time.Hour))},
		{ID: snow(old.Add(time.Minute)), ParentID: "f", OwnerID: "u2", Name: "老帖没回复", LastMessageID: snow(old.Add(time.Hour))},
		{ID: snow(now.Add(-2 * time.Hour)), ParentID: "f", OwnerID: "u1", Name: "新帖没回复"},
		{ID: snow(now.Add(-3 * time.Hour)), ParentID: "other", OwnerID: "u3", Name: "别的论坛"},
		{ID: snow(old), ParentID: "f", OwnerID: "u1", Name: "重复", LastMessageID: snow(now.Add(-time.Hour))},
		nil,
	}
	got := pickActive(th, "f", cutoff)
	if len(got) != 2 {
		t.Fatalf("want 2 posts, got %d: %+v", len(got), got)
	}
	if got[0].Title != "老帖新回复" || got[1].Title != "新帖没回复" {
		t.Fatalf("wrong order: %+v", got)
	}
	if o := owners(got); len(o) != 1 || o[0] != "u1" {
		t.Fatalf("owners = %v", o)
	}
}
