package punish

import (
	"slices"
	"testing"
)

func TestParseIDList(t *testing.T) {
	in := "100000000000000001, <@100000000000000002>\n100000000000000001 12345 abc 32345678901234567890"
	got := ParseIDList(in)
	want := []string{"100000000000000001", "100000000000000002", "32345678901234567890"}
	if !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	if len(ParseIDList("没有")) != 0 {
		t.Fatal("没有 ID 应为空")
	}
}
