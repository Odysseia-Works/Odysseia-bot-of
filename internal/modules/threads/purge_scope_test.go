package threads

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestPurgeWindowBefore(t *testing.T) {
	now := time.Now()
	for v, dur := range map[string]time.Duration{"b1d": 24 * time.Hour, "b7d": 7 * 24 * time.Hour, "b30d": 30 * 24 * time.Hour} {
		if a, b := purgeWindow(v, time.Time{}, now); !a.IsZero() || !b.Equal(now.Add(-dur)) {
			t.Errorf("%s 应该是「早于 N 天前」：%v %v", v, a, b)
		}
	}
}

func TestScopeIDsFromText(t *testing.T) {
	raw := "https://discord.com/channels/100000000000000001/100000000000000011/100000000000000999\n" +
		"<#100000000000000013> 100000000000000013\nptb.discord.com/channels/100000000000000001/100000000000000012 乱写 12"
	got := scopeIDsFromText(raw)
	want := []string{"100000000000000011", "100000000000000012", "100000000000000013"}
	if !slices.Equal(got, want) {
		t.Fatalf("排除项解析不对：%v", got)
	}
	if got := snowflakes("<@100000000000000021>, 100000000000000022 x"); !slices.Equal(got, []string{"100000000000000021", "100000000000000022"}) {
		t.Fatal(got)
	}
}

func TestPanelAllGuildAction(t *testing.T) {
	now := time.Now()
	d := purgeDraft{ID: "d", ActorID: "me", Origin: "900", Users: []string{"x"}, Range: "b7d", NoThreads: true, AllGuild: true,
		Channels: []string{"1"}, ExclSel: []string{"5", "6"}, ExclIDs: []string{"6", "7"}}
	a := buildPanelAction(d, "", time.Time{}, now)
	if a.ChannelID != "900" {
		t.Fatalf("全服务器时主频道用打开面板的频道：%s", a.ChannelID)
	}
	p, err := paramsFromAction(a)
	if err != nil || !p.AllGuild || !p.Threads || len(p.Channels) != 0 || !slices.Equal(p.Excluded, []string{"5", "6", "7"}) {
		t.Fatalf("参数不对：%+v %v", p, err)
	}
	if !p.After.IsZero() || !p.Before.Equal(now.Add(-7*24*time.Hour).Truncate(time.Second)) {
		t.Fatalf("截止时间不对：%v %v", p.After, p.Before)
	}
	lines := strings.Join(describePanelPurge(a), "\n")
	for _, want := range []string{"全服务器", "排除：<#5> <#6> <#7>", "早于"} {
		if !strings.Contains(lines, want) {
			t.Errorf("确认卡缺少 %q：\n%s", want, lines)
		}
	}
	// 不是全服务器时照旧要选频道
	a.Extra["all_guild"], a.Extra["channels"] = "", ""
	if _, err := paramsFromAction(a); err == nil {
		t.Fatal("没选频道又不是全服务器应该报错")
	}
}

func TestExpandScope(t *testing.T) {
	ch := func(id, parent string, typ discordgo.ChannelType) *discordgo.Channel {
		return &discordgo.Channel{ID: id, ParentID: parent, Type: typ}
	}
	all := []*discordgo.Channel{
		ch("c1", "", discordgo.ChannelTypeGuildCategory),
		ch("t1", "c1", discordgo.ChannelTypeGuildText),
		ch("f1", "c1", discordgo.ChannelTypeGuildForum),
		ch("v1", "c1", discordgo.ChannelTypeGuildVoice),
		ch("c2", "", discordgo.ChannelTypeGuildCategory),
		ch("t2", "c2", discordgo.ChannelTypeGuildText),
		ch("n1", "", discordgo.ChannelTypeGuildNews),
		ch("s1", "", discordgo.ChannelTypeGuildStore),
	}
	ids := func(cs []*discordgo.Channel) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.ID)
		}
		return out
	}
	// 全服务器：所有能扫的频道，排除类别 c2 下面的
	out, skipped := expandScope(nil, all, true, map[string]bool{"c2": true}, nil)
	if !slices.Equal(ids(out), []string{"t1", "f1", "v1", "n1"}) || skipped != 1 {
		t.Fatalf("全服务器展开不对：%v %d", ids(out), skipped)
	}
	// 选类别＝下面的频道；直接选的子区在排除的类别里也要去掉；重复的只算一次
	th := &discordgo.Channel{ID: "th1", ParentID: "t2", Type: discordgo.ChannelTypeGuildPublicThread}
	gp := func(c *discordgo.Channel) string {
		if c.ParentID == "t2" {
			return "c2"
		}
		return ""
	}
	out, skipped = expandScope([]*discordgo.Channel{all[0], all[1], th}, all, false, map[string]bool{"f1": true, "c2": true}, gp)
	if !slices.Equal(ids(out), []string{"t1", "v1"}) || skipped != 2 {
		t.Fatalf("类别展开不对：%v %d", ids(out), skipped)
	}
	// 排除了类别本身
	if out, _ := expandScope([]*discordgo.Channel{all[0]}, all, false, map[string]bool{"c1": true}, nil); len(out) != 0 {
		t.Fatal("排除了类别就不扫下面的频道")
	}
	if !isExcluded(&discordgo.Channel{ID: "x", ParentID: "f1"}, map[string]bool{"c1": true}, "c1") {
		t.Fatal("帖子所在论坛的类别被排除，帖子也算排除")
	}
	if isExcluded(&discordgo.Channel{ID: "x", ParentID: "f1"}, map[string]bool{"c2": true}, "c1") {
		t.Fatal("不相干的排除项不该算")
	}
}

func TestWidePurge(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	day := 24 * time.Hour
	cases := []struct {
		name string
		p    purgeParams
		want bool
	}{
		{"一个频道最近 24 小时", purgeParams{Channels: []string{"1"}, After: now.Add(-day)}, false},
		{"五个频道最近 30 天", purgeParams{Channels: []string{"1", "2", "3", "4", "5"}, After: now.Add(-30 * day)}, false},
		{"六个频道最近 30 天", purgeParams{Channels: []string{"1", "2", "3", "4", "5", "6"}, After: now.Add(-30 * day)}, false},
		{"全服务器最近 30 天", purgeParams{AllGuild: true, After: now.Add(-30 * day)}, false},
		{"全服务器全部历史", purgeParams{AllGuild: true}, true},
		{"刚好 31 天", purgeParams{Channels: []string{"1"}, After: now.Add(-31 * day)}, false},
		{"自定义起点在 32 天前", purgeParams{Channels: []string{"1"}, After: now.Add(-32 * day)}, true},
		{"全部历史", purgeParams{Channels: []string{"1"}}, true},
		{"早于七天前", purgeParams{Channels: []string{"1"}, Before: now.Add(-7 * day)}, true},
		{"自定义起点在一年前", purgeParams{Channels: []string{"1"}, After: now.Add(-365 * day)}, true},
	}
	for _, c := range cases {
		if got := widePurge(c.p, now); got != c.want {
			t.Errorf("%s：得到 %v", c.name, got)
		}
	}
}

// 只删自己的消息：范围再大也不标「大范围」（本人确认就行）；带了别人、没选人（＝所有人）照旧要标。
func TestSelfOnlyPurgeNotWide(t *testing.T) {
	now := time.Now()
	wide := func(users []string, allGuild bool) (string, string) {
		d := purgeDraft{ID: "d", ActorID: "100000000000000021", Origin: "900", Users: users, Range: "all", Channels: []string{"1"}, AllGuild: allGuild}
		a := buildPanelAction(d, "", time.Time{}, now)
		return a.Extra["wide"], a.Extra["all_guild"]
	}
	if w, _ := wide([]string{"100000000000000021"}, false); w != "" {
		t.Error("只删自己的全部历史不该算大范围")
	}
	if w, _ := wide([]string{"100000000000000021", "100000000000000022"}, false); w != "1" {
		t.Error("带了别人要算大范围")
	}
	if w, _ := wide(nil, false); w != "1" {
		t.Error("没选人（所有人）要算大范围")
	}
	if w, g := wide([]string{"100000000000000021"}, true); w != "1" || g != "1" {
		t.Error("只删自己但勾了全服务器，全部历史照旧要别的管理同意")
	}
}
