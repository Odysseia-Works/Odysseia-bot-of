package store

import (
	"context"
	"testing"
	"time"
)

func TestGrantsAndCapacity(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	if err := s.AddGrant(ctx, RoleGrant{GuildID: "g", UserID: "u1", RoleID: "r", Bundle: []string{"b"}, AppID: "a1"}); err != nil {
		t.Fatal(err)
	}
	// 同一人同一组不重复记
	if err := s.AddGrant(ctx, RoleGrant{GuildID: "g", UserID: "u1", RoleID: "r"}); err != nil {
		t.Fatal(err)
	}
	_ = s.AddGrant(ctx, RoleGrant{GuildID: "g", UserID: "u2", RoleID: "r"})
	_ = s.AddGrant(ctx, RoleGrant{GuildID: "g", UserID: "u1", RoleID: "other"})
	if n, _ := s.CountGrants(ctx, "g", "r"); n != 2 {
		t.Fatalf("现任应该是 2，得到 %d", n)
	}
	list, err := s.ActiveGrants(ctx, "g", "r")
	if err != nil || len(list) != 2 || list[0].UserID != "u1" || len(list[0].Bundle) != 1 || list[0].AppID != "a1" {
		t.Fatalf("现任记录不对：%+v %v", list, err)
	}
	// 卸任后名额放出来；没有现任记录时返回 false
	if ok, _ := s.EndGrant(ctx, "g", "u1", "r", "user_exit"); !ok {
		t.Fatal("应该结束了一条")
	}
	if ok, _ := s.EndGrant(ctx, "g", "u1", "r", "user_exit"); ok {
		t.Fatal("已经结束的不该再结束一次")
	}
	if n, _ := s.CountGrants(ctx, "g", "r"); n != 1 {
		t.Fatalf("现任应该是 1，得到 %d", n)
	}
	// 结束后可以再次发放
	_ = s.AddGrant(ctx, RoleGrant{GuildID: "g", UserID: "u1", RoleID: "r"})
	if n, _ := s.CountGrants(ctx, "g", "r"); n != 2 {
		t.Fatalf("再次发放后应该是 2，得到 %d", n)
	}

	// 和 TPB 一样：作为配套身份组发出去的也算现任，同一个人只算一次
	if n, _ := s.CountGrants(ctx, "g", "b"); n != 0 {
		t.Fatalf("u1 的 r 已经结束过，配套组 b 现任应该是 0，得到 %d", n)
	}
	_ = s.AddGrant(ctx, RoleGrant{GuildID: "g", UserID: "u6", RoleID: "x", Bundle: []string{"b", "r"}})
	if n, _ := s.CountGrants(ctx, "g", "b"); n != 1 {
		t.Fatalf("配套组 b 现任应该是 1，得到 %d", n)
	}
	if n, _ := s.CountGrants(ctx, "g", "r"); n != 3 {
		t.Fatalf("r 现任（含配套）应该是 3，得到 %d", n)
	}
	_, _ = s.EndGrant(ctx, "g", "u6", "x", "test")

	// 待审核：没过期的才占名额
	_ = s.CreateApplication(ctx, RoleApplication{ID: "p1", GuildID: "g", UserID: "u3", RoleID: "r", ExpiresAt: now.Add(time.Hour)})
	_ = s.CreateApplication(ctx, RoleApplication{ID: "p2", GuildID: "g", UserID: "u4", RoleID: "r", ExpiresAt: now.Add(-time.Hour)})
	_ = s.CreateApplication(ctx, RoleApplication{ID: "p3", GuildID: "g", UserID: "u5", RoleID: "r", ExpiresAt: now.Add(time.Hour)})
	_ = s.ResolveApplication(ctx, "p3", AppPending, AppWithdrawn, "u5", "")
	if n, _ := s.CountPendingApplications(ctx, "g", "r", now); n != 1 {
		t.Fatalf("待审核应该是 1，得到 %d", n)
	}
}

func TestCooldown(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	if until, err := s.Cooldown(ctx, "g", "r", "u", now); err != nil || !until.IsZero() {
		t.Fatalf("没记过应该没有冷却：%v %v", until, err)
	}
	_ = s.SetCooldown(ctx, "g", "r", "u", now.Add(48*time.Hour))
	if until, _ := s.Cooldown(ctx, "g", "r", "u", now); until.Unix() != now.Add(48*time.Hour).Unix() {
		t.Fatalf("冷却到期时间不对：%v", until)
	}
	// 别的组、别的人不受影响
	if until, _ := s.Cooldown(ctx, "g", "r2", "u", now); !until.IsZero() {
		t.Fatal("别的组不该有冷却")
	}
	// 过了就没有了
	if until, _ := s.Cooldown(ctx, "g", "r", "u", now.Add(49*time.Hour)); !until.IsZero() {
		t.Fatal("过期后不该还在冷却")
	}
	// 再记一次是覆盖
	_ = s.SetCooldown(ctx, "g", "r", "u", now.Add(time.Hour))
	if until, _ := s.Cooldown(ctx, "g", "r", "u", now); until.Unix() != now.Add(time.Hour).Unix() {
		t.Fatal("应该被覆盖")
	}
	_ = s.ClearCooldown(ctx, "g", "r", "u")
	if until, _ := s.Cooldown(ctx, "g", "r", "u", now); !until.IsZero() {
		t.Fatal("清掉后不该还在冷却")
	}
}

func TestActivityAccumulates(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	k := ActivityKey{GuildID: "g", ChannelID: "c", UserID: "u"}
	if a, err := s.ActivityOf(ctx, k); err != nil || a != (Activity{}) {
		t.Fatalf("没记录应该全 0：%+v %v", a, err)
	}
	_ = s.AddActivity(ctx, "2026-11-20", map[ActivityKey]Activity{k: {Messages: 60, Mentioned: 2, Mentioning: 5}})
	_ = s.AddActivity(ctx, "2026-11-20", map[ActivityKey]Activity{k: {Messages: 10}})
	_ = s.AddActivity(ctx, "2026-11-21", map[ActivityKey]Activity{k: {Messages: 49, Mentioned: 1}})
	if a, _ := s.ActivityOf(ctx, k); a != (Activity{Messages: 119, Mentioned: 3, Mentioning: 5}) {
		t.Fatalf("累计不对：%+v", a)
	}
	// 达到（含等于）门槛才算活跃日
	if n, _ := s.ActiveDays(ctx, k, 50); n != 1 {
		t.Fatalf("50 条以上的天数应该是 1，得到 %d", n)
	}
	if n, _ := s.ActiveDays(ctx, k, 49); n != 2 {
		t.Fatalf("49 条以上的天数应该是 2，得到 %d", n)
	}
	if n, _ := s.ActiveDays(ctx, k, 70); n != 1 {
		t.Fatalf("70 条以上的天数应该是 1，得到 %d", n)
	}
	if err := s.AddActivity(ctx, "2026-11-21", nil); err != nil {
		t.Fatal(err)
	}
	// 按天查和日表范围（按频道查询用）
	if a, _ := s.ActivityOn(ctx, k, "2026-11-20"); a != (Activity{Messages: 70, Mentioned: 2, Mentioning: 5}) {
		t.Fatalf("11-20 当天：%+v", a)
	}
	if a, err := s.ActivityOn(ctx, k, "2026-11-22"); err != nil || a != (Activity{}) {
		t.Fatalf("没记录的那天应该全 0：%+v %v", a, err)
	}
	if f, l, err := s.DailyRange(ctx, k); err != nil || f != "2026-11-20" || l != "2026-11-21" {
		t.Fatalf("日表范围：%q %q %v", f, l, err)
	}
	if f, l, err := s.DailyRange(ctx, ActivityKey{GuildID: "g", ChannelID: "c", UserID: "x"}); err != nil || f != "" || l != "" {
		t.Fatalf("没记录的人范围应该空：%q %q %v", f, l, err)
	}
}

func TestCreatorApprovals(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if err := s.AddCreatorApproval(ctx, CreatorApproval{GuildID: "g", UserID: "u", RoleID: "r", SourceGuildID: "g2", ForumChannelID: "f",
		ThreadID: "t", ThreadName: "帖子", PostLink: "https://discord.com/channels/g2/t", UniqueReactions: 6, RequiredReactions: 5}); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountCreatorApprovals(ctx, "g"); n != 1 {
		t.Fatalf("应该有 1 条，得到 %d", n)
	}
}
