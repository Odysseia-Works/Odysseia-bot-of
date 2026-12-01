package autodelete

import (
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

func TestShouldDelete(t *testing.T) {
	list := []config.AutoDelete{{Channel: "search", KeepRoles: []string{"admin", "botdev"}, KeepUsers: []string{"vip"}}}
	msg := func(ch, uid string, bot bool, typ discordgo.MessageType) *discordgo.Message {
		return &discordgo.Message{GuildID: "g", ChannelID: ch, Type: typ, Author: &discordgo.User{ID: uid, Bot: bot}}
	}
	cases := []struct {
		name  string
		m     *discordgo.Message
		roles []string
		want  bool
	}{
		{"普通成员打字", msg("search", "u", false, discordgo.MessageTypeDefault), []string{"verified"}, true},
		{"普通成员回复", msg("search", "u", false, discordgo.MessageTypeReply), nil, true},
		{"别的频道", msg("chat", "u", false, discordgo.MessageTypeDefault), nil, false},
		{"bot", msg("search", "b", true, discordgo.MessageTypeDefault), nil, false},
		{"保留身份组", msg("search", "u", false, discordgo.MessageTypeDefault), []string{"verified", "botdev"}, false},
		{"保留成员", msg("search", "vip", false, discordgo.MessageTypeDefault), nil, false},
		{"系统消息", msg("search", "u", false, discordgo.MessageTypeChannelPinnedMessage), nil, false},
		{"指令回复", msg("search", "u", false, discordgo.MessageTypeChatInputCommand), nil, false},
	}
	for _, c := range cases {
		if got := shouldDelete(list, c.m, c.roles); got != c.want {
			t.Errorf("%s：得到 %v，应为 %v", c.name, got, c.want)
		}
	}
	wh := msg("search", "u", false, discordgo.MessageTypeDefault)
	wh.WebhookID = "w"
	if shouldDelete(list, wh, nil) {
		t.Error("webhook 不删")
	}
	if shouldDelete(nil, msg("search", "u", false, discordgo.MessageTypeDefault), nil) {
		t.Error("没配置不删")
	}
}
