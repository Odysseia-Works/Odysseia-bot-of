package botmsg

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

// 每次以 bot 名义发消息、改消息，都把改动前后的完整内容记下来（撤销和「历史」用）。
// 列和 TPB 的 bot_message_history 一一对应，方便把 TPB 的记录搬过来。
const schema = `
CREATE TABLE IF NOT EXISTS botmsg_history (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  guild_id       TEXT NOT NULL,
  channel_id     TEXT NOT NULL,
  message_id     TEXT NOT NULL,
  editor_id      TEXT NOT NULL,
  action         TEXT NOT NULL,
  before_content TEXT,
  before_embeds  TEXT,
  after_content  TEXT,
  after_embeds   TEXT,
  created_at     INTEGER NOT NULL,
  action_id      TEXT NOT NULL DEFAULT ''   -- 操作编号；从 TPB 导入的记录是 tpb:<原来的 id>
);
CREATE INDEX IF NOT EXISTS botmsg_history_msg ON botmsg_history(guild_id, message_id, id);
CREATE UNIQUE INDEX IF NOT EXISTS botmsg_history_tpb ON botmsg_history(action_id) WHERE action_id LIKE 'tpb:%';
`

// 每条消息最多留这么多版本，再旧的删掉（和 TPB 一样）。
const maxHistory = 30

type record struct {
	ID        int64
	GuildID   string
	ChannelID string
	MessageID string
	EditorID  string
	Action    string
	HasBefore bool // 发送、发帖没有「改动前」
	Before    snapshot
	After     snapshot
	CreatedAt time.Time
	ActionID  string
}

type historyStore struct {
	db   *sql.DB
	once sync.Once
	err  error
}

func (s *historyStore) init() error {
	s.once.Do(func() { _, s.err = s.db.Exec(schema) })
	return s.err
}

func embedsJSON(e []*discordgo.MessageEmbed) string {
	if e == nil {
		e = []*discordgo.MessageEmbed{}
	}
	b, _ := json.Marshal(e)
	return string(b)
}

func (s *historyStore) insert(ctx context.Context, r record) error {
	if err := s.init(); err != nil {
		return err
	}
	var bc, be any
	if r.HasBefore {
		bc, be = r.Before.Content, embedsJSON(r.Before.Embeds)
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO botmsg_history(guild_id,channel_id,message_id,editor_id,action,before_content,before_embeds,after_content,after_embeds,created_at,action_id)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		r.GuildID, r.ChannelID, r.MessageID, r.EditorID, r.Action, bc, be, r.After.Content, embedsJSON(r.After.Embeds),
		r.CreatedAt.Unix(), r.ActionID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM botmsg_history WHERE guild_id=? AND message_id=? AND id NOT IN (
  SELECT id FROM botmsg_history WHERE guild_id=? AND message_id=? ORDER BY created_at DESC, id DESC LIMIT ?)`,
		r.GuildID, r.MessageID, r.GuildID, r.MessageID, maxHistory)
	return err
}

// list 一条消息的改动记录，从新到旧（按时间排，这样晚一点才从 TPB 导入的旧记录也排在后面）。
func (s *historyStore) list(ctx context.Context, guildID, messageID string, limit int) ([]record, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,guild_id,channel_id,message_id,editor_id,action,before_content,before_embeds,after_content,after_embeds,created_at,action_id
FROM botmsg_history WHERE guild_id=? AND message_id=? ORDER BY created_at DESC, id DESC LIMIT ?`, guildID, messageID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []record
	for rows.Next() {
		var r record
		var bc, be, ac, ae sql.NullString
		var at int64
		if err := rows.Scan(&r.ID, &r.GuildID, &r.ChannelID, &r.MessageID, &r.EditorID, &r.Action, &bc, &be, &ac, &ae, &at, &r.ActionID); err != nil {
			return nil, err
		}
		r.HasBefore = bc.Valid || be.Valid
		r.Before.Content, r.After.Content = bc.String, ac.String
		if be.Valid {
			_ = json.Unmarshal([]byte(be.String), &r.Before.Embeds)
		}
		if ae.Valid {
			_ = json.Unmarshal([]byte(ae.String), &r.After.Embeds)
		}
		// 从 TPB 导入的卡片带着 type、content_scan_version 这些只读内容，撤销时不能原样写回去
		if r.HasBefore {
			r.Before.Embeds = richEmbeds(r.Before.Embeds)
		}
		r.After.Embeds = richEmbeds(r.After.Embeds)
		r.CreatedAt = time.Unix(at, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

// latest 最近一次改动。没有返回 nil。
func (s *historyStore) latest(ctx context.Context, guildID, messageID string) (*record, error) {
	list, err := s.list(ctx, guildID, messageID, 1)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// importTPB 把 TPB 的 botMessage.sqlite 里的改动记录搬过来。搬过的（按原来的 id）会跳过，可以重复执行。
// 只搬 keepGuild 认可的服务器。返回新搬了多少条。
func (s *historyStore) importTPB(ctx context.Context, path string, keepGuild func(string) bool) (int, error) {
	if err := s.init(); err != nil {
		return 0, err
	}
	src, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return 0, err
	}
	defer src.Close()
	rows, err := src.QueryContext(ctx, `SELECT id,guild_id,channel_id,message_id,editor_id,action,before_content,before_embeds,after_content,after_embeds,created_at
FROM bot_message_history ORDER BY id`)
	if err != nil {
		return 0, fmt.Errorf("读 TPB 的改动记录失败：%w", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id int64
		var g, ch, msg, editor, action, created string
		var bc, be, ac, ae sql.NullString
		if err := rows.Scan(&id, &g, &ch, &msg, &editor, &action, &bc, &be, &ac, &ae, &created); err != nil {
			return n, err
		}
		if !keepGuild(g) {
			continue
		}
		at, err := time.Parse(time.RFC3339, created)
		if err != nil {
			at = time.Now()
		}
		res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO botmsg_history(guild_id,channel_id,message_id,editor_id,action,before_content,before_embeds,after_content,after_embeds,created_at,action_id)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`, g, ch, msg, editor, action, bc, be, ac, ae, at.Unix(), fmt.Sprintf("tpb:%d", id))
		if err != nil {
			return n, err
		}
		if k, _ := res.RowsAffected(); k > 0 {
			n++
		}
	}
	return n, rows.Err()
}
