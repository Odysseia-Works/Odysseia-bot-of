package forumtitle

// 抓帖子、拼表格、生成 Excel（用 excelize 写 .xlsx）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/xuri/excelize/v2"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	// 已归档帖子一页 100 个，最多翻这么多页（10 万帖）
	maxArchivedPages = 1000
)

var beijing = time.FixedZone("北京时间", 8*3600)

// ---- 抓帖子 ----

// fetchForumThreads 论坛里的全部帖子：活动的（按服务器查一次，缓存在 active 里）+ 已归档的（一页页翻到底）。
func fetchForumThreads(ctx context.Context, rt *core.Runtime, forum *discordgo.Channel, active map[string][]*discordgo.Channel) ([]*discordgo.Channel, error) {
	list, ok := active[forum.GuildID]
	if !ok {
		l, err := rt.S.GuildThreadsActive(forum.GuildID, discordgo.WithContext(ctx))
		if err != nil {
			return nil, fmt.Errorf("查活动帖子失败：%w", err)
		}
		list = l.Threads
		active[forum.GuildID] = list
	}
	seen := map[string]bool{}
	var out []*discordgo.Channel
	add := func(th *discordgo.Channel) bool {
		if th == nil || th.ParentID != forum.ID || seen[th.ID] {
			return false
		}
		seen[th.ID] = true
		out = append(out, th)
		return true
	}
	for _, th := range list {
		add(th)
	}
	var before *time.Time
	for page := 0; page < maxArchivedPages; page++ {
		l, err := archivedPage(ctx, rt, forum.ID, before)
		if err != nil {
			return nil, fmt.Errorf("查已归档的帖子失败：%w", err)
		}
		added := 0
		var oldest *time.Time
		for _, th := range l.Threads {
			if add(th) {
				added++
			}
			if th != nil && th.ThreadMetadata != nil {
				ts := th.ThreadMetadata.ArchiveTimestamp
				if oldest == nil || ts.Before(*oldest) {
					oldest = &ts
				}
			}
		}
		if !l.HasMore || len(l.Threads) == 0 {
			break
		}
		if oldest == nil {
			rt.Log.Warn("论坛标题导出：还有下一页但没有归档时间，停止翻页", "forum", forum.ID)
			break
		}
		next, ok := nextCursor(before, *oldest, added)
		if !ok {
			rt.Log.Warn("论坛标题导出：翻页没有进展，停止", "forum", forum.ID)
			break
		}
		before = &next
	}
	return out, ctx.Err()
}

// nextCursor 下一页的 before：这一页最早的归档时间往后 1 毫秒（同一毫秒归档、没在这页的不会漏，重复的去重）；
// 这一页一个新帖子都没有时就严格用最早的时间；cursor 没往前走就停。
func nextCursor(prev *time.Time, oldest time.Time, added int) (time.Time, bool) {
	next := oldest.Add(time.Millisecond)
	if added == 0 {
		next = oldest
	}
	if prev != nil && !next.Before(*prev) {
		if oldest.Before(*prev) {
			return oldest, true
		}
		return time.Time{}, false
	}
	return next, true
}

// archivedPage 查一页公开的已归档帖子。discordgo 自带的 ThreadsArchived 把 before 格式化到秒，
// 同一秒归档的帖子多时会漏，这里带上毫秒。
func archivedPage(ctx context.Context, rt *core.Runtime, channelID string, before *time.Time) (*discordgo.ThreadsList, error) {
	endpoint := discordgo.EndpointChannelPublicArchivedThreads(channelID)
	v := url.Values{}
	v.Set("limit", "100")
	if before != nil {
		v.Set("before", before.UTC().Format("2006-01-02T15:04:05.000Z07:00"))
	}
	body, err := rt.S.RequestWithBucketID("GET", endpoint+"?"+v.Encode(), nil, endpoint, discordgo.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	var l discordgo.ThreadsList
	if err := json.Unmarshal(body, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// ---- 表格 ----

type threadRow struct {
	GuildName, GuildID, ForumName, ForumID string
	Title, ThreadID, ThreadURL, OwnerID    string
	Created                                time.Time
	Archived, Locked                       bool
	Tags, TagIDs                           string
}

type tagRow struct {
	GuildName, GuildID, ForumName, ForumID string
	TagCount                               int
	Order                                  int // 0＝论坛没有 Tag（这一行只为了列出论坛）
	Name, ID, Moderated, Emoji, EmojiID    string
}

func toThreadRow(guildName string, forum, th *discordgo.Channel) threadRow {
	names := map[string]string{}
	for _, t := range forum.AvailableTags {
		names[t.ID] = t.Name
	}
	var tags []string
	for _, id := range th.AppliedTags {
		n, ok := names[id]
		if !ok {
			n = "[未知TAG:" + id + "]"
		}
		tags = append(tags, n)
	}
	created, _ := discordgo.SnowflakeTimestamp(th.ID)
	r := threadRow{GuildName: guildName, GuildID: forum.GuildID, ForumName: forum.Name, ForumID: forum.ID,
		Title: th.Name, ThreadID: th.ID, ThreadURL: "https://discord.com/channels/" + forum.GuildID + "/" + th.ID,
		OwnerID: th.OwnerID, Created: created, Tags: strings.Join(tags, " | "), TagIDs: strings.Join(th.AppliedTags, " | ")}
	if th.ThreadMetadata != nil {
		r.Archived, r.Locked = th.ThreadMetadata.Archived, th.ThreadMetadata.Locked
	}
	return r
}

// toTagRows 论坛没有 Tag 也留一行，导出的论坛列表才完整。
func toTagRows(guildName string, forum *discordgo.Channel) []tagRow {
	base := tagRow{GuildName: guildName, GuildID: forum.GuildID, ForumName: forum.Name, ForumID: forum.ID, TagCount: len(forum.AvailableTags)}
	if len(forum.AvailableTags) == 0 {
		return []tagRow{base}
	}
	out := make([]tagRow, 0, len(forum.AvailableTags))
	for n, t := range forum.AvailableTags {
		r := base
		r.Order, r.Name, r.ID, r.Emoji, r.EmojiID = n+1, t.Name, t.ID, t.EmojiName, t.EmojiID
		r.Moderated = "否"
		if t.Moderated {
			r.Moderated = "是"
		}
		out = append(out, r)
	}
	return out
}

// 排序：服务器名、论坛名按中文排序，再按创建时间、标题。
func sortThreadRows(rows []threadRow) {
	c := collate.New(language.Chinese)
	sort.SliceStable(rows, func(a, b int) bool {
		x, y := rows[a], rows[b]
		if v := c.CompareString(x.GuildName, y.GuildName); v != 0 {
			return v < 0
		}
		if v := c.CompareString(x.ForumName, y.ForumName); v != 0 {
			return v < 0
		}
		if !x.Created.Equal(y.Created) {
			return x.Created.Before(y.Created)
		}
		return c.CompareString(x.Title, y.Title) < 0
	})
}

func sortTagRows(rows []tagRow) {
	c := collate.New(language.Chinese)
	sort.SliceStable(rows, func(a, b int) bool {
		x, y := rows[a], rows[b]
		if v := c.CompareString(x.GuildName, y.GuildName); v != 0 {
			return v < 0
		}
		if v := c.CompareString(x.ForumName, y.ForumName); v != 0 {
			return v < 0
		}
		return x.Order < y.Order
	})
}

// ---- Excel ----

type column struct {
	Header string
	Width  float64
	Wrap   bool
	Date   bool
}

var threadColumns = []column{
	{"服务器", 24, false, false}, {"服务器ID", 22, false, false}, {"论坛", 24, false, false}, {"论坛ID", 22, false, false},
	{"帖子标题", 60, true, false}, {"帖子ID", 22, false, false}, {"帖子链接", 48, true, false}, {"作者ID", 22, false, false},
	{"创建时间（北京时间）", 22, false, true}, {"已归档", 10, false, false}, {"已锁定", 10, false, false},
	{"TAG", 40, true, false}, {"TAG ID", 45, true, false},
}

var tagColumns = []column{
	{"服务器", 24, false, false}, {"服务器ID", 22, false, false}, {"论坛", 24, true, false}, {"论坛ID", 22, false, false},
	{"论坛Tag总数", 14, false, false}, {"Tag顺序", 12, false, false}, {"Tag名称", 30, true, false}, {"Tag ID", 22, false, false},
	{"仅管理员可管理", 18, false, false}, {"Emoji", 16, true, false}, {"Emoji ID", 22, false, false},
}

// wallClock 把时间换成北京时间的「墙上时间」再写进 Excel（Excel 的日期没有时区）。
func wallClock(t time.Time) time.Time {
	b := t.In(beijing)
	return time.Date(b.Year(), b.Month(), b.Day(), b.Hour(), b.Minute(), b.Second(), 0, time.UTC)
}

func threadValues(r threadRow) []any {
	var created any
	if !r.Created.IsZero() {
		created = wallClock(r.Created)
	}
	return []any{r.GuildName, r.GuildID, r.ForumName, r.ForumID, r.Title, r.ThreadID, r.ThreadURL, r.OwnerID,
		created, r.Archived, r.Locked, r.Tags, r.TagIDs}
}

func tagValues(r tagRow) []any {
	var order any
	if r.Order > 0 {
		order = r.Order
	}
	return []any{r.GuildName, r.GuildID, r.ForumName, r.ForumID, r.TagCount, order, r.Name, r.ID, r.Moderated, r.Emoji, r.EmojiID}
}

// buildWorkbook 一个工作表：表头加粗、冻结首行、自动筛选，长文字的列自动换行。
func buildWorkbook(sheet string, cols []column, rows [][]any, now time.Time) ([]byte, error) {
	f := excelize.NewFile()
	defer f.Close()
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		return nil, err
	}
	_ = f.SetDocProps(&excelize.DocProperties{Creator: "odysseia-bot", Created: now.UTC().Format(time.RFC3339)})
	head, err := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}, Alignment: &excelize.Alignment{Vertical: "center"}})
	if err != nil {
		return nil, err
	}
	wrap, err := f.NewStyle(&excelize.Style{Alignment: &excelize.Alignment{Vertical: "top", WrapText: true}})
	if err != nil {
		return nil, err
	}
	dateFmt := "yyyy-mm-dd hh:mm:ss"
	date, err := f.NewStyle(&excelize.Style{CustomNumFmt: &dateFmt})
	if err != nil {
		return nil, err
	}
	sw, err := f.NewStreamWriter(sheet)
	if err != nil {
		return nil, err
	}
	for n, c := range cols {
		if err := sw.SetColWidth(n+1, n+1, c.Width); err != nil {
			return nil, err
		}
	}
	if err := sw.SetPanes(&excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"}); err != nil {
		return nil, err
	}
	header := make([]any, len(cols))
	for n, c := range cols {
		header[n] = excelize.Cell{StyleID: head, Value: c.Header}
	}
	if err := sw.SetRow("A1", header); err != nil {
		return nil, err
	}
	for r, vals := range rows {
		cells := make([]any, len(vals))
		for n, v := range vals {
			cell := excelize.Cell{Value: v}
			switch {
			case cols[n].Date:
				cell.StyleID = date
			case cols[n].Wrap:
				cell.StyleID = wrap
			}
			cells[n] = cell
		}
		ref, _ := excelize.CoordinatesToCellName(1, r+2)
		if err := sw.SetRow(ref, cells); err != nil {
			return nil, err
		}
	}
	if err := sw.Flush(); err != nil {
		return nil, err
	}
	last, _ := excelize.CoordinatesToCellName(len(cols), max(1, len(rows)+1))
	if err := f.AutoFilter(sheet, "A1:"+last, nil); err != nil {
		return nil, err
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildThreadWorkbook(rows []threadRow, now time.Time) ([]byte, error) {
	vals := make([][]any, len(rows))
	for n, r := range rows {
		vals[n] = threadValues(r)
	}
	return buildWorkbook("帖子标题", threadColumns, vals, now)
}

func buildTagWorkbook(rows []tagRow, now time.Time) ([]byte, error) {
	vals := make([][]any, len(rows))
	for n, r := range rows {
		vals[n] = tagValues(r)
	}
	return buildWorkbook("论坛标签", tagColumns, vals, now)
}

// ForumThreads 论坛里的全部帖子：活动的 + 已归档的（一页页翻到底）。给别的模块用（/管理 论坛换标签）。
func ForumThreads(ctx context.Context, rt *core.Runtime, forum *discordgo.Channel) ([]*discordgo.Channel, error) {
	return fetchForumThreads(ctx, rt, forum, map[string][]*discordgo.Channel{})
}
