package voting

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// 投票和每个人的票都存在 bot 的数据库里：重启后按钮照样能用，到期照样结算。
const schema = `
CREATE TABLE IF NOT EXISTS voting_polls (
  id            TEXT PRIMARY KEY,
  guild_id      TEXT NOT NULL,
  channel_id    TEXT NOT NULL,
  message_id    TEXT NOT NULL DEFAULT '',
  title         TEXT NOT NULL,
  options       TEXT NOT NULL,            -- JSON 数组
  allowed_roles TEXT NOT NULL DEFAULT '[]',
  anonymous     INTEGER NOT NULL DEFAULT 0,
  realtime      INTEGER NOT NULL DEFAULT 1,
  created_by    TEXT NOT NULL,
  created_at    INTEGER NOT NULL,
  end_at        INTEGER NOT NULL,
  status        TEXT NOT NULL DEFAULT 'open',  -- open 进行中 / closed 已结算
  closed_at     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS voting_polls_due ON voting_polls(status, end_at);

CREATE TABLE IF NOT EXISTS voting_ballots (
  vote_id    TEXT NOT NULL,
  user_id    TEXT NOT NULL,
  option_idx INTEGER NOT NULL,
  voted_at   INTEGER NOT NULL,
  PRIMARY KEY (vote_id, user_id)
);
`

var (
	errNotFound = errors.New("投票不存在或已过期")
	errEnded    = errors.New("投票已结束")
)

type voteStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func (s *voteStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

func newVoteID(now time.Time) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "vote_" + strconv.FormatInt(now.UnixMilli(), 36) + "_" + hex.EncodeToString(b)
}

func (s *voteStore) create(ctx context.Context, v *Vote) error {
	if err := s.init(); err != nil {
		return err
	}
	opts, _ := json.Marshal(v.Options)
	roles, _ := json.Marshal(append([]string{}, v.Roles...))
	status := v.Status
	if status == "" {
		status = statusOpen
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO voting_polls(id,guild_id,channel_id,message_id,title,options,allowed_roles,anonymous,realtime,created_by,created_at,end_at,status)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		v.ID, v.GuildID, v.ChannelID, v.MessageID, v.Title, string(opts), string(roles), v.Anonymous, v.RealTime,
		v.CreatedBy, v.CreatedAt.Unix(), v.EndAt.Unix(), status)
	return err
}

func (s *voteStore) setMessage(ctx context.Context, id, messageID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE voting_polls SET message_id=? WHERE id=?`, messageID, id)
	return err
}

func (s *voteStore) remove(ctx context.Context, id string) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM voting_ballots WHERE vote_id=?`, id)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM voting_polls WHERE id=?`, id)
}

const voteCols = `id,guild_id,channel_id,message_id,title,options,allowed_roles,anonymous,realtime,created_by,created_at,end_at,status`

func scanVote(sc interface{ Scan(...any) error }) (*Vote, error) {
	var v Vote
	var opts, roles string
	var created, end int64
	if err := sc.Scan(&v.ID, &v.GuildID, &v.ChannelID, &v.MessageID, &v.Title, &opts, &roles, &v.Anonymous, &v.RealTime,
		&v.CreatedBy, &created, &end, &v.Status); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(opts), &v.Options); err != nil {
		return nil, fmt.Errorf("投票 %s 的选项读不出来：%w", v.ID, err)
	}
	_ = json.Unmarshal([]byte(roles), &v.Roles)
	v.CreatedAt, v.EndAt = time.Unix(created, 0), time.Unix(end, 0)
	return &v, nil
}

// get 找不到返回 errNotFound。
func (s *voteStore) get(ctx context.Context, id string) (*Vote, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	v, err := scanVote(s.db.QueryRowContext(ctx, `SELECT `+voteCols+` FROM voting_polls WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	return v, err
}

// due 到期还没结算的投票。
func (s *voteStore) due(ctx context.Context, now time.Time) ([]*Vote, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+voteCols+` FROM voting_polls WHERE status='open' AND end_at<=? ORDER BY end_at LIMIT 100`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Vote
	for rows.Next() {
		v, err := scanVote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// close 把投票标成已结算。只有第一次返回 true，保证结果只公布一次。
func (s *voteStore) close(ctx context.Context, id string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE voting_polls SET status='closed', closed_at=? WHERE id=? AND status='open'`, now.Unix(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// cast 投一票。prev 是之前投的选项（-1＝没投过）；点同一个选项就是取消（canceled）。
// 投票不存在返回 errNotFound，已到期或已结算返回 errEnded。
func (s *voteStore) cast(ctx context.Context, voteID, userID string, idx int, now time.Time) (prev int, canceled bool, err error) {
	if err := s.init(); err != nil {
		return -1, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return -1, false, err
	}
	defer tx.Rollback()
	var status string
	var end int64
	err = tx.QueryRowContext(ctx, `SELECT status, end_at FROM voting_polls WHERE id=?`, voteID).Scan(&status, &end)
	if errors.Is(err, sql.ErrNoRows) {
		return -1, false, errNotFound
	}
	if err != nil {
		return -1, false, err
	}
	if status != statusOpen || end < now.Unix() {
		return -1, false, errEnded
	}
	prev = -1
	err = tx.QueryRowContext(ctx, `SELECT option_idx FROM voting_ballots WHERE vote_id=? AND user_id=?`, voteID, userID).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return -1, false, err
	}
	if prev == idx {
		if _, err := tx.ExecContext(ctx, `DELETE FROM voting_ballots WHERE vote_id=? AND user_id=?`, voteID, userID); err != nil {
			return prev, false, err
		}
		return prev, true, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO voting_ballots(vote_id,user_id,option_idx,voted_at) VALUES(?,?,?,?)
ON CONFLICT(vote_id,user_id) DO UPDATE SET option_idx=excluded.option_idx, voted_at=excluded.voted_at`,
		voteID, userID, idx, now.UnixMilli()); err != nil {
		return prev, false, err
	}
	return prev, false, tx.Commit()
}

// tally 每个选项的投票人，按投票先后。
func (s *voteStore) tally(ctx context.Context, v *Vote) (tally, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, option_idx FROM voting_ballots WHERE vote_id=? ORDER BY voted_at, rowid`, v.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	t := make(tally, len(v.Options))
	for rows.Next() {
		var uid string
		var idx int
		if err := rows.Scan(&uid, &idx); err != nil {
			return nil, err
		}
		if idx >= 0 && idx < len(t) {
			t[idx] = append(t[idx], uid)
		}
	}
	return t, rows.Err()
}

// ---- 从 TPB 导入 ----

// tpbVote 是 TPB 的 votes.json 里一场投票的样子。
type tpbVote struct {
	VoteID      string              `json:"voteId"`
	Title       string              `json:"title"`
	Options     []string            `json:"options"`
	Roles       []string            `json:"allowedRoles"`
	EndTime     time.Time           `json:"endTime"`
	Anonymous   bool                `json:"isAnonymous"`
	RealTime    bool                `json:"isRealTime"`
	ChannelID   string              `json:"channelId"`
	GuildID     string              `json:"guildId"`
	CreatedBy   string              `json:"createdBy"`
	Votes       map[string][]string `json:"votes"`
	CreatedAt   time.Time           `json:"createdAt"`
	MessageID   string              `json:"messageId"`
	IsProcessed bool                `json:"isProcessed"`
}

// importTPB 把 TPB 的 votes.json 导进来。已经有的投票（按 ID）跳过，所以可以重复执行。
// 只导 keepGuild 认可的服务器；TPB 已经公布过结果的标成已结算，不会再公布一次。
func (s *voteStore) importTPB(ctx context.Context, data []byte, keepGuild func(string) bool) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	var all map[string]tpbVote
	if err := json.Unmarshal(data, &all); err != nil {
		return 0, fmt.Errorf("votes.json 格式不对：%w", err)
	}
	n := 0
	for id, tv := range all {
		if tv.VoteID == "" {
			tv.VoteID = id
		}
		if !voteIDPattern.MatchString(tv.VoteID) || len(tv.Options) < 2 || !keepGuild(tv.GuildID) {
			continue
		}
		if _, err := s.get(ctx, tv.VoteID); err == nil {
			continue
		}
		v := &Vote{ID: tv.VoteID, GuildID: tv.GuildID, ChannelID: tv.ChannelID, MessageID: tv.MessageID, Title: tv.Title,
			Options: tv.Options, Roles: tv.Roles, Anonymous: tv.Anonymous, RealTime: tv.RealTime, CreatedBy: tv.CreatedBy,
			CreatedAt: tv.CreatedAt, EndAt: tv.EndTime, Status: statusOpen}
		if tv.IsProcessed {
			v.Status = statusClosed
		}
		if err := s.create(ctx, v); err != nil {
			return n, err
		}
		seq := v.CreatedAt.UnixMilli()
		for idx, opt := range tv.Options {
			for _, uid := range tv.Votes[opt] {
				seq++
				if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO voting_ballots(vote_id,user_id,option_idx,voted_at) VALUES(?,?,?,?)`,
					v.ID, uid, idx, seq); err != nil {
					return n, err
				}
			}
		}
		n++
	}
	return n, nil
}
