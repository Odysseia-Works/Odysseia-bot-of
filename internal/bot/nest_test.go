package bot

import (
	"slices"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/contest"
)

func allCmds(t *testing.T) []*discordgo.ApplicationCommand {
	cfg, err := config.Load("../../config/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var out []*discordgo.ApplicationCommand
	for _, m := range modules.All(cfg) {
		out = append(out, m.Commands()...)
	}
	return out
}

func TestNestCommands(t *testing.T) {
	out, routes, err := nestCommands(allCmds(t))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]*discordgo.ApplicationCommand{}
	for _, c := range out {
		if c.Type == 0 || c.Type == discordgo.ChatApplicationCommand {
			names[c.Name] = c
		}
		if n := commandSize(c); n > 4000 {
			t.Errorf("/%s 文字总长 %d", c.Name, n)
		}
	}
	for _, gone := range []string{"职务", "冲水", "机器人消息", "数据统计", "投票", "创作者审核", "中层配置", "领取面板", "bot", "验证"} {
		if names[gone] != nil {
			t.Errorf("/%s 应该搬进 /管理", gone)
		}
	}
	// 成员用的留下
	if c := names["分服受控邀请"]; c == nil || len(c.Options) != 1 || c.Options[0].Name != "我的状态" {
		t.Errorf("/分服受控邀请 应只剩 我的状态")
	}
	if c := names["搬石公投"]; c == nil || len(c.Options) != 5 {
		t.Errorf("/搬石公投 应剩 5 个子命令")
	}
	for _, keep := range []string{"帖子", "自助管理", "中层", "管理", "改频道名"} {
		if names[keep] == nil {
			t.Errorf("/%s 不该被搬走", keep)
		}
	}
	if len(names["管理"].Options) > 25 || len(routes[nestParent]) != len(nestSpecs) {
		t.Errorf("管理 %d 项，routes %d", len(names["管理"].Options), len(routes))
	}
}

func ic(opts ...*discordgo.ApplicationCommandInteractionDataOption) *discordgo.InteractionCreate {
	return &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{Type: discordgo.InteractionApplicationCommand,
		Data: discordgo.ApplicationCommandInteractionData{Name: nestParent, Options: opts}}}
}

func TestUnnest(t *testing.T) {
	_, routes, err := nestCommands(allCmds(t))
	if err != nil {
		t.Fatal(err)
	}
	sub := discordgo.ApplicationCommandOptionSubCommand
	grp := discordgo.ApplicationCommandOptionSubCommandGroup
	str := &discordgo.ApplicationCommandInteractionDataOption{Type: discordgo.ApplicationCommandOptionInteger, Name: "条数", Value: float64(5)}

	// 没有子命令的：/管理 冲水 条数 → /冲水 条数
	i := ic(&discordgo.ApplicationCommandInteractionDataOption{Type: sub, Name: "冲水", Options: []*discordgo.ApplicationCommandInteractionDataOption{str}})
	if !unnest(routes, i) {
		t.Fatal("冲水没改写")
	}
	if d := i.ApplicationCommandData(); d.Name != "冲水" || len(d.Options) != 1 || d.Options[0].Name != "条数" {
		t.Errorf("冲水：%+v", d)
	}
	// 子命令：/管理 职务 加 → /职务 加
	i = ic(&discordgo.ApplicationCommandInteractionDataOption{Type: grp, Name: "职务", Options: []*discordgo.ApplicationCommandInteractionDataOption{{Type: sub, Name: "加"}}})
	unnest(routes, i)
	if d := i.ApplicationCommandData(); d.Name != "职务" || d.Options[0].Name != "加" || d.Options[0].Type != sub {
		t.Errorf("职务：%+v", d)
	}
	// 摊平的：/管理 创作者审核 入口删除 → /创作者审核 入口 删除
	i = ic(&discordgo.ApplicationCommandInteractionDataOption{Type: grp, Name: "创作者审核", Options: []*discordgo.ApplicationCommandInteractionDataOption{{Type: sub, Name: "入口删除", Options: []*discordgo.ApplicationCommandInteractionDataOption{str}}}})
	unnest(routes, i)
	d := i.ApplicationCommandData()
	if d.Name != "创作者审核" || d.Options[0].Type != grp || d.Options[0].Name != "入口" || d.Options[0].Options[0].Name != "删除" || len(d.Options[0].Options[0].Options) != 1 {
		t.Errorf("创作者审核：%+v", d)
	}
	// 改了名字的：/管理 受控邀请 开关 → /分服受控邀请 开关
	i = ic(&discordgo.ApplicationCommandInteractionDataOption{Type: grp, Name: "受控邀请", Options: []*discordgo.ApplicationCommandInteractionDataOption{{Type: sub, Name: "开关"}}})
	unnest(routes, i)
	if d := i.ApplicationCommandData(); d.Name != "分服受控邀请" || d.Options[0].Name != "开关" {
		t.Errorf("受控邀请：%+v", d)
	}
	// /管理 自己的子命令不动
	i = ic(&discordgo.ApplicationCommandInteractionDataOption{Type: sub, Name: "处罚"})
	if unnest(routes, i) || i.ApplicationCommandData().Name != nestParent {
		t.Error("/管理 处罚 不该改写")
	}
}

// 赛事：管理员用的 5 个搬进 /管理 赛事，主办人和审核员用的 7 个留在 /赛事。
func TestNestContest(t *testing.T) {
	out, routes, err := nestCommands(allCmds(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range out {
		if c.Name == "赛事" && len(c.Options) != 7 {
			t.Errorf("/赛事 应剩 7 个子命令，得到 %d 个", len(c.Options))
		}
	}
	for _, sp := range nestSpecs {
		if sp.From == "赛事" && !slices.Equal(sp.Subs, contest.AdminSubs) {
			t.Errorf("nestSpecs 里赛事的 Subs %v 和 contest.AdminSubs %v 不一致", sp.Subs, contest.AdminSubs)
		}
	}
	r, ok := routes[nestParent]["赛事"]
	if !ok || r.Orig != "赛事" || r.Leaf {
		t.Errorf("/管理 赛事 路由：%+v", r)
	}
	for _, c := range out {
		if c.Name != nestParent {
			continue
		}
		for _, o := range c.Options {
			if o.Name == "赛事" && len(o.Options) != 5 {
				t.Errorf("/管理 赛事 应有 5 个子命令，得到 %d 个", len(o.Options))
			}
		}
	}
}

// 消息右键菜单超过旧上限 5 个时，注册失败的退路是去掉后加的那几个；没超过不动。
func TestWithoutExtraMenus(t *testing.T) {
	all := allCmds(t)
	menus := func(cmds []*discordgo.ApplicationCommand) (n int, extra bool) {
		for _, c := range cmds {
			if c.Type == discordgo.MessageApplicationCommand {
				n++
				extra = extra || slices.Contains(extraMenus, c.Name)
			}
		}
		return
	}
	n, extra := menus(all)
	if n <= legacyMenuLimit || !extra {
		t.Fatalf("现在应该有超过 %d 个消息右键菜单、其中有可去掉的：%d %v", legacyMenuLimit, n, extra)
	}
	slim := withoutExtraMenus(all)
	if sn, sextra := menus(slim); sn > legacyMenuLimit || sextra || len(all)-len(slim) != n-sn {
		t.Errorf("去掉以后还有 %d 个消息右键菜单（可去掉的还在=%v）", sn, sextra)
	}
	few := []*discordgo.ApplicationCommand{{Type: discordgo.MessageApplicationCommand, Name: extraMenus[0]}, {Name: "x"}}
	if got := withoutExtraMenus(few); len(got) != len(few) {
		t.Error("没超过上限不该去掉")
	}
}
