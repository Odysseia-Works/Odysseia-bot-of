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

// 统一面板：管理组照普通动作，有禁言、警告、封禁；中层（只有 mid_*、在名单里）只有禁言、警告，
// 提交时换成 mid_*，时长按中层上限（能力表更短的取更短）；不在名单里的中层没有；解除、aff、四字都不在面板种类里。
func TestBuildView(t *testing.T) {
	m := store.MidTier{MaxTimeoutS: int64(28 * day / time.Second), MaxWarnS: int64(60 * day / time.Second)}
	grants := func(rules map[string]time.Duration) func(string) (bool, time.Duration) {
		return func(a string) (bool, time.Duration) { d, ok := rules[a]; return ok, d }
	}
	yes := func() bool { return true }
	no := func() bool { return false }
	mid := func() store.MidTier { return m }

	// 管理组：普通动作，中层动作也有但不走中层
	v := buildView(grants(map[string]time.Duration{"timeout": 28 * day, "warn": 60 * day, "untimeout": 0, "ban": 0, "unban": 0, "kick": 0,
		KindMidTimeout: 0, KindMidWarn: 0, KindMidUntimeout: 0, KindAffPunish: 0}), yes, mid)
	if !slices.Equal(v.kinds, []string{"timeout", "warn", "kick", "ban"}) || len(v.mid) != 0 || midNote(v) != "" {
		t.Fatalf("管理组：%+v", v)
	}

	// 风纪委员、反商：只有 mid_*，在名单里
	v = buildView(grants(map[string]time.Duration{KindMidTimeout: 0, KindMidWarn: 0, KindMidUntimeout: 0, "history": 0, KindAffPunish: 0}), yes, mid)
	if !slices.Equal(v.kinds, []string{"timeout", "warn"}) || !v.mid["timeout"] || !v.mid["warn"] {
		t.Fatalf("中层：%+v", v)
	}
	if v.maxDur["timeout"] != 28*day || v.maxDur["warn"] != 60*day || !strings.Contains(midNote(v), "警告最长 60 天") {
		t.Fatalf("中层上限：%+v %q", v.maxDur, midNote(v))
	}
	// 不在中层可用名单里：没有处罚种类
	if v = buildView(grants(map[string]time.Duration{KindMidTimeout: 0, KindAffPunish: 0}), no, mid); len(v.kinds) != 0 {
		t.Fatalf("不在名单：%v", v.kinds)
	}
	// 答疑协管：能力表 mid_timeout 最长 1 天，没有 mid_warn
	v = buildView(grants(map[string]time.Duration{KindMidTimeout: day, KindMidUntimeout: 0}), yes, mid)
	if !slices.Equal(v.kinds, []string{"timeout"}) || v.maxDur["timeout"] != day || !strings.Contains(v.hint["timeout"], "1 天") {
		t.Fatalf("答疑协管：%+v", v)
	}
}

// 违规类型：按 roles 过滤；aff、四字还要有能力，四字还要配置了 four_word。
func TestVisiblePresets(t *testing.T) {
	cfg := &config.Config{}
	cfg.Punish.Presets = []config.PunishPreset{
		{Name: "寻求付费服务", Mute: config.Duration(2 * day), Warn: config.Duration(14 * day), Roles: []string{"反商", "管理"}},
		{Name: "aff", Type: config.PresetAff},
		{Name: "四字", Type: config.PresetFourWord},
		{Name: "大家都有", Warn: config.Duration(day)},
	}
	names := func(ps []config.PunishPreset) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.Name)
		}
		return out
	}
	can := func(acts ...string) func(string) bool { return func(a string) bool { return slices.Contains(acts, a) } }
	if got := names(visiblePresets(cfg, policy.Subject{RoleIDs: []string{"反商"}}, can(KindAffPunish, fourword.KindPunish), true)); !slices.Equal(got, []string{"寻求付费服务", "aff", "四字", "大家都有"}) {
		t.Fatalf("反商：%v", got)
	}
	if got := names(visiblePresets(cfg, policy.Subject{RoleIDs: []string{"风纪"}}, can(), true)); !slices.Equal(got, []string{"大家都有"}) {
		t.Fatalf("风纪：%v", got)
	}
	if got := names(visiblePresets(cfg, policy.Subject{RoleIDs: []string{"管理"}}, can(KindAffPunish, fourword.KindPunish), false)); !slices.Equal(got, []string{"寻求付费服务", "aff", "大家都有"}) {
		t.Fatalf("没配 four_word：%v", got)
	}
}

// 旧的中层面板 custom_id（mp:）换成 pn: 后能被处罚面板认出来。
func TestMidPanelLegacyIDs(t *testing.T) {
	s := panelState{Target: "14392718041988506845", Kind: "untimeout", Dur: 99, Reason: 99}
	old := s.idWith(mpPrefix, "go")
	op, got, ok := parseStateWith(pnPrefix, pnPrefix+strings.TrimPrefix(old, mpPrefix))
	if !ok || op != "go" || got != s {
		t.Fatalf("旧 custom_id 换不回来：%s", old)
	}
	if midEntrySpec.prefix != pnPrefix || midEntrySpec == punishSpec {
		t.Fatal("/中层 处罚应打开同一个面板（同一个前缀）")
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
