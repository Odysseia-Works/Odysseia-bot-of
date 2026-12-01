package creator

import (
	"testing"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/worksource"
)

func TestRegistered(t *testing.T) {
	for _, k := range []string{kindEntry} {
		if _, ok := core.HandlerFor(k); !ok {
			t.Errorf("动作 %s 没注册", k)
		}
		if !config.KnownAction(k) {
			t.Errorf("动作 %s 不在 config 的动作表里", k)
		}
	}
}

// 指令结构要符合 Discord 的限制，子指令要和 HandleCommand 里认的对上。
func TestCommandsValid(t *testing.T) {
	cmds := New().Commands()
	if len(cmds) != 1 || cmds[0].Name != cmdName || cmds[0].DefaultMemberPermissions == nil {
		t.Fatalf("应该只有一条对普通成员隐藏的 /%s", cmdName)
	}
	var walk func(opts []*discordgo.ApplicationCommandOption, path string)
	subs := map[string]bool{}
	walk = func(opts []*discordgo.ApplicationCommandOption, path string) {
		for _, o := range opts {
			if n := utf8.RuneCountInString(o.Name); n == 0 || n > 32 {
				t.Errorf("参数名 %q 长度不对", o.Name)
			}
			if n := utf8.RuneCountInString(o.Description); n == 0 || n > 100 {
				t.Errorf("%q 的说明长度不对", o.Name)
			}
			p := o.Name
			if path != "" {
				p = path + " " + o.Name
			}
			switch o.Type {
			case discordgo.ApplicationCommandOptionSubCommandGroup:
				walk(o.Options, p)
			case discordgo.ApplicationCommandOptionSubCommand:
				subs[p] = true
				walk(o.Options, p)
			}
		}
	}
	walk(cmds[0].Options, "")
	if len(subs) != 2 || !subs[grpEntry+" "+subSetup] || !subs[grpEntry+" "+subDelete] {
		t.Errorf("子指令：%v", subs)
	}
	if utf8.RuneCountInString(cmds[0].Description) > 100 {
		t.Error("指令说明太长")
	}
}

// 论坛帖子这种作品来源已经登记，领取流程能按名字找到。
func TestForumSourceRegistered(t *testing.T) {
	s, ok := worksource.Get(config.WorkSourceForum)
	if !ok {
		t.Fatal("discord_forum 没登记")
	}
	if _, ok := s.(ForumSource); !ok {
		t.Fatalf("登记的不是 ForumSource：%T", s)
	}
}
