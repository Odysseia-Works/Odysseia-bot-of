package fourword

import (
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

func TestPrecheck(t *testing.T) {
	f := config.FourWord{NormalRole: "normal", PenaltyRole: "penalty"}
	cases := []struct {
		name             string
		punish           bool
		roles            []string
		timedOut, warned bool
		want             string
	}{
		{"正常处罚", true, []string{"normal", "x"}, false, false, ""},
		{"没有正常组", true, []string{"x"}, false, false, "目标成员当前没有正常身份组，无法执行四字处罚。"},
		{"已有处罚组", true, []string{"normal", "penalty"}, false, false, "目标成员当前已有处罚身份组，无法重复处罚。"},
		{"在禁言中", true, []string{"normal"}, true, false, "目标成员当前已经处于禁言状态，请先处理现有禁言后再执行四字处罚。"},
		{"有警告", true, []string{"normal"}, false, true, "目标成员当前已有警告处罚，请先处理现有警告后再执行四字处罚。"},
		{"正常恢复", false, []string{"penalty"}, true, true, ""},
		{"没有处罚组", false, []string{"normal"}, false, false, "目标成员当前没有处罚身份组，无法执行四字恢复。"},
	}
	for _, c := range cases {
		if got := precheck(f, c.punish, c.roles, c.timedOut, c.warned); got != c.want {
			t.Errorf("%s：得到 %q", c.name, got)
		}
	}
}

func TestRegisteredAndCommand(t *testing.T) {
	for _, k := range []string{KindPunish, KindRestore} {
		if _, ok := core.HandlerFor(k); !ok {
			t.Errorf("动作 %s 没注册", k)
		}
		if !config.KnownAction(k) {
			t.Errorf("动作 %s 不在动作表里", k)
		}
	}
	if cmds := New().Commands(); len(cmds) != 0 {
		t.Errorf("/四字 已经并进 /处罚 面板，不该再注册指令：%+v", cmds)
	}
	if a := Action(true, "u", " 改标签 "); a.Kind != KindPunish || a.Targets[0] != "u" || a.Reason != "改标签" {
		t.Errorf("四字处罚操作不对：%+v", a)
	}
	if a := Action(false, "u", "x"); a.Kind != KindRestore || a.Targets[0] != "u" || a.Reason != "" {
		t.Errorf("四字恢复操作不对：%+v", a)
	}
	if reasonOrDefault("  ") != "四字" || reasonOrDefault("改标签") != "改标签" {
		t.Error("默认原因不对")
	}
}
