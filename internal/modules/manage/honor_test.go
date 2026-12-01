package manage

import (
	"slices"
	"testing"
)

func TestChangeHonor(t *testing.T) {
	cur := []string{"1", "2"}
	next, ok, _ := changeHonor(cur, honorAdd, "3")
	if !ok || !slices.Equal(next, []string{"1", "2", "3"}) || len(cur) != 2 {
		t.Fatalf("加入：%v", next)
	}
	if _, ok, _ := changeHonor(cur, honorAdd, "1"); ok {
		t.Fatal("重复加入不算改动")
	}
	next, ok, _ = changeHonor(cur, honorRemove, "1")
	if !ok || !slices.Equal(next, []string{"2"}) || !slices.Equal(cur, []string{"1", "2"}) {
		t.Fatalf("移出：%v cur=%v", next, cur)
	}
	if _, ok, _ := changeHonor(cur, honorRemove, "9"); ok {
		t.Fatal("不在名单里不算改动")
	}
}
