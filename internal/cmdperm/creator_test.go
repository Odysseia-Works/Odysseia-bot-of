package cmdperm

import (
	"slices"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules"
)

// 所有模块的指令：会改东西的都要在对照表里；数量不能超过 Discord 的上限
// （每个服务器斜杠命令 100 条、用户右键 5 条、消息右键 5 条）。
func TestAllModuleCommands(t *testing.T) {
	cfg, err := config.Load("../../config/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	n := map[discordgo.ApplicationCommandType]int{}
	for _, m := range modules.All(cfg) {
		for _, c := range m.Commands() {
			typ := c.Type
			if typ == 0 {
				typ = discordgo.ChatApplicationCommand
			}
			n[typ]++
			// /自助身份组申请-查询我的活跃度 只读、照 TPB 全员可用，不进对照表。
			if (m.Name() == "creator" || m.Name() == "roles") && c.Name != "自助身份组申请-查询我的活跃度" {
				if _, ok := commandActions[key(c.Type, c.Name)]; !ok {
					t.Errorf("%s 模块的指令 %q 不在对照表里", m.Name(), c.Name)
				}
			}
		}
	}
	if n[discordgo.ChatApplicationCommand] > 100 || n[discordgo.UserApplicationCommand] > 5 || n[discordgo.MessageApplicationCommand] > 5 {
		t.Errorf("指令数超过 Discord 上限：%v", n)
	}
	// 创作者审核入口只给能力表里有 creator_entry 的人看
	mgr := cfg.Aliases["管理组"]
	roles, _, everyone := audience(cfg, commandActions[key(discordgo.ChatApplicationCommand, "创作者审核")], cfg.PrimaryGuild().ID, map[string]bool{mgr: true})
	if everyone || len(roles) != 1 || roles[0] != mgr {
		t.Errorf("/创作者审核 可见范围：%v %v", roles, everyone)
	}
	// /领取面板：发布面板（role_panel）或管理领取规则（role_rule_edit）的人看得到，普通成员看不到
	roles, _, everyone = audience(cfg, commandActions[key(discordgo.ChatApplicationCommand, "领取面板")], cfg.PrimaryGuild().ID,
		map[string]bool{mgr: true, cfg.Aliases["已验证"]: true})
	if everyone || len(roles) != 1 || roles[0] != mgr {
		t.Errorf("/领取面板 可见范围：%v %v", roles, everyone)
	}
}

// /管理 只给有管理类动作的人看：帖主（已验证）的 own_thread 锁帖不能让所有人都看到它。
func TestManageNotForEveryone(t *testing.T) {
	cfg, err := config.Load("../../config/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.PrimaryGuild()
	all := map[string]bool{}
	for _, gr := range cfg.Grants {
		for _, r := range gr.Roles {
			all[r] = true
		}
	}
	roles, _, everyone := audience(cfg, commandActions[key(discordgo.ChatApplicationCommand, "管理")], g.ID, all)
	if everyone {
		t.Fatal("/管理 不该对所有人可见")
	}
	// 只有管理组和 admin（两个无名最高组）
	want := []string{cfg.Aliases["管理组"], cfg.Aliases["admin1"], cfg.Aliases["admin2"]}
	slices.Sort(want)
	if !slices.Equal(roles, want) {
		t.Errorf("/管理 可见范围：%v，应只有管理组、admin %v", roles, want)
	}
}
