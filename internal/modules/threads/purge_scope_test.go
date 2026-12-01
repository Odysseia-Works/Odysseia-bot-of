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
