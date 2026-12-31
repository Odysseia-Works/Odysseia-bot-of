package punish

import (
	"context"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// 警告两边同步：主服的到期了，卡区发的还有效，两边的被警告者身份组都不能摘；后一条也到期才摘。
func TestWarnRoleKeptByOtherGuild(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	insPunishment(t, rt, store.Punishment{ActionID: "a", GuildID: "g1", UserID: "u1", Kind: "warn", ExpiresAt: time.Now().Add(-time.Minute)})
	other := insPunishment(t, rt, store.Punishment{ActionID: "b", GuildID: "g2", UserID: "u1", Kind: "warn", ExpiresAt: time.Now().Add(time.Hour)})
	expireWarnings(ctx, rt)
	if n := fd.count("DELETE /guilds/"); n != 0 {
		t.Fatalf("另一边的警告还有效，不能摘：%v", fd.reqs)
	}
	if _, err := rt.Store.DB().Exec(`UPDATE punishments SET expires_at=? WHERE id=?`, time.Now().Add(-time.Second).Unix(), other.ID); err != nil {
		t.Fatal(err)
	}
	expireWarnings(ctx, rt)
	if fd.count("DELETE /guilds/g1/members/u1/roles/w1") != 1 || fd.count("DELETE /guilds/g2/members/u1/roles/w2") != 1 {
		t.Fatalf("都到期了两边都要摘：%v", fd.reqs)
	}
}

// 撤销早就到期的禁言只作废记录：对方现在的禁言是别的处罚，不能一起解掉。
func TestRevokeOverTimeout(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	p := insPunishment(t, rt, store.Punishment{ActionID: "a", GuildID: "g2", UserID: "u1", Kind: "timeout", ActorID: "mod1", ExpiresAt: time.Now().Add(-time.Hour)})
	a := revokeAction{}.newAction(p.ID, "误判")
	a.ID, a.GuildID, a.ActorID = "op1", "g2", "admin"
	if _, err := (revokeAction{}).Execute(ctx, rt, a); err != nil {
		t.Fatal(err)
	}
	if n := fd.count("PATCH /guilds/"); n != 0 {
		t.Fatalf("到期的禁言不该再去解除：%v", fd.reqs)
	}
	if q, _ := rt.Store.GetPunishment(ctx, p.ID); q.RevokedAt.IsZero() {
		t.Fatal("记录要作废")
	}
	// 卡区发起的，公示和留痕跟当初一样两边都发
	for _, ch := range []string{"ann1", "ann2", "log1", "log2"} {
		if n := fd.count("POST /channels/" + ch + "/messages"); n != 1 {
			t.Errorf("%s 应该发 1 次，发了 %d 次", ch, n)
		}
	}
}

// 警告没到期的人退服重进：补回这个服务器的被警告者组（另一边发的警告也算）；到期了的不补。
func TestRejoinRestoresWarnRole(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	insPunishment(t, rt, store.Punishment{ActionID: "a", GuildID: "g2", UserID: "u1", Kind: "warn", ExpiresAt: time.Now().Add(time.Hour)})
	insPunishment(t, rt, store.Punishment{ActionID: "b", GuildID: "g1", UserID: "u2", Kind: "warn", ExpiresAt: time.Now().Add(-time.Hour)})
	join := func(uid string, roles ...string) {
		onRejoin(ctx, rt, &discordgo.GuildMemberAdd{Member: &discordgo.Member{GuildID: "g1", User: &discordgo.User{ID: uid}, Roles: roles}})
	}
	join("u1")
	join("u1", "w1") // 已经有了
	join("u2")
	if n := fd.count("PUT /guilds/g1/members/u1/roles/w1"); n != 1 {
		t.Fatalf("应该正好补一次：%d %v", n, fd.reqs)
	}
	if n := fd.count("PUT /"); n != 1 {
		t.Fatalf("到期的不补：%v", fd.reqs)
	}
}
