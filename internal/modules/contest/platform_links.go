package contest

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 赛事频道 ↔ 平台赛事书单的对应关系，从平台那边 scripts/link_dc_tournaments.py --out 导出的对表 CSV 读：
//
//	application_id, channel_id, guild_id, contest_title, booklist_id, booklist_title, status, platform_url, archive_url, …
//
// 只认 status＝matched、channel_id 和 booklist_id 都是数字的行。对应关系（平台文件头同样写了）：
// contest_applications.id（赛事申请编号）→ contest_channels.channel_id（赛事频道）＝ 平台 booklist.tournament_channel_id
// → booklist.id → {site_url}/booklists/{id}。

// PlatformLinkRow CSV 里一条对上了的赛事。
type PlatformLinkRow struct {
	ChannelID  string
	BooklistID int64
	Title      string
}

// PlatformLinkReport 写对应关系的结果。
type PlatformLinkReport struct {
	Rows      int      // CSV 里 matched 的行
	Skipped   int      // 别的状态（no_booklist / no_contest）的行
	Added     int      // 新写的
	Changed   int      // 书单 ID 变了的
	Unchanged int      // 原样
	Unknown   []string // bot 数据库里没有这个赛事频道（照样写，不影响别的）
	Conflicts []string // 同一个频道对上了不同的书单（跳过）
}

func (r *PlatformLinkReport) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "对上的赛事 %d 个（其余状态的行 %d 个跳过）：新写 %d、改了 %d、原样 %d\n", r.Rows, r.Skipped, r.Added, r.Changed, r.Unchanged)
	if len(r.Unknown) > 0 {
		fmt.Fprintf(&b, "bot 数据库里没有的赛事频道 %d 个：%s\n", len(r.Unknown), strings.Join(r.Unknown, ", "))
	}
	if len(r.Conflicts) > 0 {
		fmt.Fprintf(&b, "同一个频道对上了不同书单、没写的 %d 个：%s\n", len(r.Conflicts), strings.Join(r.Conflicts, ", "))
	}
	return b.String()
}

// ParsePlatformLinks 读对表 CSV（可以带 UTF-8 BOM），返回 matched 的行、其余状态的行数、同一频道对上不同书单的频道。
func ParsePlatformLinks(r io.Reader) ([]PlatformLinkRow, int, []string, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, 0, nil, err
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	cr := csv.NewReader(bytes.NewReader(raw))
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, 0, nil, fmt.Errorf("读表头失败：%w", err)
	}
	col := map[string]int{}
	for k, h := range header {
		col[strings.TrimSpace(h)] = k
	}
	for _, need := range []string{"channel_id", "booklist_id", "status"} {
		if _, ok := col[need]; !ok {
			return nil, 0, nil, errors.New("CSV 缺少列 " + need + "（要用 link_dc_tournaments.py --out 导出的文件）")
		}
	}
	get := func(rec []string, name string) string {
		k, ok := col[name]
		if !ok || k >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[k])
	}
	byChannel := map[string]PlatformLinkRow{}
	conflict := map[string]bool{}
	skipped := 0
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, nil, err
		}
		ch, bl := get(rec, "channel_id"), get(rec, "booklist_id")
		id, perr := strconv.ParseInt(bl, 10, 64)
		if get(rec, "status") != "matched" || !isDigits(ch) || perr != nil || id <= 0 {
			skipped++
			continue
		}
		if old, ok := byChannel[ch]; ok && old.BooklistID != id {
			conflict[ch] = true
			continue
		}
		byChannel[ch] = PlatformLinkRow{ChannelID: ch, BooklistID: id, Title: get(rec, "contest_title")}
	}
	var rows []PlatformLinkRow
	for ch, row := range byChannel {
		if !conflict[ch] {
			rows = append(rows, row)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ChannelID < rows[j].ChannelID })
	conflicts := make([]string, 0, len(conflict))
	for ch := range conflict {
		conflicts = append(conflicts, ch)
	}
	sort.Strings(conflicts)
	return rows, skipped, conflicts, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ApplyPlatformLinks 按对表 CSV 写对应关系；apply 为 false 时只报会怎么改（dry-run，不写库）。可以重复跑。
// 写进去的频道，bot 下次启动时会重画作品展示、带上「📚 平台书单」按钮（要配 contest.platform.site_url）。
func ApplyPlatformLinks(ctx context.Context, st *Store, r io.Reader, apply bool) (*PlatformLinkReport, error) {
	rows, skipped, conflicts, err := ParsePlatformLinks(r)
	if err != nil {
		return nil, err
	}
	rep := &PlatformLinkReport{Rows: len(rows), Skipped: skipped, Conflicts: conflicts}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, row := range rows {
		if c, err := st.Channel(ctx, row.ChannelID); err != nil {
			return rep, err
		} else if c == nil {
			rep.Unknown = append(rep.Unknown, row.ChannelID)
		}
		old, err := st.PlatformLink(ctx, row.ChannelID)
		if err != nil {
			return rep, err
		}
		switch {
		case old == row.BooklistID:
			rep.Unchanged++
			continue
		case old == 0:
			rep.Added++
		default:
			rep.Changed++
		}
		if apply {
			if _, err := st.SetPlatformLink(ctx, row.ChannelID, row.BooklistID, now); err != nil {
				return rep, err
			}
		}
	}
	return rep, nil
}
