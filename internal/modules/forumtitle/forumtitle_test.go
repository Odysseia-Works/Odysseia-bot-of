package forumtitle

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/xuri/excelize/v2"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

func TestActionsKnown(t *testing.T) {
	for _, k := range []string{kindExport, kindEdit} {
		if !config.KnownAction(k) {
			t.Errorf("动作 %s 没有加进 actions.go", k)
		}
	}
	if _, ok := core.HandlerFor(kindEdit); !ok {
		t.Fatal("forum_title_edit 没有注册")
	}
}

func TestCommandShape(t *testing.T) {
	cmds := New().Commands()
	if len(cmds) != 1 || cmds[0].Name != cmdName {
		t.Fatalf("指令不对：%+v", cmds)
	}
	var subs []string
	for _, o := range cmds[0].Options {
		subs = append(subs, o.Name)
		if len([]rune(o.Description)) > 100 {
			t.Errorf("%s 说明太长", o.Name)
		}
	}
	if !slices.Equal(subs, []string{"添加", "移除", "列表", "导出", "导出标签"}) {
		t.Fatalf("子指令不对：%v", subs)
	}
}

func TestNormalizeAndConfig(t *testing.T) {
	if normalizeForumID(" <#123> ") != "123" || normalizeForumID(" 456 ") != "456" || normalizeForumID("abc") != "abc" {
		t.Fatal("normalizeForumID 不对")
	}
	c, err := parseConfig(`{"forumIds":["1"," 2","1",""]}`)
	if err != nil || !slices.Equal(c.ForumIDs, []string{"1", "2"}) {
		t.Fatalf("读列表不对：%v %v", c, err)
	}
	if c, err := parseConfig(""); err != nil || len(c.ForumIDs) != 0 {
		t.Fatal("空的应该是空列表")
	}
	if _, err := parseConfig("{坏的"); err == nil {
		t.Fatal("坏 JSON 应该报错")
	}
}

func TestApplyEdit(t *testing.T) {
	c := exportConfig{ForumIDs: []string{"1"}}
	next, msg, err := applyEdit(c, map[string]string{"op": "add", "forum": "2", "guild_name": "主服", "forum_name": "聊天"})
	if err != nil || !slices.Equal(next.ForumIDs, []string{"1", "2"}) || !strings.Contains(msg, "现在一共 **2** 个论坛") ||
		!strings.Contains(msg, "**主服 / 聊天**（`2`）") {
		t.Fatalf("添加不对：%v %q %v", next, msg, err)
	}
	if !slices.Equal(c.ForumIDs, []string{"1"}) {
		t.Fatal("不该改原来的列表")
	}
	if n, msg, err := applyEdit(next, map[string]string{"op": "add", "forum": "2"}); err != nil || len(n.ForumIDs) != 2 || !strings.Contains(msg, "本来就在导出列表里了") {
		t.Fatalf("重复添加不对：%q %v", msg, err)
	}
	next, msg, err = applyEdit(next, map[string]string{"op": "remove", "forum": "1"})
	if err != nil || !slices.Equal(next.ForumIDs, []string{"2"}) || !strings.Contains(msg, "现在还有 **1** 个") {
		t.Fatalf("移除不对：%v %q %v", next, msg, err)
	}
	if _, _, err := applyEdit(next, map[string]string{"op": "remove", "forum": "9"}); err == nil {
		t.Fatal("移除不在列表的应该报错")
	}
}

func forumFixture() *discordgo.Channel {
	return &discordgo.Channel{ID: "500", GuildID: "100", Name: "聊天论坛", Type: discordgo.ChannelTypeGuildForum,
		AvailableTags: []discordgo.ForumTag{{ID: "t1", Name: "求助", Moderated: true, EmojiName: "❓"}, {ID: "t2", Name: "分享"}}}
}

func TestRows(t *testing.T) {
	forum := forumFixture()
	// 1300000000000000000 这个 ID 的时间是 2024-10-23 左右
	th := &discordgo.Channel{ID: "1300000000000000000", ParentID: "500", Name: "标题", OwnerID: "42", AppliedTags: []string{"t2", "tx"},
		ThreadMetadata: &discordgo.ThreadMetadata{Archived: true, Locked: false}}
	r := toThreadRow("主服", forum, th)
	if r.Tags != "分享 | [未知TAG:tx]" || r.TagIDs != "t2 | tx" || !r.Archived || r.Locked ||
		r.ThreadURL != "https://discord.com/channels/100/1300000000000000000" || r.Created.IsZero() {
		t.Fatalf("帖子行不对：%+v", r)
	}
	tags := toTagRows("主服", forum)
	if len(tags) != 2 || tags[0].Order != 1 || tags[0].Moderated != "是" || tags[1].Moderated != "否" || tags[0].TagCount != 2 || tags[0].Emoji != "❓" {
		t.Fatalf("Tag 行不对：%+v", tags)
	}
	empty := toTagRows("主服", &discordgo.Channel{ID: "501", GuildID: "100", Name: "空论坛"})
	if len(empty) != 1 || empty[0].Order != 0 || empty[0].TagCount != 0 {
		t.Fatalf("没有 Tag 的论坛也要留一行：%+v", empty)
	}
}

func TestSort(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []threadRow{
		{GuildName: "主服", ForumName: "论坛B", Title: "x", Created: t0},
		{GuildName: "卡区", ForumName: "论坛A", Title: "b", Created: t0.Add(time.Hour)},
		{GuildName: "卡区", ForumName: "论坛A", Title: "a", Created: t0.Add(time.Hour)},
		{GuildName: "卡区", ForumName: "论坛A", Title: "z", Created: t0},
	}
	sortThreadRows(rows)
	var got []string
	for _, r := range rows {
		got = append(got, r.GuildName+r.Title)
	}
	// 拼音：卡（ka）在主（zhu）前面
	if !slices.Equal(got, []string{"卡区z", "卡区a", "卡区b", "主服x"}) {
		t.Fatalf("排序不对：%v", got)
	}
	tags := []tagRow{{GuildName: "主服", ForumName: "甲", Order: 2}, {GuildName: "主服", ForumName: "甲", Order: 1}}
	sortTagRows(tags)
	if tags[0].Order != 1 {
		t.Fatal("Tag 按顺序排")
	}
}

func TestNextCursor(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if n, ok := nextCursor(nil, t0, 100); !ok || !n.Equal(t0.Add(time.Millisecond)) {
		t.Fatal("第一页之后往后 1 毫秒")
	}
	prev := t0.Add(time.Millisecond)
	// 整页都在同一毫秒：严格用最早的时间往前走
	if n, ok := nextCursor(&prev, t0, 99); !ok || !n.Equal(t0) {
		t.Fatalf("同一毫秒要严格往前：%v %v", n, ok)
	}
	if _, ok := nextCursor(&t0, t0, 0); ok {
		t.Fatal("没有进展应该停")
	}
	early := t0.Add(-time.Hour)
	if n, ok := nextCursor(&t0, early, 0); !ok || !n.Equal(early) {
		t.Fatal("没有新帖子时严格用最早时间")
	}
}

func TestWorkbooks(t *testing.T) {
	forum := forumFixture()
	th := &discordgo.Channel{ID: "1300000000000000000", ParentID: "500", Name: "很长的标题", AppliedTags: []string{"t1"}}
	data, err := buildThreadWorkbook([]threadRow{toThreadRow("主服", forum, th)}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := f.GetSheetList(); !slices.Equal(got, []string{"帖子标题"}) {
		t.Fatalf("工作表不对：%v", got)
	}
	rows, err := f.GetRows("帖子标题")
	if err != nil || len(rows) != 2 {
		t.Fatalf("行数不对：%v %v", rows, err)
	}
	if rows[0][4] != "帖子标题" || rows[1][4] != "很长的标题" || rows[1][11] != "求助" || rows[1][0] != "主服" {
		t.Fatalf("内容不对：%v", rows)
	}
	if !strings.HasPrefix(rows[1][8], "2024-") {
		t.Fatalf("创建时间应该是日期：%q", rows[1][8])
	}
	if rows[1][9] != "FALSE" {
		t.Fatalf("已归档应该是布尔值：%q", rows[1][9])
	}

	data, err = buildTagWorkbook(toTagRows("主服", forum), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f2, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	rows, err = f2.GetRows("论坛标签")
	if err != nil || len(rows) != 3 || rows[0][8] != "仅管理员可管理" || rows[1][6] != "求助" || rows[1][5] != "1" {
		t.Fatalf("Tag 表不对：%v %v", rows, err)
	}
}

func TestFileStamp(t *testing.T) {
	got := fileStamp(time.Date(2026, 11, 28, 10, 5, 6, 789e6, time.UTC))
	if got != "2026-11-28T10-05-06-789Z" {
		t.Fatal(got)
	}
	if clip("一二三四", 3) != "一二…" || clip("ab", 3) != "ab" {
		t.Fatal("clip 不对")
	}
}
