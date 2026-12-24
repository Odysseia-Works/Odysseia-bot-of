package punish

import "testing"

func TestRCState(t *testing.T) {
	s := rcState{User: "100000000000000001", Kind: "ban", Page: 2}
	op, got, ok := parseRC(s.id("next"))
	if !ok || op != "next" || got != s {
		t.Fatalf("%v %v %v", op, got, ok)
	}
	if op, got, ok = parseRC(rcState{}.id("go")); !ok || op != "go" || got != (rcState{}) {
		t.Fatalf("空状态：%v %v %v", op, got, ok)
	}
	if len(s.id("prev")) > 100 {
		t.Error("custom_id 超过 100 字")
	}
	for _, bad := range []string{"rc:x", "pn:a:b:c:1", "rc:next:u:k:-1", "rc:next:u:k:x"} {
		if _, _, ok := parseRC(bad); ok {
			t.Errorf("%q 不该能解析", bad)
		}
	}
}
