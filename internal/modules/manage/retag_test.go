package manage

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func TestRetagged(t *testing.T) {
	cases := []struct {
		name    string
		cur     []string
		want    []string
		changed bool
	}{
		{"没有旧标签", []string{"x", "y"}, nil, false},
		{"没有标签", nil, nil, false},
		{"只有旧标签", []string{"old"}, []string{"new"}, true},
		{"其他标签不动、位置不变", []string{"a", "old", "b"}, []string{"a", "new", "b"}, true},
		{"本来就带新标签只去掉旧的", []string{"new", "a", "old"}, []string{"new", "a"}, true},
		{"新标签在旧标签后面", []string{"old", "a", "new"}, []string{"a", "new"}, true},
		{"满 5 个也不会超", []string{"a", "b", "old", "c", "d"}, []string{"a", "b", "new", "c", "d"}, true},
	}
	for _, c := range cases {
		got, changed := retagged(c.cur, "old", "new")
		if changed != c.changed || !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v changed=%v", c.name, got, changed)
		}
	}
}

func TestFindTagAndChoices(t *testing.T) {
	tags := []discordgo.ForumTag{
		{ID: "1", Name: "当期作品"},
		{ID: "2", Name: "往期作品", Moderated: true},
		{ID: "3", Name: "主服务器｜类脑娘"},
		{ID: "4", Name: "Tag A"},
	}
	for in, want := range map[string]string{"1": "1", "往期作品": "2", " 当期作品 ": "1", "tag a": "4", "没有": "", "": ""} {
		got, ok := findTag(tags, in)
		if ok != (want != "") || got.ID != want {
			t.Errorf("findTag(%q) = %q %v", in, got.ID, ok)
		}
	}
	all := retagChoices(tags, "")
	if len(all) != 4 || all[1].Name != "往期作品（仅管理可用）" || all[1].Value != "2" {
		t.Errorf("全部候选不对：%+v", all)
	}
	if got := retagChoices(tags, "作品"); len(got) != 2 {
		t.Errorf("按名字筛选不对：%+v", got)
	}
	if got := retagChoices(nil, ""); got == nil || len(got) != 0 {
		t.Errorf("没有标签时要给空列表（不是 nil）")
	}
}

type editCall struct {
	id       string
	tags     []string
	archived string // ""＝没带，"true" / "false"
}

func recorder(calls *[]editCall, fail func(c editCall) error) retagEdit {
	return func(id string, e *discordgo.ChannelEdit) error {
		c := editCall{id: id}
		if e.AppliedTags != nil {
			c.tags = *e.AppliedTags
		}
		if e.Archived != nil {
			c.archived = "false"
			if *e.Archived {
				c.archived = "true"
			}
		}
		if e.Locked != nil {
			return errors.New("不该动锁定状态")
		}
		*calls = append(*calls, c)
		if fail != nil {
			return fail(c)
		}
		return nil
	}
}

func thread(id string, archived bool, tags ...string) *discordgo.Channel {
	return &discordgo.Channel{ID: id, AppliedTags: tags, ThreadMetadata: &discordgo.ThreadMetadata{Archived: archived, Locked: archived}}
}

func TestRetagAllKeepsArchiveState(t *testing.T) {
	list := []*discordgo.Channel{
		thread("open", false, "old", "a"),
		thread("arch", true, "b", "old"),
	}
	var calls []editCall
	r, err := retagAll(context.Background(), list, "old", "new", 0, recorder(&calls, nil))
	if err != nil || r.ok != 2 || r.archived != 1 || r.left != 0 || len(r.failed) != 0 {
		t.Fatalf("结果不对：%+v %v", r, err)
	}
	want := []editCall{
		{id: "open", tags: []string{"new", "a"}},
		{id: "arch", archived: "false"},
		{id: "arch", tags: []string{"b", "new"}, archived: "true"},
	}
	if len(calls) != len(want) {
		t.Fatalf("调用次数不对：%+v", calls)
	}
	for n := range want {
		if calls[n].id != want[n].id || calls[n].archived != want[n].archived || !slices.Equal(calls[n].tags, want[n].tags) {
			t.Errorf("第 %d 次调用 %+v，应该是 %+v", n, calls[n], want[n])
		}
	}
	s := r.summary("当期作品", "往期作品")
	if !strings.Contains(s, "换了 2 个帖子") || !strings.Contains(s, "已归档 1 个") {
		t.Errorf("汇总不对：%s", s)
	}
}

func TestRetagAllFailure(t *testing.T) {
	list := []*discordgo.Channel{
		thread("ok", false, "old"),
		thread("bad", true, "old"),
		thread("ok2", false, "old"),
	}
	var calls []editCall
	// 归档帖打开以后改标签失败：要归档回去，后面的照常继续
	r, err := retagAll(context.Background(), list, "old", "new", 0, recorder(&calls, func(c editCall) error {
		if c.id == "bad" && c.tags != nil {
			return errors.New("boom")
		}
		return nil
	}))
	if err != nil || r.ok != 2 || r.archived != 0 || r.failed["bad"] == "" {
		t.Fatalf("结果不对：%+v %v", r, err)
	}
	last := calls[len(calls)-2]
	if last.id != "bad" || last.archived != "true" || last.tags != nil {
		t.Errorf("改标签失败后没有把帖子归档回去：%+v", calls)
	}
	if s := r.summary("a", "b"); !strings.Contains(s, "失败 1 个：<#bad>") {
		t.Errorf("汇总不对：%s", s)
	}
}

func TestRetagAllStopsOnFirstForbidden(t *testing.T) {
	list := []*discordgo.Channel{thread("a", false, "old"), thread("b", false, "old")}
	var calls []editCall
	forbidden := &discordgo.RESTError{Response: &http.Response{StatusCode: 403}, Message: &discordgo.APIErrorMessage{Code: 50013, Message: "Missing Permissions"}}
	_, err := retagAll(context.Background(), list, "old", "new", 0, recorder(&calls, func(editCall) error { return forbidden }))
	if !errors.Is(err, errRetagForbidden) || len(calls) != 1 {
		t.Fatalf("第一个就被拒绝时应该停下：err=%v calls=%d", err, len(calls))
	}
}

func TestRetagAllTimeout(t *testing.T) {
	list := []*discordgo.Channel{thread("a", false, "old"), thread("b", false, "old"), thread("c", false, "old")}
	ctx, cancel := context.WithCancel(context.Background())
	var calls []editCall
	r, err := retagAll(ctx, list, "old", "new", time.Hour, recorder(&calls, func(editCall) error { cancel(); return nil }))
	if err != nil || r.ok != 1 || r.left != 2 || len(calls) != 1 {
		t.Fatalf("到时间后剩下的要记在 left：%+v %v calls=%d", r, err, len(calls))
	}
	if s := r.summary("a", "b"); !strings.Contains(s, "还剩 2 个没换") {
		t.Errorf("汇总不对：%s", s)
	}
}

// 自动补全先看权限：没有「论坛换标签」能力的人拿不到任何候选，有的人照常列出标签。
func TestRetagAutocompleteNeedsPermission(t *testing.T) {
	s, _ := discordgo.New("Bot test")
	if err := s.State.GuildAdd(&discordgo.Guild{ID: "g1", Channels: []*discordgo.Channel{
		{ID: "f1", GuildID: "g1", Type: discordgo.ChannelTypeGuildForum,
			AvailableTags: []discordgo.ForumTag{{ID: "t1", Name: "旧标签"}, {ID: "t2", Name: "新标签"}}},
	}}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Grants: []config.Grant{{Name: "管理", Roles: []string{"r-admin"}, Actions: map[string]config.Rule{kindForumRetag: {}}}}}
	rt := &core.Runtime{S: s, Cfg: cfg, Policy: policy.New(cfg)}
	ask := func(m *discordgo.Member) []*discordgo.ApplicationCommandOptionChoice {
		return retagAutocompleteChoices(context.Background(), rt, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
			Type: discordgo.InteractionApplicationCommandAutocomplete, GuildID: "g1", ChannelID: "f1", Member: m,
			Data: discordgo.ApplicationCommandInteractionData{Name: cmdManage, Options: []*discordgo.ApplicationCommandInteractionDataOption{
				{Name: subRetag, Type: discordgo.ApplicationCommandOptionSubCommand, Options: []*discordgo.ApplicationCommandInteractionDataOption{
					{Name: optRetagFrom, Type: discordgo.ApplicationCommandOptionString, Value: "", Focused: true},
				}},
			}},
		}})
	}
	if got := ask(&discordgo.Member{User: &discordgo.User{ID: "u1"}, Roles: []string{"r-admin"}}); len(got) != 2 {
		t.Fatalf("有权限的人应该看到 2 个标签：%v", got)
	}
	for name, m := range map[string]*discordgo.Member{
		"普通成员":   {User: &discordgo.User{ID: "u2"}, Roles: []string{"r-member"}},
		"没有成员信息": nil,
	} {
		if got := ask(m); got == nil || len(got) != 0 {
			t.Errorf("%s：应该是空列表（不是 nil），拿到 %v", name, got)
		}
	}
}
