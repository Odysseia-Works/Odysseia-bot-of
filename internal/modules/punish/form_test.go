package punish

import (
	"testing"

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
	for _, op := range []string{"b", "m"} {
		gotOp, pid, ok := parseReasonID(reasonID(op, 1532))
		if !ok || gotOp != op || pid != 1532 {
			t.Fatal("改理由 custom_id 解析不回来")
		}
	}
	for _, bad := range []string{"pe:x:1", "pe:b:0", "pe:b:abc", "pr:b:1", "pe:b"} {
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
	sp := &panelSpec{reasons: func(_ *core.Runtime, _ policy.Subject, kind string) ([]string, bool) {
		if kind == "ban_request" {
			return []string{"商业化"}, true
		}
		return []string{"刷屏"}, false
	}}
	cases := []struct {
		kind           string
		d              formDraft
		reason, detail string
		wantErr        bool
	}{
		{"timeout", formDraft{Preset: "刷屏"}, "刷屏", "", false},
		{"timeout", formDraft{Preset: "刷屏", Reason: "在作品区连发"}, "刷屏；在作品区连发", "", false},
		{"timeout", formDraft{Reason: "自己写的"}, "自己写的", "", false},
		{"timeout", formDraft{}, "", "", true},                  // 七种处罚理由必填
		{fourword.KindPunish, formDraft{}, "", "", false},       // 四字可以不填
		{"ban_request", formDraft{Reason: "随便写"}, "", "", true}, // 限定理由必须选
		{"ban_request", formDraft{Preset: "商业化", Reason: "发了广告"}, "商业化", "发了广告", false},
	}
	for _, c := range cases {
		r, d, why := composeReason(nil, sp, policy.Subject{}, c.kind, c.d)
		if (why != "") != c.wantErr || r != c.reason || d != c.detail {
			t.Errorf("%s %+v → %q %q %q", c.kind, c.d, r, d, why)
		}
	}
}
