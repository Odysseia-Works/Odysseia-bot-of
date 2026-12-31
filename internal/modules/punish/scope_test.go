package punish

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func run(t *testing.T, rt *core.Runtime, kind string, extra map[string]string) (string, error) {
	t.Helper()
	return memberAction{}.Execute(context.Background(), rt, &core.Action{ID: core.NewID(), Kind: kind, GuildID: "g1", ChannelID: "c", ActorID: "mod",
		Targets: []string{"u1"}, Reason: "r", Duration: time.Hour, Extra: extra})
}

// 踢出按 sync.kick 两边一起踢；同步那边只踢，不走封禁再解封。
func TestKickSynced(t *testing.T) {
	for _, on := range []bool{true, false} {
		r, fd := mirrorRuntime(t)
		r.rt.Cfg.Sync.Kick = on
		if _, err := run(t, r.rt, "kick", nil); err != nil {
			t.Fatal(err)
		}
		if _, in := fd.until["g1/u1"]; in {
			t.Fatal("发起的那边没踢")
		}
		if _, in := fd.until["g2/u1"]; in == on {
			t.Fatalf("sync.kick=%v 时另一边还在=%v", on, in)
		}
	}
	rt, fd := revokeRuntime(t)
	rt.Cfg.Sync.Kick = true
	a := kickDelAction()
	if _, err := (memberAction{}).Execute(context.Background(), rt, a); err != nil {
		t.Fatal(err)
	}
	if fd.count("PUT /guilds/g2/bans/") != 0 || fd.count("DELETE /guilds/g2/members/u") != 1 {
		t.Fatalf("另一边只踢：%v", fd.reqs)
	}
}

// 只在卡区的人：面板能罚、能解除；两边都不在的照旧拒绝。
func TestPanelOnlyInOtherGuild(t *testing.T) {
	ctx := context.Background()
	r, fd := mirrorRuntime(t)
	rt := r.rt
	rt.Policy = policy.New(rt.Cfg)
	rt.Cfg.Sync.Kick = true
	delete(fd.until, "g1/u1")
	u := &discordgo.User{ID: "u1"}
	if _, err := BuildProxy(ctx, rt, "g1", "c", u, "", ProxyForm{Kind: "timeout", Duration: "1h", Reason: "刷屏"}); err != nil {
		t.Fatal(err)
	}
	res, err := run(t, rt, "timeout", nil)
	if err != nil || fd.until["g2/u1"] == "" {
		t.Fatal(res, err, fd.until)
	}
	p, _, err := buildUndo(ctx, rt, "g1", "c", "u1", UndoForm{Kind: "untimeout", Reason: "误判"})
	if err != nil {
		t.Fatal(err)
	}
	if why, err := p.undoChanged(ctx, rt); why != "" || err != nil {
		t.Fatal(why, err)
	}
	if _, err := run(t, rt, "untimeout", nil); err != nil || fd.until["g2/u1"] != "" {
		t.Fatal(err, fd.until)
	}
	if _, err := run(t, rt, "kick", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, rt, "timeout", nil); err == nil || !notThere(err) {
		t.Fatalf("两边都不在要报错：%v", err)
	}
	if _, err := BuildProxy(ctx, rt, "g1", "c", u, "", ProxyForm{Kind: "timeout", Duration: "1h", Reason: "刷屏"}); err == nil {
		t.Fatal("两边都不在不能弹面板")
	}
}

// 只在卡区被封的，面板能解封；两边都没封的拒绝。
func TestPanelUnbanOtherGuild(t *testing.T) {
	ctx := context.Background()
	r, fd := mirrorRuntime(t)
	r.rt.Cfg.Sync.Ban = true
	fd.banned = map[string]bool{"g2/u1": true}
	p, _, err := buildUndo(ctx, r.rt, "g1", "c", "u1", UndoForm{Kind: "unban", Reason: "误封"})
	if err != nil {
		t.Fatal(err)
	}
	if why, err := p.undoChanged(ctx, r.rt); why != "" || err != nil {
		t.Fatal(why, err)
	}
	if _, err := run(t, r.rt, "unban", nil); err != nil || fd.banned["g2/u1"] {
		t.Fatal(err, fd.banned)
	}
	if _, _, err := buildUndo(ctx, r.rt, "g1", "c", "u1", UndoForm{Kind: "unban", Reason: "误封"}); err == nil || !strings.Contains(err.Error(), "没有被封禁") {
		t.Fatal(err)
	}
}

// 发起的服务器查不到人时，比职务高低用他在另一边的身份组。
func TestTargetRolesFromOtherGuild(t *testing.T) {
	r, fd := mirrorRuntime(t)
	delete(fd.until, "g1/u1")
	fd.roles = []string{"card-admin"}
	req, err := memberAction{}.Request(context.Background(), r.rt, &core.Action{Kind: "timeout", GuildID: "g1", Targets: []string{"u1"}}, policy.Subject{UserID: "mod"})
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Targets) != 1 || req.Targets[0].UserID != "u1" || len(req.Targets[0].RoleIDs) != 1 {
		t.Fatalf("%+v", req.Targets)
	}
}
