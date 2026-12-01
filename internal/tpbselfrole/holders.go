package tpbselfrole

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// ImportHolders 把切换当天 Discord 上实际持有某些身份组的人登记成现任（source=holders），
// 任期从 now 算。用于别的 bot 发出去、TPB 里没有记录的现任，让他们也进入留任问询和轮换。
// CSV 每行：身份组ID,成员ID（第一行是表头可以有；不是数字的行跳过）。roles 不空时只登记这些组。
// 已经有现任记录的（比如 TPB 导入的）不重复写。返回新登记的条数。
func ImportHolders(ctx context.Context, r io.Reader, guildID string, roles map[string]bool, st *store.Store, now time.Time) (int, error) {
	if err := st.EnsureSelfRoleTables(); err != nil {
		return 0, err
	}
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	n := 0
	for line := 1; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return n, fmt.Errorf("第 %d 行：%w", line, err)
		}
		if len(rec) < 2 {
			continue
		}
		rid, uid := strings.TrimSpace(strings.TrimPrefix(rec[0], "\ufeff")), strings.TrimSpace(rec[1])
		if !isID(rid) || !isID(uid) || (len(roles) > 0 && !roles[rid]) {
			continue
		}
		ok, err := st.AddGrantIfAbsent(ctx, store.RoleGrant{GuildID: guildID, UserID: uid, RoleID: rid, GrantedAt: now, Source: "holders"})
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	return n, nil
}

func isID(s string) bool {
	if len(s) < 15 || len(s) > 20 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
