package contest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"sync"
)

// 赛事数据都存在 bot 的数据库里，每条记录一行、内容是 TPB 格式的 JSON。
// source 记这行是谁最后写的：tpb＝离线导入（重复导入会用 TPB 的新数据覆盖），bot＝本 bot 改过（导入不再覆盖）。
// 本 bot 删掉的投稿记一条墓碑，重复导入时不会把它导回来。
const schema = `
CREATE TABLE IF NOT EXISTS contest_settings (
  guild_id TEXT PRIMARY KEY,
  data     TEXT NOT NULL,
  source   TEXT NOT NULL DEFAULT 'bot'
);
CREATE TABLE IF NOT EXISTS contest_applications (
  id           INTEGER PRIMARY KEY,
  guild_id     TEXT NOT NULL,
  thread_id    TEXT NOT NULL DEFAULT '',
  applicant_id TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT '',
  data         TEXT NOT NULL,
  source       TEXT NOT NULL DEFAULT 'bot'
);
CREATE INDEX IF NOT EXISTS contest_applications_thread ON contest_applications(thread_id);
CREATE TABLE IF NOT EXISTS contest_channels (
  channel_id   TEXT PRIMARY KEY,
  guild_id     TEXT NOT NULL,
  applicant_id TEXT NOT NULL DEFAULT '',
  data         TEXT NOT NULL,
  source       TEXT NOT NULL DEFAULT 'bot'
);
CREATE INDEX IF NOT EXISTS contest_channels_guild ON contest_channels(guild_id);
CREATE TABLE IF NOT EXISTS contest_submissions (
  global_id      INTEGER PRIMARY KEY,
  channel_id     TEXT NOT NULL,
  contest_sub_id INTEGER NOT NULL,
  submitter_id   TEXT NOT NULL DEFAULT '',
  data           TEXT NOT NULL,
  source         TEXT NOT NULL DEFAULT 'bot'
);
CREATE INDEX IF NOT EXISTS contest_submissions_channel ON contest_submissions(channel_id);
CREATE TABLE IF NOT EXISTS contest_sync_exclusions (
  guild_id   TEXT NOT NULL,
  channel_id TEXT NOT NULL,
  PRIMARY KEY (guild_id, channel_id)
);
CREATE TABLE IF NOT EXISTS contest_platform_links (
  channel_id  TEXT PRIMARY KEY,
  booklist_id INTEGER NOT NULL,
  shown       INTEGER NOT NULL DEFAULT 0,
  updated_at  TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS contest_tombstones (
  kind TEXT NOT NULL,
  key  TEXT NOT NULL,
  PRIMARY KEY (kind, key)
);
`

const (
	srcBot = "bot"
	srcTPB = "tpb"
)

// Store 赛事数据。
type Store struct {
	db   *sql.DB
	mu   sync.Mutex // 分配编号时串行（SQLite 本来也是单写）
	once sync.Once
	err  error
}

// NewStore 用 bot 的数据库（store.Store.DB()）。
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Init 建表，可以重复调用。
func (s *Store) Init(ctx context.Context) error {
	s.once.Do(func() { _, s.err = s.db.ExecContext(ctx, schema) })
	return s.err
}

var errNotFound = errors.New("not found")

func getJSON[T any](ctx context.Context, db *sql.DB, q string, args ...any) (*T, error) {
	var raw string
	if err := db.QueryRowContext(ctx, q, args...).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	v := new(T)
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		return nil, err
	}
	return v, nil
}

func listJSON[T any](ctx context.Context, db *sql.DB, q string, args ...any) ([]*T, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*T
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		v := new(T)
		if err := json.Unmarshal([]byte(raw), v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---- 设置 ----

// Settings 没设置过返回 nil。
func (s *Store) Settings(ctx context.Context, guildID string) (*Settings, error) {
	st, err := getJSON[Settings](ctx, s.db, `SELECT data FROM contest_settings WHERE guild_id = ?`, guildID)
	if st != nil {
		st.normalize()
	}
	return st, err
}

func (s *Store) SaveSettings(ctx context.Context, st *Settings) error {
	st.UpdatedAt = nowISO()
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO contest_settings(guild_id, data, source) VALUES(?, ?, 'bot')
		ON CONFLICT(guild_id) DO UPDATE SET data = excluded.data, source = 'bot'`, st.GuildID, string(b))
	return err
}

// UpdateSettings 读出来改完写回（没有就新建一份空的）。
func (s *Store) UpdateSettings(ctx context.Context, guildID string, f func(*Settings) error) (*Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.Settings(ctx, guildID)
	if err != nil {
		return nil, err
	}
	if st == nil {
		st = &Settings{GuildID: guildID, Tracks: map[string]*Track{}, ItemsPerPage: 6, ReviewerRoles: []string{},
			ApplicationPermissionRoles: []string{}}
	}
	if err := f(st); err != nil {
		return nil, err
	}
	return st, s.SaveSettings(ctx, st)
}

// ---- 申请 ----

func (s *Store) Application(ctx context.Context, id int64) (*Application, error) {
	return getJSON[Application](ctx, s.db, `SELECT data FROM contest_applications WHERE id = ?`, id)
}

func (s *Store) ApplicationByThread(ctx context.Context, threadID string) (*Application, error) {
	return getJSON[Application](ctx, s.db, `SELECT data FROM contest_applications WHERE thread_id = ? ORDER BY id DESC LIMIT 1`, threadID)
}

func (s *Store) SaveApplication(ctx context.Context, a *Application) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO contest_applications(id, guild_id, thread_id, applicant_id, status, data, source)
		VALUES(?, ?, ?, ?, ?, ?, 'bot')
		ON CONFLICT(id) DO UPDATE SET guild_id = excluded.guild_id, thread_id = excluded.thread_id, applicant_id = excluded.applicant_id,
		  status = excluded.status, data = excluded.data, source = 'bot'`,
		a.ID, a.GuildID, a.ThreadID, a.ApplicantID, a.Status, string(b))
	return err
}

// OpenApplications 这个人还没审完（待审核、待修改）的申请有几个。
func (s *Store) OpenApplications(ctx context.Context, guildID, applicantID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM contest_applications WHERE guild_id = ? AND applicant_id = ? AND status IN (?, ?)`,
		guildID, applicantID, statusPending, statusModification).Scan(&n)
	return n, err
}

// NewApplication 分配申请编号（最大的 +1，和 TPB 一样）并保存。
func (s *Store) NewApplication(ctx context.Context, a *Application) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var maxID sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(id) FROM contest_applications`).Scan(&maxID); err != nil {
		return err
	}
	a.ID = maxID.Int64 + 1
	return s.SaveApplication(ctx, a)
}

// ---- 赛事频道 ----

func (s *Store) Channel(ctx context.Context, channelID string) (*Channel, error) {
	c, err := getJSON[Channel](ctx, s.db, `SELECT data FROM contest_channels WHERE channel_id = ?`, channelID)
	if c != nil && c.TrackID == "" {
		if st, _ := s.Settings(ctx, c.GuildID); st != nil {
			c.TrackID = st.DefaultTrackID
		}
	}
	return c, err
}

func (s *Store) Channels(ctx context.Context, guildID string) ([]*Channel, error) {
	return listJSON[Channel](ctx, s.db, `SELECT data FROM contest_channels WHERE guild_id = ? ORDER BY rowid`, guildID)
}

func (s *Store) SaveChannel(ctx context.Context, c *Channel) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO contest_channels(channel_id, guild_id, applicant_id, data, source) VALUES(?, ?, ?, ?, 'bot')
		ON CONFLICT(channel_id) DO UPDATE SET guild_id = excluded.guild_id, applicant_id = excluded.applicant_id, data = excluded.data, source = 'bot'`,
		c.ChannelID, c.GuildID, c.ApplicantID, string(b))
	return err
}

// UpdateChannel 读出来改完写回。频道不存在返回 nil, nil。
func (s *Store) UpdateChannel(ctx context.Context, channelID string, f func(*Channel)) (*Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.Channel(ctx, channelID)
	if err != nil || c == nil {
		return nil, err
	}
	f(c)
	return c, s.SaveChannel(ctx, c)
}

// ---- 投稿 ----

// Submissions 一个赛事的全部投稿（含无效的），按全局编号排。
func (s *Store) Submissions(ctx context.Context, channelID string) ([]*Submission, error) {
	return listJSON[Submission](ctx, s.db, `SELECT data FROM contest_submissions WHERE channel_id = ? ORDER BY global_id`, channelID)
}

func (s *Store) Submission(ctx context.Context, globalID int64) (*Submission, error) {
	return getJSON[Submission](ctx, s.db, `SELECT data FROM contest_submissions WHERE global_id = ?`, globalID)
}

func (s *Store) saveSubmission(ctx context.Context, sub *Submission) error {
	b, err := json.Marshal(sub)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO contest_submissions(global_id, channel_id, contest_sub_id, submitter_id, data, source)
		VALUES(?, ?, ?, ?, ?, 'bot')
		ON CONFLICT(global_id) DO UPDATE SET channel_id = excluded.channel_id, contest_sub_id = excluded.contest_sub_id,
		  submitter_id = excluded.submitter_id, data = excluded.data, source = 'bot'`,
		sub.GlobalID, sub.ContestChannelID, sub.ContestSubmissionID, sub.SubmitterID, string(b))
	return err
}

// AddSubmission 分配比赛内编号和全局编号，保存，并把全局编号记进赛事频道的投稿列表。
func (s *Store) AddSubmission(ctx context.Context, sub *Submission) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var maxG, maxC sql.NullInt64
	// 全局编号不复用删掉的（算上墓碑），免得和以后再导入的 TPB 数据撞号；比赛内编号和 TPB 一样按现存最大值 +1
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(n) FROM (SELECT MAX(global_id) AS n FROM contest_submissions
		UNION ALL SELECT MAX(CAST(key AS INTEGER)) FROM contest_tombstones WHERE kind = 'submission')`).Scan(&maxG); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(contest_sub_id) FROM contest_submissions WHERE channel_id = ?`, sub.ContestChannelID).Scan(&maxC); err != nil {
		return err
	}
	sub.GlobalID = maxG.Int64 + 1
	sub.ContestSubmissionID = maxC.Int64 + 1
	if err := s.saveSubmission(ctx, sub); err != nil {
		return err
	}
	c, err := s.Channel(ctx, sub.ContestChannelID)
	if err != nil || c == nil {
		return err
	}
	c.Submissions = append(c.Submissions, sub.GlobalID)
	c.TotalSubmissions = len(c.Submissions)
	return s.SaveChannel(ctx, c)
}

// UpdateSubmission 读出来改完写回。不存在返回 nil, nil。
func (s *Store) UpdateSubmission(ctx context.Context, globalID int64, f func(*Submission)) (*Submission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, err := s.Submission(ctx, globalID)
	if err != nil || sub == nil {
		return nil, err
	}
	f(sub)
	return sub, s.saveSubmission(ctx, sub)
}

// DeleteSubmission 删除投稿（拒稿），从赛事频道的投稿列表里去掉，并记墓碑。
func (s *Store) DeleteSubmission(ctx context.Context, globalID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, err := s.Submission(ctx, globalID)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM contest_submissions WHERE global_id = ?`, globalID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO contest_tombstones(kind, key) VALUES('submission', ?)`, strconv.FormatInt(globalID, 10)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if sub == nil {
		return nil
	}
	c, err := s.Channel(ctx, sub.ContestChannelID)
	if err != nil || c == nil {
		return err
	}
	kept := c.Submissions[:0]
	for _, id := range c.Submissions {
		if id != globalID {
			kept = append(kept, id)
		}
	}
	c.Submissions = kept
	c.TotalSubmissions = len(kept)
	return s.SaveChannel(ctx, c)
}

// ---- 书单同步排除名单 ----

func (s *Store) Exclusions(ctx context.Context, guildID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id FROM contest_sync_exclusions WHERE guild_id = ? ORDER BY rowid`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AddExclusion 返回是否新加。
func (s *Store) AddExclusion(ctx context.Context, guildID, channelID string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO contest_sync_exclusions(guild_id, channel_id) VALUES(?, ?)`, guildID, channelID)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// RemoveExclusion 返回是否原本在名单里。
func (s *Store) RemoveExclusion(ctx context.Context, guildID, channelID string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM contest_sync_exclusions WHERE guild_id = ? AND channel_id = ?`, guildID, channelID)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// ---- 统计（缓存统计指令用） ----

type counts struct{ Settings, Applications, Channels, Submissions, Exclusions int }

func (s *Store) counts(ctx context.Context) (counts, error) {
	var c counts
	for _, q := range []struct {
		table string
		dst   *int
	}{{"contest_settings", &c.Settings}, {"contest_applications", &c.Applications}, {"contest_channels", &c.Channels},
		{"contest_submissions", &c.Submissions}, {"contest_sync_exclusions", &c.Exclusions}} {
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+q.table).Scan(q.dst); err != nil {
			return c, err
		}
	}
	return c, nil
}

// validSorted 有效投稿按投稿时间从早到晚排（TPB 的 preprocessSubmissions）。
func validSorted(subs []*Submission) []*Submission {
	var out []*Submission
	for _, s := range subs {
		if s.IsValid {
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].submittedTime().Before(out[j].submittedTime()) })
	return out
}

// deleteApplication 发审核帖失败时撤掉刚分配的申请（TPB 也是这样回滚）。
func (s *Store) deleteApplication(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM contest_applications WHERE id = ?`, id)
	return err
}

// contest_platform_links：赛事频道 → 平台上的赛事书单 ID（tools/contest-platform-links 写）。
// shown＝0 表示对应关系新写或改过、频道里的作品展示还没重画过（模块启动后补画一遍，带上「📚 平台书单」按钮）。

// PlatformLink 赛事频道对应的平台书单 ID，没有为 0。
func (s *Store) PlatformLink(ctx context.Context, channelID string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT booklist_id FROM contest_platform_links WHERE channel_id = ?`, channelID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// SetPlatformLink 写对应关系；返回是否真改了（新写或书单 ID 变了，改了的标成待重画）。booklistID 为 0 删掉这条。
func (s *Store) SetPlatformLink(ctx context.Context, channelID string, booklistID int64, now string) (bool, error) {
	if booklistID <= 0 {
		res, err := s.db.ExecContext(ctx, `DELETE FROM contest_platform_links WHERE channel_id = ?`, channelID)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO contest_platform_links (channel_id, booklist_id, shown, updated_at) VALUES (?, ?, 0, ?)
		ON CONFLICT(channel_id) DO UPDATE SET booklist_id = excluded.booklist_id, shown = 0, updated_at = excluded.updated_at
		WHERE contest_platform_links.booklist_id != excluded.booklist_id`, channelID, booklistID, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// PendingPlatformLinks 对应关系改过、作品展示还没重画的频道。
func (s *Store) PendingPlatformLinks(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id FROM contest_platform_links WHERE shown = 0 ORDER BY channel_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ch string
		if err := rows.Scan(&ch); err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

// MarkPlatformLinkShown 作品展示已经按这条对应关系重画过。
func (s *Store) MarkPlatformLinkShown(ctx context.Context, channelID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE contest_platform_links SET shown = 1 WHERE channel_id = ?`, channelID)
	return err
}
