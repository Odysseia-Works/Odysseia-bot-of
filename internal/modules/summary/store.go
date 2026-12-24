package summary

// 预设和「使用预设」时的会话都存在数据库里，bot 重启后确认卡上的按钮照样能点。
// 预设里不存接口地址和密钥：接口地址写在配置里或用 /总结 接口 填，密钥放环境变量或加密存在接口表里。

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
)

const schema = `
CREATE TABLE IF NOT EXISTS summary_presets (
  guild_id     TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  name         TEXT NOT NULL,
  start_time   TEXT NOT NULL DEFAULT '',
  end_time     TEXT NOT NULL DEFAULT '',
  model        TEXT NOT NULL DEFAULT '',
  extra_prompt TEXT NOT NULL DEFAULT '',
  is_public    INTEGER NOT NULL DEFAULT 0,
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL,
  PRIMARY KEY (guild_id, user_id, name)
);
CREATE TABLE IF NOT EXISTS summary_discussion_presets (
  guild_id     TEXT NOT NULL,
  name         TEXT NOT NULL,
  start_time   TEXT NOT NULL DEFAULT '',
  end_time     TEXT NOT NULL DEFAULT '',
  model        TEXT NOT NULL DEFAULT '',
  extra_prompt TEXT NOT NULL DEFAULT '',
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL,
  created_by   TEXT NOT NULL,
  updated_by   TEXT NOT NULL,
  PRIMARY KEY (guild_id, name)
);
CREATE TABLE IF NOT EXISTS summary_flows (
  id           TEXT PRIMARY KEY,
  kind         TEXT NOT NULL,             -- preset 个人/公开预设，discussion 讨论专用预设
  guild_id     TEXT NOT NULL,
  channel_id   TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  preset_name  TEXT NOT NULL,
  owner_id     TEXT NOT NULL DEFAULT '',
  is_public    INTEGER NOT NULL DEFAULT 0,
  start_time   TEXT NOT NULL DEFAULT '',
  end_time     TEXT NOT NULL DEFAULT '',
  model        TEXT NOT NULL DEFAULT '',
  extra_prompt TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL
);
`

// EnsureTables 建本模块的表（导入工具也用）。
func EnsureTables(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, endpointSchema); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, userEndpointSchema)
	return err
}

// flowTTL 「使用预设」确认卡多久内有效。
const flowTTL = 30 * time.Minute

type preset struct {
	GuildID, OwnerID, Name string
	StartTime, EndTime     string
	Model, ExtraPrompt     string
	IsPublic               bool
	CreatedAt, UpdatedAt   string
}

type flow struct {
	ID, Kind, GuildID, ChannelID, UserID string
	PresetName, OwnerID                  string
	IsPublic                             bool
	StartTime, EndTime, Model, Extra     string
	CreatedAt                            time.Time
}

const (
	flowPreset     = "preset"
	flowDiscussion = "discussion"
)

type presetStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

var stores sync.Map

func storeFor(db *sql.DB) *presetStore {
	if s, ok := stores.Load(db); ok {
		return s.(*presetStore)
	}
	s, _ := stores.LoadOrStore(db, &presetStore{db: db})
	return s.(*presetStore)
}

func (s *presetStore) init() error {
	s.once.Do(func() { s.err = EnsureTables(context.Background(), s.db) })
	return s.err
}

func isoNow(now time.Time) string { return now.UTC().Format("2006-01-02T15:04:05.000Z") }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

const presetCols = `guild_id, user_id, name, start_time, end_time, model, extra_prompt, is_public, created_at, updated_at`

func scanPresets(rows *sql.Rows) ([]preset, error) {
	defer rows.Close()
	var out []preset
	for rows.Next() {
		var p preset
		var pub int
		if err := rows.Scan(&p.GuildID, &p.OwnerID, &p.Name, &p.StartTime, &p.EndTime, &p.Model, &p.ExtraPrompt, &pub, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.IsPublic = pub == 1
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *presetStore) query(ctx context.Context, q string, args ...any) ([]preset, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+presetCols+` FROM summary_presets WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	return scanPresets(rows)
}

// visible 自己的预设 + 所有公开预设，公开的在前。
func (s *presetStore) visible(ctx context.Context, guildID, userID string) ([]preset, error) {
	return s.query(ctx, `guild_id=? AND (user_id=? OR is_public=1) ORDER BY is_public DESC, name ASC`, guildID, userID)
}

func (s *presetStore) all(ctx context.Context, guildID string) ([]preset, error) {
	return s.query(ctx, `guild_id=? ORDER BY user_id, name ASC`, guildID)
}

func (s *presetStore) own(ctx context.Context, guildID, userID string) ([]preset, error) {
	return s.query(ctx, `guild_id=? AND user_id=? ORDER BY name ASC`, guildID, userID)
}

// get 先找自己的，再找别人的公开预设。
func (s *presetStore) get(ctx context.Context, guildID, userID, name string) (*preset, error) {
	list, err := s.query(ctx, `guild_id=? AND user_id=? AND name=?`, guildID, userID, name)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		list, err = s.query(ctx, `guild_id=? AND name=? AND is_public=1 AND user_id!=? ORDER BY created_at LIMIT 1`, guildID, name, userID)
		if err != nil {
			return nil, err
		}
	}
	if len(list) == 0 {
		return nil, nil
	}
	return &list[0], nil
}

func (s *presetStore) count(ctx context.Context, q string, args ...any) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM summary_presets WHERE `+q, args...).Scan(&n)
	return n, err
}

// save 新建或覆盖自己的预设，返回是不是新建。
func (s *presetStore) save(ctx context.Context, p preset, now time.Time) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	ts := isoNow(now)
	res, err := s.db.ExecContext(ctx, `UPDATE summary_presets SET start_time=?, end_time=?, model=?, extra_prompt=?, is_public=?, updated_at=?
		WHERE guild_id=? AND user_id=? AND name=?`, p.StartTime, p.EndTime, p.Model, p.ExtraPrompt, b2i(p.IsPublic), ts, p.GuildID, p.OwnerID, p.Name)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return false, nil
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO summary_presets(`+presetCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		p.GuildID, p.OwnerID, p.Name, p.StartTime, p.EndTime, p.Model, p.ExtraPrompt, b2i(p.IsPublic), ts, ts)
	return err == nil, err
}

// remove 删自己的（owner 非空）或服务器里所有同名的（owner 空，管理用）。
func (s *presetStore) remove(ctx context.Context, guildID, owner, name string) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	var res sql.Result
	var err error
	if owner != "" {
		res, err = s.db.ExecContext(ctx, `DELETE FROM summary_presets WHERE guild_id=? AND user_id=? AND name=?`, guildID, owner, name)
	} else {
		res, err = s.db.ExecContext(ctx, `DELETE FROM summary_presets WHERE guild_id=? AND name=?`, guildID, name)
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---- 讨论专用预设（全服共享，按服务器+名称定位） ----

func (s *presetStore) discussion(ctx context.Context, guildID, name string) (*preset, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	var p preset
	err := s.db.QueryRowContext(ctx, `SELECT guild_id, name, start_time, end_time, model, extra_prompt, created_at, updated_at, created_by
		FROM summary_discussion_presets WHERE guild_id=? AND name=?`, guildID, name).
		Scan(&p.GuildID, &p.Name, &p.StartTime, &p.EndTime, &p.Model, &p.ExtraPrompt, &p.CreatedAt, &p.UpdatedAt, &p.OwnerID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *presetStore) discussionNames(ctx context.Context, guildID string) ([]string, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM summary_discussion_presets WHERE guild_id=? ORDER BY name`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// saveDiscussion 新建或覆盖，actor 只记在 created_by / updated_by 里。返回是不是新建。
func (s *presetStore) saveDiscussion(ctx context.Context, p preset, actor string, now time.Time) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var one int
	isNew := tx.QueryRowContext(ctx, `SELECT 1 FROM summary_discussion_presets WHERE guild_id=? AND name=?`, p.GuildID, p.Name).Scan(&one) != nil
	ts := isoNow(now)
	if _, err := tx.ExecContext(ctx, `INSERT INTO summary_discussion_presets
		(guild_id, name, start_time, end_time, model, extra_prompt, created_at, updated_at, created_by, updated_by)
		VALUES (?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(guild_id, name) DO UPDATE SET start_time=excluded.start_time, end_time=excluded.end_time,
		  model=excluded.model, extra_prompt=excluded.extra_prompt, updated_at=excluded.updated_at, updated_by=excluded.updated_by`,
		p.GuildID, p.Name, p.StartTime, p.EndTime, p.Model, p.ExtraPrompt, ts, ts, actor, actor); err != nil {
		return false, err
	}
	return isNew, tx.Commit()
}

func (s *presetStore) removeDiscussion(ctx context.Context, guildID, name string) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM summary_discussion_presets WHERE guild_id=? AND name=?`, guildID, name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---- 会话 ----

func (s *presetStore) createFlow(ctx context.Context, f flow) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO summary_flows(id, kind, guild_id, channel_id, user_id, preset_name, owner_id, is_public,
		start_time, end_time, model, extra_prompt, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		f.ID, f.Kind, f.GuildID, f.ChannelID, f.UserID, f.PresetName, f.OwnerID, b2i(f.IsPublic),
		f.StartTime, f.EndTime, f.Model, f.Extra, f.CreatedAt.Unix())
	return err
}

// getFlow 取会话；过期的当没有。
func (s *presetStore) getFlow(ctx context.Context, id string, now time.Time) (*flow, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	var f flow
	var pub int
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT id, kind, guild_id, channel_id, user_id, preset_name, owner_id, is_public,
		start_time, end_time, model, extra_prompt, created_at FROM summary_flows WHERE id=?`, id).
		Scan(&f.ID, &f.Kind, &f.GuildID, &f.ChannelID, &f.UserID, &f.PresetName, &f.OwnerID, &pub,
			&f.StartTime, &f.EndTime, &f.Model, &f.Extra, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.IsPublic = pub == 1
	f.CreatedAt = time.Unix(created, 0)
	if now.Sub(f.CreatedAt) > flowTTL {
		return nil, nil
	}
	return &f, nil
}

func (s *presetStore) updateFlow(ctx context.Context, f flow) error {
	_, err := s.db.ExecContext(ctx, `UPDATE summary_flows SET start_time=?, end_time=?, model=?, extra_prompt=? WHERE id=?`,
		f.StartTime, f.EndTime, f.Model, f.Extra, f.ID)
	return err
}

// takeFlow 删掉会话；返回是不是真的删到了（同一张卡只能执行一次）。
func (s *presetStore) takeFlow(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM summary_flows WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *presetStore) purgeFlows(ctx context.Context, now time.Time) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM summary_flows WHERE created_at < ?`, now.Add(-flowTTL).Unix())
	return err
}

// filterNames 自动补全：名字里包含输入（不分大小写）的前 25 个。
func filterNames(names []string, typed string) []string {
	typed = strings.ToLower(typed)
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] || !strings.Contains(strings.ToLower(n), typed) {
			continue
		}
		seen[n] = true
		out = append(out, n)
		if len(out) == 25 {
			break
		}
	}
	return out
}
