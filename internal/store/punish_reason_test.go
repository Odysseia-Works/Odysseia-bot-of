package store

import (
	"context"
	"path/filepath"
	"testing"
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
