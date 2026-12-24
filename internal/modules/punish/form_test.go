package punish

import (
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func TestFormIDs(t *testing.T) {
	for _, c := range []struct{ prefix, target, msg, old string }{
		{pnPrefix, "10000000000000000025", "", ""},
		{mpPrefix, "10000000000000000025", "1000000000000000001", "a1b2c3d4e5f6"},
	} {
		id := formID(c.prefix, c.target, c.msg, c.old)
		if len(id) > 100 {
			t.Fatalf("太长：%s", id)
		}
		op, target, msg, old, ok := parseFormID(c.prefix, id)
		if !ok || op != "F" || target != c.target || msg != c.msg || old != c.old {
			t.Fatalf("解析不回来：%s", id)
		}
		op, target, msg, _, ok = parseFormID(c.prefix, redoID(c.prefix, c.target, c.msg))
		if !ok || op != "R" || target != c.target || msg != c.msg {
			t.Fatal("重新填写解析不回来")
		}
		// 旧的面板状态 custom_id 不能被当成表单
		if _, _, _, _, ok := parseFormID(c.prefix, c.prefix+"go:1:-:-:-1:-1"); ok {
			t.Fatal("不该认旧面板")
		}
	}
	if _, _, _, _, ok := parseFormID(pnPrefix, formID(mpPrefix, "1", "", "")); ok {
		t.Fatal("/处罚 不该认中层的表单")
	}
}

func TestReasonIDs(t *testing.T) {
	for _, op := range []string{"b", "m", "d", "dm"} {
		gotOp, pid, ok := parseReasonID(reasonID(op, 1532))
		if !ok || gotOp != op || pid != 1532 {
			t.Fatal("改理由 custom_id 解析不回来")
		}
	}
	for _, bad := range []string{"pe:x:1", "pe:b:0", "pe:b:abc", "pe:dx:1", "pe:d:0", "pr:b:1", "pe:b"} {
		if _, _, ok := parseReasonID(bad); ok {
			t.Errorf("不该认 %s", bad)
		}
	}
}

func TestHigherRank(t *testing.T) {
	cases := []struct {
		a, b int
		want bool
	}{{0, 1, true}, {1, 0, false}, {1, 1, false}, {0, -1, true}, {-1, 0, false}, {-1, -1, false}}
	for _, c := range cases {
		if higherRank(c.a, c.b) != c.want {
			t.Errorf("higherRank(%d,%d) 应为 %v", c.a, c.b, c.want)
		}
	}
}

func TestComposeReason(t *testing.T) {
	restrict := func(kind string) ([]string, bool) {
		if kind == "ban_request" {
			return []string{"商业化"}, true
		}
		return []string{"刷屏"}, false
	}
	cases := []struct {
		kind    string
		d       formDraft
		reason  string
		wantErr bool
	}{
		{"timeout", formDraft{Reason: "自己写的"}, "自己写的", false},
		{"timeout", formDraft{Reason: "  前后空白  "}, "前后空白", false},
		{"timeout", formDraft{Preset: "刷屏"}, "", true},          // 理由只看手填的（违规项名称由 applyPreset 先填进去）
		{"timeout", formDraft{}, "", true},                      // 七种处罚理由必填
		{fourword.KindPunish, formDraft{}, "", false},           // 四字可以不填
		{KindAffPunish, formDraft{}, "", false},                 // aff 不填用默认
		{"ban_request", formDraft{Reason: "随便写"}, "", true},     // 能力表限定了理由
		{"ban_request", formDraft{Reason: "商业化"}, "商业化", false}, // 限定理由手填也行
	}
	for _, c := range cases {
		r, why := composeReason(restrict, c.kind, c.d)
		if (why != "") != c.wantErr || r != c.reason {
			t.Errorf("%s %+v → %q %q", c.kind, c.d, r, why)
		}
	}
}

func TestApplyPreset(t *testing.T) {
	ps := []config.PunishPreset{
		{Name: "寻求付费服务", Mute: config.Duration(2 * day), Warn: config.Duration(14 * day)},
		{Name: "只警告", Warn: config.Duration(7 * day)},
		{Name: "aff", Type: config.PresetAff},
		{Name: "四字", Type: config.PresetFourWord},
	}
	cases := []struct {
		in, want formDraft
		wantErr  bool
	}{
		// 违规类型空白：原样，全手填
		{formDraft{Kind: "timeout", Dur: "1h"}, formDraft{Kind: "timeout", Dur: "1h"}, false},
		// 只选违规类型：处罚种类按违规类型（有禁言＝禁言+警告期），时长、警告期、理由都补上
		{formDraft{Preset: "寻求付费服务"}, formDraft{Kind: "timeout", Preset: "寻求付费服务", Dur: "2d", Warn: "14d", Reason: "寻求付费服务"}, false},
		// 填了的以填的为准
		{formDraft{Preset: "寻求付费服务", Dur: "1d", Reason: "私信拉人买号"}, formDraft{Kind: "timeout", Preset: "寻求付费服务", Dur: "1d", Warn: "14d", Reason: "私信拉人买号"}, false},
		// 选了单纯警告期：警告期用违规类型的
		{formDraft{Kind: "warn", Preset: "寻求付费服务"}, formDraft{Kind: "warn", Preset: "寻求付费服务", Warn: "14d", Reason: "寻求付费服务"}, false},
		{formDraft{Preset: "只警告"}, formDraft{Kind: "warn", Preset: "只警告", Warn: "7d", Reason: "只警告"}, false},
		// 封禁只补理由
		{formDraft{Kind: "ban", Preset: "只警告"}, formDraft{Kind: "ban", Preset: "只警告", Reason: "只警告"}, false},
		// aff 什么都不补（理由留空，执行时用 aff 的默认理由）；四字只补理由
		{formDraft{Preset: "aff", Dur: "1h"}, formDraft{Preset: "aff", Dur: "1h"}, false},
		{formDraft{Preset: "四字"}, formDraft{Preset: "四字", Reason: "四字"}, false},
		// 看不到的、旧卡上的常用理由
		{formDraft{Preset: "刷屏"}, formDraft{Preset: "刷屏"}, true},
	}
	for _, c := range cases {
		got, _, why := applyPreset(c.in, ps)
		if (why != "") != c.wantErr || got != c.want {
			t.Errorf("%+v → %+v %q，应为 %+v", c.in, got, why, c.want)
		}
	}
	for d, want := range map[time.Duration]string{2 * day: "2d", 36 * time.Hour: "1d12h", 90 * time.Minute: "1h30m", 0: ""} {
		if got := shortDur(d); got != want {
			t.Errorf("shortDur(%v) = %q，应为 %q", d, got, want)
		}
		if want != "" {
			if back, err := config.ParseDuration(want); err != nil || back != d {
				t.Errorf("%q 读不回来", want)
			}
		}
	}
}

// 表单最多 5 项（Discord 上限），违规类型下拉最多 25 项。
func TestFormModalFits(t *testing.T) {
	var ps []config.PunishPreset
	for n := 0; n < 25; n++ {
		ps = append(ps, config.PunishPreset{Name: strings.Repeat("违", 100), Warn: config.Duration(day)})
	}
	v := panelView{kinds: []string{"timeout", "warn", "ban"}, maxDur: map[string]time.Duration{}, presets: ps}
	data := formModal(v, formID(pnPrefix, "1", "", ""), "处罚 某人", formDraft{})
	if len(data.Components) != 5 {
		t.Fatalf("管理组应正好 5 项，得到 %d", len(data.Components))
	}
	// 没有违规类型：处罚种类、禁言时长、警告期、理由
	v.presets = nil
	if data := formModal(v, "x", "t", formDraft{}); len(data.Components) != 4 {
		t.Fatalf("没有违规类型应 4 项，得到 %d", len(data.Components))
	}
	// 答疑协管：只有禁言 → 处罚种类、禁言时长、理由
	if data := formModal(panelView{kinds: []string{"timeout"}}, "x", "t", formDraft{}); len(data.Components) != 3 {
		t.Fatalf("只有禁言应 3 项，得到 %d", len(data.Components))
	}
}

// 表单组装：处罚种类、时长、警告期、封禁几种、aff、四字。
func TestBuildFormAction(t *testing.T) {
	rt := &core.Runtime{Cfg: &config.Config{}, Policy: policy.New(&config.Config{})}
	admin := panelView{kinds: []string{"timeout", "warn", "ban"}, mid: map[string]bool{}}
	kicker := panelView{kinds: []string{"timeout", "warn", "kick", "ban"}, mid: map[string]bool{}}
	mid := panelView{kinds: []string{"timeout", "warn"}, mid: map[string]bool{"timeout": true, "warn": true}}
	only := panelView{kinds: []string{"timeout"}, mid: map[string]bool{"timeout": true}}
	type want struct {
		kind  string
		dur   time.Duration
		warn  time.Duration
		del   string
		quiet bool
		err   bool
	}
	cases := []struct {
		name string
		v    panelView
		d    formDraft
		p    config.PunishPreset
		w    want
	}{
		{"禁言+警告期", admin, formDraft{Kind: "timeout", Dur: "2d", Warn: "14d", Reason: "r"}, config.PunishPreset{}, want{kind: "timeout", dur: 2 * day, warn: 14 * day}},
		{"只禁言", admin, formDraft{Kind: "timeout", Dur: "1h", Reason: "r"}, config.PunishPreset{}, want{kind: "timeout", dur: time.Hour}},
		{"禁言没填时长", admin, formDraft{Kind: "timeout", Reason: "r"}, config.PunishPreset{}, want{err: true}},
		{"单纯警告期", admin, formDraft{Kind: "warn", Warn: "7d", Reason: "r"}, config.PunishPreset{}, want{kind: "warn", dur: 7 * day}},
		{"单纯警告期填在上面一格", admin, formDraft{Kind: "warn", Dur: "7d", Reason: "r"}, config.PunishPreset{}, want{kind: "warn", dur: 7 * day}},
		{"没理由", admin, formDraft{Kind: "warn", Warn: "7d"}, config.PunishPreset{}, want{err: true}},
		{"封禁", admin, formDraft{Kind: "ban", Reason: "r"}, config.PunishPreset{}, want{kind: "ban", del: "0"}},
		{"封禁不公示", admin, formDraft{Kind: kindBanQuiet, Reason: "r"}, config.PunishPreset{}, want{kind: "ban", del: "0", quiet: true}},
		{"封禁删 7 天", admin, formDraft{Kind: kindBanDel7, Reason: "r"}, config.PunishPreset{}, want{kind: "ban", del: "7"}},
		{"踢出", kicker, formDraft{Kind: "kick", Reason: "r"}, config.PunishPreset{}, want{kind: "kick"}},
		{"踢出并删 1 天", kicker, formDraft{Kind: kindKickDel1, Reason: "r"}, config.PunishPreset{}, want{kind: "kick", del: "1"}},
		{"踢出并删 7 天", kicker, formDraft{Kind: kindKickDel7, Reason: "r"}, config.PunishPreset{}, want{kind: "kick", del: "7"}},
		{"踢出没理由", kicker, formDraft{Kind: kindKickDel1}, config.PunishPreset{}, want{err: true}},
		{"没给 kick 不能踢出", admin, formDraft{Kind: "kick", Reason: "r"}, config.PunishPreset{}, want{err: true}},
		{"中层不能踢出", mid, formDraft{Kind: kindKickDel1, Reason: "r"}, config.PunishPreset{}, want{err: true}},
		{"中层不能封禁", mid, formDraft{Kind: "ban", Reason: "r"}, config.PunishPreset{}, want{err: true}},
		{"没选种类", admin, formDraft{Reason: "r"}, config.PunishPreset{}, want{err: true}},
		{"只有一种就用它", only, formDraft{Dur: "1h", Reason: "r"}, config.PunishPreset{}, want{kind: "timeout", dur: time.Hour}},
		{"没警告权限填了警告期", only, formDraft{Kind: "timeout", Dur: "1h", Warn: "1d", Reason: "r"}, config.PunishPreset{}, want{err: true}},
		{"aff", mid, formDraft{Preset: "aff"}, config.PunishPreset{Name: "aff", Type: config.PresetAff}, want{kind: KindAffPunish}},
		{"四字", mid, formDraft{Preset: "四字", Reason: "四字"}, config.PunishPreset{Name: "四字", Type: config.PresetFourWord}, want{kind: fourword.KindPunish}},
	}
	for _, c := range cases {
		a, why := buildFormAction(rt, policy.Subject{}, c.v, c.d, c.p, "1")
		if c.w.err {
			if why == "" {
				t.Errorf("%s：应报错", c.name)
			}
			continue
		}
		if why != "" || a == nil {
			t.Errorf("%s：%q", c.name, why)
			continue
		}
		if a.Kind != c.w.kind || a.Duration != c.w.dur || attachedWarn(a) != c.w.warn || a.Extra["delete_days"] != c.w.del || (a.Extra[ExtraQuiet] == "1") != c.w.quiet {
			t.Errorf("%s：得到 %+v", c.name, a)
		}
	}
}
