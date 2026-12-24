package stats

// /数据统计 活跃帖子（挂在 /管理 数据统计 下面）：某个论坛最近 N 天有活跃（发帖或回复）的帖子，
// 列出楼主名字、楼主 ID、是哪个帖子。统计完可以把 ID 名单
// 直接贴进 /管理 频道授权。
//
// 和别的子指令不一样，这个不用 bot 自己记的计数，而是当场问 Discord：活动帖子 + 已归档帖子，
// 看每个帖子最后一条消息的时间。所以 bot 开始记录之前的帖子也算得到，也不用打开 stats.enabled。

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	subActive     = "活跃帖子"
	optActiveIn   = "论坛"
	maxActiveDays = 90
	memberPace    = 40 * time.Millisecond
)

func activeSub() *discordgo.ApplicationCommandOption {
	min := float64(1)
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subActive,
		Description: "某个论坛最近 N 天有人发帖或回复的帖子：楼主名字、ID、帖子（附名单文件）",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionChannel, Name: optActiveIn, Description: "论坛（也可以选文字频道，统计它下面的子区）", Required: true,
				ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildForum, discordgo.ChannelTypeGuildMedia,
					discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews}},
			{Type: discordgo.ApplicationCommandOptionInteger, Name: optDays, Description: fmt.Sprintf("最近几天，默认 7，最多 %d", maxActiveDays),
				MinValue: &min, MaxValue: maxActiveDays},
		},
	}
}

// activePost 一个有活跃的帖子。
type activePost struct {
	ID, Title, OwnerID string
	Created, LastAt    time.Time
}

// lastActivity 帖子最后一次有人说话的时间：最后一条消息的 ID 里带着时间；没有消息就用开帖时间。
func lastActivity(th *discordgo.Channel) time.Time {
	if th.LastMessageID != "" {
		if t, err := discordgo.SnowflakeTimestamp(th.LastMessageID); err == nil {
			return t
		}
	}
	t, _ := discordgo.SnowflakeTimestamp(th.ID)
	return t
}

// pickActive 从帖子里挑出 parentID 下面、cutoff 之后有活跃的，按最后活跃时间从新到旧排。同一个帖子只算一次。
func pickActive(threads []*discordgo.Channel, parentID string, cutoff time.Time) []activePost {
	seen := map[string]bool{}
	var out []activePost
	for _, th := range threads {
		if th == nil || th.ParentID != parentID || seen[th.ID] {
			continue
		}
		seen[th.ID] = true
		last := lastActivity(th)
		if last.Before(cutoff) {
			continue
		}
		created, _ := discordgo.SnowflakeTimestamp(th.ID)
		out = append(out, activePost{ID: th.ID, Title: th.Name, OwnerID: th.OwnerID, Created: created, LastAt: last})
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].LastAt.After(out[b].LastAt) })
	return out
}

// owners 楼主 ID（去重，按第一次出现的顺序）。
func owners(posts []activePost) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range posts {
		if p.OwnerID != "" && !seen[p.OwnerID] {
			seen[p.OwnerID] = true
			out = append(out, p.OwnerID)
		}
	}
	return out
}

// listThreads 列出 parent 下面的活动帖子和 cutoff 之后归档的帖子。
// 已归档的按归档时间从新到旧返回；归档时间早于 cutoff 的帖子之后不可能有新消息（有新消息会自动取消归档），到那里就停。
func listThreads(ctx context.Context, rt *core.Runtime, guildID, parentID string, cutoff time.Time) ([]*discordgo.Channel, error) {
	var all []*discordgo.Channel
	act, err := rt.S.GuildThreadsActive(guildID, discordgo.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("查活动帖子失败：%s", core.ExplainError(err))
	}
	all = append(all, act.Threads...)
	var cursor *time.Time
	for page := 0; page < 200 && ctx.Err() == nil; page++ {
		l, err := rt.S.ThreadsArchived(parentID, cursor, 100, discordgo.WithContext(ctx))
		if err != nil {
			return nil, fmt.Errorf("查已归档的帖子失败：%s", core.ExplainError(err))
		}
		stop := false
		for _, th := range l.Threads {
			if th.ThreadMetadata != nil {
				ts := th.ThreadMetadata.ArchiveTimestamp
				if ts.Before(cutoff) {
					stop = true
					break
				}
				cursor = &ts
			}
			all = append(all, th)
		}
		if stop || !l.HasMore || len(l.Threads) == 0 || cursor == nil {
			break
		}
	}
	return all, ctx.Err()
}

// ownerName 楼主现在叫什么：服务器昵称 > 显示名 > 用户名；已经不在服务器就查用户本身。
func ownerName(ctx context.Context, rt *core.Runtime, guildID, userID string) (name, username string, inGuild bool) {
	if m, err := rt.Member(ctx, guildID, userID); err == nil && m != nil && m.User != nil {
		n := m.Nick
		if n == "" {
			n = m.User.GlobalName
		}
		if n == "" {
			n = m.User.Username
		}
		return n, m.User.Username, true
	}
	if u, err := rt.S.User(userID, discordgo.WithContext(ctx)); err == nil && u != nil {
		n := u.GlobalName
		if n == "" {
			n = u.Username
		}
		return n, u.Username, false
	}
	return "", "", false
}

func (q *query) activePosts(ctx context.Context, forumID string) (*result, []activeFile, error) {
	forum, err := q.rt.Channel(ctx, forumID)
	if err != nil {
		return nil, nil, fmt.Errorf("查不到这个频道：%s", core.ExplainError(err))
	}
	if forum.GuildID != "" && forum.GuildID != q.guildID {
		return nil, nil, fmt.Errorf("这个频道不在本服务器")
	}
	cutoff := q.now.Add(-time.Duration(q.days) * 24 * time.Hour)
	threads, err := listThreads(ctx, q.rt, q.guildID, forum.ID, cutoff)
	if err != nil {
		return nil, nil, err
	}
	posts := pickActive(threads, forum.ID, cutoff)
	ids := owners(posts)

	type person struct {
		name, username string
		in             bool
	}
	people := map[string]person{}
	for _, id := range ids {
		n, u, in := ownerName(ctx, q.rt, q.guildID, id)
		people[id] = person{n, u, in}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(memberPace):
		}
	}
	left := 0
	for _, p := range people {
		if !p.in {
			left++
		}
	}

	link := func(id string) string { return "https://discord.com/channels/" + q.guildID + "/" + id }
	when := func(t time.Time) string { return t.In(zone).Format("2006-01-02 15:04") }

	// 文字版：按楼主分组，一个楼主下面列他的帖子
	byOwner := map[string][]activePost{}
	for _, p := range posts {
		byOwner[p.OwnerID] = append(byOwner[p.OwnerID], p)
	}
	var txt strings.Builder
	fmt.Fprintf(&txt, "#%s 最近 %d 天有活跃（发帖或回复）的帖子\n统计时间：%s（北京时间），从 %s 起\n帖子 %d 个，楼主 %d 位（其中 %d 位已不在服务器）\n\n",
		forum.Name, q.days, when(q.now), when(cutoff), len(posts), len(ids), left)
	order := ids
	if len(byOwner[""]) > 0 {
		order = append(append([]string{}, ids...), "")
	}
	for n, id := range order {
		p := people[id]
		head := fmt.Sprintf("%d. %s", n+1, p.name)
		switch {
		case id == "":
			head = fmt.Sprintf("%d. （查不到楼主）", n+1)
		case p.name == "":
			head += "（查不到名字）"
		}
		if p.username != "" && p.username != p.name {
			head += "（@" + p.username + "）"
		}
		if id != "" {
			head += "  ID " + id
		}
		if id != "" && !p.in {
			head += "  [已不在服务器]"
		}
		txt.WriteString(head + "\n")
		for _, post := range byOwner[id] {
			fmt.Fprintf(&txt, "   - %s  最后活跃 %s  %s\n", post.Title, when(post.LastAt), link(post.ID))
		}
	}
	txt.WriteString("\n楼主 ID（英文逗号分隔，可以直接贴进 /管理 频道授权）：\n" + strings.Join(ids, ",") + "\n")

	header := []string{"楼主名字", "用户名", "楼主ID", "是否在服务器", "帖子标题", "帖子ID", "帖子链接", "开帖时间", "最后活跃"}
	var rows [][]string
	for _, post := range posts {
		p := people[post.OwnerID]
		in := "是"
		if !p.in {
			in = "否"
		}
		rows = append(rows, []string{p.name, p.username, post.OwnerID, in, post.Title, post.ID, link(post.ID), when(post.Created), when(post.LastAt)})
	}

	// embed：摘要 + 前面几位楼主
	var b strings.Builder
	fmt.Fprintf(&b, "论坛：<#%s>　时间：最近 %d 天（%s 起）\n**帖子 %d 个，楼主 %d 位**（%d 位已不在服务器）\n\n", forum.ID, q.days, when(cutoff), len(posts), len(ids), left)
	for n, id := range ids {
		if n >= 15 {
			fmt.Fprintf(&b, "…… 还有 %d 位，完整名单见附件\n", len(ids)-n)
			break
		}
		ps := byOwner[id]
		fmt.Fprintf(&b, "%d. <@%s> `%s` · %d 帖：[%s](%s)\n", n+1, id, id, len(ps), clip(ps[0].Title, 40), link(ps[0].ID))
	}
	if len(posts) == 0 {
		b.WriteString("这段时间里没有人发帖或回复。")
	}
	day := dayOf(q.now)
	files := []activeFile{
		{Name: "活跃帖子-" + forum.ID + "-" + day + ".txt", Type: "text/plain", Data: []byte(txt.String())},
		{Name: "活跃帖子-" + forum.ID + "-" + day + ".csv", Type: "text/csv", Data: csvBytes(header, rows)},
		{Name: "楼主ID-" + forum.ID + "-" + day + ".txt", Type: "text/plain", Data: []byte(strings.Join(ids, ","))},
	}
	res := &result{Title: "活跃帖子统计 · #" + forum.Name, Body: b.String(),
		Footer: "按每个帖子最后一条消息的时间算（北京时间）；被删的消息可能让时间偏早或偏晚。只有你看得到"}
	return res, files, nil
}

type activeFile struct {
	Name, Type string
	Data       []byte
}
