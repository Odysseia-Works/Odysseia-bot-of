package rotation

import (
	"slices"
	"testing"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// /分管轮替 的子指令（没有添加/移除蛙人呼叫组：呼叫权限在能力表 frog_call）。
func TestCommands(t *testing.T) {
	cmds := New().Commands()
	if len(cmds) != 2 || cmds[0].Name != cmdRotation || cmds[1].Name != cmdFrog {
		t.Fatalf("%+v", cmds)
	}
	var subs []string
	for _, o := range cmds[0].Options {
		if o.Type != discordgo.ApplicationCommandOptionSubCommand {
			t.Errorf("%s 不是子指令", o.Name)
		}
		subs = append(subs, o.Name)
		for _, x := range o.Options {
			if utf8.RuneCountInString(x.Description) > 100 || utf8.RuneCountInString(x.Name) > 32 {
				t.Errorf("%s.%s 名字或说明太长", o.Name, x.Name)
			}
		}
	}
	want := []string{"创建", "删除", "查看", "设置规则", "添加频道", "移除频道", "添加冲突", "移除冲突", "设置蛙人", "清除蛙人", "设置蛙人冷却",
		"查看蛙人设置", "立即问询", "立即招募", "立即结算", "结束招募", "审计"}
	if !slices.Equal(subs, want) {
		t.Errorf("子指令：%v", subs)
	}
	if len(subs) > 25 {
		t.Error("超过 Discord 上限 25")
	}
	for _, c := range cmds {
		if c.DefaultMemberPermissions != nil {
			t.Errorf("%s 不设默认权限（蛙人、权限组也要能用，可见范围由 cmdperm 按能力表同步）", c.Name)
		}
	}
}

func TestActionsKnown(t *testing.T) {
	for _, k := range []string{kindConfig, kindRun, kindView, kindApply, kindFrog} {
		if !config.KnownAction(k) {
			t.Errorf("%s 没加在 config/actions.go", k)
		}
		if _, ok := core.HandlerFor(k); !ok {
			t.Errorf("%s 没注册", k)
		}
	}
}

func TestDescribe(t *testing.T) {
	a := &core.Action{RoleID: "frog", Extra: map[string]string{"sub": subRules, "set:" + optCapacity: "30", "set:" + optEnabled: "false"}}
	if got := (configHandler{}).Describe(nil, a); len(got) != 1 || got[0] != "修改 <@&frog> 的轮替规则：人数上限=30，是否启用=false" {
		t.Errorf("%v", got)
	}
	a = &core.Action{RoleID: "frog", Extra: map[string]string{"sub": subAddChannel, "kind": kindRecruit, "channel": "c"}}
	if got := (configHandler{}).Describe(nil, a); got[0] != "添加 <@&frog> 的招募频道：<#c>" {
		t.Errorf("%v", got)
	}
	a = &core.Action{RoleID: "frog", Extra: map[string]string{"round": "5"}}
	if got := (applyHandler{}).Describe(nil, a); len(got) != 2 || got[0] != "确定要申请 <@&frog> 吗？（公开招募场次 #5）" {
		t.Errorf("%v", got)
	}
	for _, sub := range []string{subInquireNow, subRecruitNow, subSettleNow, subCloseRecruit} {
		if got := (runHandler{}).Describe(nil, &core.Action{RoleID: "frog", Extra: map[string]string{"sub": sub}}); len(got) != 1 {
			t.Errorf("%s：%v", sub, got)
		}
	}
}
