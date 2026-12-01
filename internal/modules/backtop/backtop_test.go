package backtop

import (
	"context"
	"errors"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// fakeAPI 模拟 Discord：starters 是「频道/消息」→ 是否存在，oldest 是频道 → 最早消息 ID。
type fakeAPI struct {
	starters map[string]bool
	oldest   map[string]string
	calls    []string
}

func (f *fakeAPI) ChannelMessage(channelID, messageID string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	f.calls = append(f.calls, "msg "+channelID+"/"+messageID)
	if f.starters[channelID+"/"+messageID] {
		return &discordgo.Message{ID: messageID, ChannelID: channelID}, nil
	}
	return nil, errors.New("404 Unknown Message")
}

func (f *fakeAPI) ChannelMessages(channelID string, limit int, beforeID, afterID, aroundID string, _ ...discordgo.RequestOption) ([]*discordgo.Message, error) {
	f.calls = append(f.calls, "list "+channelID+" after="+afterID)
	if limit != 1 || afterID != "0" || beforeID != "" || aroundID != "" {
		return nil, errors.New("参数不对")
	}
	if id, ok := f.oldest[channelID]; ok {
		return []*discordgo.Message{{ID: id}}, nil
	}
	return nil, nil
}

var (
	forum = &discordgo.Channel{ID: "F", Type: discordgo.ChannelTypeGuildForum}
	media = &discordgo.Channel{ID: "M", Type: discordgo.ChannelTypeGuildMedia}
	text  = &discordgo.Channel{ID: "T", Type: discordgo.ChannelTypeGuildText}
)

func thread(id, parent string) *discordgo.Channel {
	return &discordgo.Channel{ID: id, ParentID: parent, Type: discordgo.ChannelTypeGuildPublicThread}
}

func TestForumThreadUsesThreadID(t *testing.T) {
	for _, p := range []*discordgo.Channel{forum, media} {
		api := &fakeAPI{}
		got, ok := findFirst(context.Background(), api, thread("100", p.ID), p)
		if !ok || got != (Target{ChannelID: "100", MessageID: "100"}) {
			t.Fatalf("论坛帖应直接用帖子 ID：%+v", got)
		}
		if len(api.calls) != 0 {
			t.Fatalf("论坛帖不应该调接口：%v", api.calls)
		}
	}
}

func TestTextThreadStarter(t *testing.T) {
	api := &fakeAPI{starters: map[string]bool{"T/200": true}, oldest: map[string]string{"200": "201"}}
	got, ok := findFirst(context.Background(), api, thread("200", "T"), text)
	if !ok || got != (Target{ChannelID: "T", MessageID: "200"}) {
		t.Fatalf("应该跳到上级频道里的开帖消息：%+v", got)
	}
}

func TestTextThreadNoStarterFallsBackToEarliest(t *testing.T) {
	api := &fakeAPI{oldest: map[string]string{"300": "305"}}
	got, ok := findFirst(context.Background(), api, thread("300", "T"), text)
	if !ok || got != (Target{ChannelID: "300", MessageID: "305"}) {
		t.Fatalf("查不到开帖消息应该用帖子里最早的一条：%+v", got)
	}
}

func TestThreadUnknownParent(t *testing.T) {
	// 上级频道查不到时按普通帖子处理：先查开帖消息，再找最早一条
	api := &fakeAPI{oldest: map[string]string{"400": "401"}}
	got, ok := findFirst(context.Background(), api, thread("400", "X"), nil)
	if !ok || got.MessageID != "401" {
		t.Fatalf("得到 %+v", got)
	}
	if len(api.calls) != 2 {
		t.Fatalf("应该先查开帖消息再查最早一条：%v", api.calls)
	}
}

func TestEmptyThread(t *testing.T) {
	api := &fakeAPI{}
	if _, ok := findFirst(context.Background(), api, thread("500", "T"), text); ok {
		t.Fatal("空帖子应该找不到")
	}
}

func TestNormalChannelEarliest(t *testing.T) {
	api := &fakeAPI{oldest: map[string]string{"T": "999"}}
	got, ok := findFirst(context.Background(), api, text, nil)
	if !ok || got != (Target{ChannelID: "T", MessageID: "999"}) {
		t.Fatalf("普通频道应该跳到最早一条：%+v", got)
	}
	if len(api.calls) != 1 || api.calls[0] != "list T after=0" {
		t.Fatalf("应该只用 after=0 查一次：%v", api.calls)
	}
}

func TestNormalChannelEmpty(t *testing.T) {
	if _, ok := findFirst(context.Background(), &fakeAPI{}, text, nil); ok {
		t.Fatal("空频道应该找不到")
	}
}

func TestURL(t *testing.T) {
	got := Target{ChannelID: "2", MessageID: "3"}.URL("1")
	if got != "https://discord.com/channels/1/2/3" {
		t.Fatalf("链接不对：%s", got)
	}
}

func TestCommandsRespectConfig(t *testing.T) {
	if n := len(New().Commands()); n != 2 {
		t.Fatalf("没设置配置时应注册 2 个命令，得到 %d", n)
	}
	off := &config.Config{BackTop: config.BackTop{Enabled: false}}
	if n := len(New().WithConfig(off).Commands()); n != 0 {
		t.Fatalf("关闭时不应注册命令，得到 %d", n)
	}
	on := &config.Config{BackTop: config.BackTop{Enabled: true}}
	cmds := New().WithConfig(on).Commands()
	if len(cmds) != 2 {
		t.Fatalf("开启时应注册 2 个命令，得到 %d", len(cmds))
	}
	// bot.go 按名字去重，两个命令不能同名
	if cmds[0].Name == cmds[1].Name {
		t.Fatal("斜杠命令和右键菜单不能同名")
	}
	if cmds[1].Type != discordgo.MessageApplicationCommand {
		t.Fatal("第二个应该是消息右键菜单")
	}
	for _, c := range cmds {
		if c.DefaultMemberPermissions != nil {
			t.Fatal("任何人都能用，不应该设置默认权限")
		}
	}
}
