package bot

// 管理用的指令都挂在 /管理 下面：菜单里只有一个 /管理，「整合」里也只要管它一条的可见范围。
//
// 各模块照旧写自己的指令（/职务、/冲水……），注册前在这里搬进 /管理：
//   - 没有子命令的指令（/冲水）变成 /管理 冲水
//   - 有子命令的（/职务 加）变成子命令组 /管理 职务 加
//   - 子命令组再往下一层（/创作者审核 入口 设置）Discord 放不下，摊平成 /管理 创作者审核 入口设置
//
// 成员也要用的子命令（/分服受控邀请 我的状态、/搬石公投 发起…）留在原指令里，只搬管理用的那几个。
// 收到 /管理 xx 时把交互改写回原来的样子再交给模块，模块不用改。

import (
	"fmt"
	"slices"

	"github.com/bwmarrin/discordgo"
)

const nestParent = "管理"

type nestSpec struct {
	Parent string   // 挂到哪条指令下面；空＝/管理
	From   string   // 模块里的原指令名
	To     string   // /管理 下面的名字
	Subs   []string // 只搬这几个子命令；nil＝整条搬
}

var nestSpecs = []nestSpec{
	{From: "职务", To: "职务"},
	{From: "领取面板", To: "领取面板"},
	{From: "冲水", To: "冲水"},
	{From: "机器人消息", To: "机器人消息"},
	{From: "数据统计", To: "数据统计"},
	{From: "投票", To: "投票"},
	{From: "创作者审核", To: "创作者审核"},
	{From: "验证", To: "验证"},
	{From: "中层配置", To: "中层配置"},
	{From: "分服受控邀请", To: "受控邀请", Subs: []string{"开关", "创建入口", "刷新入口", "查看配置", "活跃邀请码", "撤销邀请码", "黑名单添加", "黑名单移除", "黑名单列表"}},
	{From: "搬石公投", To: "搬石公投", Subs: []string{"配置", "黑名单"}},
	{From: "bot", To: "bot"},
	// 赛事：管理员用的设置搬进来；主办人用的（更新信息等）和审核员（赛事委员会，不是管理组）用的
	// 审核、书单、绑定身份组留在 /赛事。名字和 contest.AdminSubs 一致。
	{From: "赛事", To: "赛事", Subs: []string{"入口", "轨道", "名单", "外部投稿", "工具"}},
	// /改频道名 单独一条指令，管理组和答疑协管都直接用，不挂在 /管理、/中层 下面。
}

func (sp nestSpec) parent() string {
	if sp.Parent == "" {
		return nestParent
	}
	return sp.Parent
}

// nestRoutes 父指令名 → 下面搬进来的项 → 原指令。
type nestRoutes map[string]map[string]nestRoute

// nestRoute 记着 /管理 下面的一项原来是哪条指令。
type nestRoute struct {
	Orig string
	Leaf bool                 // 原指令没有子命令
	Flat map[string][2]string // 摊平的子命令名 → 原来的（子命令组, 子命令）
}

func isSub(o *discordgo.ApplicationCommandOption) bool {
	return o.Type == discordgo.ApplicationCommandOptionSubCommand || o.Type == discordgo.ApplicationCommandOptionSubCommandGroup
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// nestCommands 把 nestSpecs 里的指令搬进父指令（/管理、/中层）。父指令不在（没加载那个模块）的项跳过，原指令照旧单独注册。
func nestCommands(cmds []*discordgo.ApplicationCommand) ([]*discordgo.ApplicationCommand, nestRoutes, error) {
	chat := func(name string) *discordgo.ApplicationCommand {
		for _, x := range cmds {
			if x.Name == name && (x.Type == 0 || x.Type == discordgo.ChatApplicationCommand) {
				return x
			}
		}
		return nil
	}
	all := nestRoutes{}
	drop := map[*discordgo.ApplicationCommand]bool{}
	// 同一条指令可以挂到几个父指令下面：先按原样记下选项，各处都从原样复制
	orig := map[*discordgo.ApplicationCommand][]*discordgo.ApplicationCommandOption{}
	for _, sp := range nestSpecs {
		parent, c := chat(sp.parent()), chat(sp.From)
		if parent == nil || c == nil {
			continue
		}
		if _, ok := orig[c]; !ok {
			orig[c] = c.Options
		}
		routes := all[sp.parent()]
		if routes == nil {
			routes = map[string]nestRoute{}
			all[sp.parent()] = routes
		}
		opts := orig[c]
		desc := cut(c.Description, 100)
		leaf := !slices.ContainsFunc(opts, isSub)
		if leaf {
			if sp.Subs != nil {
				return nil, nil, fmt.Errorf("/%s 没有子命令，不能只搬一部分", sp.From)
			}
			parent.Options = append(parent.Options, &discordgo.ApplicationCommandOption{
				Type: discordgo.ApplicationCommandOptionSubCommand, Name: sp.To, Description: desc, Options: opts})
			routes[sp.To] = nestRoute{Orig: sp.From, Leaf: true}
			drop[c] = true
			continue
		}
		r := nestRoute{Orig: sp.From, Flat: map[string][2]string{}}
		var moved, kept []*discordgo.ApplicationCommandOption
		for _, o := range opts {
			if sp.Subs == nil || slices.Contains(sp.Subs, o.Name) {
				moved = append(moved, o)
			} else {
				kept = append(kept, o)
			}
		}
		if len(moved) == 0 {
			return nil, nil, fmt.Errorf("/%s 里找不到要搬的子命令 %v", sp.From, sp.Subs)
		}
		group := &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommandGroup, Name: sp.To, Description: desc}
		for _, o := range moved {
			if o.Type == discordgo.ApplicationCommandOptionSubCommand {
				group.Options = append(group.Options, o)
				continue
			}
			for _, s := range o.Options {
				name := o.Name + s.Name
				group.Options = append(group.Options, &discordgo.ApplicationCommandOption{
					Type: discordgo.ApplicationCommandOptionSubCommand, Name: name,
					Description: cut(s.Description, 100), Options: s.Options})
				r.Flat[name] = [2]string{o.Name, s.Name}
			}
		}
		if len(group.Options) > 25 {
			return nil, nil, fmt.Errorf("/%s %s 的子命令超过 25 个", sp.parent(), sp.To)
		}
		parent.Options = append(parent.Options, group)
		routes[sp.To] = r
		if len(kept) == 0 {
			drop[c] = true
		} else {
			c.Options = kept
		}
	}
	for name := range all {
		if p := chat(name); len(p.Options) > 25 {
			return nil, nil, fmt.Errorf("/%s 下面超过 25 项", name)
		}
	}
	out := cmds[:0:0]
	for _, c := range cmds {
		if !drop[c] {
			out = append(out, c)
		}
	}
	return out, all, nil
}

// unnest 收到 /管理 xx、/中层 xx 时，把交互改写成原指令的样子。不是搬进来的项原样返回 false。
func unnest(all nestRoutes, i *discordgo.InteractionCreate) bool {
	d := i.ApplicationCommandData()
	routes := all[d.Name]
	if routes == nil || len(d.Options) != 1 {
		return false
	}
	top := d.Options[0]
	r, ok := routes[top.Name]
	if !ok {
		return false
	}
	nd := d
	nd.Name = r.Orig
	switch {
	case r.Leaf:
		nd.Options = top.Options
	case len(top.Options) == 1:
		inner := top.Options[0]
		if gs, ok := r.Flat[inner.Name]; ok {
			nd.Options = []*discordgo.ApplicationCommandInteractionDataOption{{
				Type: discordgo.ApplicationCommandOptionSubCommandGroup, Name: gs[0],
				Options: []*discordgo.ApplicationCommandInteractionDataOption{{
					Type: discordgo.ApplicationCommandOptionSubCommand, Name: gs[1], Options: inner.Options}},
			}}
		} else {
			nd.Options = []*discordgo.ApplicationCommandInteractionDataOption{inner}
		}
	default:
		return false
	}
	i.Interaction.Data = nd
	return true
}

// commandSize Discord 每条指令名字、说明、选项、选项值的字数加起来不能超过 4000。
func commandSize(c *discordgo.ApplicationCommand) int {
	n := len([]rune(c.Name)) + len([]rune(c.Description))
	var walk func([]*discordgo.ApplicationCommandOption)
	walk = func(opts []*discordgo.ApplicationCommandOption) {
		for _, o := range opts {
			n += len([]rune(o.Name)) + len([]rune(o.Description))
			for _, ch := range o.Choices {
				n += len([]rune(ch.Name)) + len([]rune(fmt.Sprint(ch.Value)))
			}
			walk(o.Options)
		}
	}
	walk(c.Options)
	return n
}
