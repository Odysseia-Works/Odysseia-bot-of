package invitelog

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"time"
)

// 进退服播报自己的表，用 bot 同一个 SQLite 文件。
//
//	invitelog_joins     每次进服一行：谁、什么时候、怎么进来的（链接、邀请人）、什么时候走的。
//	                    「第几次加入」「首次加入」「上一次加入」都从这里数。
//	invitelog_inviters  每位邀请人一共邀请了多少人＝base（导入的历史底数）+ counted（bot 自己数的，
//	                    只算第一次进服的人，重复进出的不重复算）。
//	invitelog_code_base 导入的历史底数：某个链接的邀请人在导入时累计邀请了多少人。
//	                    邀请人第一次出现在 invitelog_inviters 时，base 取他名下链接里最大的那个底数。
const schema = `
CREATE TABLE IF NOT EXISTS invitelog_joins (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  guild_id     TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  joined_at    INTEGER NOT NULL,              -- Unix 秒
  left_at      INTEGER NOT NULL DEFAULT 0,    -- 0＝还在，或者没记到离开
  source       TEXT NOT NULL,                 -- invite / vanity / unknown / bot
  code         TEXT NOT NULL DEFAULT '',
  inviter_id   TEXT NOT NULL DEFAULT '',      -- 导入的历史记录没有邀请人 ID，只有当时的名字
  inviter_name TEXT NOT NULL DEFAULT '',
  guess        INTEGER NOT NULL DEFAULT 0,    -- 1＝同一时间多人进服，链接是按顺序配的
  imported     INTEGER NOT NULL DEFAULT 0,    -- 1＝从以前的播报里导入的
  UNIQUE (guild_id, user_id, joined_at)
);
CREATE INDEX IF NOT EXISTS invitelog_joins_inviter ON invitelog_joins(guild_id, inviter_id) WHERE inviter_id <> '';

CREATE TABLE IF NOT EXISTS invitelog_inviters (
  guild_id   TEXT NOT NULL,
  inviter_id TEXT NOT NULL,
  name       TEXT NOT NULL DEFAULT '',
  base       INTEGER NOT NULL DEFAULT 0,
  counted    INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (guild_id, inviter_id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS invitelog_code_base (
  guild_id     TEXT NOT NULL,
  code         TEXT NOT NULL,
  inviter_name TEXT NOT NULL DEFAULT '',
  total        INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (guild_id, code)
) WITHOUT ROWID;
`

// Schema 建表语句，离线导入工具也用它。
func Schema() string { return schema }

type logStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func (s *logStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// joinRecord 是记完一次进服后，播报要用的数。
type joinRecord struct {
	Count    int       // 第几次加入（含这次）
	First    time.Time // 首次加入
	Prev     time.Time // 上一次加入，零值＝没有
	Total    int       // 邀请人累计邀请人数
	HasTotal bool
}

// recordJoin 记一次进服。inviterCodes 是邀请人现在名下的链接，用来找导入的历史底数。
func (s *logStore) recordJoin(ctx context.Context, guildID, userID string, at time.Time, h hit, inviterCodes []string) (joinRecord, error) {
	var rec joinRecord
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return rec, err
	}
	defer tx.Rollback()
	var n int
	var first, last int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MIN(joined_at),0), COALESCE(MAX(joined_at),0) FROM invitelog_joins WHERE guild_id=? AND user_id=? AND joined_at<>?`,
		guildID, userID, unix(at)).Scan(&n, &first, &last); err != nil {
		return rec, err
	}
	guess := 0
	if h.Guess {
		guess = 1
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO invitelog_joins(guild_id,user_id,joined_at,source,code,inviter_id,inviter_name,guess) VALUES(?,?,?,?,?,?,?,?)`,
		guildID, userID, unix(at), h.Source, h.Code, h.InviterID, h.InviterName, guess)
	if err != nil {
		return rec, err
	}
	fresh, _ := res.RowsAffected() // 0＝同一条进服事件来了两次，不重复算
	rec.Count = n + 1
	rec.First = at
	if n > 0 {
		rec.Prev = fromUnix(last)
		if f := fromUnix(first); f.Before(at) {
			rec.First = f
		}
	}
	if h.Source == srcInvite && h.InviterID != "" {
		total, err := inviterTotal(ctx, tx, guildID, h.InviterID, h.InviterName, append(inviterCodes, h.Code))
		if err != nil {
			return rec, err
		}
		// 只算第一次进服的人：反复退了再进的不给邀请人重复加
		if n == 0 && fresh > 0 {
			total++
			if _, err := tx.ExecContext(ctx, `UPDATE invitelog_inviters SET counted=counted+1 WHERE guild_id=? AND inviter_id=?`, guildID, h.InviterID); err != nil {
				return rec, err
			}
		}
		rec.Total, rec.HasTotal = total, true
	}
	return rec, tx.Commit()
}

// inviterTotal 读邀请人的累计数（底数 + 自己数的）；第一次见到这位邀请人时，用他名下链接里导入的最大底数建一行。
func inviterTotal(ctx context.Context, tx *sql.Tx, guildID, inviterID, name string, codes []string) (int, error) {
	var total int
	err := tx.QueryRowContext(ctx, `SELECT base+counted FROM invitelog_inviters WHERE guild_id=? AND inviter_id=?`, guildID, inviterID).Scan(&total)
	if err == nil {
		if name != "" {
			_, err = tx.ExecContext(ctx, `UPDATE invitelog_inviters SET name=? WHERE guild_id=? AND inviter_id=? AND name<>?`, name, guildID, inviterID, name)
		}
		return total, err
	}
	if err != sql.ErrNoRows {
		return 0, err
	}
	for start := 0; start < len(codes); start += 400 {
		part := codes[start:min(start+400, len(codes))]
		args := make([]any, 0, len(part)+1)
		args = append(args, guildID)
		for _, c := range part {
			args = append(args, c)
		}
		var base int
		q := `SELECT COALESCE(MAX(total),0) FROM invitelog_code_base WHERE guild_id=? AND code IN (?` + strings.Repeat(",?", len(part)-1) + `)`
		if err := tx.QueryRowContext(ctx, q, args...).Scan(&base); err != nil {
			return 0, err
		}
		total = max(total, base)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO invitelog_inviters(guild_id,inviter_id,name,base) VALUES(?,?,?,?)`, guildID, inviterID, name, total)
	return total, err
}

// leaveRecord 是记完一次退服后，播报要用的数。
type leaveRecord struct {
	Found       bool // 有没有这位成员的进服记录
	JoinedAt    time.Time
	First       time.Time
	Prev        time.Time
	Count       int
	Source      string
	Code        string
	InviterName string
	Guess       bool
	Total       int
	HasTotal    bool
}

// recordLeave 记一次退服：把最近一次进服记录标上离开时间，带回播报要用的数。
func (s *logStore) recordLeave(ctx context.Context, guildID, userID string, at time.Time) (leaveRecord, error) {
	var rec leaveRecord
	var first int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MIN(joined_at),0) FROM invitelog_joins WHERE guild_id=? AND user_id=?`,
		guildID, userID).Scan(&rec.Count, &first); err != nil {
		return rec, err
	}
	if rec.Count == 0 {
		return rec, nil
	}
	rec.Found, rec.First = true, fromUnix(first)
	rows, err := s.db.QueryContext(ctx, `SELECT id, joined_at, source, code, inviter_id, inviter_name, guess FROM invitelog_joins
		WHERE guild_id=? AND user_id=? ORDER BY joined_at DESC LIMIT 2`, guildID, userID)
	if err != nil {
		return rec, err
	}
	var id, joined int64
	var inviterID string
	for i := 0; rows.Next(); i++ {
		if i == 1 {
			var pid, pj int64
			var a, b, c, d string
			var g int
			if err := rows.Scan(&pid, &pj, &a, &b, &c, &d, &g); err != nil {
				rows.Close()
				return rec, err
			}
			rec.Prev = fromUnix(pj)
			continue
		}
		var g int
		if err := rows.Scan(&id, &joined, &rec.Source, &rec.Code, &inviterID, &rec.InviterName, &g); err != nil {
			rows.Close()
			return rec, err
		}
		rec.Guess = g == 1
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rec, err
	}
	rec.JoinedAt = fromUnix(joined)
	if _, err := s.db.ExecContext(ctx, `UPDATE invitelog_joins SET left_at=? WHERE id=?`, unix(at), id); err != nil {
		return rec, err
	}
	if rec.Source != srcInvite {
		return rec, nil
	}
	var err2 error
	switch {
	case inviterID != "":
		var name string
		err2 = s.db.QueryRowContext(ctx, `SELECT base+counted, name FROM invitelog_inviters WHERE guild_id=? AND inviter_id=?`, guildID, inviterID).Scan(&rec.Total, &name)
		if err2 == nil && name != "" {
			rec.InviterName = name
		}
	case rec.Code != "":
		// 导入的历史记录只有链接：用导入的历史底数（邀请人后来又邀请了人的话，这个数会偏小）
		err2 = s.db.QueryRowContext(ctx, `SELECT total FROM invitelog_code_base WHERE guild_id=? AND code=?`, guildID, rec.Code).Scan(&rec.Total)
	default:
		err2 = sql.ErrNoRows
	}
	if err2 == nil {
		rec.HasTotal = true
	} else if err2 != sql.ErrNoRows {
		return rec, err2
	}
	return rec, nil
}
