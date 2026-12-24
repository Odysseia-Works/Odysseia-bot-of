package tpbimport

// 中层配置（TPB 的 /中层配置，原 /风纪配置）：punishment_settings 表里每个服务器的
// discipline_allowed_roles（JSON 数组）和 discipline_limits（{"maxMuteMs":…,"maxWarnMs":…}）。
// 导进本库 kv 表的 midtier:<服务器 ID>（和 /中层配置 用的是同一个键）。
// 可以重复执行：再导一次就是用 TPB 的值再写一遍；管理已经在 /中层配置 改过的服务器不覆盖。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// TPB 没设上限时的默认值（punishmentDatabase.js 的 DISCIPLINE_DEFAULT_MAX_MS）。
const tpbDisciplineDefault = 28 * 24 * time.Hour

// MidTierResult 是一次中层配置导入的统计。
type MidTierResult struct {
	Imported map[string]store.MidTier // 写入（或试运行时会写入）的服务器
	Kept     []string                 // /中层配置 改过、没有覆盖的服务器
}

func (r *MidTierResult) String() string {
	if len(r.Imported) == 0 && len(r.Kept) == 0 {
		return "TPB 里没有中层配置（discipline_*），没有导入。\n"
	}
	var b strings.Builder
	gids := make([]string, 0, len(r.Imported))
	for g := range r.Imported {
		gids = append(gids, g)
	}
	sort.Strings(gids)
	for _, g := range gids {
		m := r.Imported[g]
		fmt.Fprintf(&b, "中层配置：服务器 %s 导入可用身份组 %d 个（%s），禁言上限 %s，警告上限 %s。\n",
			g, len(m.AllowedRoles), strings.Join(m.AllowedRoles, "、"), config.HumanDuration(m.MaxTimeout()), config.HumanDuration(m.MaxWarn()))
	}
	for _, g := range r.Kept {
		fmt.Fprintf(&b, "中层配置：服务器 %s 已经在 /管理 中层配置 里改过，没有覆盖。\n", g)
	}
	return b.String()
}

// parseDiscipline 把 TPB 一个服务器的两项设置换成本库的格式。值为空表示 TPB 没设（用 TPB 的默认值）。
func parseDiscipline(rolesRaw, limitsRaw string) (store.MidTier, error) {
	m := store.MidTier{AllowedRoles: []string{}, MaxTimeoutS: int64(tpbDisciplineDefault / time.Second),
		MaxWarnS: int64(tpbDisciplineDefault / time.Second), Source: store.MidTierFromTPB}
	if rolesRaw != "" {
		var roles []string
		if err := json.Unmarshal([]byte(rolesRaw), &roles); err != nil {
			return m, fmt.Errorf("discipline_allowed_roles 读不懂：%w", err)
		}
		seen := map[string]bool{}
		for _, r := range roles {
			if r != "" && !seen[r] {
				seen[r] = true
				m.AllowedRoles = append(m.AllowedRoles, r)
			}
		}
		sort.Strings(m.AllowedRoles)
	}
	if limitsRaw != "" {
		var lim struct {
			MaxMuteMs *int64 `json:"maxMuteMs"`
			MaxWarnMs *int64 `json:"maxWarnMs"`
		}
		if err := json.Unmarshal([]byte(limitsRaw), &lim); err != nil {
			return m, fmt.Errorf("discipline_limits 读不懂：%w", err)
		}
		if lim.MaxMuteMs != nil && *lim.MaxMuteMs > 0 {
			m.MaxTimeoutS = *lim.MaxMuteMs / 1000
		}
		if lim.MaxWarnMs != nil && *lim.MaxWarnMs > 0 {
			m.MaxWarnS = *lim.MaxWarnMs / 1000
		}
	}
	if m.MaxTimeoutS > int64(config.MaxMidTimeout/time.Second) {
		m.MaxTimeoutS = int64(config.MaxMidTimeout / time.Second) // 中层禁言上限最多 365 天
	}
	return m, nil
}

// ImportMidTier 从 TPB 的 punishment.sqlite 导入中层配置到 db（本库，要已经建好 kv 表）。
func ImportMidTier(ctx context.Context, db *sql.DB, tpbPath string, dryRun bool) (*MidTierResult, error) {
	src, err := sql.Open("sqlite", "file:"+tpbPath+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	defer src.Close()
	rows, err := src.QueryContext(ctx, `SELECT guild_id, key, value FROM punishment_settings WHERE key IN ('discipline_allowed_roles','discipline_limits')`)
	if err != nil {
		return nil, fmt.Errorf("读 TPB 的 punishment_settings 失败：%w", err)
	}
	raw := map[string]map[string]string{}
	for rows.Next() {
		var g, k, v string
		if err := rows.Scan(&g, &k, &v); err != nil {
			rows.Close()
			return nil, err
		}
		if raw[g] == nil {
			raw[g] = map[string]string{}
		}
		raw[g][k] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	res := &MidTierResult{Imported: map[string]store.MidTier{}}
	for g, kv := range raw {
		m, err := parseDiscipline(kv["discipline_allowed_roles"], kv["discipline_limits"])
		if err != nil {
			return nil, fmt.Errorf("服务器 %s：%w", g, err)
		}
		var cur string
		err = db.QueryRowContext(ctx, `SELECT v FROM kv WHERE k=?`, store.MidTierKey(g)).Scan(&cur)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if old, _ := store.DecodeMidTier(cur); old != nil && old.Source == store.MidTierEdited {
			res.Kept = append(res.Kept, g)
			continue
		}
		res.Imported[g] = m
		if dryRun {
			continue
		}
		m.UpdatedAt = time.Now().Unix()
		if _, err := db.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
			store.MidTierKey(g), store.EncodeMidTier(m)); err != nil {
			return nil, err
		}
	}
	sort.Strings(res.Kept)
	return res, nil
}
