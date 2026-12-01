package punish

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const day = 24 * time.Hour

func TestMidActionsRegistered(t *testing.T) {
	for _, k := range MidActions() {
		if !config.KnownAction(k) {
			t.Errorf("%s 不在动作表里", k)
		}
		if _, ok := core.HandlerFor(k); !ok {
			t.Errorf("%s 没注册", k)
		}
		if innerKind(k) == "" || midKinds[innerKind(k)] != k {
			t.Errorf("%s 换不回 /处罚 的种类", k)
		}
	}
	if !slices.Equal(config.MidPunishActions, MidActions()) {
		t.Error("config.MidPunishActions 和 MidActions 不一致")
	}
}

// 中层上限。
func TestMidLimitProblem(t *testing.T) {
	m := store.MidTier{MaxTimeoutS: int64(28 * day / time.Second), MaxWarnS: int64(60 * day / time.Second)}
	cases := []struct {
		kind    string
		d, warn time.Duration
		want    string
	}{
		{"timeout", 28 * day, 60 * day, ""},
		{"timeout", 29 * day, 0, "中层最多能禁言 28 天"},
		{"timeout", day, 61 * day, "中层最多能警告 60 天"},
		{"warn", 60 * day, 0, ""},
		{"warn", 61 * day, 0, "警告时长超出上限"},
		{"untimeout", 0, 0, ""},
	}
	for _, c := range cases {
		got := midLimitProblem(c.kind, c.d, c.warn, m)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s %v %v：得到 %q，应含 %q", c.kind, c.d, c.warn, got, c.want)
		}
	}
}

// 中层面板：种类按能力表列（查记录总有），时长下拉不超过上限。
func TestMidView(t *testing.T) {
	m := store.MidTier{MaxTimeoutS: int64(3 * day / time.Second), MaxWarnS: int64(60 * day / time.Second)}
	all := func(string) bool { return true }
	v := midView(m, func(a string) bool { return a != kindRevoke })
	if !slices.Equal(v.kinds, []string{"timeout", "warn", "untimeout", "ban_request", KindAffPunish, KindAffBackfill, fourword.KindPunish, fourword.KindRestore}) || v.canRevoke || !v.canPeek {
		t.Fatalf("种类不对：%+v", v)
	}
	if !midView(m, all).canRevoke {
		t.Error("能力表给了撤销就能撤销")
	}
	if v := midView(m, func(a string) bool { return a == KindMidUntimeout }); !slices.Equal(v.kinds, []string{"untimeout"}) {
		t.Errorf("只有解除禁言：%v", v.kinds)
	}
	// 反商业化委员会：申请封禁、四字处罚照能力表的原动作
	if v := midView(m, func(a string) bool { return a == "ban_request" || a == fourword.KindPunish }); !slices.Equal(v.kinds, []string{"ban_request", fourword.KindPunish}) {
		t.Errorf("申请封禁、四字处罚：%v", v.kinds)
	}
	if v.maxDur["timeout"] != 3*day || v.maxDur["warn"] != 60*day || !strings.Contains(v.hint["timeout"], "3 天") {
		t.Errorf("上限不对：%+v", v)
	}
}

// 中层面板的 custom_id 用 mp: 前缀，能解析回来，和 /处罚 的互不认。
func TestMidPanelState(t *testing.T) {
	s := panelState{Target: "14392718041988506845", Msg: "", Kind: "untimeout", Dur: 99, Reason: 99}
	for _, op := range []string{"k", "d", "r", "go", "x", "m", "im", "u", "id"} {
		id := midSpec.id(s, op)
		if len(id) > 100 || !strings.HasPrefix(id, mpPrefix) {
			t.Fatalf("custom_id 不对：%s", id)
		}
		gotOp, got, ok := parseStateWith(mpPrefix, id)
		if !ok || gotOp != op || got != s {
			t.Fatalf("解析不回来：%s", id)
		}
		if _, _, ok := parseState(id); ok {
			t.Fatalf("/处罚 不该认中层面板的 %s", id)
		}
	}
	if punishSpec.id(s, "k") != s.id("k") {
		t.Fatal("/处罚 面板的 custom_id 变了")
	}
}

// 中层动作执行时换回 /处罚 的种类，带上中层标记；记录、公示据此写「中层」。
func TestMidInner(t *testing.T) {
	a := &core.Action{ID: "x", Kind: KindMidTimeout, Targets: []string{"1"}, Duration: day, Extra: map[string]string{"detail": "d"}}
	setAttachedWarn(a, 7*day) // setAttachedWarn 不看种类
	in := midAction{}.inner(a)
	if in.Kind != "timeout" || !byMid(in) || byMid(a) || in.Extra["detail"] != "d" || attachedWarn(in) != 7*day || in.ID != "x" {
		t.Fatalf("换回来不对：%+v", in)
	}
	lines := midAction{}.Describe(&core.Runtime{Cfg: &config.Config{}}, a)
	if !strings.Contains(lines[0], "中层") || !strings.Contains(strings.Join(lines, "\n"), "同时警告 7 天") {
		t.Fatalf("确认卡不对：%v", lines)
	}
	e := PublicEmbed(Announcement{Kind: "timeout", UserID: "1", ActorID: "2", Duration: day, ByMid: true})
	names := []string{}
	for _, f := range e.Fields {
		names = append(names, f.Name)
	}
	if !slices.Contains(names, "执行人（中层）") || slices.Contains(names, "管理员") {
		t.Fatalf("中层公示应写执行人（中层）：%v", names)
	}
}

func TestInMidList(t *testing.T) {
	m := store.MidTier{AllowedRoles: []string{"10", "11"}}
	if !inMidList(policy.Subject{RoleIDs: []string{"9", "11"}}, m) || inMidList(policy.Subject{RoleIDs: []string{"9"}}, m) || inMidList(policy.Subject{}, store.MidTier{}) {
		t.Fatal("名单判断不对")
	}
	cfg := &config.Config{}
	cfg.MidTier.AllowedRoles = []string{"10"}
	if m := MidFromConfig(cfg); m.MaxTimeout() != 28*day || m.Source != store.MidTierFromConfig || m.AllowedRoles[0] != "10" {
		t.Fatalf("配置初始值不对：%+v", m)
	}
}

// 反商业化委员会只有四字、aff：面板只列这几项，也不显示中层上限。
func TestMidViewAntiCommercialOnly(t *testing.T) {
	m := store.MidTier{MaxTimeoutS: 28 * 86400, MaxWarnS: 60 * 86400}
	pass := map[string]bool{KindAffPunish: true, KindAffBackfill: true, fourword.KindPunish: true, fourword.KindRestore: true}
	v := midView(m, func(a string) bool { return pass[a] })
	want := []string{KindAffPunish, KindAffBackfill, fourword.KindPunish, fourword.KindRestore}
	if !slices.Equal(v.kinds, want) {
		t.Fatalf("反商业化委员会的种类不对：%v", v.kinds)
	}
	if n := midSpec.note(v); n != "" {
		t.Fatalf("只有四字、aff 时不该显示中层上限：%q", n)
	}
	// 风纪委员（只有中层动作）看不到四字、aff
	v = midView(m, func(a string) bool { return slices.Contains(MidActions(), a) })
	if !slices.Equal(v.kinds, []string{"timeout", "warn", "untimeout"}) || midSpec.note(v) == "" {
		t.Fatalf("风纪委员的种类不对：%v", v.kinds)
	}
}
