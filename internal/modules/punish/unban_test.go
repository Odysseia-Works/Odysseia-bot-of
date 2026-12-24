package punish

import (
	"testing"

	"github.com/bwmarrin/discordgo"
)

// /解封：用户、理由两项都必填，理由最长 300 字（和「按 ID 解封」表单一样）。
func TestUnbanCommand(t *testing.T) {
	c := unbanCommand()
	if c.Name != "解封" || len(c.Options) != 2 {
		t.Fatalf("指令定义不对：%+v", c)
	}
	u, r := c.Options[0], c.Options[1]
	if u.Name != optUnbanUser || u.Type != discordgo.ApplicationCommandOptionUser || !u.Required {
		t.Fatalf("用户选项不对：%+v", u)
	}
	if r.Name != optUnbanReason || r.Type != discordgo.ApplicationCommandOptionString || !r.Required || r.MaxLength != 300 {
		t.Fatalf("理由选项不对：%+v", r)
	}
}
