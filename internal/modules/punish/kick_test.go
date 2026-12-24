package punish

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

func kickDelAction() *core.Action {
	return &core.Action{ID: "k1", Kind: "kick", GuildID: "g1", ChannelID: "c1", ActorID: "m", Targets: []string{"u"},
		Reason: "被盗号发广告", Extra: map[string]string{"delete_days": "1"}}
}

func shortUnbanRetry(t *testing.T) {
	t.Helper()
	old := unbanRetryWait
	unbanRetryWait = time.Millisecond
	t.Cleanup(func() { unbanRetryWait = old })
}

// 踢出并删消息：解封第一次没成功会再试一次，试成了就和平常一样，不带任何提示。
func TestKickDeleteUnbanRetried(t *testing.T) {
	shortUnbanRetry(t)
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	fd.unbanFails = 1
	a := kickDelAction()
	res, err := memberAction{}.Execute(ctx, rt, a)
	if err != nil {
		t.Fatal(err)
	}
	if n := fd.count("DELETE /guilds/g1/bans/u"); n != 2 {
		t.Fatalf("解封应该试 2 次，实际 %d 次", n)
	}
	if strings.Contains(res, "解封没成功") || a.Extra[extraUnbanFailed] != "" {
		t.Fatalf("重试成功不该带提示：%s", res)
	}
	list, _ := rt.Store.ListPunishments(ctx, "u", 10)
	if len(list) != 1 || list[0].Kind != "kick" || list[0].Reason != "被盗号发广告" {
		t.Fatalf("记录：%+v", list)
	}
}

// 解封两次都没成功：人已经移出、消息已经删了，不能算整体失败。
// 处罚记录、留痕卡照常有，记录、留痕卡、回执、日志频道都写明对方还封着。
func TestKickDeleteUnbanFailedStillRecorded(t *testing.T) {
	shortUnbanRetry(t)
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	rt.Cfg.Guilds[0].Channels["bot_monitor"] = "mon1"
	fd.unbanFails = -1
	a := kickDelAction()
	res, err := memberAction{}.Execute(ctx, rt, a)
	if err != nil {
		t.Fatalf("解封失败不该让整次处罚算失败：%v", err)
	}
	if n := fd.count("PUT /guilds/g1/bans/u"); n != 1 {
		t.Fatalf("封禁（删消息）应该只做 1 次，实际 %d 次", n)
	}
	if n := fd.count("DELETE /guilds/g1/bans/u"); n != 2 {
		t.Fatalf("解封应该试 2 次，实际 %d 次", n)
	}
	for _, want := range []string{"已踢出 <@u>", "处罚编号", "解封没成功", "仍是封禁状态", "/解封"} {
		if !strings.Contains(res, want) {
			t.Errorf("回执里没有「%s」：%s", want, res)
		}
	}
	// 处罚表里查得到，理由后面写明还封着
	list, _ := rt.Store.ListPunishments(ctx, "u", 10)
	if len(list) != 1 || list[0].Kind != "kick" || list[0].ActionID != "k1" {
		t.Fatalf("应该有一条踢出记录：%+v", list)
	}
	if r := list[0].Reason; !strings.HasPrefix(r, "被盗号发广告") || !strings.Contains(r, "解封没成功") || !strings.Contains(r, "/解封") {
		t.Errorf("记录的理由要写明还封着：%s", r)
	}
	// 留痕区有卡片，卡片上写明；公示照常发，公示上不带这句（那是给管理看的）
	if fd.count("POST /channels/log1/messages") != 1 || fd.count("POST /channels/ann1/messages") != 1 {
		t.Fatalf("留痕、公示各发 1 条：%v", fd.reqs)
	}
	if b := fd.body("POST /channels/log1/messages"); !strings.Contains(b, "解封没成功") || !strings.Contains(b, "被盗号发广告") {
		t.Errorf("留痕卡要写明还封着：%s", b)
	}
	if b := fd.body("POST /channels/ann1/messages"); strings.Contains(b, "解封没成功") {
		t.Errorf("公示上不该带内部提示：%s", b)
	}
	// 日志频道保留失败提示，带上 Discord 返回的错误
	if fd.count("POST /channels/mon1/messages") != 1 {
		t.Fatalf("日志频道应该有 1 条提示：%v", fd.reqs)
	}
	if b := fd.body("POST /channels/mon1/messages"); !strings.Contains(b, "解封没成功") || !strings.Contains(b, "Discord 返回") {
		t.Errorf("日志频道的提示：%s", b)
	}
}

// 没选删消息的踢出不走封禁、解封，不受影响。
func TestKickPlainUnaffected(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	fd.unbanFails = -1
	a := kickDelAction()
	a.Extra = map[string]string{}
	res, err := memberAction{}.Execute(ctx, rt, a)
	if err != nil || strings.Contains(res, "解封") {
		t.Fatalf("%s %v", res, err)
	}
	if fd.count("PUT /guilds/g1/bans/") != 0 || fd.count("DELETE /guilds/g1/members/u") != 1 {
		t.Fatalf("%v", fd.reqs)
	}
}

// 封禁那一步就失败：什么都没做成，照旧整体失败、不留记录。
func TestKickDeleteBanFailed(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	fd.banFails = true
	if _, err := (memberAction{}).Execute(ctx, rt, kickDelAction()); err == nil {
		t.Fatal("封禁没成功应该报错")
	}
	if fd.count("DELETE /guilds/g1/bans/") != 0 || fd.count("POST /channels/") != 0 {
		t.Fatalf("不该再解封、发卡片：%v", fd.reqs)
	}
	if list, _ := rt.Store.ListPunishments(ctx, "u", 10); len(list) != 0 {
		t.Fatalf("不该有记录：%+v", list)
	}
}
