package roles

import (
	"slices"
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func TestBundleOnRemove(t *testing.T) {
	rules := map[string]config.RoleApply{
		"proposal": {Bundle: []string{"supervisor", "secretary"}}, // 提案执行监理 → 提案议事督导、秘书组
		"contest":  {Bundle: []string{"secretary"}},               // 赛事委员会 → 秘书组
	}
	// 只有提案岗位：两个配套组都摘
	got := bundleOnRemove(rules, "proposal", []string{"proposal", "supervisor", "secretary"}, nil)
	if !slices.Equal(got, []string{"supervisor", "secretary"}) {
		t.Fatalf("got %v", got)
	}
	// 还兼着赛事委员会：秘书组留着
	got = bundleOnRemove(rules, "proposal", []string{"proposal", "supervisor", "secretary", "contest"}, nil)
	if !slices.Equal(got, []string{"supervisor"}) {
		t.Fatalf("got %v", got)
	}
	// 秘书组是另一条现任发放记录带的：留着
	got = bundleOnRemove(rules, "proposal", []string{"proposal", "supervisor", "secretary"},
		[]store.RoleGrant{{RoleID: "proposal", Bundle: []string{"supervisor", "secretary"}}, {RoleID: "x", Bundle: []string{"secretary"}}})
	if !slices.Equal(got, []string{"supervisor"}) {
		t.Fatalf("got %v", got)
	}
	// 本人没有的配套组不动；不是岗位主组的什么也不摘
	if got = bundleOnRemove(rules, "proposal", []string{"proposal"}, nil); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	if got = bundleOnRemove(rules, "supervisor", []string{"proposal", "supervisor"}, nil); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestBundleOwners(t *testing.T) {
	rules := map[string]config.RoleApply{
		"proposal": {Bundle: []string{"supervisor", "secretary"}},
		"contest":  {Bundle: []string{"secretary"}},
	}
	if got := bundleOwners(rules, "supervisor", []string{"proposal", "secretary"}); !slices.Equal(got, []string{"proposal"}) {
		t.Fatalf("got %v", got)
	}
	if got := bundleOwners(rules, "secretary", []string{"proposal", "contest"}); !slices.Equal(got, []string{"contest", "proposal"}) {
		t.Fatalf("got %v", got)
	}
	if got := bundleOwners(rules, "supervisor", []string{"secretary"}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}
