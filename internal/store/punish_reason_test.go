package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestEditPunishmentReason(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	pid, err := st.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "timeout", Reason: "旧", ActorID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddPunishmentMessage(ctx, PunishmentMessage{PunishmentID: pid, Kind: "log", ChannelID: "c", MessageID: "m"}); err != nil {
		t.Fatal(err)
	}
	_ = st.AddPunishmentMessage(ctx, PunishmentMessage{PunishmentID: pid, Kind: "log", ChannelID: "c", MessageID: "m"}) // 重复不报错
	if ms, _ := st.PunishmentMessages(ctx, pid); len(ms) != 1 || ms[0].MessageID != "m" {
		t.Fatalf("消息记录不对：%+v", ms)
	}
	old, err := st.EditPunishmentReason(ctx, pid, "新", "写错了", "b")
	if err != nil || old != "旧" {
		t.Fatalf("改理由：%q %v", old, err)
	}
	if _, err := st.EditPunishmentReason(ctx, pid, "新", "", "b"); err != nil {
		t.Fatal(err) // 一样就不动
	}
	p, _ := st.GetPunishment(ctx, pid)
	edits, _ := st.ReasonEdits(ctx, pid)
	if p.Reason != "新" || len(edits) != 1 || edits[0].OldReason != "旧" || edits[0].NewReason != "新" || edits[0].Why != "写错了" || edits[0].By != "b" {
		t.Fatalf("历史不对：%+v %+v", p, edits)
	}
	if _, err := st.EditPunishmentReason(ctx, 9999, "x", "", "b"); err == nil {
		t.Fatal("不存在的编号应报错")
	}
}

func TestEditPunishmentExpiry(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	created := time.Unix(1_800_000_000, 0)
	oldExp := created.Add(7 * 24 * time.Hour)
	pid, err := st.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "timeout", ActorID: "a", CreatedAt: created, ExpiresAt: oldExp})
	if err != nil {
		t.Fatal(err)
	}
	newExp := created.Add(24 * time.Hour)
	if err := st.EditPunishmentExpiry(ctx, pid, oldExp, newExp, "多打了个 7", "b"); err != nil {
		t.Fatal(err)
	}
	// 到期时间已经不是 oldExp 了（别人先改了）：不动
	if err := st.EditPunishmentExpiry(ctx, pid, oldExp, newExp.Add(time.Hour), "", "c"); err != ErrStale {
		t.Fatalf("应返回 ErrStale：%v", err)
	}
	p, _ := st.GetPunishment(ctx, pid)
	edits, _ := st.DurationEdits(ctx, pid)
	if !p.ExpiresAt.Equal(newExp) || len(edits) != 1 || !edits[0].OldExpires.Equal(oldExp) || !edits[0].NewExpires.Equal(newExp) ||
		edits[0].Why != "多打了个 7" || edits[0].By != "b" {
		t.Fatalf("改时长不对：%+v %+v", p, edits)
	}
	// 已撤销的不能改
	_ = st.RevokePunishment(ctx, pid, "b", "x")
	if err := st.EditPunishmentExpiry(ctx, pid, newExp, oldExp, "", "b"); err != ErrStale {
		t.Fatalf("已撤销的不该能改：%v", err)
	}
	// 没有时长的（封禁）不能改
	ban, _ := st.InsertPunishment(ctx, Punishment{GuildID: "g", UserID: "u", Kind: "ban", ActorID: "a"})
	if err := st.EditPunishmentExpiry(ctx, ban, time.Time{}, newExp, "", "b"); err != ErrStale {
		t.Fatalf("没有时长的不该能改：%v", err)
	}
}
