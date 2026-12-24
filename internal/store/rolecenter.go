package store

// 统一「身份组领取」用到的数据：
//
//	role_grants 加了 source（bot / tpb / appoint）和 last_ask_at（上一次问留任的时间），旧库启动时自动补列
//	role_rules  各身份组的领取规则（JSON）。配置文件的 role_apply 只当初始值，之后以这里为准
//
// 另外是几个跨表的查询：几个频道合算的活跃度、最近的处罚次数。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const grantCols = `id,guild_id,user_id,role_id,bundle,app_id,granted_at,source,last_ask_at,renewed_at`

const roleRulesSchema = `
CREATE TABLE IF NOT EXISTS role_rules (
  role_id    TEXT PRIMARY KEY,
  rule       TEXT NOT NULL,
  source     TEXT NOT NULL DEFAULT 'config',
  disabled   INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL DEFAULT ''
);
`

// backfillRenewed 从操作日志里找每条现任记录最后一次点「留任」的时间，写进还没有续期时间的记录。
const backfillRenewed = `
UPDATE role_grants SET renewed_at=k.ts FROM (
  SELECT CAST(json_extract(detail,'$.grant') AS INTEGER) AS id, MAX(ts) AS ts
  FROM oplog WHERE event='term_keep' AND json_valid(detail) GROUP BY 1
) AS k
WHERE role_grants.id=k.id AND role_grants.status='active' AND role_grants.renewed_at=0 AND k.ts>role_grants.granted_at`

// migrateRoleCenter 给旧库补列、建规则表。重复执行没有副作用。
func (s *Store) migrateRoleCenter() error {
	cols := map[string]string{
		"source":      `TEXT NOT NULL DEFAULT 'bot'`,
		"last_ask_at": `INTEGER NOT NULL DEFAULT 0`,
		"renewed_at":  `INTEGER NOT NULL DEFAULT 0`,
	}
	have, err := s.columns("role_grants")
	if err != nil {
		return err
	}
	for _, name := range []string{"source", "last_ask_at", "renewed_at"} {
		if have[name] {
			continue
		}
		if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE role_grants ADD COLUMN %s %s`, name, cols[name])); err != nil {
			return fmt.Errorf("给 role_grants 补列 %s：%w", name, err)
		}
	}
	// 每次启动都补：记续期时间之前点过的「留任」只在日志里，把那次点击当成续期时间。
	if _, err := s.db.Exec(backfillRenewed); err != nil {
		return fmt.Errorf("按留任记录补续期时间：%w", err)
	}
	_, err = s.db.Exec(roleRulesSchema)
	return err
}

func (s *Store) columns(table string) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

func scanGrant(sc interface{ Scan(...any) error }) (RoleGrant, error) {
	var g RoleGrant
	var bundle string
	var at, ask, renewed int64
	if err := sc.Scan(&g.ID, &g.GuildID, &g.UserID, &g.RoleID, &bundle, &g.AppID, &at, &g.Source, &ask, &renewed); err != nil {
		return g, err
	}
	_ = json.Unmarshal([]byte(bundle), &g.Bundle)
	g.GrantedAt, g.LastAskAt, g.RenewedAt = time.Unix(at, 0), fromUnix(ask), fromUnix(renewed)
	return g, nil
}

func (s *Store) listGrants(ctx context.Context, q string, args ...any) ([]RoleGrant, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoleGrant
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// GetGrant 按编号取一条发放记录；active 表示还是现任。
func (s *Store) GetGrant(ctx context.Context, id int64) (g RoleGrant, active bool, err error) {
	if err = s.EnsureSelfRoleTables(); err != nil {
		return g, false, err
	}
	var status string
	row := s.db.QueryRowContext(ctx, `SELECT `+grantCols+`,status FROM role_grants WHERE id=?`, id)
	var bundle string
	var at, ask, renewed int64
	err = row.Scan(&g.ID, &g.GuildID, &g.UserID, &g.RoleID, &bundle, &g.AppID, &at, &g.Source, &ask, &renewed, &status)
	if err != nil {
		return g, false, err
	}
	_ = json.Unmarshal([]byte(bundle), &g.Bundle)
	g.GrantedAt, g.LastAskAt, g.RenewedAt = time.Unix(at, 0), fromUnix(ask), fromUnix(renewed)
	return g, status == "active", nil
}

// GrantsOfRoles 这些身份组的全部现任记录（到期、任期检查用）。
func (s *Store) GrantsOfRoles(ctx context.Context, guildID string, roleIDs []string) ([]RoleGrant, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return nil, err
	}
	if len(roleIDs) == 0 {
		return nil, nil
	}
	q := `SELECT ` + grantCols + ` FROM role_grants WHERE guild_id=? AND status='active' AND role_id IN (?` + strings.Repeat(",?", len(roleIDs)-1) + `) ORDER BY granted_at, id`
	args := []any{guildID}
	for _, r := range roleIDs {
		args = append(args, r)
	}
	return s.listGrants(ctx, q, args...)
}

// UserGrants 一个人的全部现任记录。
func (s *Store) UserGrants(ctx context.Context, guildID, userID string) ([]RoleGrant, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return nil, err
	}
	return s.listGrants(ctx, `SELECT `+grantCols+` FROM role_grants WHERE guild_id=? AND user_id=? AND status='active' ORDER BY granted_at, id`, guildID, userID)
}

// MarkAsked 记下这次问过留任。只改现任记录，返回是否改到。
func (s *Store) MarkAsked(ctx context.Context, id int64, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE role_grants SET last_ask_at=? WHERE id=? AND status='active'`, at.Unix(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RenewGrant 点了留任：任期从 at 重新算。只改现任记录，返回是否改到。
func (s *Store) RenewGrant(ctx context.Context, id int64, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE role_grants SET renewed_at=? WHERE id=? AND status='active'`, at.Unix(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// EndGrantByID 结束一条现任记录。已经结束了返回 false（并发时只有一处能结束成功）。
func (s *Store) EndGrantByID(ctx context.Context, id int64, reason string, at time.Time) (bool, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE role_grants SET status='ended', ended_at=?, ended_reason=? WHERE id=? AND status='active'`, at.Unix(), reason, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---- 活跃度（几个频道合算） ----

func inClause(n int) string { return "(?" + strings.Repeat(",?", n-1) + ")" }

// ActivitySum 一个人在这些频道的累计活跃度之和。
func (s *Store) ActivitySum(ctx context.Context, guildID, userID string, channels []string) (Activity, error) {
	var a Activity
	if len(channels) == 0 {
		return a, nil
	}
	if err := s.EnsureSelfRoleTables(); err != nil {
		return a, err
	}
	args := []any{guildID, userID}
	for _, c := range channels {
		args = append(args, c)
	}
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(messages),0),COALESCE(SUM(mentioned),0),COALESCE(SUM(mentioning),0) FROM activity_total WHERE guild_id=? AND user_id=? AND channel_id IN `+inClause(len(channels)), args...).
		Scan(&a.Messages, &a.Mentioned, &a.Mentioning)
	return a, err
}

// ActiveDaysSum 这些频道每天的发言数加起来达到 threshold 的天数。
func (s *Store) ActiveDaysSum(ctx context.Context, guildID, userID string, channels []string, threshold int) (int, error) {
	if len(channels) == 0 {
		return 0, nil
	}
	if err := s.EnsureSelfRoleTables(); err != nil {
		return 0, err
	}
	args := []any{guildID, userID}
	for _, c := range channels {
		args = append(args, c)
	}
	args = append(args, threshold)
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT date, SUM(messages) AS m FROM activity_daily WHERE guild_id=? AND user_id=? AND channel_id IN `+inClause(len(channels))+` GROUP BY date) WHERE m>=?`, args...).Scan(&n)
	return n, err
}

// ---- 处罚 ----

// LastPunishment 一个人 since 之后最近一次没被撤销的禁言或警告（任何服务器、含从 TPB 导入的）。没有返回零值。
func (s *Store) LastPunishment(ctx context.Context, userID string, since time.Time) (time.Time, error) {
	var at sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(created_at) FROM punishments WHERE user_id=? AND kind IN ('timeout','warn') AND revoked_at=0 AND created_at>=?`,
		userID, since.Unix()).Scan(&at)
	if err != nil || !at.Valid {
		return time.Time{}, err
	}
	return time.Unix(at.Int64, 0), nil
}

// ---- 领取规则 ----

// 规则从哪来。
const (
	RuleFromConfig = "config" // 从配置文件导入的，配置改了会跟着改
	RuleEdited     = "edited" // 管理在 Discord 里改过（或新加的），以后不再被配置文件覆盖
)

type RoleRule struct {
	RoleID    string
	Rule      json.RawMessage
	Source    string
	Disabled  bool
	UpdatedAt time.Time
	UpdatedBy string
}

// RoleRules 全部领取规则（含停用的）。
func (s *Store) RoleRules(ctx context.Context) ([]RoleRule, error) {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT role_id,rule,source,disabled,updated_at,updated_by FROM role_rules ORDER BY role_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoleRule
	for rows.Next() {
		var r RoleRule
		var raw string
		var at int64
		if err := rows.Scan(&r.RoleID, &raw, &r.Source, &r.Disabled, &at, &r.UpdatedBy); err != nil {
			return nil, err
		}
		r.Rule, r.UpdatedAt = json.RawMessage(raw), time.Unix(at, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

// RoleRuleOf 一个组的规则。没有返回 nil, nil。
func (s *Store) RoleRuleOf(ctx context.Context, roleID string) (*RoleRule, error) {
	list, err := s.RoleRules(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].RoleID == roleID {
			return &list[i], nil
		}
	}
	return nil, nil
}

// SeedReport 是一次用配置文件初始化规则的结果。
type SeedReport struct {
	Added    []string // 库里没有，按配置导入的
	Updated  []string // 库里是从配置导入的、没人改过，配置变了就跟着改
	Diverged []string // 管理改过（或停用了），和配置文件不一样，以库里为准
}

// SeedRoleRules 用配置文件里的规则（身份组 → JSON）初始化。管理改过的组不覆盖。
func (s *Store) SeedRoleRules(ctx context.Context, seeds map[string][]byte, now time.Time) (SeedReport, error) {
	var rep SeedReport
	if err := s.EnsureSelfRoleTables(); err != nil {
		return rep, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()
	ids := make([]string, 0, len(seeds))
	for id := range seeds {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		want := string(seeds[id])
		var raw, source string
		var disabled bool
		err := tx.QueryRowContext(ctx, `SELECT rule,source,disabled FROM role_rules WHERE role_id=?`, id).Scan(&raw, &source, &disabled)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx, `INSERT INTO role_rules(role_id,rule,source,disabled,updated_at,updated_by) VALUES(?,?,?,0,?,'config')`, id, want, RuleFromConfig, now.Unix()); err != nil {
				return rep, err
			}
			rep.Added = append(rep.Added, id)
		case err != nil:
			return rep, err
		case source == RuleFromConfig && !disabled:
			if raw != want {
				if _, err := tx.ExecContext(ctx, `UPDATE role_rules SET rule=?, updated_at=?, updated_by='config' WHERE role_id=?`, want, now.Unix(), id); err != nil {
					return rep, err
				}
				rep.Updated = append(rep.Updated, id)
			}
		default:
			if raw != want || disabled {
				rep.Diverged = append(rep.Diverged, id)
			}
		}
	}
	return rep, tx.Commit()
}

// SaveRoleRule 管理改了一个组的规则（或新加、停用）。以后配置文件不再覆盖它。
func (s *Store) SaveRoleRule(ctx context.Context, roleID string, rule []byte, disabled bool, by string, now time.Time) error {
	if err := s.EnsureSelfRoleTables(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO role_rules(role_id,rule,source,disabled,updated_at,updated_by) VALUES(?,?,?,?,?,?)
ON CONFLICT(role_id) DO UPDATE SET rule=excluded.rule, source=excluded.source, disabled=excluded.disabled, updated_at=excluded.updated_at, updated_by=excluded.updated_by`,
		roleID, string(rule), RuleEdited, disabled, now.Unix(), by)
	return err
}

// ---- 申请面板 ----

// PanelRow 是一个登记过的申请面板。
type PanelRow struct {
	MessageID, GuildID, ChannelID string
	RoleIDs                       []string
}

// RolePanels 全部登记过的申请面板（定时刷新面板上的现任/待审核用）。
func (s *Store) RolePanels(ctx context.Context) ([]PanelRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT message_id,guild_id,channel_id,role_ids FROM role_panels ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PanelRow
	for rows.Next() {
		var p PanelRow
		var raw string
		if err := rows.Scan(&p.MessageID, &p.GuildID, &p.ChannelID, &raw); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(raw), &p.RoleIDs)
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeleteRolePanel 面板消息已经被删了，去掉登记。
func (s *Store) DeleteRolePanel(ctx context.Context, messageID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM role_panels WHERE message_id=?`, messageID)
	return err
}
