package archive

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 指令照原归档 bot（名字改成中文）：
//
//	/归档 规则        ← /set-archive-rules（改全服上限、新帖保护天数；只填要改的）
//	/归档 立即执行    ← /manual-guild-archive
//	/归档 频道组合设置 ← /set-channel-group
//	/归档 频道组合删除 ← /delete-channel-group
//	/归档查看 配置     ← /view-guild-config（任何人可用）
//	/归档查看 活跃帖统计 ← /count-active-threads（任何人可用）
//
// 原 bot 的管理指令要「管理服务器」权限，这里一样：Discord 菜单里默认只给有这个权限的人看，执行时再查一遍。
// 原 bot 的 max_active_posts（单频道上限）在 3 月版里没有用到，这里不做。

var zeroF = 0.0

const (
	cmdAdmin = "归档"
	cmdView  = "归档查看"
)

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	sub := discordgo.ApplicationCommandOptionSubCommand
	return []*discordgo.ApplicationCommand{
		{
			Name:                     cmdAdmin,
			Description:              "自动归档的管理指令（要「管理服务器」权限）",
			DefaultMemberPermissions: core.Perm(discordgo.PermissionManageGuild),
			Options: []*discordgo.ApplicationCommandOption{
				{Type: sub, Name: "规则", Description: "修改本服务器的归档规则（只填要改的，没填的不变）",
					Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionInteger, Name: "全服上限", Description: "整个服务器最多多少个活跃帖（0 表示不限）"},
						{Type: discordgo.ApplicationCommandOptionInteger, Name: "触发线", Description: "活跃帖超过这个数才清理，一次清回全服上限（0 表示不要缓冲，一过上限就清）", MinValue: &zeroF, MaxValue: 999},
						{Type: discordgo.ApplicationCommandOptionInteger, Name: "新帖保护天数", Description: "保护频道里，帖子创建后多少天内不会被挤掉（0 表示关闭保护）"},
					}},
				{Type: sub, Name: "立即执行", Description: "马上对本服务器跑一轮归档（超上限挤帖 + 置顶帖保活和补查）"},
				{Type: sub, Name: "频道组合设置", Description: "设置或更新一个频道组合（给「活跃帖统计」用）",
					Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionString, Name: "名称", Description: "组合名，例如：资源区", Required: true},
						{Type: discordgo.ApplicationCommandOptionString, Name: "频道", Description: "频道提及或 ID，多个用空格或逗号分隔", Required: true},
					}},
				{Type: sub, Name: "频道组合删除", Description: "删除一个频道组合",
					Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionString, Name: "名称", Description: "要删除的组合名", Required: true, Autocomplete: true},
					}},
			},
		},
		{
			Name:        cmdView,
			Description: "查看自动归档的设置和活跃帖数量",
			Options: []*discordgo.ApplicationCommandOption{
				{Type: sub, Name: "配置", Description: "查看本服务器现在生效的归档设置"},
				{Type: sub, Name: "活跃帖统计", Description: "统计某个频道或频道组合里的活跃帖数",
					Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionString, Name: "目标", Description: "频道组合名，或频道提及 / ID", Required: true, Autocomplete: true},
					}},
			},
		},
	}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand && i.Type != discordgo.InteractionApplicationCommandAutocomplete {
		return false
	}
	name := i.ApplicationCommandData().Name
	if name != cmdAdmin && name != cmdView {
		return false
	}
	g := rt.Cfg.Guild(i.GuildID)
	if g == nil {
		return true
	}
	if i.Type == discordgo.InteractionApplicationCommandAutocomplete {
		m.autocomplete(ctx, rt, i)
		return true
	}
	sub, opts := core.Options(i)
	if name == cmdAdmin {
		if i.Member == nil || i.Member.Permissions&(discordgo.PermissionManageGuild|discordgo.PermissionAdministrator) == 0 {
			rt.ReplyEphemeral(i, "❌ 这条指令要「管理服务器」权限。")
			return true
		}
	}
	rt.Defer(i)
	switch name + " " + sub {
	case cmdAdmin + " 规则":
		m.cmdRules(ctx, rt, i, g, opts)
	case cmdAdmin + " 立即执行":
		m.cmdRunNow(ctx, rt, i, g)
	case cmdAdmin + " 频道组合设置":
		m.cmdGroupSet(ctx, rt, i, g, opts)
	case cmdAdmin + " 频道组合删除":
		m.cmdGroupDelete(ctx, rt, i, g, opts)
	case cmdView + " 配置":
		m.cmdView(ctx, rt, i, g)
	case cmdView + " 活跃帖统计":
		m.cmdCount(ctx, rt, i, g, opts)
	default:
		rt.ReplyEphemeral(i, "没有这个子指令。")
	}
	return true
}

func (m *Module) cmdRules(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, g *config.Guild, opts core.Opts) {
	if !opts.Has("全服上限") && !opts.Has("触发线") && !opts.Has("新帖保护天数") {
		rt.ReplyEphemeral(i, "没有填要改的项，规则没变。")
		return
	}
	o := loadOverrides(ctx, rt, g.ID)
	if opts.Has("全服上限") {
		n := int(opts.Int("全服上限"))
		if n <= 0 {
			n = -1 // 0 = 不限
		}
		o.MaxActive = &n
	}
	if opts.Has("触发线") {
		n := int(opts.Int("触发线"))
		if n < 0 {
			n = 0
		}
		o.TriggerActive = &n
	}
	if opts.Has("新帖保护天数") {
		d := int(opts.Int("新帖保护天数"))
		if d < 0 {
			d = 0
		}
		o.ProtectDays = &d
	}
	if err := saveOverrides(ctx, rt, g.ID, o); err != nil {
		rt.ReplyEphemeral(i, "保存失败："+err.Error())
		return
	}
	actor := ""
	if i.Member != nil && i.Member.User != nil {
		actor = i.Member.User.ID
	}
	_ = rt.Store.Log(ctx, "", actor, "archive_rules", o)
	rt.ReplyEphemeral(i, "✅ 规则已更新：\n"+settingsText(effective(ctx, rt, g)))
	rt.Audit(g.ID, fmt.Sprintf("🗄️ <@%s> 修改了自动归档规则。", actor))
}

func (m *Module) cmdRunNow(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, g *config.Guild) {
	if !m.mu.TryLock() {
		rt.ReplyEphemeral(i, "⏳ 现在正在跑一轮归档，等它跑完再试。")
		return
	}
	defer m.mu.Unlock()
	if rt.Paused(ctx) {
		rt.ReplyEphemeral(i, "bot 已暂停，不能手动归档。")
		return
	}
	rt.ReplyEphemeral(i, "⏳ 正在对本服务器跑一轮归档，可能要几分钟……")
	res := m.runGuildWith(ctx, rt, g, true)
	if res == nil {
		rt.ReplyEphemeral(i, "❌ 获取活跃帖子失败，详情见 bot 日志。")
		return
	}
	verb := "归档"
	n := len(res.archived)
	if res.dryRun {
		verb, n = "将会归档（试运行）", len(res.plan.Archive)
	}
	rt.ReplyEphemeral(i, fmt.Sprintf("✅ 跑完了：%s **%d** 个，失败 %d 个。报告已发到报告频道。", verb, n, len(res.archiveFail)))
}

var digits = regexp.MustCompile(`\d{15,21}`)

func (m *Module) cmdGroupSet(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, g *config.Guild, opts core.Opts) {
	name := strings.TrimSpace(opts.String("名称"))
	var valid, ignored []string
	seen := map[string]bool{}
	for _, id := range digits.FindAllString(opts.String("频道"), -1) {
		if seen[id] {
			continue
		}
		seen[id] = true
		ch, err := rt.Channel(ctx, id)
		if err != nil || ch == nil || ch.GuildID != g.ID ||
			(ch.Type != discordgo.ChannelTypeGuildText && ch.Type != discordgo.ChannelTypeGuildForum && ch.Type != discordgo.ChannelTypeGuildMedia) {
			ignored = append(ignored, id)
			continue
		}
		valid = append(valid, id)
	}
	if len(valid) == 0 {
		rt.ReplyEphemeral(i, "未能解析出任何有效的文本频道或论坛频道，请检查你输入的频道。")
		return
	}
	sort.Strings(valid)
	groups := loadGroups(ctx, rt, g.ID)
	groups[name] = valid
	if err := saveGroups(ctx, rt, g.ID, groups); err != nil {
		rt.ReplyEphemeral(i, "保存失败："+err.Error())
		return
	}
	text := fmt.Sprintf("✅ 频道组合「%s」已保存：%s", name, mentions(valid))
	if len(ignored) > 0 {
		text += "\n已忽略的无效输入：" + strings.Join(ignored, ", ")
	}
	rt.ReplyEphemeral(i, text)
}

func (m *Module) cmdGroupDelete(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, g *config.Guild, opts core.Opts) {
	name := strings.TrimSpace(opts.String("名称"))
	groups := loadGroups(ctx, rt, g.ID)
	ids, ok := groups[name]
	if !ok {
		rt.ReplyEphemeral(i, fmt.Sprintf("未找到名为「%s」的频道组合。", name))
		return
	}
	delete(groups, name)
	if err := saveGroups(ctx, rt, g.ID, groups); err != nil {
		rt.ReplyEphemeral(i, "保存失败："+err.Error())
		return
	}
	rt.ReplyEphemeral(i, fmt.Sprintf("🗑️ 频道组合「%s」已删除（原包含：%s）", name, mentions(ids)))
}

func (m *Module) cmdView(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, g *config.Guild) {
	cfg := rt.Cfg.Archive
	text := fmt.Sprintf("🗄️ **%s 的归档设置**\n%s", g.Key, settingsText(effective(ctx, rt, g)))
	if !cfg.Enabled {
		text += "\n⚠️ 本进程没有开启自动归档。"
	} else if cfg.DryRun {
		text += "\n🧪 现在是试运行：只出报告，不动手。"
	}
	if groups := loadGroups(ctx, rt, g.ID); len(groups) > 0 {
		text += "\n频道组合：" + strings.Join(groups.Names(), "、")
	}
	rt.ReplyEphemeral(i, truncate(text, 1900))
}

func (m *Module) cmdCount(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, g *config.Guild, opts core.Opts) {
	target := strings.TrimSpace(opts.String("目标"))
	var chans []string
	label := ""
	if ids, ok := loadGroups(ctx, rt, g.ID)[target]; ok {
		chans, label = ids, "频道组合：**"+target+"**"
	} else if id := digits.FindString(target); id != "" {
		chans, label = []string{id}, "单个频道：<#"+id+">"
	} else {
		rt.ReplyEphemeral(i, "未找到同名频道组合，也无法从输入中解析出频道 ID。")
		return
	}
	list, err := rt.S.GuildThreadsActive(g.ID, discordgo.WithContext(ctx))
	if err != nil {
		rt.ReplyEphemeral(i, "获取活跃帖子列表时出错，请稍后再试。")
		return
	}
	want := toSet(chans)
	per := map[string]int{}
	total := 0
	for _, t := range list.Threads {
		if t != nil && want[t.ParentID] {
			per[t.ParentID]++
			total++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📊 **活跃帖子统计**\n目标：%s\n总活跃帖子数：**%d**", label, total)
	if len(per) > 0 {
		keys := make([]string, 0, len(per))
		for k := range per {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("\n各频道明细：")
		for _, k := range keys {
			fmt.Fprintf(&b, "\n<#%s>: **%d**", k, per[k])
		}
	}
	rt.ReplyEphemeral(i, truncate(b.String(), 1900))
}

func (m *Module) autocomplete(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	var choices []*discordgo.ApplicationCommandOptionChoice
	typed := ""
	for _, o := range i.ApplicationCommandData().Options {
		for _, so := range o.Options {
			if so.Focused {
				typed, _ = so.Value.(string)
			}
		}
	}
	for _, n := range loadGroups(ctx, rt, i.GuildID).Names() {
		if typed == "" || strings.Contains(n, typed) {
			choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: n, Value: n})
		}
		if len(choices) >= 25 {
			break
		}
	}
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices},
	})
}

// settingsText 给人看的设置摘要。
func settingsText(s config.ArchiveSettings) string {
	var b strings.Builder
	if l, on := capOf(s); on {
		fmt.Fprintf(&b, "- 全服活跃帖上限：**%d**\n", l)
		if t := triggerOf(s); t > l {
			fmt.Fprintf(&b, "- 触发线：**%d**（超过才清理，一次清回 %d）\n", t, l)
		} else {
			b.WriteString("- 触发线：**无缓冲**（一过上限就清理）\n")
		}
	} else {
		b.WriteString("- 全服活跃帖上限：**不限**\n")
	}
	if s.ProtectNew > 0 && len(s.Protected) > 0 {
		fmt.Fprintf(&b, "- 新帖保护：**%s**（保护频道 %d 个）\n", human(s.ProtectNew.D()), len(s.Protected))
	} else {
		b.WriteString("- 新帖保护：**未启用**\n")
	}
	if s.InactiveOff {
		b.WriteString("- 不活跃归档：**未启用**（只在超上限时挤帖）\n")
	} else {
		fmt.Fprintf(&b, "- 不活跃归档：**%s**\n", human(s.InactiveAfter.D()))
	}
	fmt.Fprintf(&b, "- 优先归档频道：%s\n", mentionsOrNone(s.Priority))
	fmt.Fprintf(&b, "- 黑名单频道：%s\n", mentionsOrNone(s.Exclude))
	if s.ReportChannel != "" {
		fmt.Fprintf(&b, "- 报告发到：<#%s>\n", s.ReportChannel)
	}
	if s.PinnedModeration.Enabled {
		fmt.Fprintf(&b, "- 置顶帖发言管理：**开启**（豁免身份组 %d 个、用户 %d 个）", len(s.PinnedModeration.Roles), len(s.PinnedModeration.Users))
	} else {
		b.WriteString("- 置顶帖发言管理：**关闭**")
	}
	return b.String()
}

func mentions(ids []string) string {
	parts := make([]string, len(ids))
	for k, id := range ids {
		parts[k] = "<#" + id + ">"
	}
	return strings.Join(parts, " ")
}

func mentionsOrNone(ids []string) string {
	if len(ids) == 0 {
		return "无"
	}
	return mentions(ids)
}
