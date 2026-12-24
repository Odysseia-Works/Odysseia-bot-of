package wishboard

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

// 愿望的状态：
//
//	open       待认领（帖子里只有 bot 和管理能发言）
//	doing      执行中（有冒险者，开放讨论）
//	done       已完成（许愿人结愿，锁帖归档）
//	withdrawn  已撤下（锁帖归档，不计完成）
//	gone       帖子被删了（释放名额）
//
// open、doing 占许愿名额。ever_claimed：有人认领过就不能再改需求，退回待认领也一样。
// dirty：库里改了、帖子还没更新成功，后台会重试。
//
// 认领（冒险者）的状态：active 在做；done 完成委托；quit 自己退出；removed 管理移出；ended 愿望被撤下。
const schema = `
CREATE TABLE IF NOT EXISTS wishes (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  guild_id      TEXT NOT NULL,
  thread_id     TEXT NOT NULL UNIQUE,
  user_id       TEXT NOT NULL,
  kind          TEXT NOT NULL,
  title         TEXT NOT NULL,
  want          TEXT NOT NULL,
  offer         TEXT NOT NULL DEFAULT '',
  need          TEXT NOT NULL DEFAULT '',
  status        TEXT NOT NULL,
  ever_claimed  INTEGER NOT NULL DEFAULT 0,
  created_at    INTEGER NOT NULL,
  closed_at     INTEGER NOT NULL DEFAULT 0,
  closed_by     TEXT NOT NULL DEFAULT '',
  close_note    TEXT NOT NULL DEFAULT '',
  dirty         INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS wishes_user ON wishes(user_id, status);
CREATE TABLE IF NOT EXISTS wish_claims (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  wish_id     INTEGER NOT NULL,
  user_id     TEXT NOT NULL,
  part        TEXT NOT NULL,
  status      TEXT NOT NULL,
  created_at  INTEGER NOT NULL,
  ended_at    INTEGER NOT NULL DEFAULT 0,
  ended_by    TEXT NOT NULL DEFAULT '',
  note        TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS wish_claims_active ON wish_claims(wish_id, user_id) WHERE status='active';
CREATE INDEX IF NOT EXISTS wish_claims_user ON wish_claims(user_id, status);
`

const (
	stOpen      = "open"
	stDoing     = "doing"
	stDone      = "done"
	stWithdrawn = "withdrawn"
	stGone      = "gone"

	clActive  = "active"
	clDone    = "done"
	clQuit    = "quit"
	clRemoved = "removed"
	clEnded   = "ended"
)

type wish struct {
	ID          int64
	GuildID     string
	ThreadID    string
	UserID      string
	Kind        string
	Title       string
	Want        string
	Offer       string
	Need        string
	Status      string
	EverClaimed bool
	CreatedAt   time.Time
	ClosedBy    string
	CloseNote   string
}

// live 还占着名额、还能操作。
func (w *wish) live() bool { return w.Status == stOpen || w.Status == stDoing }

type claim struct {
	UserID string
	Part   string
	Status string
}

var errChanged = errors.New("这个愿望的状态刚刚变了，请重新点一次")

type wishStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func (s *wishStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

const cols = `id,guild_id,thread_id,user_id,kind,title,want,offer,need,status,ever_claimed,created_at,closed_by,close_note`

func (s *wishStore) query(ctx context.Context, where string, args ...any) ([]*wish, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM wishes WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*wish
	for rows.Next() {
		var w wish
		var created int64
		if err := rows.Scan(&w.ID, &w.GuildID, &w.ThreadID, &w.UserID, &w.Kind, &w.Title, &w.Want, &w.Offer, &w.Need,
			&w.Status, &w.EverClaimed, &created, &w.ClosedBy, &w.CloseNote); err != nil {
			return nil, err
		}
		w.CreatedAt = time.Unix(created, 0)
		out = append(out, &w)
	}
	return out, rows.Err()
}

// byThread 帖子对应的愿望；不是愿望帖返回 nil, nil。
func (s *wishStore) byThread(ctx context.Context, threadID string) (*wish, error) {
	list, err := s.query(ctx, `thread_id=?`, threadID)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return list[0], nil
}

// liveOf 这个人还占着名额的愿望。
func (s *wishStore) liveOf(ctx context.Context, userID string) ([]*wish, error) {
	return s.query(ctx, `user_id=? AND status IN ('open','doing')`, userID)
}

// claimedBy 这个人正在做的委托。
func (s *wishStore) claimedBy(ctx context.Context, userID string) ([]*wish, error) {
	return s.query(ctx, `status='doing' AND id IN (SELECT wish_id FROM wish_claims WHERE user_id=? AND status='active')`, userID)
}

func (s *wishStore) dirty(ctx context.Context) ([]*wish, error) { return s.query(ctx, `dirty=1`) }

// markOpen 待认领的愿望全部标成待更新。
func (s *wishStore) markOpen(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE wishes SET dirty=1 WHERE status='open'`)
	return err
}

func (s *wishStore) clean(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE wishes SET dirty=0 WHERE id=?`, id)
	return err
}

// doneCount 这个人作为冒险者完成过几单。
func (s *wishStore) doneCount(ctx context.Context, userID string) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wish_claims WHERE user_id=? AND status='done'`, userID).Scan(&n)
	return n, err
}

// party 这个愿望当前的冒险者；已完成的愿望返回完成委托的人。
func (s *wishStore) party(ctx context.Context, w *wish) ([]claim, error) {
	st := clActive
	if w.Status == stDone {
		st = clDone
	}
	rows, err := s.db.QueryContext(ctx, `SELECT user_id,part,status FROM wish_claims WHERE wish_id=? AND status=? ORDER BY id`, w.ID, st)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []claim
	for rows.Next() {
		var c claim
		if err := rows.Scan(&c.UserID, &c.Part, &c.Status); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *wishStore) insert(ctx context.Context, w *wish) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO wishes(guild_id,thread_id,user_id,kind,title,want,offer,need,status,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, w.GuildID, w.ThreadID, w.UserID, w.Kind, w.Title, w.Want, w.Offer, w.Need, stOpen, w.CreatedAt.Unix())
	if err != nil {
		return err
	}
	w.Status = stOpen
	w.ID, err = res.LastInsertId()
	return err
}

// edit 改需求。只在还没有人认领过时成功。
func (s *wishStore) edit(ctx context.Context, w *wish) error {
	return oneRow(s.db.ExecContext(ctx, `UPDATE wishes SET kind=?,title=?,want=?,offer=?,need=?,dirty=1
		WHERE id=? AND status='open' AND ever_claimed=0`, w.Kind, w.Title, w.Want, w.Offer, w.Need, w.ID))
}

// tx 在一个事务里改愿望和认领。
func (s *wishStore) tx(ctx context.Context, f func(*sql.Tx) error) error {
	t, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = t.Rollback() }()
	if err := f(t); err != nil {
		return err
	}
	return t.Commit()
}

// claim 认领：加一名冒险者，愿望变成执行中。
func (s *wishStore) claim(ctx context.Context, id int64, userID, part string, at time.Time) error {
	return s.tx(ctx, func(t *sql.Tx) error {
		if err := oneRow(t.ExecContext(ctx, `UPDATE wishes SET status='doing',ever_claimed=1,dirty=1 WHERE id=? AND status IN ('open','doing')`, id)); err != nil {
			return err
		}
		_, err := t.ExecContext(ctx, `INSERT INTO wish_claims(wish_id,user_id,part,status,created_at) VALUES(?,?,?,?,?)`,
			id, userID, part, clActive, at.Unix())
		return err
	})
}

// leave 一名冒险者退出（quit）或被移出（removed）。没人继续做了就退回待认领，reopened=true。
func (s *wishStore) leave(ctx context.Context, id int64, userID, how, by, note string, at time.Time) (reopened bool, err error) {
	err = s.tx(ctx, func(t *sql.Tx) error {
		if err := oneRow(t.ExecContext(ctx, `UPDATE wish_claims SET status=?,ended_at=?,ended_by=?,note=?
			WHERE wish_id=? AND user_id=? AND status='active'`, how, at.Unix(), by, note, id, userID)); err != nil {
			return err
		}
		var left int
		if err := t.QueryRowContext(ctx, `SELECT COUNT(*) FROM wish_claims WHERE wish_id=? AND status='active'`, id).Scan(&left); err != nil {
			return err
		}
		reopened = left == 0
		st := stDoing
		if reopened {
			st = stOpen
		}
		return oneRow(t.ExecContext(ctx, `UPDATE wishes SET status=?,dirty=1 WHERE id=? AND status='doing'`, st, id))
	})
	return reopened, err
}

// close 结束愿望：done 只能从执行中来（冒险者都记为完成委托）；withdrawn、gone 不计完成。
func (s *wishStore) close(ctx context.Context, id int64, status, by, note string, at time.Time) error {
	from, cl, dirty := `status IN ('open','doing')`, clEnded, 1
	switch status {
	case stDone:
		from, cl = `status='doing'`, clDone
	case stGone:
		dirty = 0 // 帖子没了，不用再更新
	}
	return s.tx(ctx, func(t *sql.Tx) error {
		if err := oneRow(t.ExecContext(ctx, `UPDATE wishes SET status=?,closed_at=?,closed_by=?,close_note=?,dirty=? WHERE id=? AND `+from,
			status, at.Unix(), by, note, dirty, id)); err != nil {
			return err
		}
		_, err := t.ExecContext(ctx, `UPDATE wish_claims SET status=?,ended_at=?,ended_by=? WHERE wish_id=? AND status='active'`, cl, at.Unix(), by, id)
		return err
	})
}

func oneRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errChanged
	}
	return nil
}
