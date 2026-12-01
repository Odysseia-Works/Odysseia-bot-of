package threadclean

// 发言统计缓存和「关闭了自动清理的子区」列表，对应 Odysseia-Main db.py 里的
// thread_cache_meta / thread_cache_stats / auto_clear_disabled 三张表。
// 表都是这个模块自己建的（不碰 store.go 的建表语句），用 bot 同一个 SQLite 文件，表名加 threadclean_ 前缀。

import (
	"context"
	"database/sql"
	"sync"
)

const schema = `
CREATE TABLE IF NOT EXISTS threadclean_cache_meta (
  thread_id       TEXT PRIMARY KEY,
  last_message_id TEXT NOT NULL            -- 已经统计到的最后一条消息
);
CREATE TABLE IF NOT EXISTS threadclean_cache_stats (
  thread_id     TEXT NOT NULL,
  user_id       TEXT NOT NULL,
  message_count INTEGER NOT NULL DEFAULT 0,
  last_active   INTEGER,                   -- 最后发言时间（Unix 毫秒），旧数据可能为空
  PRIMARY KEY (thread_id, user_id)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS threadclean_disabled (
  thread_id TEXT PRIMARY KEY               -- 帖主关闭了自动清理的子区
);
`

type cacheStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func newCacheStore(db *sql.DB) *cacheStore { return &cacheStore{db: db} }

func (s *cacheStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

// load 读一个子区的缓存：最后统计到的消息 ID（没有为空）和统计。
func (s *cacheStore) load(ctx context.Context, threadID string) (string, *Stats, error) {
	st := newStats()
	if err := s.init(); err != nil {
		return "", st, err
	}
	var last string
	err := s.db.QueryRowContext(ctx, `SELECT last_message_id FROM threadclean_cache_meta WHERE thread_id = ?`, threadID).Scan(&last)
	if err != nil && err != sql.ErrNoRows {
		return "", st, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, message_count, last_active FROM threadclean_cache_stats WHERE thread_id = ?`, threadID)
	if err != nil {
		return "", st, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid string
		var n int
		var at sql.NullInt64
		if err := rows.Scan(&uid, &n, &at); err != nil {
			return "", st, err
		}
		st.Counts[uid] = n
		if at.Valid {
			st.LastActive[uid] = at.Int64
		}
	}
	return last, st, rows.Err()
}

// save 写回缓存。users 是要写的用户（nil＝st 里的全部）；lastID 为空时不改 meta。
// 和 Main 一样只覆盖写到的用户，不删别的行。
func (s *cacheStore) save(ctx context.Context, threadID, lastID string, st *Stats, users map[string]bool) error {
	if err := s.init(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if lastID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO threadclean_cache_meta (thread_id, last_message_id) VALUES (?, ?)
			ON CONFLICT(thread_id) DO UPDATE SET last_message_id = excluded.last_message_id`, threadID, lastID); err != nil {
			return err
		}
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO threadclean_cache_stats (thread_id, user_id, message_count, last_active) VALUES (?, ?, ?, ?)
		ON CONFLICT(thread_id, user_id) DO UPDATE SET message_count = excluded.message_count, last_active = excluded.last_active`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for uid, n := range st.Counts {
		if users != nil && !users[uid] {
			continue
		}
		var at any
		if v, ok := st.LastActive[uid]; ok {
			at = v
		}
		if _, err := stmt.ExecContext(ctx, threadID, uid, n, at); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---- 关闭了自动清理的子区 ----

func (s *cacheStore) loadDisabled(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	if err := s.init(); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT thread_id FROM threadclean_disabled`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return out, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func (s *cacheStore) setDisabled(ctx context.Context, threadID string, disabled bool) error {
	if err := s.init(); err != nil {
		return err
	}
	var err error
	if disabled {
		_, err = s.db.ExecContext(ctx, `INSERT OR IGNORE INTO threadclean_disabled (thread_id) VALUES (?)`, threadID)
	} else {
		_, err = s.db.ExecContext(ctx, `DELETE FROM threadclean_disabled WHERE thread_id = ?`, threadID)
	}
	return err
}
