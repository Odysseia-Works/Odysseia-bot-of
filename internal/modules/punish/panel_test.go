package punish

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func TestPanelStateRoundTrip(t *testing.T) {
	for _, s := range []panelState{
		{Dur: -1, Reason: -1},
		{Target: "1000000000000000002", Dur: -1, Reason: -1},
		{Target: "1000000000000000002", Msg: "1000000000000000003", Kind: "ban_request", Dur: 10, Reason: 24},
		// 新加的种类：最长的种类名、查记录、帖内禁言（带「其他」时长）
		{Target: "1000000000000000002", Msg: "1000000000000000003", Kind: "fourword_restore", Dur: 99, Reason: 99},
		{Target: "1000000000000000002", Msg: "1000000000000000003", Kind: kindHistory, Dur: -1, Reason: -1},
		{Target: "10000000000000000025", Msg: "10000000000000000035", Kind: kindThreadUnmute, Dur: 99, Reason: -1},
	} {
		for _, op := range []string{"k", "d", "r", "go", "x", "m"} {
			id := s.id(op)
			if len(id) > 100 {
				t.Fatalf("custom_id 超过 100 字符：%d %s", len(id), id)
			}
			gotOp, got, ok := parseState(id)
			if !ok || gotOp != op || got != s {
				t.Fatalf("解析不回来：%s → %v %+v", id, ok, got)
			}
		}
	}
	if _, _, ok := parseState("pn:k:bad"); ok {
		t.Fatal("坏的 custom_id 不该解析成功")
	}
}

func TestParseUserID(t *testing.T) {
	for in, want := range map[string]string{
		"1000000000000000002": "1000000000000000002", " <@1000000000000000002> ": "1000000000000000002",
		"<@!1000000000000000002>": "1000000000000000002", "abc": "", "123": "", "10000000000000001x4": "",
	} {
		if got := parseUserID(in); got != want {
			t.Errorf("%q → %q，应为 %q", in, got, want)
		}
	}
}

// 删消息要几位同意的说明跟着配置走。
func TestDeleteHints(t *testing.T) {
	h := deleteHints(&config.Approval{Escalate: map[string]int{"ban_delete_messages": 0, "kick_delete_messages": 3}})
	if _, ok := h[kindBanDel7]; ok || h[kindKickDel7] != "移出服务器并删最近 7 天消息，不封禁（要 3 位别的管理同意）" {
		t.Errorf("说明要跟配置走：%v", h)
	}
	if h := deleteHints(&config.Approval{Escalate: map[string]int{"ban_delete_messages": 0, "kick_delete_messages": 0}}); len(h) != 0 {
		t.Errorf("都写 0 时说明里不该再提要别的管理同意：%v", h)
	}
}

// 批量永封表单的删消息那一格要提前写明几位同意，不超过 Discord 标题的 45 字。
func TestBatchDeleteLabel(t *testing.T) {
	got := batchDeleteLabel(&config.Approval{Escalate: map[string]int{"ban_delete_messages": 0, "ban_batch_delete_messages": 3}})
	if !strings.Contains(got, "要 3 位别的管理同意") || len([]rune(got)) > 45 {
		t.Errorf("标题：%q（%d 字）", got, len([]rune(got)))
	}
	if got := batchDeleteLabel(&config.Approval{Escalate: map[string]int{"ban_batch_delete_messages": 0}}); strings.Contains(got, "同意") {
		t.Errorf("不用加人时不该写：%q", got)
	}
}

// 面板是禁言、警告、踢出、封禁；表单里封禁再分四种（都对应能力表的 ban），踢出再分三种（都对应 kick）。
func TestPanelKinds(t *testing.T) {
	if !slices.Equal(panelKinds, []string{"timeout", "warn", "kick", "ban"}) {
		t.Fatalf("面板种类：%v", panelKinds)
	}
	got := formKinds(panelView{kinds: []string{"timeout", "warn", "ban"}})
	if !slices.Equal(got, []string{"timeout", "warn", "ban", kindBanQuiet, kindBanDel1, kindBanDel7}) {
		t.Fatalf("管理组的处罚种类：%v", got)
	}
	got = formKinds(panelView{kinds: []string{"timeout", "kick", "ban"}})
	if !slices.Equal(got, []string{"timeout", "kick", kindKickDel1, kindKickDel7, "ban", kindBanQuiet, kindBanDel1, kindBanDel7}) {
		t.Fatalf("能踢出的人的处罚种类：%v", got)
	}
	if kindAction(kindKickDel1) != "kick" || kindAction(kindKickDel7) != "kick" || banKind(kindKickDel1) {
		t.Fatal("踢出并删消息应对应能力表的 kick")
	}
	if got := formKinds(panelView{kinds: []string{"timeout", "warn"}}); !slices.Equal(got, []string{"timeout", "warn"}) {
		t.Fatalf("中层的处罚种类：%v", got)
	}
	for _, k := range formKinds(panelView{kinds: panelKinds}) {
		if !config.KnownAction(kindAction(k)) {
			t.Errorf("种类 %s 对应的动作 %s 不在动作表里", k, kindAction(k))
		}
		if _, ok := core.HandlerFor(kindAction(k)); !ok {
			t.Errorf("种类 %s 对应的动作 %s 没注册", k, kindAction(k))
		}
		if formKindLabel[k] == "" || panelKindHint[k] == "" {
			t.Errorf("种类 %s 缺名字或说明", k)
		}
		if !punishKinds[k] {
			t.Errorf("种类 %s 理由应必填", k)
		}
	}
	if !banKind(kindBanDel7) || banKind("warn") || kindLabel(kindThreadUnmute) != "解除帖内禁言" {
		t.Error("种类名字或动作不对")
	}
}

// 查记录：撤销按钮、表单的 custom_id 能解析回来；坏的不认。
func TestRevokeIDs(t *testing.T) {
	for _, op := range []string{"b", "m"} {
		for _, pid := range []int64{1, 12345, math.MaxInt64} {
			id := revokeID(op, pid)
			if len(id) > 100 {
				t.Fatalf("custom_id 太长：%s", id)
			}
			gotOp, gotPid, ok := parseRevokeID(id)
			if !ok || gotOp != op || gotPid != pid {
				t.Fatalf("解析不回来：%s → %q %d %v", id, gotOp, gotPid, ok)
			}
		}
	}
	for _, id := range []string{revokeNumberID, revokeNumberModalID} {
		op, pid, ok := parseRevokeID(id)
		if !ok || pid != 0 || prPrefix+op != id {
			t.Fatalf("按编号撤销解析不对：%s → %q %d %v", id, op, pid, ok)
		}
	}
	for _, bad := range []string{"pr:", "pr:b", "pr:b:0", "pr:b:-3", "pr:b:x", "pr:x:1", "pr:n:1", "pn:b:1", "pr:b:1:2"} {
		if _, _, ok := parseRevokeID(bad); ok {
			t.Errorf("%q 不该解析成功", bad)
		}
	}
	// 撤销操作和原来的 /处罚 撤销 一样：编号放在 Extra["punishment"]
	a := revokeAction{}.newAction(42, " 误判 ")
	if a.Kind != "revoke" || a.Extra["punishment"] != "42" || a.Reason != "误判" {
		t.Fatalf("撤销操作不对：%+v", a)
	}
}

// 留痕区、查记录的记录按钮：禁言多「提前解除」，封禁多「解封」，警告没有；提前解除的 custom_id 能解析回来。
func TestRecordButtons(t *testing.T) {
	labels := func(kind string, lift bool) []string {
		var out []string
		for _, b := range recordButtons(7, kind, lift, false, false)[0].(discordgo.ActionsRow).Components {
			out = append(out, b.(discordgo.Button).Label)
		}
		return out
	}
	if got := labels("timeout", true); !slices.Equal(got, []string{"改理由", "撤销", "提前解除"}) {
		t.Fatalf("禁言：%v", got)
	}
	if got := labels("ban", true); !slices.Equal(got, []string{"改理由", "撤销", "解封"}) {
		t.Fatalf("封禁：%v", got)
	}
	if got := labels("warn", true); len(got) != 2 {
		t.Fatalf("警告：%v", got)
	}
	if got := labels("timeout", false); len(got) != 2 {
		t.Fatalf("已到期的禁言不该有提前解除：%v", got)
	}
	for _, op := range []string{"l", "ml"} {
		gotOp, pid, ok := parseRevokeID(revokeID(op, 1532))
		if !ok || gotOp != op || pid != 1532 {
			t.Fatalf("%s 解析不回来", op)
		}
	}
	now := time.Now()
	cases := []struct {
		p    store.Punishment
		want bool
	}{
		{store.Punishment{Kind: "timeout", ExpiresAt: now.Add(time.Hour)}, true},
		{store.Punishment{Kind: "timeout", ExpiresAt: now.Add(-time.Hour)}, false},
		{store.Punishment{Kind: "timeout", ExpiresAt: now.Add(time.Hour), LiftedAt: now}, false},
		{store.Punishment{Kind: "ban"}, true},
		{store.Punishment{Kind: "ban", RevokedAt: now}, false},
		{store.Punishment{Kind: "ban", Source: store.HistorySourcePrefix + "x"}, false},
		{store.Punishment{Kind: "warn", ExpiresAt: now.Add(time.Hour)}, false},
	}
	for _, c := range cases {
		if got := liftable(&c.p, now); got != c.want {
			t.Errorf("%+v：%v，应为 %v", c.p, got, c.want)
		}
	}
}

// /处罚 并进了 /管理 处罚：右键用户一条、消息一条，再加 /查记录、/解封。
func TestCommands(t *testing.T) {
	cmds := New().Commands()
	if len(cmds) != 4 || cmds[0].Type != discordgo.UserApplicationCommand || cmds[1].Type != discordgo.MessageApplicationCommand || cmds[2].Name != cmdRecords || cmds[3].Name != cmdUnban {
		t.Fatalf("应为右键用户、右键消息、/查记录、/解封：%+v", cmds)
	}
}
