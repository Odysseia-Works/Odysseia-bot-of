package invite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// ImportReport 是一次从 TPB 导入的结果。
type ImportReport struct {
	Blacklist, Cooldowns, Requests int // 新写入的条数
	EntrySet                       bool
	Disabled                       []string // 在 TPB 里是关着的分服（导入后同样关着）
	Settings                       []string // TPB 的设置，给人和 config.yaml 对照
	Skipped                        []string
}

func (r ImportReport) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "黑名单 %d 条\n还没到期的冷却 %d 条\n还没结果的邀请码（active/suspect）%d 条\n", r.Blacklist, r.Cooldowns, r.Requests)
	if r.EntrySet {
		b.WriteString("入口消息位置：已写入（/管理 受控邀请 刷新入口 会改这条消息）\n")
	} else {
		b.WriteString("入口消息位置：没写（TPB 没有，或本库已经有了）\n")
	}
	for _, d := range r.Disabled {
		b.WriteString("TPB 里关着的分服（导入后也关着）：" + d + "\n")
	}
	for _, s := range r.Settings {
		b.WriteString("TPB 设置：" + s + "\n")
	}
	for _, s := range r.Skipped {
		b.WriteString("跳过：" + s + "\n")
	}
	return b.String()
}

// parseISO 读 TPB 存的 ISO 时间（如 2026-03-04T10:51:13.614Z），读不出返回 0。
func parseISO(s sql.NullString) int64 {
	if !s.Valid || s.String == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, s.String)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// ImportTPB 把 TPB 的 controlledInvite.sqlite 里还在用的数据导进本 bot 的数据库（可以重复跑，不会重复写）：
//
//	黑名单       ci_blacklist 全部（已经有的条目不覆盖）
//	冷却         ci_cooldowns 里还没到期的（取较晚的那个）
//	邀请码记录   ci_invite_requests 里 active 且没过期的、以及 suspect 的（巡检要接着确认）
//	入口消息     ci_configs 的 entry_channel_id/entry_message_id（本库还没有时）
//	开关         ci_configs.enabled=0 的分服在本库也关上（本库还没设过时）
//
// 不导：已经结束的邀请码记录（约 19 万条，留在 TPB 文件里备查）、预占位表、运行时调优参数。
// 绑定、频道、有效期、冷却时长、处罚策略、资格身份组写在 config.yaml 里，这里只打印出来对照。
func ImportTPB(ctx context.Context, tpbFile string, st *store.Store, now time.Time) (ImportReport, error) {
	var rep ImportReport
	if _, err := os.Stat(tpbFile); err != nil {
		return rep, err
	}
	src, err := sql.Open("sqlite", "file:"+tpbFile+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return rep, err
	}
	defer src.Close()
	if err := EnsureTables(st.DB()); err != nil {
		return rep, err
	}
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()
	n := func(res sql.Result, err error) (int, error) {
		if err != nil {
			return 0, err
		}
		k, _ := res.RowsAffected()
		return int(k), nil
	}

	// 设置（只读出来对照，以及入口消息、开关）
	rows, err := src.QueryContext(ctx, `SELECT main_guild_id, sub_guild_id, IFNULL(sub_invite_channel_id,''), IFNULL(entry_channel_id,''), IFNULL(entry_message_id,''),
IFNULL(log_channel_id,''), invite_max_age_seconds, cooldown_seconds, ban_on_unknown_join, blacklist_owner_on_misuse, enabled FROM ci_configs`)
	if err != nil {
		return rep, fmt.Errorf("读 ci_configs：%w", err)
	}
	type cfgRow struct {
		main, sub, inviteCh, entryCh, entryMsg, logCh string
		maxAge, cooldown, ban, black, enabled         int64
	}
	var cfgs []cfgRow
	for rows.Next() {
		var c cfgRow
		if err := rows.Scan(&c.main, &c.sub, &c.inviteCh, &c.entryCh, &c.entryMsg, &c.logCh, &c.maxAge, &c.cooldown, &c.ban, &c.black, &c.enabled); err != nil {
			rows.Close()
			return rep, err
		}
		cfgs = append(cfgs, c)
	}
	rows.Close()
	for _, c := range cfgs {
		rep.Settings = append(rep.Settings, fmt.Sprintf("主服 %s → 分服 %s：邀请码频道 %s，日志频道 %s，有效期 %d 分钟，冷却 %d 小时，陌生人封禁 %v，误用拉黑 %v，启用 %v",
			c.main, c.sub, c.inviteCh, c.logCh, c.maxAge/60, c.cooldown/3600, c.ban == 1, c.black == 1, c.enabled == 1))
		if c.entryMsg != "" && c.entryCh != "" {
			k, err := n(tx.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO NOTHING`, entryKey, c.entryCh+"/"+c.entryMsg))
			if err != nil {
				return rep, err
			}
			rep.EntrySet = rep.EntrySet || k > 0
		}
		if c.enabled == 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO NOTHING`, offKey(c.sub), "1"); err != nil {
				return rep, err
			}
			rep.Disabled = append(rep.Disabled, c.sub)
		}
	}
	if rows, err := src.QueryContext(ctx, `SELECT main_guild_id, role_id FROM ci_eligible_roles`); err == nil {
		for rows.Next() {
			var m, r string
			if rows.Scan(&m, &r) == nil {
				rep.Settings = append(rep.Settings, fmt.Sprintf("主服 %s 的资格身份组 %s（写在 grants 的 invite_request 里）", m, r))
			}
		}
		rows.Close()
	}

	// 黑名单
	rows, err = src.QueryContext(ctx, `SELECT main_guild_id, user_id, IFNULL(sub_guild_id,''), IFNULL(reason,''), IFNULL(source_request_id,0), created_by, created_at, expires_at FROM ci_blacklist`)
	if err != nil {
		return rep, fmt.Errorf("读 ci_blacklist：%w", err)
	}
	for rows.Next() {
		var main, user, sub, reason, by string
		var srcID int64
		var created, expires sql.NullString
		if err := rows.Scan(&main, &user, &sub, &reason, &srcID, &by, &created, &expires); err != nil {
			rows.Close()
			return rep, err
		}
		k, err := n(tx.ExecContext(ctx, `INSERT OR IGNORE INTO invite_blacklist(main_guild_id,user_id,sub_guild_id,reason,source_request_id,created_by,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?)`,
			main, user, sub, reason, srcID, by, parseISO(created), parseISO(expires)))
		if err != nil {
			rows.Close()
			return rep, err
		}
		rep.Blacklist += k
	}
	rows.Close()

	// 冷却（只要还没到期的）
	rows, err = src.QueryContext(ctx, `SELECT main_guild_id, sub_guild_id, user_id, next_available_at FROM ci_cooldowns`)
	if err != nil {
		return rep, fmt.Errorf("读 ci_cooldowns：%w", err)
	}
	for rows.Next() {
		var main, sub, user string
		var next sql.NullString
		if err := rows.Scan(&main, &sub, &user, &next); err != nil {
			rows.Close()
			return rep, err
		}
		at := parseISO(next)
		if at <= now.Unix() {
			continue
		}
		k, err := n(tx.ExecContext(ctx, `INSERT INTO invite_cooldowns(main_guild_id,sub_guild_id,user_id,next_at) VALUES(?,?,?,?)
ON CONFLICT(main_guild_id,sub_guild_id,user_id) DO UPDATE SET next_at=excluded.next_at WHERE excluded.next_at > invite_cooldowns.next_at`, main, sub, user, at))
		if err != nil {
			rows.Close()
			return rep, err
		}
		rep.Cooldowns += k
	}
	rows.Close()

	// 还没结果的邀请码
	rows, err = src.QueryContext(ctx, `SELECT id, main_guild_id, sub_guild_id, owner_user_id, invite_code, invite_url, status, created_at, expires_at, suspect_at
FROM ci_invite_requests WHERE status IN ('active','suspect')`)
	if err != nil {
		return rep, fmt.Errorf("读 ci_invite_requests：%w", err)
	}
	for rows.Next() {
		var id int64
		var main, sub, owner, code, url, status string
		var created, expires, suspect sql.NullString
		if err := rows.Scan(&id, &main, &sub, &owner, &code, &url, &status, &created, &expires, &suspect); err != nil {
			rows.Close()
			return rep, err
		}
		exp := parseISO(expires)
		if status == stActive && exp <= now.Unix() {
			continue // 已经过期，导进来也只会马上标成 expired
		}
		k, err := n(tx.ExecContext(ctx, `INSERT OR IGNORE INTO invite_requests(main_guild_id,sub_guild_id,owner_user_id,invite_code,invite_url,status,created_at,expires_at,suspect_at,tpb_id)
VALUES(?,?,?,?,?,?,?,?,?,?)`, main, sub, owner, code, url, status, parseISO(created), exp, parseISO(suspect), id))
		if err != nil {
			rows.Close()
			return rep, err
		}
		rep.Requests += k
	}
	rows.Close()
	return rep, tx.Commit()
}
