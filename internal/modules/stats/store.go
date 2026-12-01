package stats

// 数据统计只存按天的计数：哪天、哪个频道、哪个人发了几条，不存消息正文、不存消息 ID。
// 表都是这个模块自己建的（不碰 store.go 的建表语句），用 bot 同一个 SQLite 文件。

import (
	"context"
	"database/sql"
	"sync"
)

const schema = `
CREATE TABLE IF NOT EXISTS stats_user_daily (
  guild_id   TEXT NOT NULL,
  day        TEXT NOT NULL,              -- YYYY-MM-DD（北京时间）
  channel_id TEXT NOT NULL,              -- 发言所在的频道或子区
  user_id    TEXT NOT NULL,
  parent_id  TEXT NOT NULL DEFAULT '',   -- 子区所属的论坛/频道；不是子区为空
  messages   INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (guild_id, day, channel_id, user_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS stats_user_daily_chan ON stats_user_daily(guild_id, channel_id, day);
CREATE INDEX IF NOT EXISTS stats_user_daily_parent ON stats_user_daily(guild_id, parent_id, day);

CREATE TABLE IF NOT EXISTS stats_role_daily (
  guild_id TEXT NOT NULL,
  day      TEXT NOT NULL,
  role_id  TEXT NOT NULL,
  messages INTEGER NOT NULL DEFAULT 0,   -- 发言时带着这个身份组的成员发的消息数
  PRIMARY KEY (guild_id, day, role_id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS stats_member_daily (
  guild_id TEXT NOT NULL,
  day      TEXT NOT NULL,
  joins    INTEGER NOT NULL DEFAULT 0,
  leaves   INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (guild_id, day)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS stats_thread_daily (
  guild_id  TEXT NOT NULL,
  day       TEXT NOT NULL,
  parent_id TEXT NOT NULL,               -- 新帖/新子区所在的论坛或频道
  threads   INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (guild_id, day, parent_id)
) WITHOUT ROWID;

-- 每个服务器 bot 开始自己记录的第一天。离线导入只导这天以前的，避免和实时记录重复。
CREATE TABLE IF NOT EXISTS stats_meta (
  guild_id  TEXT PRIMARY KEY,
  first_day TEXT NOT NULL
);
`

type statsStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func newStatsStore(db *sql.DB) *statsStore { return &statsStore{db: db} }

func (s *statsStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

// ---- 写 ----

type userKey struct{ Guild, Day, Channel, User string }
type roleKey struct{ Guild, Day, Role string }
type dayKey struct{ Guild, Day string }
type threadKey struct{ Guild, Day, Parent string }

// batch 是一批增量。实时记录和离线导入都用它写库。
type batch struct {
	Users   map[userKey]int
	Parents map[string]string // 频道 → 所属论坛/频道（只有子区有）
	Roles   map[roleKey]int
	Joins   map[dayKey]int
	Leaves  map[dayKey]int
	Threads map[threadKey]int
}

func newBatch() *batch {
	return &batch{Users: map[userKey]int{}, Parents: map[string]string{}, Roles: map[roleKey]int{},
		Joins: map[dayKey]int{}, Leaves: map[dayKey]int{}, Threads: map[threadKey]int{}}
}

func (b *batch) empty() bool {
	return len(b.Users) == 0 && len(b.Roles) == 0 && len(b.Joins) == 0 && len(b.Leaves) == 0 && len(b.Threads) == 0
}

// merge 把 o 并进 b（落库失败时放回去用）。
func (b *batch) merge(o *batch) {
	for k, v := range o.Users {
		b.Users[k] += v
	}
	for k, v := range o.Parents {
		if v != "" {
			b.Parents[k] = v
		}
	}
	for k, v := range o.Roles {
		b.Roles[k] += v
	}
	for k, v := range o.Joins {
		b.Joins[k] += v
	}
	for k, v := range o.Leaves {
		b.Leaves[k] += v
	}
	for k, v := range o.Threads {
		b.Threads[k] += v
	}
}

// guildDays 这批数据涉及的服务器和最早的一天（记 first_day 用）。
func (b *batch) guildDays() map[string]string {
	out := map[string]string{}
	add := func(g, d string) {
		if cur, ok := out[g]; !ok || d < cur {
			out[g] = d
		}
	}
	for k := range b.Users {
		add(k.Guild, k.Day)
	}
	for k := range b.Roles {
		add(k.Guild, k.Day)
	}
	for k := range b.Joins {
		add(k.Guild, k.Day)
	}
	for k := range b.Leaves {
		add(k.Guild, k.Day)
	}
	for k := range b.Threads {
		add(k.Guild, k.Day)
	}
	return out
}

// write 在一个事务里把一批增量累加进去。markStart 为 true 时记下各服务器开始记录的日子（只记第一次）。
func (s *statsStore) write(ctx context.Context, b *batch, markStart bool) error {
	if err := s.init(); err != nil {
		return err
	}
	if b.empty() {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	exec := func(q string, args ...any) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}
	for k, n := range b.Users {
		if err := exec(`INSERT INTO stats_user_daily(guild_id,day,channel_id,user_id,parent_id,messages) VALUES(?,?,?,?,?,?)
ON CONFLICT(guild_id,day,channel_id,user_id) DO UPDATE SET messages=messages+excluded.messages,
  parent_id=CASE WHEN excluded.parent_id<>'' THEN excluded.parent_id ELSE parent_id END`,
			k.Guild, k.Day, k.Channel, k.User, b.Parents[k.Channel], n); err != nil {
			return err
		}
	}
	for k, n := range b.Roles {
		if err := exec(`INSERT INTO stats_role_daily(guild_id,day,role_id,messages) VALUES(?,?,?,?)
ON CONFLICT(guild_id,day,role_id) DO UPDATE SET messages=messages+excluded.messages`, k.Guild, k.Day, k.Role, n); err != nil {
			return err
		}
	}
	for k, n := range b.Joins {
		if err := exec(`INSERT INTO stats_member_daily(guild_id,day,joins) VALUES(?,?,?)
ON CONFLICT(guild_id,day) DO UPDATE SET joins=joins+excluded.joins`, k.Guild, k.Day, n); err != nil {
			return err
		}
	}
	for k, n := range b.Leaves {
		if err := exec(`INSERT INTO stats_member_daily(guild_id,day,leaves) VALUES(?,?,?)
ON CONFLICT(guild_id,day) DO UPDATE SET leaves=leaves+excluded.leaves`, k.Guild, k.Day, n); err != nil {
			return err
		}
	}
	for k, n := range b.Threads {
		if err := exec(`INSERT INTO stats_thread_daily(guild_id,day,parent_id,threads) VALUES(?,?,?,?)
ON CONFLICT(guild_id,day,parent_id) DO UPDATE SET threads=threads+excluded.threads`, k.Guild, k.Day, k.Parent, n); err != nil {
			return err
		}
	}
	if markStart {
		for g, d := range b.guildDays() {
			if err := exec(`INSERT OR IGNORE INTO stats_meta(guild_id, first_day) VALUES(?,?)`, g, d); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// prune 删掉 before（不含）以前的数据。返回删了几行。
func (s *statsStore) prune(ctx context.Context, before string) (int64, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	var total int64
	for _, t := range []string{"stats_user_daily", "stats_role_daily", "stats_member_daily", "stats_thread_daily"} {
		res, err := s.db.ExecContext(ctx, `DELETE FROM `+t+` WHERE day < ?`, before)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
	}
	return total, nil
}

// firstDay 这个服务器从哪天开始实时记录，没记过返回空。
func (s *statsStore) firstDay(ctx context.Context, guildID string) (string, error) {
	if err := s.init(); err != nil {
		return "", err
	}
	var d string
	err := s.db.QueryRowContext(ctx, `SELECT first_day FROM stats_meta WHERE guild_id=?`, guildID).Scan(&d)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return d, err
}

// ---- 读 ----

// scope 查哪些发言。
type scope struct {
	Mode    int    // scopeAll 全服；scopeTree 某频道/论坛和它下面的子区；scopeExact 只这一个频道/子区
	Channel string // scopeTree、scopeExact 时的频道 ID
}

const (
	scopeAll = iota
	scopeTree
	scopeExact
)

// where 返回 stats_user_daily 的筛选条件（不含 WHERE 关键字）和参数。
func (sc scope) where(guildID, from, to string) (string, []any) {
	cond := "guild_id=? AND day>=? AND day<=?"
	args := []any{guildID, from, to}
	switch sc.Mode {
	case scopeTree:
		cond += " AND (channel_id=? OR parent_id=?)"
		args = append(args, sc.Channel, sc.Channel)
	case scopeExact:
		cond += " AND channel_id=?"
		args = append(args, sc.Channel)
	}
	return cond, args
}

type totals struct {
	Messages int
	Speakers int
}

func (s *statsStore) totals(ctx context.Context, guildID string, sc scope, from, to string) (totals, error) {
	if err := s.init(); err != nil {
		return totals{}, err
	}
	cond, args := sc.where(guildID, from, to)
	var t totals
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(messages),0), COUNT(DISTINCT user_id) FROM stats_user_daily WHERE `+cond, args...).
		Scan(&t.Messages, &t.Speakers)
	return t, err
}

type ranked struct {
	ID       string
	Messages int
	Speakers int
}

// topUsers 发言最多的 n 个人。
func (s *statsStore) topUsers(ctx context.Context, guildID string, sc scope, from, to string, n int) ([]ranked, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	cond, args := sc.where(guildID, from, to)
	q := `SELECT user_id, SUM(messages) AS m FROM stats_user_daily WHERE ` + cond + ` GROUP BY user_id ORDER BY m DESC, user_id LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, append(args, n)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ranked
	for rows.Next() {
		var r ranked
		if err := rows.Scan(&r.ID, &r.Messages); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// topChannels 全服发言最多的 n 个频道。子区并进它所属的论坛/频道算。
func (s *statsStore) topChannels(ctx context.Context, guildID, from, to string, n int) ([]ranked, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT CASE WHEN parent_id<>'' THEN parent_id ELSE channel_id END AS c,
  SUM(messages) AS m, COUNT(DISTINCT user_id)
FROM stats_user_daily WHERE guild_id=? AND day>=? AND day<=? GROUP BY c ORDER BY m DESC, c LIMIT ?`, guildID, from, to, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ranked
	for rows.Next() {
		var r ranked
		if err := rows.Scan(&r.ID, &r.Messages, &r.Speakers); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type dayRow struct {
	Day      string
	Messages int
	Speakers int
	Threads  int
}

// daily 按天的发言数、发言人数，没有数据的日子也列出来（填 0）。threadParent 不为空时附上这天的新帖数。
func (s *statsStore) daily(ctx context.Context, guildID string, sc scope, days []string, threadParent string) ([]dayRow, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	if len(days) == 0 {
		return nil, nil
	}
	from, to := days[0], days[len(days)-1]
	cond, args := sc.where(guildID, from, to)
	rows, err := s.db.QueryContext(ctx, `SELECT day, SUM(messages), COUNT(DISTINCT user_id) FROM stats_user_daily WHERE `+cond+` GROUP BY day`, args...)
	if err != nil {
		return nil, err
	}
	got := map[string]dayRow{}
	for rows.Next() {
		var r dayRow
		if err := rows.Scan(&r.Day, &r.Messages, &r.Speakers); err != nil {
			rows.Close()
			return nil, err
		}
		got[r.Day] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if threadParent != "" {
		trs, err := s.db.QueryContext(ctx, `SELECT day, threads FROM stats_thread_daily WHERE guild_id=? AND parent_id=? AND day>=? AND day<=?`,
			guildID, threadParent, from, to)
		if err != nil {
			return nil, err
		}
		for trs.Next() {
			var d string
			var n int
			if err := trs.Scan(&d, &n); err != nil {
				trs.Close()
				return nil, err
			}
			r := got[d]
			r.Threads = n
			got[d] = r
		}
		trs.Close()
	}
	out := make([]dayRow, 0, len(days))
	for _, d := range days {
		r := got[d]
		r.Day = d
		out = append(out, r)
	}
	return out, nil
}

// newThreads 新帖/新子区数。parent 为空时算全服。
func (s *statsStore) newThreads(ctx context.Context, guildID, parent, from, to string) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	q := `SELECT COALESCE(SUM(threads),0) FROM stats_thread_daily WHERE guild_id=? AND day>=? AND day<=?`
	args := []any{guildID, from, to}
	if parent != "" {
		q += ` AND parent_id=?`
		args = append(args, parent)
	}
	var n int
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// memberFlow 新加入、离开人数。
func (s *statsStore) memberFlow(ctx context.Context, guildID, from, to string) (joins, leaves int, err error) {
	if err := s.init(); err != nil {
		return 0, 0, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(joins),0), COALESCE(SUM(leaves),0) FROM stats_member_daily WHERE guild_id=? AND day>=? AND day<=?`,
		guildID, from, to).Scan(&joins, &leaves)
	return
}

// roleMessages 各身份组成员的发言数。
func (s *statsStore) roleMessages(ctx context.Context, guildID, from, to string) (map[string]int, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT role_id, SUM(messages) FROM stats_role_daily WHERE guild_id=? AND day>=? AND day<=? GROUP BY role_id`,
		guildID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
