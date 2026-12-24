package punish

import (
	"context"
	"strings"
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

func banDelAction(days string) *core.Action {
	return &core.Action{ID: "b1", Kind: "ban", GuildID: "g1", ChannelID: "c1", ActorID: "m", Targets: []string{"u"},
		Reason: "商业化引流", Extra: map[string]string{"delete_days": days}}
}

// 对方还没封：和原来一样直接带删消息封一次，不解封。
func TestBanDeleteNotYetBanned(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	fd.banned = map[string]bool{}
	res, err := memberAction{}.Execute(ctx, rt, banDelAction("7"))
	if err != nil {
		t.Fatal(err)
	}
	if fd.count("DELETE /guilds/g1/bans/u") != 0 || fd.count("PUT /guilds/g1/bans/u") != 1 {
		t.Fatalf("没封过的人不该解封：%v", fd.reqs)
	}
	if !strings.Contains(fd.body("PUT /guilds/g1/bans/u"), `"delete_message_seconds":604800`) {
		t.Fatalf("要带删 7 天消息：%s", fd.body("PUT /guilds/g1/bans/u"))
	}
	if strings.Contains(res, "原本已封禁") {
		t.Fatalf("不该带重封提示：%s", res)
	}
}

// 对方已被封禁（没删消息）时再走「封禁+删 7 天」，Discord 什么都不做，也不删消息。
// 现在要先解封再带删消息重封，回执写明。两个服务器都这样。
func TestBanDeleteAlreadyBannedRebans(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	rt.Cfg.Sync.Ban = true
	fd.banned = map[string]bool{"g1/u": true, "g2/u": true}
	res, err := memberAction{}.Execute(ctx, rt, banDelAction("7"))
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{"g1", "g2"} {
		if fd.count("DELETE /guilds/"+g+"/bans/u") != 1 || fd.count("PUT /guilds/"+g+"/bans/u") != 1 {
			t.Fatalf("%s 要先解封再重封：%v", g, fd.reqs)
		}
		if !fd.banned[g+"/u"] {
			t.Fatalf("%s 最后要是封着的", g)
		}
		if !strings.Contains(fd.body("PUT /guilds/"+g+"/bans/u"), `"delete_message_seconds":604800`) {
			t.Fatalf("%s 重封要带删消息", g)
		}
	}
	if !strings.Contains(res, "原本已封禁") {
		t.Fatalf("回执要写明重封：%s", res)
	}
}

// 不删消息的封禁：已经封着也不动（不解封）。
func TestBanNoDeleteAlreadyBannedUntouched(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	fd.banned = map[string]bool{"g1/u": true}
	if _, err := (memberAction{}).Execute(ctx, rt, banDelAction("0")); err != nil {
		t.Fatal(err)
	}
	if fd.count("DELETE /guilds/g1/bans/") != 0 || fd.count("GET /guilds/g1/bans/") != 0 {
		t.Fatalf("不删消息时不用查也不用解封：%v", fd.reqs)
	}
}

// 解封后重封一直失败：最后不带删消息封回去，不能把人放出来。
func TestBanDeleteRebanFailsStillBanned(t *testing.T) {
	shortUnbanRetry(t)
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	fd.banned = map[string]bool{"g1/u": true}
	fd.banFailsN = 2
	a := banDelAction("7")
	err := applyOne(ctx, rt, a, "g1", "u", auditReason(a))
	if err == nil || !strings.Contains(err.Error(), "消息没删") {
		t.Fatalf("要报出消息没删：%v", err)
	}
	if !fd.banned["g1/u"] {
		t.Fatalf("最后必须是封着的：%v", fd.reqs)
	}
	if n := fd.count("PUT /guilds/g1/bans/u"); n != 3 {
		t.Fatalf("应该试 2 次带删消息 + 1 次封回，实际 %d 次", n)
	}
	if strings.Contains(fd.body("PUT /guilds/g1/bans/u"), "604800") {
		t.Fatalf("最后一次封回不带删消息：%s", fd.body("PUT /guilds/g1/bans/u"))
	}
}
