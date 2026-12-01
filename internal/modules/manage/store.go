package manage

import (
	"context"
	"database/sql"
	"sync"
)

const schema = `
-- 关门：由 bot 托管邀请暂停的服务器。resume_at 为 0 表示无限期，直到 /管理 开门。
CREATE TABLE IF NOT EXISTS manage_invite_pause (
  guild_id   TEXT PRIMARY KEY,
  resume_at  INTEGER NOT NULL DEFAULT 0,
  enabled_by TEXT NOT NULL,
  action_id  TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

-- 批量身份组任务（jobs + members 两张表，时间存秒）。
CREATE TABLE IF NOT EXISTS manage_bulk_jobs (
  id               TEXT PRIMARY KEY,
  guild_id         TEXT NOT NULL,
  channel_id       TEXT NOT NULL DEFAULT '',
  actor_id         TEXT NOT NULL,
  role_id          TEXT NOT NULL,
  action           TEXT NOT NULL CHECK(action IN ('add','remove')),
  status           TEXT NOT NULL,
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL,
  finished_at      INTEGER NOT NULL DEFAULT 0,
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  reason           TEXT NOT NULL DEFAULT '',
  next_at          INTEGER NOT NULL DEFAULT 0,
  parent_id        TEXT NOT NULL DEFAULT ''
);
-- 一个服务器同时只能有一个进行中的任务
CREATE UNIQUE INDEX IF NOT EXISTS manage_bulk_one_active ON manage_bulk_jobs(guild_id) WHERE status IN ('queued','running');
CREATE TABLE IF NOT EXISTS manage_bulk_members (
  job_id   TEXT NOT NULL,
  user_id  TEXT NOT NULL,
  ordinal  INTEGER NOT NULL,
  status   TEXT NOT NULL DEFAULT 'pending',
  attempts INTEGER NOT NULL DEFAULT 0,
  failures INTEGER NOT NULL DEFAULT 0,
  reason   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (job_id, user_id)
);
`

var schemaMu sync.Mutex

// ensureSchema 建表。重复调用没有副作用。
func ensureSchema(ctx context.Context, db *sql.DB) error {
	schemaMu.Lock()
	defer schemaMu.Unlock()
	_, err := db.ExecContext(ctx, schema)
	return err
}
