package bot

import (
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

func component(guild, id string) *discordgo.InteractionCreate {
	return &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		Type: discordgo.InteractionMessageComponent, GuildID: guild,
		Data: discordgo.MessageComponentInteractionData{CustomID: id},
	}}
}

// 私信里的按钮没有 GuildID：任期问询和别的模块登记过的要放行，别的不放行。
func TestDMComponent(t *testing.T) {
	core.AllowDMComponent("dmtest:")
	for id, want := range map[string]bool{
		"rt:k:12": true, "rt:q:12": true, "dmtest:ok:abc": true, "dmtest:no:abc": true,
		"rp:open": false, "wb:x": false, "": false,
	} {
		if got := dmComponent(component("", id)); got != want {
			t.Errorf("私信 %q：%v，想要 %v", id, got, want)
		}
	}
	if dmComponent(component("123", "rt:k:12")) {
		t.Error("不在配置里的服务器不能借这个例外进来")
	}
	form := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{Type: discordgo.InteractionModalSubmit,
		Data: discordgo.ModalSubmitInteractionData{CustomID: "rt:k:12"}}}
	if dmComponent(form) {
		t.Error("只放行按钮，不放行表单")
	}
}

func TestClicker(t *testing.T) {
	i := component("", "rt:k:1")
	i.User = &discordgo.User{ID: "7"}
	if u := clicker(i); u == nil || u.ID != "7" {
		t.Fatal("私信里认 User")
	}
	i.Member = &discordgo.Member{User: &discordgo.User{ID: "8"}}
	if u := clicker(i); u == nil || u.ID != "8" {
		t.Fatal("服务器里认 Member")
	}
	if clicker(component("", "x")) != nil {
		t.Fatal("都没有就是 nil")
	}
}
