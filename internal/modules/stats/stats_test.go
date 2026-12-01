package stats

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const g = "100000000000000001"

func newTestStore(t *testing.T) *statsStore {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return newStatsStore(st.DB())
}

// at 北京时间某天中午。
func at(day string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", day+" 12:00", zone)
	if err != nil {
		panic(err)
	}
	return t
}

func msg(guild, channel, user string, ts time.Time, roles ...string) *discordgo.Message {
	return &discordgo.Message{GuildID: guild, ChannelID: channel, Author: &discordgo.User{ID: user}, Timestamp: ts,
		Type: discordgo.MessageTypeDefault, Member: &discordgo.Member{Roles: roles}}
}

func newTestRecorder() *recorder {
	parents := map[string]string{"thread1": "forum", "thread2": "forum"}
	return newRecorder(func(id string) bool { return id == g }, func(_ context.Context, id string) string { return parents[id] })
}

func TestDayOfUsesBeijingTime(t *testing.T) {
	// UTC 11-23 16:30 是北京时间 11-24 00:30
	if d := dayOf(time.Date(2026, 11, 23, 16, 30, 0, 0, time.UTC)); d != "2026-11-24" {
		t.Fatalf("得到 %s", d)
	}
	got := dayRange(at("2026-03-01"), 3)
	if strings.Join(got, ",") != "2026-02-27,2026-02-28,2026-03-01" {
		t.Fatalf("dayRange 得到 %v", got)
	}
	if from, to := window(at("2026-11-24"), 7); from != "2026-11-18" || to != "2026-11-24" {
		t.Fatalf("window 得到 %s~%s", from, to)
	}
}

func TestRecordFiltersAndFlushAccumulates(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	r := newTestRecorder()
	now := at("2026-11-24")

	r.message(msg(g, "chat", "u1", now, "r1", "r2"), now)
	r.message(msg(g, "chat", "u1", now, "r1"), now)
	r.message(msg(g, "thread1", "u2", now, "r1"), now)
	// 不该算的：bot、别的服务器、系统消息、webhook
	bot := msg(g, "chat", "b", now)
	bot.Author.Bot = true
	r.message(bot, now)
	r.message(msg("999999999999999999", "chat", "u1", now), now)
	sys := msg(g, "chat", "u1", now)
	sys.Type = discordgo.MessageTypeChannelPinnedMessage
	r.message(sys, now)
	hook := msg(g, "chat", "u1", now)
	hook.WebhookID = "1"
	r.message(hook, now)

	r.memberJoin(g, false, now)
	r.memberJoin(g, false, now)
	r.memberJoin(g, true, now) // bot 进服不算
	r.memberLeave(g, false, now)
	r.thread(&discordgo.Channel{ID: "thread2", GuildID: g, ParentID: "forum", Type: discordgo.ChannelTypeGuildPublicThread}, true, now)
	r.thread(&discordgo.Channel{ID: "old", GuildID: g, ParentID: "forum", Type: discordgo.ChannelTypeGuildPublicThread}, false, now)

	if err := r.flush(ctx, st); err != nil {
		t.Fatal(err)
	}
	// 第二批累加到同一天
	r.message(msg(g, "chat", "u1", now), now)
	if err := r.flush(ctx, st); err != nil {
		t.Fatal(err)
	}
	from, to := window(now, 1)
	tot, err := st.totals(ctx, g, scope{Mode: scopeAll}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if tot.Messages != 4 || tot.Speakers != 2 {
		t.Fatalf("全服 %+v，应为 4 条 2 人", tot)
	}
	j, l, _ := st.memberFlow(ctx, g, from, to)
	if j != 2 || l != 1 {
		t.Fatalf("加入 %d 离开 %d", j, l)
	}
	if n, _ := st.newThreads(ctx, g, "forum", from, to); n != 1 {
		t.Fatalf("新帖 %d", n)
	}
	// 子区的发言能按论坛查到
	ft, _ := st.totals(ctx, g, scope{Mode: scopeTree, Channel: "forum"}, from, to)
	if ft.Messages != 1 || ft.Speakers != 1 {
		t.Fatalf("论坛 %+v", ft)
	}
	if d, _ := st.firstDay(ctx, g); d != "2026-11-24" {
		t.Fatalf("开始记录日 %q", d)
	}
	roles, _ := st.roleMessages(ctx, g, from, to)
	if roles["r1"] != 3 || roles["r2"] != 1 {
		t.Fatalf("身份组发言 %v", roles)
	}
}

func TestFlushFailurePutsBack(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	r := newTestRecorder()
	now := at("2026-11-24")
	r.message(msg(g, "chat", "u1", now), now)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.flush(cctx, st); err == nil {
		t.Fatal("ctx 取消了应该写不进去")
	}
	if err := r.flush(ctx, st); err != nil {
		t.Fatal(err)
	}
	tot, _ := st.totals(ctx, g, scope{Mode: scopeAll}, "2026-11-24", "2026-11-24")
	if tot.Messages != 1 {
		t.Fatalf("失败后放回再写，应为 1 条，得到 %d", tot.Messages)
	}
}

// 时间窗口：近 1/7/30 天只算窗口里的日子；按天趋势空的日子补 0。
func TestTimeWindowsAndDaily(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	r := newTestRecorder()
	now := at("2026-11-24")
	for _, c := range []struct {
		day  string
		user string
		n    int
	}{{"2026-11-24", "u1", 2}, {"2026-11-23", "u2", 3}, {"2026-11-18", "u3", 5}, {"2026-11-17", "u4", 7}, {"2026-10-26", "u5", 11}, {"2026-10-25", "u6", 13}} {
		for i := 0; i < c.n; i++ {
			r.message(msg(g, "chat", c.user, at(c.day)), now)
		}
	}
	if err := r.flush(ctx, st); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ days, msgs, speakers int }{{1, 2, 1}, {2, 5, 2}, {7, 10, 3}, {8, 17, 4}, {30, 28, 5}, {31, 41, 6}} {
		from, to := window(now, c.days)
		tot, err := st.totals(ctx, g, scope{Mode: scopeExact, Channel: "chat"}, from, to)
		if err != nil {
			t.Fatal(err)
		}
		if tot.Messages != c.msgs || tot.Speakers != c.speakers {
			t.Errorf("近 %d 天：%+v，应为 %d 条 %d 人", c.days, tot, c.msgs, c.speakers)
		}
	}
	days := dayRange(now, 3)
	rows, err := st.daily(ctx, g, scope{Mode: scopeTree, Channel: "chat"}, days, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].Messages != 0 || rows[1].Messages != 3 || rows[2].Messages != 2 || rows[2].Day != "2026-11-24" {
		t.Fatalf("按天 %+v", rows)
	}
	// 保留期：删掉 11-01 以前的
	if _, err := st.prune(ctx, "2026-11-01"); err != nil {
		t.Fatal(err)
	}
	tot, _ := st.totals(ctx, g, scope{Mode: scopeAll}, "2000-01-01", "2099-01-01")
	if tot.Messages != 17 {
		t.Fatalf("清理后剩 %d 条，应为 17", tot.Messages)
	}
}

func TestTopN(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	r := newTestRecorder()
	now := at("2026-11-24")
	add := func(ch, u string, n int) {
		for i := 0; i < n; i++ {
			r.message(msg(g, ch, u, now), now)
		}
	}
	for i := 0; i < 12; i++ {
		add("chat", "u"+string(rune('a'+i)), i+1) // ua 1 条 … ul 12 条
	}
	add("thread1", "ux", 20)
	add("thread2", "uy", 30)
	add("other", "uz", 40)
	if err := r.flush(ctx, st); err != nil {
		t.Fatal(err)
	}
	from, to := window(now, 7)
	top, err := st.topUsers(ctx, g, scope{Mode: scopeExact, Channel: "chat"}, from, to, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != 10 || top[0].ID != "ul" || top[0].Messages != 12 || top[9].ID != "uc" {
		t.Fatalf("成员 Top10 %+v", top)
	}
	ch, err := st.topChannels(ctx, g, from, to, 2)
	if err != nil {
		t.Fatal(err)
	}
	// chat 1+…+12=78 条；两个帖子并进论坛 50 条 2 人，比 other 的 40 条多
	if len(ch) != 2 || ch[0].ID != "chat" || ch[0].Messages != 78 || ch[0].Speakers != 12 ||
		ch[1].ID != "forum" || ch[1].Messages != 50 || ch[1].Speakers != 2 {
		t.Fatalf("频道 Top2 %+v", ch)
	}
	text := rankLines(top[:2], userMention, false)
	if text != "1. <@ul> — 12 条\n2. <@uk> — 11 条" {
		t.Fatalf("排行文字 %q", text)
	}
}

func TestRoleRows(t *testing.T) {
	roles := []*discordgo.Role{
		{ID: g, Name: "@everyone"},
		{ID: "bot", Name: "Bot", Managed: true},
		{ID: "r1", Name: "管理组"},
		{ID: "r2", Name: "已验证"},
		{ID: "r3", Name: "冷门"},
	}
	counts, err := parseRoleCounts([]byte(`{"r1": 5, "r2": 4000, "bot": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	msgs := map[string]int{"r1": 30, "r2": 900}
	rows := buildRoleRows(roles, g, counts, msgs, "")
	if len(rows) != 3 || rows[0].ID != "r2" || rows[0].Members != 4000 || rows[1].ID != "r1" || rows[2].ID != "r3" || rows[2].Members != 0 {
		t.Fatalf("身份组表 %+v", rows)
	}
	one := buildRoleRows(roles, g, nil, msgs, "r1")
	if len(one) != 1 || one[0].Members != -1 || one[0].Messages != 30 || membersText(one[0].Members) != "—" {
		t.Fatalf("只看一个组 %+v", one)
	}
	if _, err := parseRoleCounts([]byte(`[1,2]`)); err == nil {
		t.Fatal("格式不对应该报错")
	}
}

func TestReportHelpers(t *testing.T) {
	if num(1234567) != "1,234,567" || num(999) != "999" || num(-1000) != "-1,000" {
		t.Fatal("千分位不对")
	}
	b := string(csvBytes([]string{"日期", "发言数"}, [][]string{{"2026-11-24", "3"}, {"a,b", "1"}}))
	if b != "\ufeff日期,发言数\n2026-11-24,3\n\"a,b\",1\n" {
		t.Fatalf("CSV %q", b)
	}
	rows := make([]dayRow, 40)
	for i := range rows {
		rows[i] = dayRow{Day: at("2026-10-01").AddDate(0, 0, i).Format("2006-01-02"), Messages: i}
	}
	tt := trendTable(rows, true)
	if strings.Count(tt, "\n") != trendMaxRows+2 || !strings.Contains(tt, "11-09") || strings.Contains(tt, "10-09 ") {
		t.Fatalf("趋势表只列最近 %d 天：\n%s", trendMaxRows, tt)
	}
	if c := clip(strings.Repeat("字", 5000), 4000); len([]rune(c)) > 4000 {
		t.Fatal("没截断")
	}
}

type sliceSource []Record

func (s sliceSource) Each(_ context.Context, fn func(Record) error) error {
	for _, r := range s {
		if err := fn(r); err != nil {
			return err
		}
	}
	return nil
}
func (sliceSource) Close() error { return nil }

func TestImportSkipsLiveDays(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	r := newTestRecorder()
	r.message(msg(g, "chat", "u1", at("2026-11-20")), at("2026-11-20"))
	if err := r.flush(ctx, st); err != nil { // 实时记录从 11-20 开始
		t.Fatal(err)
	}
	src := sliceSource{
		{GuildID: g, ChannelID: "chat", AuthorID: "u9", Time: at("2026-11-19")},
		{GuildID: g, ChannelID: "thread1", ParentID: "forum", AuthorID: "u9", Time: at("2026-11-18"), RoleIDs: []string{"r1"}},
		{GuildID: g, ChannelID: "chat", AuthorID: "u9", Time: at("2026-11-20")},           // 已有实时记录的日子
		{GuildID: g, ChannelID: "chat", AuthorID: "b", Time: at("2026-11-10"), Bot: true}, // bot
		{GuildID: "2", ChannelID: "chat", AuthorID: "u9", Time: at("2026-11-10")},         // 别的服务器
		{GuildID: g, ChannelID: "chat", AuthorID: "u9"},                                   // 没有时间
	}
	res, err := Import(ctx, st.db, src, func(id string) bool { return id == g })
	if err != nil {
		t.Fatal(err)
	}
	if res.Read != 6 || res.Imported != 2 || res.Skipped != 4 {
		t.Fatalf("导入结果 %+v", res)
	}
	tot, _ := st.totals(ctx, g, scope{Mode: scopeTree, Channel: "forum"}, "2026-11-01", "2026-11-30")
	if tot.Messages != 1 {
		t.Fatalf("导入的子区发言应能按论坛查到：%+v", tot)
	}
	if d, _ := st.firstDay(ctx, g); d != "2026-11-20" {
		t.Fatalf("导入不应改开始记录日：%q", d)
	}
	if _, err := OpenBackup("x"); !errors.Is(err, ErrBackupFormat) {
		t.Fatal("备份读取还没实现，应该报 ErrBackupFormat")
	}
}
