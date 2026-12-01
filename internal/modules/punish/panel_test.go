package punish

import (
	"math"
	"slices"
	"strconv"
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

// 面板种类按能力过滤：只列有能力的；帖内禁言两项只在帖子里出现，都看 thread_mute。
func TestAvailableKinds(t *testing.T) {
	can := func(acts ...string) func(string) bool {
		return func(a string) bool { return slices.Contains(acts, a) }
	}
	cases := []struct {
		name     string
		acts     []string
		inThread bool
		want     []string
	}{
		{"什么都没有", nil, true, nil},
		{"风纪", []string{"warn", "timeout", "history"}, false, []string{"timeout", "warn"}}, // 查记录在 /查记录
		{"四字", []string{"fourword_punish", "fourword_restore"}, false, []string{"fourword_punish", "fourword_restore"}},
		{"aff", []string{"aff_punish", "aff_backfill", "history"}, false, []string{"aff_punish", "aff_backfill"}},
		{"只有恢复", []string{"fourword_restore"}, false, []string{"fourword_restore"}},
		{"帖内禁言不在帖子里", []string{"thread_mute", "kick"}, false, []string{"kick"}},
		{"帖内禁言在帖子里", []string{"thread_mute", "kick"}, true, []string{"kick", "thread_mute", "thread_unmute"}},
		{"撤销不是种类", []string{"revoke"}, true, nil},
		{"全都有", []string{"timeout", "warn", "untimeout", "kick", "ban_request", "ban", "unban", "history", "revoke",
			"aff_punish", "aff_backfill", "fourword_punish", "fourword_restore", "thread_mute"}, true, panelKinds},
	}
	for _, c := range cases {
		got := availableKinds(can(c.acts...), c.inThread)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s：得到 %v，应为 %v", c.name, got, c.want)
		}
	}
	if len(panelKinds) > 25 {
		t.Fatalf("下拉最多 25 项，现在 %d", len(panelKinds))
	}
	for _, k := range panelKinds {
		if !config.KnownAction(kindAction(k)) {
			t.Errorf("种类 %s 对应的动作 %s 不在动作表里", k, kindAction(k))
		}
		if _, ok := core.HandlerFor(kindAction(k)); !ok {
			t.Errorf("种类 %s 对应的动作 %s 没注册", k, kindAction(k))
		}
		if kindLabel(k) == "" || panelKindHint[k] == "" {
			t.Errorf("种类 %s 缺名字或说明", k)
		}
	}
	if kindLabel(kindHistory) != "查记录" || kindLabel(kindThreadUnmute) != "解除帖内禁言" || kindLabel("fourword_punish") != "四字处罚" {
		t.Error("种类名字不对")
	}
	if !needsDuration(kindThreadMute) || needsDuration(kindThreadUnmute) || needsDuration("fourword_punish") {
		t.Error("哪些种类要选时长不对")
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

// 查记录：只给没撤销的记录配按钮，最多 10 个，每行 5 个。
func TestRevokeButtons(t *testing.T) {
	now := time.Now()
	var list []*store.Punishment
	for id := int64(20); id >= 1; id-- {
		p := &store.Punishment{ID: id, Kind: "warn"}
		if id%3 == 0 {
			p.RevokedAt = now
		}
		list = append(list, p)
	}
	ids := revocableIDs(list, maxRevokeButtons)
	want := []int64{20, 19, 17, 16, 14, 13, 11, 10, 8, 7}
	if !slices.Equal(ids, want) {
		t.Fatalf("可撤销的记录 %v，应为 %v", ids, want)
	}
	rows := revokeRows(ids)
	if len(rows) != 2 {
		t.Fatalf("应为 2 行，实际 %d", len(rows))
	}
	for _, r := range rows {
		btns := r.(discordgo.ActionsRow).Components
		if len(btns) != 5 {
			t.Fatalf("每行 5 个按钮，实际 %d", len(btns))
		}
		for _, b := range btns {
			btn := b.(discordgo.Button)
			op, pid, ok := parseRevokeID(btn.CustomID)
			if !ok || op != "b" || !strings.HasSuffix(btn.Label, " "+strconv.FormatInt(pid, 10)) {
				t.Fatalf("按钮不对：%+v", btn)
			}
		}
	}
	if len(revokeRows(revocableIDs(list[:3], maxRevokeButtons))) != 1 || revokeRows(nil) != nil {
		t.Fatal("少于 5 条应为 1 行，没有就不加行")
	}
}

// /处罚 并进了 /管理 处罚：右键用户一条、消息一条，再加 /查记录。
func TestCommands(t *testing.T) {
	cmds := New().Commands()
	if len(cmds) != 3 || cmds[0].Type != discordgo.UserApplicationCommand || cmds[1].Type != discordgo.MessageApplicationCommand || cmds[2].Name != cmdRecords {
		t.Fatalf("应为右键用户、右键消息、/查记录：%+v", cmds)
	}
}
