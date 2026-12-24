package rotation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// 轮替配置、场次、回答、面板位置、申请记录、现任名单、蛙人设置和冷却都存在 bot 的数据库里：
// 重启不丢，错过的到点任务恢复后补做。
const schema = `
CREATE TABLE IF NOT EXISTS rotation_configs (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  guild_id         TEXT NOT NULL,
  role_id          TEXT NOT NULL,
  capacity         INTEGER NOT NULL,
  schedule_day     INTEGER NOT NULL DEFAULT 15,
  schedule_time    TEXT NOT NULL DEFAULT '09:00',
  timezone         TEXT NOT NULL DEFAULT 'Asia/Shanghai',
  inquiry_hours    INTEGER NOT NULL DEFAULT 48,
  min_tenure_days  INTEGER NOT NULL DEFAULT 0,
  enabled          INTEGER NOT NULL DEFAULT 1,
  next_run_at      INTEGER NOT NULL,
  notify_channels  TEXT NOT NULL DEFAULT '[]',
  recruit_channels TEXT NOT NULL DEFAULT '[]',
  conflict_roles   TEXT NOT NULL DEFAULT '[]',
  created_by       TEXT NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL,
  UNIQUE (guild_id, role_id)
);

CREATE TABLE IF NOT EXISTS rotation_rounds (
  id                    INTEGER PRIMARY KEY AUTOINCREMENT,
  config_id             INTEGER NOT NULL,
  guild_id              TEXT NOT NULL,
  role_id               TEXT NOT NULL,
  cycle_key             TEXT NOT NULL,
  status                TEXT NOT NULL,
  opened_at             INTEGER NOT NULL,
  inquiry_deadline      INTEGER NOT NULL DEFAULT 0,
  recruitment_opened_at INTEGER NOT NULL DEFAULT 0,
  closed_at             INTEGER NOT NULL DEFAULT 0,
  vacancies_at_open     INTEGER NOT NULL DEFAULT 0,
  created_by            TEXT NOT NULL DEFAULT '',
  error                 TEXT NOT NULL DEFAULT '',
  UNIQUE (config_id, cycle_key)
);
CREATE INDEX IF NOT EXISTS rotation_rounds_status ON rotation_rounds(status, inquiry_deadline);

CREATE TABLE IF NOT EXISTS rotation_participants (
  round_id     INTEGER NOT NULL,
  user_id      TEXT NOT NULL,
  response     TEXT NOT NULL DEFAULT '',
  responded_at INTEGER NOT NULL DEFAULT 0,
  removed_at   INTEGER NOT NULL DEFAULT 0,
  remove_error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (round_id, user_id)
);

CREATE TABLE IF NOT EXISTS rotation_messages (
  round_id       INTEGER NOT NULL,
  phase          TEXT NOT NULL,
  destination_id TEXT NOT NULL,
  channel_id     TEXT NOT NULL,
  message_id     TEXT NOT NULL,
  PRIMARY KEY (round_id, phase, destination_id)
);

CREATE TABLE IF NOT EXISTS rotation_applications (
  round_id   INTEGER NOT NULL,
  user_id    TEXT NOT NULL,
  applied_at INTEGER NOT NULL,
  PRIMARY KEY (round_id, user_id)
);

CREATE TABLE IF NOT EXISTS rotation_members (
  guild_id TEXT NOT NULL,
  role_id  TEXT NOT NULL,
  user_id  TEXT NOT NULL,
  is_bot   INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (guild_id, role_id, user_id)
);

CREATE TABLE IF NOT EXISTS rotation_settings (
  guild_id      TEXT PRIMARY KEY,
  frog_role_set INTEGER NOT NULL DEFAULT 0,
  frog_role_id  TEXT NOT NULL DEFAULT '',
  frog_cooldown INTEGER NOT NULL DEFAULT 0,
  updated_by    TEXT NOT NULL DEFAULT '',
  updated_at    INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS rotation_frog_calls (
  guild_id       TEXT NOT NULL,
  user_id        TEXT NOT NULL,
  last_called_at INTEGER NOT NULL,
  PRIMARY KEY (guild_id, user_id)
);

CREATE TABLE IF NOT EXISTS rotation_audit (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  guild_id   TEXT NOT NULL,
  config_id  INTEGER NOT NULL DEFAULT 0,
  round_id   INTEGER NOT NULL DEFAULT 0,
  actor_id   TEXT NOT NULL DEFAULT '',
  user_id    TEXT NOT NULL DEFAULT '',
  event      TEXT NOT NULL,
  detail     TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS rotation_audit_guild ON rotation_audit(guild_id, created_at DESC);
`

// 场次状态。
const (
	statusInquiry    = "inquiry"
	statusRecruiting = "recruiting"
	statusClosed     = "closed"
	statusFailed     = "failed"

	respKeep  = "keep"
	respLeave = "leave"

	phaseInquiry = "inquiry"
	phaseRecruit = "recruitment"

	kindNotify  = "notification"
	kindRecruit = "recruitment"
)

var errNoConfig = errors.New("该身份组没有轮替配置")

// Config 一个被轮替身份组的配置。
type Config struct {
	ID              int64
	GuildID         string
	RoleID          string
	Capacity        int
	ScheduleDay     int
	ScheduleTime    string
	Timezone        string
	InquiryHours    int
	MinTenureDays   int
	Enabled         bool
	NextRunAt       time.Time
	NotifyChannels  []string
	RecruitChannels []string
	ConflictRoles   []string
	CreatedBy       string
}

// Round 一轮问询（和接着的招募）。
type Round struct {
	ID                  int64
	ConfigID            int64
	GuildID             string
	RoleID              string
	CycleKey            string
	Status              string
	OpenedAt            time.Time
	InquiryDeadline     time.Time
	RecruitmentOpenedAt time.Time
	ClosedAt            time.Time
	VacanciesAtOpen     int
	CreatedBy           string
	Error               string
}

type Participant struct {
	UserID      string
	Response    string
	RespondedAt time.Time
	RemovedAt   time.Time
	RemoveError string
}

type PanelMsg struct {
	Phase         string
	DestinationID string // 配置里的频道（论坛就是论坛本身）
	ChannelID     string // 实际发出的频道（论坛就是新建的帖子）
	MessageID     string
}

type AuditRow struct {
	ConfigID  int64
	RoundID   int64
	ActorID   string
	UserID    string
	Event     string
	Detail    string
	CreatedAt time.Time
}

// FrogSettings 蛙人呼叫设置。RoleSet＝数据库里设置过（包括清除）；没设置过就用配置文件的初始值。
type FrogSettings struct {
	RoleSet  bool
	RoleID   string
	Cooldown time.Duration // 0＝没设置过
}

type rstore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func newStore(db *sql.DB) *rstore { return &rstore{db: db} }

func (s *rstore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

func toJSON(v []string) string {
	if v == nil {
		v = []string{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func fromJSON(s string) []string {
	var out []string
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

func ts(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromTS(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.UnixMilli(n)
}

// ---- 配置 ----

const configCols = `id,guild_id,role_id,capacity,schedule_day,schedule_time,timezone,inquiry_hours,min_tenure_days,enabled,next_run_at,notify_channels,recruit_channels,conflict_roles,created_by`

func scanConfig(sc interface{ Scan(...any) error }) (*Config, error) {
	var c Config
	var next int64
	var notify, recruit, conflict string
	if err := sc.Scan(&c.ID, &c.GuildID, &c.RoleID, &c.Capacity, &c.ScheduleDay, &c.ScheduleTime, &c.Timezone, &c.InquiryHours,
		&c.MinTenureDays, &c.Enabled, &next, &notify, &recruit, &conflict, &c.CreatedBy); err != nil {
		return nil, err
	}
	c.NextRunAt = fromTS(next)
	c.NotifyChannels, c.RecruitChannels, c.ConflictRoles = fromJSON(notify), fromJSON(recruit), fromJSON(conflict)
	return &c, nil
}

func (s *rstore) createConfig(ctx context.Context, c *Config, now time.Time) (*Config, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO rotation_configs(guild_id,role_id,capacity,schedule_day,schedule_time,timezone,inquiry_hours,min_tenure_days,enabled,next_run_at,notify_channels,recruit_channels,conflict_roles,created_by,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, c.GuildID, c.RoleID, c.Capacity, c.ScheduleDay, c.ScheduleTime, c.Timezone, c.InquiryHours,
		c.MinTenureDays, c.Enabled, ts(c.NextRunAt), toJSON(c.NotifyChannels), toJSON(c.RecruitChannels), toJSON(c.ConflictRoles),
		c.CreatedBy, now.Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.configByID(ctx, id)
}

func (s *rstore) saveConfig(ctx context.Context, c *Config) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE rotation_configs SET capacity=?,schedule_day=?,schedule_time=?,timezone=?,inquiry_hours=?,min_tenure_days=?,enabled=?,next_run_at=?,
notify_channels=?,recruit_channels=?,conflict_roles=?,updated_at=? WHERE id=?`, c.Capacity, c.ScheduleDay, c.ScheduleTime, c.Timezone,
		c.InquiryHours, c.MinTenureDays, c.Enabled, ts(c.NextRunAt), toJSON(c.NotifyChannels), toJSON(c.RecruitChannels), toJSON(c.ConflictRoles),
		time.Now().Unix(), c.ID)
	return err
}

func (s *rstore) deleteConfig(ctx context.Context, id int64) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM rotation_configs WHERE id=?`, id)
	return err
}

func (s *rstore) configByID(ctx context.Context, id int64) (*Config, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	c, err := scanConfig(s.db.QueryRowContext(ctx, `SELECT `+configCols+` FROM rotation_configs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoConfig
	}
	return c, err
}

func (s *rstore) configByRole(ctx context.Context, guildID, roleID string) (*Config, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	c, err := scanConfig(s.db.QueryRowContext(ctx, `SELECT `+configCols+` FROM rotation_configs WHERE guild_id=? AND role_id=?`, guildID, roleID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoConfig
	}
	return c, err
}

// listConfigs guildID 为空＝所有服务器；onlyEnabled＝只要开了自动执行的。
func (s *rstore) listConfigs(ctx context.Context, guildID string, onlyEnabled bool) ([]*Config, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	q := `SELECT ` + configCols + ` FROM rotation_configs WHERE (?='' OR guild_id=?)`
	if onlyEnabled {
		q += ` AND enabled=1`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY id`, guildID, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Config
	for rows.Next() {
		c, err := scanConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- 场次 ----

const roundCols = `id,config_id,guild_id,role_id,cycle_key,status,opened_at,inquiry_deadline,recruitment_opened_at,closed_at,vacancies_at_open,created_by,error`

func scanRound(sc interface{ Scan(...any) error }) (*Round, error) {
	var r Round
	var opened, deadline, recruit, closed int64
	if err := sc.Scan(&r.ID, &r.ConfigID, &r.GuildID, &r.RoleID, &r.CycleKey, &r.Status, &opened, &deadline, &recruit, &closed,
		&r.VacanciesAtOpen, &r.CreatedBy, &r.Error); err != nil {
		return nil, err
	}
	r.OpenedAt, r.InquiryDeadline, r.RecruitmentOpenedAt, r.ClosedAt = fromTS(opened), fromTS(deadline), fromTS(recruit), fromTS(closed)
	return &r, nil
}

// createRound 新建一个场次，问询场次同时写入成员快照。
func (s *rstore) createRound(ctx context.Context, r *Round, participants []string) (*Round, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO rotation_rounds(config_id,guild_id,role_id,cycle_key,status,opened_at,inquiry_deadline,recruitment_opened_at,vacancies_at_open,created_by)
VALUES(?,?,?,?,?,?,?,?,?,?)`, r.ConfigID, r.GuildID, r.RoleID, r.CycleKey, r.Status, ts(r.OpenedAt), ts(r.InquiryDeadline),
		ts(r.RecruitmentOpenedAt), r.VacanciesAtOpen, r.CreatedBy)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	for _, u := range participants {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO rotation_participants(round_id,user_id) VALUES(?,?)`, id, u); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.round(ctx, id)
}

// reopenFailed 本周期失败的场次重新开始问询（每月最多一个场次）。
func (s *rstore) reopenFailed(ctx context.Context, id int64, deadline time.Time) (*Round, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE rotation_rounds SET status=?,inquiry_deadline=?,closed_at=0,error='' WHERE id=? AND status=?`,
		statusInquiry, ts(deadline), id, statusFailed); err != nil {
		return nil, err
	}
	return s.round(ctx, id)
}

func (s *rstore) round(ctx context.Context, id int64) (*Round, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	r, err := scanRound(s.db.QueryRowContext(ctx, `SELECT `+roundCols+` FROM rotation_rounds WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (s *rstore) roundByCycle(ctx context.Context, configID int64, cycle string) (*Round, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	r, err := scanRound(s.db.QueryRowContext(ctx, `SELECT `+roundCols+` FROM rotation_rounds WHERE config_id=? AND cycle_key=?`, configID, cycle))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// activeRound 这个配置正在问询或招募的场次，没有返回 nil。
func (s *rstore) activeRound(ctx context.Context, configID int64) (*Round, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	r, err := scanRound(s.db.QueryRowContext(ctx, `SELECT `+roundCols+` FROM rotation_rounds WHERE config_id=? AND status IN (?,?) ORDER BY id DESC LIMIT 1`,
		configID, statusInquiry, statusRecruiting))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (s *rstore) roundsByStatus(ctx context.Context, status string) ([]*Round, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+roundCols+` FROM rotation_rounds WHERE status=? ORDER BY id`, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Round
	for rows.Next() {
		r, err := scanRound(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// setRoundStatus 改场次状态。closedAt / recruitAt 为零值时不改。
func (s *rstore) setRoundStatus(ctx context.Context, id int64, status string, closedAt, recruitAt time.Time, vacancies int, errText string) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE rotation_rounds SET status=?,
closed_at=CASE WHEN ?=0 THEN closed_at ELSE ? END,
recruitment_opened_at=CASE WHEN ?=0 THEN recruitment_opened_at ELSE ? END,
vacancies_at_open=CASE WHEN ?<0 THEN vacancies_at_open ELSE ? END,
error=? WHERE id=?`, status, ts(closedAt), ts(closedAt), ts(recruitAt), ts(recruitAt), vacancies, vacancies, errText, id)
	return err
}

// ---- 回答 ----

func (s *rstore) participant(ctx context.Context, roundID int64, userID string) (*Participant, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	var p Participant
	var at, removed int64
	err := s.db.QueryRowContext(ctx, `SELECT user_id,response,responded_at,removed_at,remove_error FROM rotation_participants WHERE round_id=? AND user_id=?`,
		roundID, userID).Scan(&p.UserID, &p.Response, &at, &removed, &p.RemoveError)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	p.RespondedAt, p.RemovedAt = fromTS(at), fromTS(removed)
	return &p, err
}

func (s *rstore) participants(ctx context.Context, roundID int64) ([]Participant, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT user_id,response,responded_at,removed_at,remove_error FROM rotation_participants WHERE round_id=? ORDER BY user_id`, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Participant
	for rows.Next() {
		var p Participant
		var at, removed int64
		if err := rows.Scan(&p.UserID, &p.Response, &at, &removed, &p.RemoveError); err != nil {
			return nil, err
		}
		p.RespondedAt, p.RemovedAt = fromTS(at), fromTS(removed)
		out = append(out, p)
	}
	return out, rows.Err()
}

// recordResponse 只在还没回答时记下（选择一经提交不可修改）。返回是否记下了。
func (s *rstore) recordResponse(ctx context.Context, roundID int64, userID, resp string, now time.Time) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE rotation_participants SET response=?,responded_at=? WHERE round_id=? AND user_id=? AND response=''`,
		resp, ts(now), roundID, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *rstore) markRemoval(ctx context.Context, roundID int64, userID, errText string, now time.Time) error {
	if err := s.init(); err != nil {
		return err
	}
	at := ts(now)
	if errText != "" {
		at = 0
	}
	_, err := s.db.ExecContext(ctx, `UPDATE rotation_participants SET removed_at=?,remove_error=? WHERE round_id=? AND user_id=?`, at, errText, roundID, userID)
	return err
}

// ---- 面板 ----

func (s *rstore) saveMessage(ctx context.Context, roundID int64, m PanelMsg) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO rotation_messages(round_id,phase,destination_id,channel_id,message_id) VALUES(?,?,?,?,?)`,
		roundID, m.Phase, m.DestinationID, m.ChannelID, m.MessageID)
	return err
}

func (s *rstore) messages(ctx context.Context, roundID int64, phase string) ([]PanelMsg, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT phase,destination_id,channel_id,message_id FROM rotation_messages WHERE round_id=? AND phase=? ORDER BY destination_id`, roundID, phase)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PanelMsg
	for rows.Next() {
		var m PanelMsg
		if err := rows.Scan(&m.Phase, &m.DestinationID, &m.ChannelID, &m.MessageID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ---- 申请 ----

func (s *rstore) hasApplication(ctx context.Context, roundID int64, userID string) (bool, error) {
	if err := s.init(); err != nil {
		return false, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rotation_applications WHERE round_id=? AND user_id=?`, roundID, userID).Scan(&n)
	return n > 0, err
}

func (s *rstore) recordApplication(ctx context.Context, roundID int64, userID string, now time.Time) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO rotation_applications(round_id,user_id,applied_at) VALUES(?,?,?)`, roundID, userID, ts(now))
	return err
}

// ---- 现任名单 ----

func (s *rstore) loadMembers(ctx context.Context) (map[string]map[string]bool, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT guild_id,role_id,user_id,is_bot FROM rotation_members`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]bool{}
	for rows.Next() {
		var g, r, u string
		var bot bool
		if err := rows.Scan(&g, &r, &u, &bot); err != nil {
			return nil, err
		}
		k := memberKey(g, r)
		if out[k] == nil {
			out[k] = map[string]bool{}
		}
		out[k][u] = bot
	}
	return out, rows.Err()
}

func (s *rstore) setMember(ctx context.Context, guildID, roleID, userID string, isBot, has bool) error {
	if err := s.init(); err != nil {
		return err
	}
	if has {
		_, err := s.db.ExecContext(ctx, `INSERT INTO rotation_members(guild_id,role_id,user_id,is_bot) VALUES(?,?,?,?) ON CONFLICT(guild_id,role_id,user_id) DO UPDATE SET is_bot=excluded.is_bot`,
			guildID, roleID, userID, isBot)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM rotation_members WHERE guild_id=? AND role_id=? AND user_id=?`, guildID, roleID, userID)
	return err
}

// replaceMembers 全服核对后整个替换一个组的现任名单。
func (s *rstore) replaceMembers(ctx context.Context, guildID, roleID string, list map[string]bool) error {
	if err := s.init(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM rotation_members WHERE guild_id=? AND role_id=?`, guildID, roleID); err != nil {
		return err
	}
	for u, bot := range list {
		if _, err := tx.ExecContext(ctx, `INSERT INTO rotation_members(guild_id,role_id,user_id,is_bot) VALUES(?,?,?,?)`, guildID, roleID, u, bot); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---- 蛙人 ----

func (s *rstore) frogSettings(ctx context.Context, guildID string) (FrogSettings, error) {
	if err := s.init(); err != nil {
		return FrogSettings{}, err
	}
	var f FrogSettings
	var cd int64
	err := s.db.QueryRowContext(ctx, `SELECT frog_role_set,frog_role_id,frog_cooldown FROM rotation_settings WHERE guild_id=?`, guildID).Scan(&f.RoleSet, &f.RoleID, &cd)
	if errors.Is(err, sql.ErrNoRows) {
		return FrogSettings{}, nil
	}
	f.Cooldown = time.Duration(cd) * time.Second
	return f, err
}

// setFrogRole roleID 为空＝清除（关闭呼唤蛙人）。
func (s *rstore) setFrogRole(ctx context.Context, guildID, roleID, by string) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO rotation_settings(guild_id,frog_role_set,frog_role_id,updated_by,updated_at) VALUES(?,1,?,?,?)
ON CONFLICT(guild_id) DO UPDATE SET frog_role_set=1,frog_role_id=excluded.frog_role_id,updated_by=excluded.updated_by,updated_at=excluded.updated_at`,
		guildID, roleID, by, time.Now().Unix())
	return err
}

func (s *rstore) setFrogCooldown(ctx context.Context, guildID string, d time.Duration, by string) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO rotation_settings(guild_id,frog_cooldown,updated_by,updated_at) VALUES(?,?,?,?)
ON CONFLICT(guild_id) DO UPDATE SET frog_cooldown=excluded.frog_cooldown,updated_by=excluded.updated_by,updated_at=excluded.updated_at`,
		guildID, int64(d/time.Second), by, time.Now().Unix())
	return err
}

// claimFrogCall 冷却过了就占下这次呼唤，返回 (是否允许, 下次可以呼唤的时间)。
func (s *rstore) claimFrogCall(ctx context.Context, guildID, userID string, cooldown time.Duration, now time.Time) (bool, time.Time, error) {
	if err := s.init(); err != nil {
		return false, time.Time{}, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO rotation_frog_calls(guild_id,user_id,last_called_at) VALUES(?,?,?)
ON CONFLICT(guild_id,user_id) DO UPDATE SET last_called_at=excluded.last_called_at WHERE rotation_frog_calls.last_called_at <= ?`,
		guildID, userID, ts(now), ts(now.Add(-cooldown)))
	if err != nil {
		return false, time.Time{}, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, now.Add(cooldown), nil
	}
	var last int64
	if err := s.db.QueryRowContext(ctx, `SELECT last_called_at FROM rotation_frog_calls WHERE guild_id=? AND user_id=?`, guildID, userID).Scan(&last); err != nil {
		return false, time.Time{}, err
	}
	return false, fromTS(last).Add(cooldown), nil
}

// frogRetryAt 下次可以呼唤的时间（只读，提交前先看一眼）；零值＝现在就可以。
func (s *rstore) frogRetryAt(ctx context.Context, guildID, userID string, cooldown time.Duration) (time.Time, error) {
	if err := s.init(); err != nil {
		return time.Time{}, err
	}
	var last int64
	err := s.db.QueryRowContext(ctx, `SELECT last_called_at FROM rotation_frog_calls WHERE guild_id=? AND user_id=?`, guildID, userID).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return fromTS(last).Add(cooldown), nil
}

// releaseFrogCall 消息没发出去：把刚占下的这次退回（发送失败不消耗冷却）。
func (s *rstore) releaseFrogCall(ctx context.Context, guildID, userID string, claimedAt time.Time) error {
	if err := s.init(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM rotation_frog_calls WHERE guild_id=? AND user_id=? AND last_called_at=?`, guildID, userID, ts(claimedAt))
	return err
}

// ---- 审计 ----

func (s *rstore) addAudit(ctx context.Context, guildID string, r AuditRow) error {
	if err := s.init(); err != nil {
		return err
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO rotation_audit(guild_id,config_id,round_id,actor_id,user_id,event,detail,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		guildID, r.ConfigID, r.RoundID, r.ActorID, r.UserID, r.Event, r.Detail, ts(r.CreatedAt))
	return err
}

func (s *rstore) listAudit(ctx context.Context, guildID string, configID int64, limit int) ([]AuditRow, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT config_id,round_id,actor_id,user_id,event,detail,created_at FROM rotation_audit
WHERE guild_id=? AND (?=0 OR config_id=?) ORDER BY created_at DESC, id DESC LIMIT ?`, guildID, configID, configID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRow
	for rows.Next() {
		var r AuditRow
		var at int64
		if err := rows.Scan(&r.ConfigID, &r.RoundID, &r.ActorID, &r.UserID, &r.Event, &r.Detail, &at); err != nil {
			return nil, err
		}
		r.CreatedAt = fromTS(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

func memberKey(guildID, roleID string) string { return guildID + ":" + roleID }
