package issuesync

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

// 自己的表，用 bot 同一个 SQLite 文件。
//
//	issuesync_threads  一个 DC 帖子一行：对应哪个仓库的哪个 issue（并到别的 issue 后改指那个）、
//	                   首楼内容的指纹（改了首楼就更新 issue 正文）、扫到哪条消息、关闭通知发到哪次。
//	issuesync_msgs     已经同步成 issue 评论的补充消息（不重复同步）。
//	issuesync_state    杂项：模块第一次启动时间、上次查关闭 issue 的时间。
const schema = `
CREATE TABLE IF NOT EXISTS issuesync_threads (
  thread_id     TEXT PRIMARY KEY,
  title         TEXT NOT NULL DEFAULT '',
  author_id     TEXT NOT NULL DEFAULT '',
  target        TEXT NOT NULL,              -- 配置里的仓库短名
  number        INTEGER NOT NULL,
  node_id       TEXT NOT NULL DEFAULT '',
  own           INTEGER NOT NULL DEFAULT 1, -- 1＝这个 issue 是为这个帖子开的；0＝并到了别的帖子的 issue
  reply_id      TEXT NOT NULL DEFAULT '',   -- bot 在帖子里回的那条消息（带按钮）
  starter_hash  TEXT NOT NULL DEFAULT '',
  last_seen     TEXT NOT NULL DEFAULT '',   -- 扫到的最后一条消息 ID
  last_scan     INTEGER NOT NULL DEFAULT 0, -- Unix 秒
  notified_at   INTEGER NOT NULL DEFAULT 0, -- 发过关闭通知的那次 closed_at（Unix 秒）
  created_at    INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS issuesync_threads_issue ON issuesync_threads(target, number);

CREATE TABLE IF NOT EXISTS issuesync_msgs (
  msg_id    TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS issuesync_state (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
) WITHOUT ROWID;
`

type syncStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func (s *syncStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

type threadRow struct {
	ThreadID    string
	Title       string
	AuthorID    string
	Target      string
	Number      int
	NodeID      string
	Own         bool
	ReplyID     string
	StarterHash string
	LastSeen    string
	LastScan    time.Time
	NotifiedAt  int64
	CreatedAt   time.Time
}

const threadCols = `thread_id, title, author_id, target, number, node_id, own, reply_id, starter_hash, last_seen, last_scan, notified_at, created_at`

func scanThread(sc interface{ Scan(...any) error }) (threadRow, error) {
	var r threadRow
	var own int
	var scan, created int64
	err := sc.Scan(&r.ThreadID, &r.Title, &r.AuthorID, &r.Target, &r.Number, &r.NodeID, &own, &r.ReplyID, &r.StarterHash, &r.LastSeen, &scan, &r.NotifiedAt, &created)
	r.Own = own == 1
	r.LastScan = time.Unix(scan, 0)
	r.CreatedAt = time.Unix(created, 0)
	return r, err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *syncStore) insertThread(ctx context.Context, r threadRow) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO issuesync_threads(`+threadCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ThreadID, r.Title, r.AuthorID, r.Target, r.Number, r.NodeID, b2i(r.Own), r.ReplyID, r.StarterHash, r.LastSeen, r.LastScan.Unix(), r.NotifiedAt, r.CreatedAt.Unix())
	return err
}

func (s *syncStore) thread(ctx context.Context, id string) (threadRow, bool, error) {
	r, err := scanThread(s.db.QueryRowContext(ctx, `SELECT `+threadCols+` FROM issuesync_threads WHERE thread_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

func (s *syncStore) threadsOf(ctx context.Context, target string, number int) ([]threadRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+threadCols+` FROM issuesync_threads WHERE target=? AND number=? ORDER BY created_at`, target, number)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []threadRow
	for rows.Next() {
		r, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// openOwn 还没发过关闭通知、自己开的 issue（查相似标题用）。
func (s *syncStore) openOwn(ctx context.Context) ([]threadRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+threadCols+` FROM issuesync_threads WHERE own=1 AND notified_at=0 ORDER BY created_at DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []threadRow
	for rows.Next() {
		r, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *syncStore) setReply(ctx context.Context, threadID, replyID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE issuesync_threads SET reply_id=? WHERE thread_id=?`, replyID, threadID)
	return err
}

func (s *syncStore) setScan(ctx context.Context, threadID, lastSeen, starterHash string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE issuesync_threads SET last_seen=?, starter_hash=?, last_scan=? WHERE thread_id=?`, lastSeen, starterHash, at.Unix(), threadID)
	return err
}

// moveIssue issue 搬了仓库（编号也变了）：所有指着它的帖子一起改。
func (s *syncStore) moveIssue(ctx context.Context, fromTarget string, fromNumber int, toTarget string, toNumber int, nodeID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE issuesync_threads SET target=?, number=?, node_id=? WHERE target=? AND number=?`, toTarget, toNumber, nodeID, fromTarget, fromNumber)
	return err
}

// mergeInto 帖子改指另一个 issue（并成重复）。原来跟着这个 issue 的帖子也一起改。
func (s *syncStore) mergeInto(ctx context.Context, fromTarget string, fromNumber int, toTarget string, toNumber int, toNode string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE issuesync_threads SET target=?, number=?, node_id=?, own=0 WHERE target=? AND number=?`, toTarget, toNumber, toNode, fromTarget, fromNumber)
	return err
}

func (s *syncStore) setNotified(ctx context.Context, threadID string, closedAt int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE issuesync_threads SET notified_at=? WHERE thread_id=?`, closedAt, threadID)
	return err
}

// reopen issue 又被打开：清掉通知记录，下次关掉再通知。
func (s *syncStore) reopen(ctx context.Context, target string, number int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE issuesync_threads SET notified_at=0 WHERE target=? AND number=?`, target, number)
	return err
}

func (s *syncStore) msgSynced(ctx context.Context, msgID string) (bool, error) {
	var x int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM issuesync_msgs WHERE msg_id=?`, msgID).Scan(&x)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *syncStore) markMsg(ctx context.Context, msgID, threadID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO issuesync_msgs(msg_id, thread_id) VALUES(?,?)`, msgID, threadID)
	return err
}

func (s *syncStore) get(ctx context.Context, k string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT v FROM issuesync_state WHERE k=?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *syncStore) set(ctx context.Context, k, v string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO issuesync_state(k, v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}
