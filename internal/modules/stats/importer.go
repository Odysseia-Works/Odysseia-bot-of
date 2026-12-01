package stats

// 历史数据离线导入。bot 只能从开启那天起自己记；更早的发言数可以从 DC 消息备份库（backup.sqlite）补。
// backup.sqlite 的表结构现在还不知道，所以这里只把「导入」这一半做好（Import：按天汇总、去重、写库），
// 「读备份」那一半（OpenBackup）留空，拿到表结构后在 OpenBackup 里实现一个 Source 即可。
// 命令行入口：tools/stats-import。

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Record 是一条历史消息，只要这些字段，不要正文。
type Record struct {
	GuildID   string
	ChannelID string // 消息所在的频道或子区
	ParentID  string // 子区所属的论坛/频道；不是子区为空
	AuthorID  string
	Bot       bool // bot、webhook 发的不算
	Time      time.Time
	RoleIDs   []string // 发言时带着的身份组；备份里没有就留空（身份组发言数就不补）
}

// Source 是历史数据的来源。Each 按任意顺序把每条记录交给 fn，fn 返回错误时停下。
type Source interface {
	Each(ctx context.Context, fn func(Record) error) error
	Close() error
}

// ErrBackupFormat 备份库的读取还没实现。
var ErrBackupFormat = errors.New("还没实现：DC 消息备份库（backup.sqlite）的表结构未知，拿到后在 stats.OpenBackup 里补上读取")

// OpenBackup 打开 DC 消息备份库（只读）。TODO：按 backup.sqlite 的实际表结构实现，
// 大致是 SELECT guild_id, channel_id, 父频道, author_id, 是否 bot, 时间 FROM 消息表，逐行交给 fn。
func OpenBackup(path string) (Source, error) {
	_ = path
	return nil, ErrBackupFormat
}

// ImportResult 导入了多少。
type ImportResult struct {
	Read     int // 读到的记录
	Imported int // 记进去的消息
	Skipped  int // 跳过的（bot、不在 guilds 里、日子已经有实时记录）
}

// importChunk 攒够这么多条写一次库。
const importChunk = 50000

// Import 把 src 里的历史消息按天汇总写进统计表。guildOK 决定统计哪些服务器（传配置里的 guilds）。
// 某个服务器 bot 已经开始实时记录的那天及以后的记录一律跳过，所以和实时数据不会重复；
// 但同一份备份导两次会重复累加，导之前先确认没导过（或者先清空 stats_* 表里那段日子）。
func Import(ctx context.Context, db *sql.DB, src Source, guildOK func(string) bool) (ImportResult, error) {
	st := newStatsStore(db)
	if err := st.init(); err != nil {
		return ImportResult{}, err
	}
	firsts := map[string]string{}
	firstOf := func(g string) (string, error) {
		if d, ok := firsts[g]; ok {
			return d, nil
		}
		d, err := st.firstDay(ctx, g)
		if err != nil {
			return "", err
		}
		firsts[g] = d
		return d, nil
	}
	var res ImportResult
	b := newBatch()
	pending := 0
	flush := func() error {
		if pending == 0 {
			return nil
		}
		if err := st.write(ctx, b, false); err != nil {
			return err
		}
		b, pending = newBatch(), 0
		return nil
	}
	err := src.Each(ctx, func(r Record) error {
		res.Read++
		if r.Bot || r.AuthorID == "" || r.ChannelID == "" || r.Time.IsZero() || !guildOK(r.GuildID) {
			res.Skipped++
			return nil
		}
		day := dayOf(r.Time)
		first, err := firstOf(r.GuildID)
		if err != nil {
			return err
		}
		if first != "" && day >= first {
			res.Skipped++
			return nil
		}
		b.Users[userKey{r.GuildID, day, r.ChannelID, r.AuthorID}]++
		if r.ParentID != "" {
			b.Parents[r.ChannelID] = r.ParentID
		}
		for _, id := range r.RoleIDs {
			b.Roles[roleKey{r.GuildID, day, id}]++
		}
		res.Imported++
		pending++
		if pending >= importChunk {
			return flush()
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	return res, flush()
}
