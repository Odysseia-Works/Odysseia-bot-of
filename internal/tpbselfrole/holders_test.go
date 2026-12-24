package tpbselfrole

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func TestImportHolders(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	csv := "\ufeff身份组ID,成员ID\n2000000000000000003,1000000000000000001\n2000000000000000003,1000000000000000002\n坏行,x\n2000000000000000004,1000000000000000001\n"
	n, err := ImportHolders(ctx, strings.NewReader(csv), "2000000000000000001", nil, st, now)
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	// 再跑一次不重复
	n, err = ImportHolders(ctx, strings.NewReader(csv), "2000000000000000001", nil, st, now)
	if err != nil || n != 0 {
		t.Fatalf("重复 n=%d err=%v", n, err)
	}
	// 只登记指定组
	n, _ = ImportHolders(ctx, strings.NewReader("2000000000000000002,1000000000000000009\n"), "2000000000000000001", map[string]bool{"2000000000000000003": true}, st, now)
	if n != 0 {
		t.Fatalf("过滤 n=%d", n)
	}
}
