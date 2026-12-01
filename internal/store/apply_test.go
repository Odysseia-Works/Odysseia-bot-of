package store

import (
	"context"
	"testing"
	"time"
)

func TestApplicationLifecycle(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	app := RoleApplication{ID: "a1", GuildID: "g", ChannelID: "c", UserID: "u", RoleID: "r", Reason: "想帮忙", ExpiresAt: now.Add(time.Hour)}
	if err := s.CreateApplication(ctx, app); err != nil {
		t.Fatal(err)
	}
	// 同一人同一组只能有一个进行中的申请
	dup := app
	dup.ID = "a2"
	if err := s.CreateApplication(ctx, dup); err != ErrDuplicate {
		t.Fatalf("want ErrDuplicate, got %v", err)
	}
	// 别的组可以
	other := app
	other.ID, other.RoleID = "a3", "r2"
	if err := s.CreateApplication(ctx, other); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PendingApplications(ctx, "g", "u"); len(list) != 2 {
		t.Fatalf("进行中的申请 %d 个", len(list))
	}

	// 每人一票，再投是改票
	if _, err := s.CastVote(ctx, "a1", "v1", VoteNo, "理由", now); err != nil {
		t.Fatal(err)
	}
	votes, err := s.CastVote(ctx, "a1", "v1", VoteYes, "支持票不留理由", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(votes) != 1 || votes[0].Vote != VoteYes || votes[0].Reason != "" {
		t.Fatalf("改票不对：%+v", votes)
	}
	votes, _ = s.CastVote(ctx, "a1", "v2", VoteNo, "不熟悉", now)
	if len(votes) != 2 {
		t.Fatalf("票数 %d", len(votes))
	}
	if _, err := s.CastVote(ctx, "a1", "v3", "maybe", "", now); err == nil {
		t.Fatal("不认识的投票应该报错")
	}

	// 只能处理一次
	if err := s.ResolveApplication(ctx, "a1", AppPending, AppApproved, "v1", "够票"); err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveApplication(ctx, "a1", AppPending, AppRejected, "v2", ""); err != ErrStale {
		t.Fatalf("第二次处理应该 ErrStale，got %v", err)
	}
	if _, err := s.CastVote(ctx, "a1", "v3", VoteYes, "", now); err != ErrStale {
		t.Fatalf("结束后投票应该 ErrStale，got %v", err)
	}
	if err := s.ResolveApplication(ctx, "a1", AppApproved, AppFailed, "", "前置组没了"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetApplication(ctx, "a1")
	if err != nil || got.Status != AppFailed || got.ResolvedBy != "v1" || got.Result != "前置组没了" || got.Reason != "想帮忙" {
		t.Fatalf("状态不对：%+v %v", got, err)
	}
	// 结束后可以重新申请
	if err := s.CreateApplication(ctx, dup); err != nil {
		t.Fatalf("结束后应该能重新申请：%v", err)
	}
}

func TestApplicationExpiry(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	_ = s.CreateApplication(ctx, RoleApplication{ID: "old", GuildID: "g", UserID: "u", RoleID: "r", CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour)})
	_ = s.CreateApplication(ctx, RoleApplication{ID: "new", GuildID: "g", UserID: "u", RoleID: "r2", ExpiresAt: now.Add(time.Hour)})
	due, err := s.DueApplications(ctx, now)
	if err != nil || len(due) != 1 || due[0].ID != "old" {
		t.Fatalf("到期的申请不对：%+v %v", due, err)
	}
	// 过期后不能再投
	if _, err := s.CastVote(ctx, "old", "v", VoteYes, "", now); err != ErrStale {
		t.Fatalf("过期后投票应该 ErrStale，got %v", err)
	}
	if err := s.SetReviewMessage(ctx, "new", "ch", "msg"); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.GetApplication(ctx, "new"); a.ReviewChannelID != "ch" || a.ReviewMessageID != "msg" {
		t.Fatalf("审核消息没记上：%+v", a)
	}
}

func TestRolePanel(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if ids, err := s.RolePanel(ctx, "m"); err != nil || ids != nil {
		t.Fatalf("没有的面板：%v %v", ids, err)
	}
	if err := s.SaveRolePanel(ctx, "m", "g", "c", "u", []string{"r1", "r2"}); err != nil {
		t.Fatal(err)
	}
	ids, err := s.RolePanel(ctx, "m")
	if err != nil || len(ids) != 2 || ids[1] != "r2" {
		t.Fatalf("面板：%v %v", ids, err)
	}
}
