package contest

// 指令。TPB 的 20 多条赛事指令收成：
//
//	/查看赛事稿件                      TPB /view-submissions（中文名就是它）
//	/赛事 更新信息|更新标题|重新生成消息|比赛身份组   主办人（申请人）、管理员；比赛身份组还有审核员
//	/赛事 审核|书单|绑定身份组          审核员、管理员（审核员是赛事委员会，不是管理组，看不到 /管理）
//	/管理 赛事 入口|轨道|名单|外部投稿|工具   管理员（bot/nest.go 搬进 /管理）
//
// /管理 整条指令有 4000 字的上限，剩下的不多，所以管理的子命令说明写得很短，几条 TPB 指令合成一条「操作」选项。

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 子命令名
const (
	subInfo     = "更新信息"
	subTitle    = "更新标题"
	subRegen    = "重新生成消息"
	subRolePnl  = "比赛身份组"
	subReview   = "审核"
	subSetup    = "入口"
	subTrack    = "轨道"
	subList     = "名单"
	subExternal = "外部投稿"
	subBook     = "书单"
	subTool     = "工具"
	subBind     = "绑定身份组"
)

// AdminSubs 搬进 /管理 赛事 的子命令（和 bot/nest.go 里写的一致）。
var AdminSubs = []string{subSetup, subTrack, subList, subExternal, subTool}

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	str := func(name, desc string, req bool, max int) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: name, Description: desc, Required: req, MaxLength: max}
	}
	choice := func(name, desc string, req bool, kv ...string) *discordgo.ApplicationCommandOption {
		o := str(name, desc, req, 0)
		for k := 0; k+1 < len(kv); k += 2 {
			o.Choices = append(o.Choices, &discordgo.ApplicationCommandOptionChoice{Name: kv[k], Value: kv[k+1]})
		}
		return o
	}
	ch := func(name, desc string, req bool, types ...discordgo.ChannelType) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: name, Description: desc, Required: req, ChannelTypes: types}
	}
	role := func(name, desc string, req bool) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: name, Description: desc, Required: req}
	}
	boolean := func(name, desc string) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: name, Description: desc}
	}
	sc := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	one, five, eight := 1.0, 5.0, 8.0
	forum, text, cat := discordgo.ChannelTypeGuildForum, discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildCategory
	return []*discordgo.ApplicationCommand{
		{
			Name: CmdView, Description: "查看当前赛事频道的所有投稿作品", DMPermission: &core.False,
		},
		{
			Name: CmdName, Description: "赛事", DMPermission: &core.False,
			Options: []*discordgo.ApplicationCommandOption{
				// 主办人用（TPB /赛事-更新赛事信息、/赛事-更新赛事标题、/赛事-生成赛事频道初始信息、/赛事-管理比赛身份组）
				sc(subInfo, "更新赛事频道的详细信息", str("新内容", "新的赛事信息内容", true, 4000)),
				sc(subTitle, "更新赛事频道的标题和名称", str("新标题", "新的赛事标题", true, 100)),
				sc(subRegen, "重新生成赛事频道的初始消息（用于恢复被删除的消息）",
					str("赛事频道id", "赛事频道的ID", true, 0),
					choice("消息类型", "要生成的消息类型", true, "全部", "all", "比赛详情", "info", "投稿入口", "submission", "最近投稿作品展示", "display")),
				sc(subRolePnl, "打开参赛者身份组的管理面板"),
				// 审核员用（TPB /审核赛事申请、/赛事-书单列表、/赛事-同步书单、/赛事-删除书单、/赛事-同步排除、/赛事-绑定比赛身份组）
				sc(subReview, "审核赛事申请",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: "申请id", Description: "要审核的申请ID", Required: true, MinValue: &one},
					choice("审核结果", "审核结果", true, "✅ 通过", "ok", "⚠️ 需要修改", "mod", "❌ 拒绝", "no"),
					str("审核意见", "审核意见或修改要求（可选）", false, 500)),
				sc(subBook, "赛事书单同步（索引页）：列表、同步、删除、同步排除",
					choice("操作", "要执行的操作", true, "书单列表", "ls", "同步书单", "sync", "删除书单", "rm",
						"查看排除名单", "exls", "添加排除", "ex", "移除排除", "unex"),
					ch("频道", "赛事频道（同步、删除时用；不填同步全部）", false, text),
					str("频道id", "赛事频道ID（删除孤儿书单、添加/移除排除时用）", false, 30), boolean("全部", "删除本服全部书单")),
				sc(subBind, "为当前比赛绑定一个参赛者专属的装饰身份组", role("身份组", "要绑定的装饰性身份组（必须没有任何权限）", true)),
				// 管理用（搬进 /管理 赛事）。说明尽量短：/管理 整条只剩几百字。
				sc(subSetup, "设置申请入口",
					ch("审批论坛", "论坛", true, forum), ch("赛事分类", "分类", true, cat),
					str("许可论坛", "论坛ID,逗号分隔", false, 0),
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: "每页作品数", Description: "5-8", MinValue: &five, MaxValue: eight},
					str("轨道id", "轨道", false, 50), str("轨道名称", "名称", false, 100), role("前置身份组", "申请资格", false)),
				sc(subTrack, "轨道",
					choice("操作", "操作", true, "列出", "ls", "删除", "rm", "设为默认", "def", "重命名", "mv"),
					str("轨道id", "轨道", false, 50), str("新名称", "名称", false, 100)),
				sc(subList, "审核员等名单",
					choice("类型", "类型", true, "审核员", "rv", "申请权限", "ap", "通知身份组", "nt", "许可论坛", "fm", "外部服务器", "ex"),
					choice("操作", "操作", true, "查看", "ls", "添加", "add", "移除", "rm", "清空", "clr"),
					role("身份组", "身份组", false), ch("论坛", "论坛", false, forum), str("id", "服务器ID", false, 30), boolean("分服", "是分服")),
				sc(subExternal, "外部投稿开关", boolean("开启", "不填=查看")),
				sc(subTool, "工具",
					choice("操作", "操作", true, "初始化标签", "tags", "数据统计", "stats"), ch("论坛", "论坛", false, forum)),
			},
		},
	}
}

// opts 子命令的选项。
type opts struct {
	sub string
	m   map[string]*discordgo.ApplicationCommandInteractionDataOption
	d   discordgo.ApplicationCommandInteractionData
}

func optsOf(i *discordgo.InteractionCreate) opts {
	d := i.ApplicationCommandData()
	o := opts{m: map[string]*discordgo.ApplicationCommandInteractionDataOption{}, d: d}
	if len(d.Options) == 1 && d.Options[0].Type == discordgo.ApplicationCommandOptionSubCommand {
		o.sub = d.Options[0].Name
		for _, x := range d.Options[0].Options {
			o.m[x.Name] = x
		}
	}
	return o
}

func (o opts) str(name string) string {
	if x := o.m[name]; x != nil {
		if s, ok := x.Value.(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func (o opts) num(name string) int64 {
	if x := o.m[name]; x != nil {
		if f, ok := x.Value.(float64); ok {
			return int64(f)
		}
	}
	return 0
}

// flag 没填返回 nil。
func (o opts) flag(name string) *bool {
	if x := o.m[name]; x != nil {
		if b, ok := x.Value.(bool); ok {
			return &b
		}
	}
	return nil
}

// id 频道、身份组选项的 ID。
func (o opts) id(name string) string {
	if x := o.m[name]; x != nil {
		if s, ok := x.Value.(string); ok {
			return s
		}
	}
	return ""
}

// resolvedChannel 频道选项带的频道信息。
func (o opts) resolvedChannel(name string) *discordgo.Channel {
	id := o.id(name)
	if id == "" || o.d.Resolved == nil {
		return nil
	}
	return o.d.Resolved.Channels[id]
}

func (m *Module) handleContestCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	o := optsOf(i)
	switch o.sub {
	case subInfo:
		m.cmdUpdateInfo(ctx, rt, i, o)
	case subTitle:
		m.cmdUpdateTitle(ctx, rt, i, o)
	case subRegen:
		m.cmdRegenerate(ctx, rt, i, o)
	case subRolePnl:
		m.openRolePanel(ctx, rt, i)
	case subReview:
		result := map[string]string{"ok": statusApproved, "mod": statusModification, "no": statusRejected}[o.str("审核结果")]
		if result == "" {
			reply(rt, i, "❌ 未知的审核结果。")
			return
		}
		m.review(ctx, rt, i, o.num("申请id"), result, o.str("审核意见"))
	case subBind:
		m.bindRole(ctx, rt, i, o.id("身份组"))
	case subBook:
		m.cmdBooklist(ctx, rt, i, o)
	case subList:
		m.cmdList(ctx, rt, i, o)
	case subSetup, subTrack, subExternal, subTool:
		if !isAdmin(ctx, rt, i) {
			reply(rt, i, msgAdminDenied)
			return
		}
		deferEph(rt, i)
		switch o.sub {
		case subSetup:
			m.cmdSetup(ctx, rt, i, o)
		case subTrack:
			m.cmdTrack(ctx, rt, i, o)
		case subExternal:
			m.cmdExternal(ctx, rt, i, o)
		case subTool:
			m.cmdTool(ctx, rt, i, o)
		}
	default:
		reply(rt, i, "❌ 未知的子命令。")
	}
}

// ---- 主办人 ----

// contestHere 当前频道是赛事频道、本人是主办人或管理员。失败时已回复。
func (m *Module) contestHere(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) *Channel {
	c, err := m.store(rt).Channel(ctx, i.ChannelID)
	if err != nil {
		reply(rt, i, "❌ 出错了："+err.Error())
		return nil
	}
	if c == nil {
		reply(rt, i, msgNotContestChannel)
		return nil
	}
	if !canManageContest(ctx, rt, i, c) {
		reply(rt, i, msgManageDenied)
		return nil
	}
	return c
}

func (m *Module) applicantName(ctx context.Context, rt *core.Runtime, guildID, uid string) (string, string) {
	mem, _ := rt.Member(ctx, guildID, uid)
	if mem == nil {
		return "未知", ""
	}
	return memberName(mem), mem.AvatarURL("")
}

// cmdUpdateInfo TPB /赛事-更新赛事信息。
func (m *Module) cmdUpdateInfo(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o opts) {
	c := m.contestHere(ctx, rt, i)
	if c == nil {
		return
	}
	deferEph(rt, i)
	edit(rt, i, "⏳ 正在更新赛事信息...", nil, nil)
	name, avatar := m.applicantName(ctx, rt, i.GuildID, c.ApplicantID)
	e := &discordgo.MessageEmbed{Title: cut("🏆 "+c.ContestTitle, 256), Description: cut(o.str("新内容"), 4096), Color: colorInfo,
		Footer: &discordgo.MessageEmbedFooter{Text: "申请人: " + name + " | 最后更新", IconURL: avatar}, Timestamp: nowStamp()}
	embeds := []*discordgo.MessageEmbed{e}
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: i.ChannelID, ID: c.ContestInfo, Embeds: &embeds},
		discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("更新赛事信息失败", "channel", c.ChannelID, "err", err)
		editText(rt, i, "❌ 更新赛事信息时出现错误，请确保信息消息存在且机器人有权限编辑。")
		return
	}
	editText(rt, i, "✅ 赛事信息已成功更新！")
	rt.Log.Info("赛事信息已更新", "channel", c.ChannelID, "by", userID(i))
}

// cmdUpdateTitle TPB /赛事-更新赛事标题。
func (m *Module) cmdUpdateTitle(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o opts) {
	c := m.contestHere(ctx, rt, i)
	if c == nil {
		return
	}
	title := o.str("新标题")
	if title == "" {
		reply(rt, i, "❌ 标题不能为空。")
		return
	}
	deferEph(rt, i)
	edit(rt, i, "⏳ 正在更新赛事标题...", nil, nil)
	name, _ := m.applicantName(ctx, rt, i.GuildID, c.ApplicantID)
	if _, err := rt.S.ChannelEditComplex(i.ChannelID, &discordgo.ChannelEdit{Name: title, Topic: cut("🏆 "+title+" | 申请人: "+name, 1024)},
		discordgo.WithContext(ctx), core.AuditReason("赛事主办更新标题 "+userID(i))); err != nil {
		rt.Log.Warn("更新赛事标题失败", "channel", c.ChannelID, "err", err)
		editText(rt, i, "❌ 更新赛事标题时出现错误，请确保机器人有管理频道的权限。")
		return
	}
	if msg, err := rt.S.ChannelMessage(i.ChannelID, c.ContestInfo, discordgo.WithContext(ctx)); err == nil && len(msg.Embeds) > 0 {
		old := msg.Embeds[0]
		e := &discordgo.MessageEmbed{Title: cut("🏆 "+title, 256), Description: old.Description, Color: old.Color, Footer: old.Footer, Timestamp: nowStamp()}
		embeds := []*discordgo.MessageEmbed{e}
		if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: i.ChannelID, ID: msg.ID, Embeds: &embeds}); err != nil {
			rt.Log.Warn("更新赛事信息标题失败", "channel", c.ChannelID, "err", err)
		}
	}
	if _, err := m.store(rt).UpdateChannel(ctx, c.ChannelID, func(c *Channel) { c.ContestTitle = title }); err != nil {
		editText(rt, i, "❌ 更新赛事标题时出现错误："+err.Error())
		return
	}
	m.forumAsync(rt, func(f *forumClient) error { return f.updateTitle(c.ChannelID, title) })
	editText(rt, i, "✅ 赛事标题已成功更新为：**"+title+"**")
	rt.Log.Info("赛事标题已更新", "channel", c.ChannelID, "title", title, "by", userID(i))
}

// cmdRegenerate TPB /赛事-生成赛事频道初始信息。
func (m *Module) cmdRegenerate(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o opts) {
	deferEph(rt, i)
	chID := strings.Trim(o.str("赛事频道id"), "<#>")
	kind := o.str("消息类型")
	st := m.store(rt)
	c, err := st.Channel(ctx, chID)
	if err != nil || c == nil {
		editText(rt, i, "❌ 未找到指定的赛事频道数据。请确认频道ID是否正确。")
		return
	}
	if !canManageContest(ctx, rt, i, c) {
		editText(rt, i, msgManageDenied)
		return
	}
	if _, err := rt.Channel(ctx, chID); err != nil {
		editText(rt, i, "❌ 无法访问指定的频道。请确认频道ID是否正确且机器人有权限访问。")
		return
	}
	a, err := st.Application(ctx, c.ApplicationID)
	if err != nil || a == nil {
		editText(rt, i, "❌ 未找到对应的申请数据，无法生成消息内容。")
		return
	}
	edit(rt, i, "⏳ 正在生成赛事频道消息...", nil, nil)
	send := func(ms *discordgo.MessageSend) (string, error) {
		ms.AllowedMentions = noMentions
		msg, err := rt.S.ChannelMessageSendComplex(chID, ms, discordgo.WithContext(ctx))
		if err != nil {
			return "", err
		}
		if err := rt.S.ChannelMessagePin(chID, msg.ID); err != nil {
			rt.Log.Warn("标注赛事消息失败", "channel", chID, "err", err)
		}
		return msg.ID, nil
	}
	got := map[string]string{}
	var failed []string
	if kind == "all" || kind == "info" {
		name, avatar := m.applicantName(ctx, rt, c.GuildID, a.ApplicantID)
		desc := a.FormData.Theme
		if desc == "" {
			desc = "比赛详情"
		}
		if id, err := send(&discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{{Title: cut("🏆 "+a.FormData.Title, 256), Description: cut(desc, 4096),
			Color: colorInfo, Footer: &discordgo.MessageEmbedFooter{Text: "申请人: " + name, IconURL: avatar}, Timestamp: nowStamp()}}}); err == nil {
			got["info"] = id
		} else {
			failed = append(failed, "比赛详情："+core.ExplainError(err))
		}
	}
	if kind == "all" || kind == "submission" {
		e, comps := submissionEntry(chID, c.AllowExternalServers)
		if id, err := send(&discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}, Components: comps}); err == nil {
			got["submission"] = id
		} else {
			failed = append(failed, "投稿入口："+core.ExplainError(err))
		}
	}
	if kind == "all" || kind == "display" {
		valid, _ := m.validOf(ctx, rt, chID)
		e := recentEmbed(recentSubmissions(valid), len(valid), func(g string) string { return guildName(rt, g) }, nowStamp())
		if id, err := send(&discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}, Components: recentComponents(chID, m.platformURL(ctx, rt, chID))}); err == nil {
			got["display"] = id
		} else {
			failed = append(failed, "作品展示："+core.ExplainError(err))
		}
	}
	if len(got) > 0 {
		if _, err := st.UpdateChannel(ctx, chID, func(c *Channel) {
			if v := got["info"]; v != "" {
				c.ContestInfo = v
			}
			if v := got["submission"]; v != "" {
				c.SubmissionEntry = v
			}
			if v := got["display"]; v != "" {
				c.DisplayMessage = v
			}
		}); err != nil {
			editText(rt, i, "❌ 生成消息时出现错误："+err.Error())
			return
		}
	}
	editText(rt, i, regenResult(chID, kind, got, isAdmin(ctx, rt, i), failed))
	rt.Log.Info("赛事频道消息重新生成", "channel", chID, "kind", kind, "by", userID(i))
}

func regenResult(chID, kind string, got map[string]string, admin bool, failed []string) string {
	names := map[string]string{"info": "比赛详情", "submission": "投稿入口", "display": "作品展示"}
	who := "主办人"
	if admin {
		who = "管理员"
	}
	var b strings.Builder
	b.WriteString("✅ **赛事频道消息生成完成！**\n\n")
	fmt.Fprintf(&b, "📍 **目标频道：** <#%s>\n", chID)
	if kind == "all" {
		b.WriteString("🎯 **生成类型：** 全部消息\n")
	} else {
		fmt.Fprintf(&b, "🎯 **生成类型：** %s\n", names[kind])
	}
	fmt.Fprintf(&b, "👤 **操作者：** %s\n\n", who)
	if kind == "all" {
		b.WriteString("**生成的消息：**\n")
		for _, k := range []struct{ key, icon string }{{"info", "📋"}, {"submission", "📝"}, {"display", "🎨"}} {
			if id := got[k.key]; id != "" {
				fmt.Fprintf(&b, "• %s %s (ID: `%s`)\n", k.icon, names[k.key], id)
			}
		}
	} else if id := got[kind]; id != "" {
		fmt.Fprintf(&b, "**消息ID：** `%s`\n", id)
	}
	if len(failed) > 0 {
		b.WriteString("\n⚠️ **生成失败：**\n• " + strings.Join(failed, "\n• ") + "\n")
	}
	b.WriteString("\n📌 **所有消息已自动标注，方便用户查看。**\n🔄 **消息内容已自动同步最新的投稿数据。**")
	return b.String()
}

// ---- 管理：设置入口、轨道 ----

var snowflake = regexp.MustCompile(`^\d{17,20}$`)

// cmdSetup TPB /赛事-设置赛事申请入口：建或改轨道，在当前频道发申请入口按钮。
func (m *Module) cmdSetup(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o opts) {
	forumID, catID := o.id("审批论坛"), o.id("赛事分类")
	if c := o.resolvedChannel("审批论坛"); c != nil && c.Type != discordgo.ChannelTypeGuildForum {
		editText(rt, i, "❌ 审批论坛必须是论坛类型频道。")
		return
	}
	if c := o.resolvedChannel("赛事分类"); c != nil && c.Type != discordgo.ChannelTypeGuildCategory {
		editText(rt, i, "❌ 赛事分类必须是分类频道。")
		return
	}
	if why := botLacks(rt, forumID, discordgo.PermissionViewChannel|discordgo.PermissionCreatePublicThreads|discordgo.PermissionSendMessages); why {
		editText(rt, i, fmt.Sprintf("❌ 机器人在审批论坛 <#%s> 没有足够的权限。需要：查看频道、创建公共帖子、发送消息权限。", forumID))
		return
	}
	if why := botLacks(rt, catID, discordgo.PermissionViewChannel|discordgo.PermissionManageChannels); why {
		editText(rt, i, fmt.Sprintf("❌ 机器人在赛事分类 <#%s> 没有足够的权限。需要：查看频道、管理频道权限。", catID))
		return
	}
	var allowed []string
	for _, id := range strings.Split(o.str("许可论坛"), ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		f, err := rt.Channel(ctx, id)
		if err != nil || f == nil {
			editText(rt, i, fmt.Sprintf("❌ 无法访问论坛ID %s，请检查ID是否正确。", id))
			return
		}
		if f.Type != discordgo.ChannelTypeGuildForum || f.GuildID != i.GuildID {
			editText(rt, i, fmt.Sprintf("❌ 论坛ID %s 无效或不是本服务器的论坛频道。", id))
			return
		}
		allowed = append(allowed, id)
	}
	if allowed == nil {
		allowed = []string{}
	}
	per := int(o.num("每页作品数"))
	if per == 0 {
		per = 6
	}
	edit(rt, i, "⏳ 正在设置论坛审核标签...", nil, nil)
	tagMap, err := ensureTags(ctx, rt, forumID)
	if err != nil {
		editText(rt, i, "❌ 设置时出错："+core.ExplainError(err))
		return
	}
	edit(rt, i, "⏳ 正在保存配置...", nil, nil)
	trackID, trackName, prereq := o.str("轨道id"), o.str("轨道名称"), o.id("前置身份组")
	var isNew bool
	var track *Track
	settings, err := m.store(rt).UpdateSettings(ctx, i.GuildID, func(s *Settings) error {
		first := len(s.Tracks) == 0
		id := trackID
		if id == "" {
			if first {
				id = "default"
			} else {
				id = s.DefaultTrackID
			}
		}
		now := nowISO()
		t := s.Tracks[id]
		isNew = t == nil
		if isNew {
			t = &Track{ID: id, CreatedAt: now}
			s.Tracks[id] = t
		}
		switch {
		case trackName != "":
			t.Name = trackName
		case t.Name == "" && id == "default":
			t.Name = "默认轨道"
		case t.Name == "":
			t.Name = "轨道 " + id
		}
		t.ReviewForumID, t.ContestCategoryID, t.AllowedForumIDs, t.TagMap, t.UpdatedAt = forumID, catID, allowed, tagMap, now
		if first {
			s.DefaultTrackID = id
		}
		s.ItemsPerPage = per
		if prereq != "" {
			s.ApplicationPermissionRoles = []string{prereq}
		}
		track = t
		return nil
	})
	if err != nil {
		editText(rt, i, "❌ 设置时出错："+err.Error())
		return
	}
	info := ""
	if track.Name != "默认轨道" {
		info = "\n\n**轨道：** " + track.Name
	}
	entry, err := rt.S.ChannelMessageSendComplex(i.ChannelID, &discordgo.MessageSend{
		Content:    "🏆 **赛事申请入口**" + info + "\n\n欢迎申请举办比赛！\n\n**申请流程：**\n1️⃣ 点击下方按钮填写申请表单\n2️⃣ 等待管理员在审批论坛中审核\n3️⃣ 审核通过后确认建立赛事频道\n4️⃣ 开始管理您的比赛\n\n**表单内容包括：**\n• 比赛标题\n• 主题和参赛要求\n• 比赛持续时间\n• 奖项设置和评价标准\n• 注意事项和其他补充",
		Components: []discordgo.MessageComponent{row(button("contest_application_"+track.ID, "🏆 申请办赛事", discordgo.PrimaryButton, false))},
	}, discordgo.WithContext(ctx))
	if err != nil {
		editText(rt, i, "❌ 发送申请入口消息失败，请检查机器人权限。错误信息："+core.ExplainError(err))
		return
	}
	op := "更新"
	if isNew {
		op = "创建"
	}
	isDefault := "否"
	if settings.DefaultTrackID == track.ID {
		isDefault = "是"
	}
	editText(rt, i, fmt.Sprintf("✅ **赛事申请系统设置完成！**\n\n**操作类型：** %s轨道\n**轨道信息：**\n• **轨道ID：** `%s`\n• **轨道名称：** %s\n• **是否为默认轨道：** %s\n\n**配置信息：**\n• **申请入口频道：** <#%s>\n• **审批论坛：** <#%s>\n• **赛事分类：** <#%s>\n• **全服申请前置身份组：** %s\n• **每页作品数：** %d\n• **许可论坛数量：** %d 个\n• **入口消息ID：** `%s`\n• **按钮ID：** `contest_application_%s`\n\n用户现在可以点击按钮申请举办赛事。\n\n**下一步：**\n• 使用 `/管理 赛事 轨道` 管理多个轨道\n• 使用 `/管理 赛事 名单 类型:审核员` 设置审核权限\n• 使用 `/管理 赛事 名单 类型:申请权限` 设置申请权限（可选）",
		op, track.ID, track.Name, isDefault, i.ChannelID, forumID, catID, prereqText(settings.ApplicationPermissionRoles), per, len(allowed), entry.ID, track.ID))
	rt.Log.Info("赛事申请入口", "track", track.ID, "message", entry.ID, "by", userID(i))
}

func prereqText(roles []string) string {
	if len(roles) == 0 {
		return "不限制，所有成员均可申请"
	}
	var parts []string
	for _, r := range roles {
		parts = append(parts, fmt.Sprintf("<@&%s>（ID：`%s`）", r, r))
	}
	return strings.Join(parts, "、") + "（持有任一身份组；管理员也需满足）"
}

// botLacks bot 在这个频道缺权限（查不到就当不缺，交给 Discord）。
func botLacks(rt *core.Runtime, channelID string, need int64) bool {
	if rt.S.State == nil || rt.S.State.User == nil || channelID == "" {
		return false
	}
	p, err := rt.S.State.UserChannelPermissions(rt.S.State.User.ID, channelID)
	if err != nil {
		return false
	}
	return p&discordgo.PermissionAdministrator == 0 && p&need != need
}

// cmdTrack TPB /赛事-管理轨道。
func (m *Module) cmdTrack(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o opts) {
	st := m.store(rt)
	s, err := st.Settings(ctx, i.GuildID)
	if err != nil {
		editText(rt, i, "❌ 操作时出错："+err.Error())
		return
	}
	op, id := o.str("操作"), o.str("轨道id")
	if s == nil || len(s.Tracks) == 0 {
		editText(rt, i, "❌ 当前服务器没有配置任何赛事轨道。\n\n请先使用 `/管理 赛事 入口` 创建轨道。")
		return
	}
	if op == "ls" {
		edit(rt, i, "", []*discordgo.MessageEmbed{m.trackList(ctx, rt, s)}, nil)
		return
	}
	if id == "" {
		editText(rt, i, "❌ 请填写「轨道id」。")
		return
	}
	t := s.Tracks[id]
	if t == nil {
		editText(rt, i, fmt.Sprintf("❌ 轨道 `%s` 不存在。\n\n使用 `/管理 赛事 轨道 操作:列出` 查看所有轨道。", id))
		return
	}
	switch op {
	case "rm":
		if s.DefaultTrackID == id {
			editText(rt, i, fmt.Sprintf("❌ 无法删除当前默认轨道 `%s`。\n\n请先使用 `/管理 赛事 轨道 操作:设为默认` 将其他轨道设为默认，然后再删除此轨道。", id))
			return
		}
		if _, err := st.UpdateSettings(ctx, i.GuildID, func(s *Settings) error { delete(s.Tracks, id); return nil }); err != nil {
			editText(rt, i, "❌ 操作时出错："+err.Error())
			return
		}
		editText(rt, i, fmt.Sprintf("✅ 成功删除轨道\n\n**轨道 ID：** `%s`\n**轨道名称：** %s\n\n这个轨道的申请入口按钮已失效，可以删掉那条消息。", id, t.Name))
	case "def":
		if s.DefaultTrackID == id {
			editText(rt, i, fmt.Sprintf("ℹ️ 轨道 `%s` 已经是默认轨道了。", id))
			return
		}
		old := s.DefaultTrackID
		if _, err := st.UpdateSettings(ctx, i.GuildID, func(s *Settings) error { s.DefaultTrackID = id; return nil }); err != nil {
			editText(rt, i, "❌ 操作时出错："+err.Error())
			return
		}
		editText(rt, i, fmt.Sprintf("✅ 成功设置默认轨道\n\n**新默认轨道：** `%s` (%s)\n**原默认轨道：** `%s`\n\n📝 旧的 `contest_application` 按钮（无轨道后缀）现在将使用新的默认轨道。", id, t.Name, old))
	case "mv":
		name := o.str("新名称")
		if name == "" {
			editText(rt, i, "❌ 请填写「新名称」。")
			return
		}
		if _, err := st.UpdateSettings(ctx, i.GuildID, func(s *Settings) error {
			s.Tracks[id].Name, s.Tracks[id].UpdatedAt = name, nowISO()
			return nil
		}); err != nil {
			editText(rt, i, "❌ 操作时出错："+err.Error())
			return
		}
		editText(rt, i, fmt.Sprintf("✅ 成功重命名轨道\n\n**轨道 ID：** `%s`\n**原名称：** %s\n**新名称：** %s", id, t.Name, name))
	default:
		editText(rt, i, "❌ 未知的子命令。")
		return
	}
	rt.Log.Info("赛事轨道", "op", op, "track", id, "by", userID(i))
}

func (m *Module) trackList(ctx context.Context, rt *core.Runtime, s *Settings) *discordgo.MessageEmbed {
	var b strings.Builder
	fmt.Fprintf(&b, "**当前默认轨道：** `%s`\n\n**轨道总数：** %d\n\n━━━━━━━━━━━━━━━━━━━━\n\n", s.DefaultTrackID, len(s.Tracks))
	for _, id := range s.TrackIDs() {
		t := s.Tracks[id]
		badge := ""
		if id == s.DefaultTrackID {
			badge = " 🌟 **(默认)**"
		}
		fmt.Fprintf(&b, "**轨道 ID：** `%s`%s\n**名称：** %s\n", id, badge, t.Name)
		if t.Description != "" {
			fmt.Fprintf(&b, "**描述：** %s\n", t.Description)
		}
		forum, cat := "未设置", "未设置"
		if t.ReviewForumID != "" {
			if _, err := rt.Channel(ctx, t.ReviewForumID); err == nil {
				forum = "<#" + t.ReviewForumID + ">"
			} else {
				forum = "ID: " + t.ReviewForumID + " (无法访问)"
			}
		}
		if t.ContestCategoryID != "" {
			if c, err := rt.Channel(ctx, t.ContestCategoryID); err == nil && c != nil {
				cat = c.Name
			} else {
				cat = "ID: " + t.ContestCategoryID + " (无法访问)"
			}
		}
		fmt.Fprintf(&b, "**审批论坛：** %s\n**赛事分类：** %s\n**许可论坛数量：** %d 个\n", forum, cat, len(t.AllowedForumIDs))
		if u := unixOf(t.CreatedAt); u > 0 {
			fmt.Fprintf(&b, "**创建时间：** <t:%d:R>\n", u)
		}
		if u := unixOf(t.UpdatedAt); u > 0 {
			fmt.Fprintf(&b, "**更新时间：** <t:%d:R>\n", u)
		}
		b.WriteString("\n━━━━━━━━━━━━━━━━━━━━\n\n")
	}
	return &discordgo.MessageEmbed{Title: "🏆 赛事轨道列表", Color: 0x00AE86, Description: cut(b.String(), 4096), Timestamp: nowStamp()}
}

// ---- 管理：名单 ----

// cmdList 合并 TPB 的 /赛事-设置赛事审核员身份组、/赛事-设置申请权限、/赛事-管理申请通知身份组、/赛事-管理许可论坛、
// /赛事-管理外部服务器（都是管理员）。同步排除是审核员用的，在 /赛事 书单 里。
func (m *Module) cmdList(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o opts) {
	kind, op := o.str("类型"), o.str("操作")
	if !isAdmin(ctx, rt, i) {
		reply(rt, i, msgAdminDenied)
		return
	}
	deferEph(rt, i)
	var text string
	var err error
	switch kind {
	case "rv":
		text, err = m.listRoles(ctx, rt, i.GuildID, op, o.id("身份组"), roleList{
			field: func(s *Settings) *[]string { return &s.ReviewerRoles },
			added: "✅ 已添加身份组 %s 为赛事审核员。\n\n现在拥有此身份组的成员可以审核赛事申请。", dup: "❌ 身份组 %s 已经是审核员了。",
			removed: "✅ 已移除身份组 %s 的审核员权限。", missing: "❌ 身份组 %s 不是审核员。",
			empty:   "📋 **当前审核员设置**\n\n❌ 未设置审核员身份组 - 只有管理员可以审核\n\n*使用 `/管理 赛事 名单 类型:审核员 操作:添加` 来添加审核员身份组*",
			list:    "📋 **当前审核员设置**\n\n✅ **审核员身份组：**\n%s\n\n*管理员始终拥有审核权限*",
			cleared: "✅ 已清除所有审核员身份组。\n\n现在只有管理员可以审核赛事申请。"})
	case "nt":
		text, err = m.listRoles(ctx, rt, i.GuildID, op, o.id("身份组"), roleList{
			field: func(s *Settings) *[]string { return &s.ApplicationNotifyRoles },
			added: "✅ 已添加身份组 %s 到申请通知列表。\n\n今后每当有新的赛事申请提交，该身份组将在审核帖中被@通知。", dup: "❌ 身份组 %s 已经在通知列表中了。",
			removed: "✅ 已从申请通知列表中移除身份组 %s。", missing: "❌ 身份组 %s 不在通知列表中。",
			empty:   "📋 **当前申请通知身份组**\n\n未设置任何通知身份组，有新申请时不会主动@任何人。\n\n*使用 `/管理 赛事 名单 类型:通知身份组 操作:添加` 来添加身份组*",
			list:    "📋 **当前申请通知身份组**\n\n%s\n\n有新申请时，以上身份组将在审核帖中被@。",
			cleared: "✅ 已清除所有申请通知身份组。\n\n今后有新申请提交时，不会主动@任何身份组。"})
	case "ap":
		text, err = m.listApplyPerm(ctx, rt, i.GuildID, op, o.id("身份组"))
	case "fm":
		text, err = m.listForums(ctx, rt, i.GuildID, op, o.id("论坛"))
	case "ex":
		text, err = m.listServers(ctx, rt, i.GuildID, op, o.str("id"), o.flag("分服"))
	default:
		text = "❌ 未知的类型。"
	}
	if err != nil {
		text = "❌ 操作失败：" + err.Error()
	}
	editText(rt, i, text)
	rt.Log.Info("赛事名单", "kind", kind, "op", op, "by", userID(i))
}

type roleList struct {
	field                                              func(*Settings) *[]string
	added, dup, removed, missing, empty, list, cleared string
}

func (m *Module) listRoles(ctx context.Context, rt *core.Runtime, guildID, op, roleID string, l roleList) (string, error) {
	st := m.store(rt)
	mention := "<@&" + roleID + ">"
	switch op {
	case "add", "rm":
		if roleID == "" {
			return "❌ 请选择「身份组」。", nil
		}
		var msg string
		_, err := st.UpdateSettings(ctx, guildID, func(s *Settings) error {
			p := l.field(s)
			has := slices.Contains(*p, roleID)
			switch {
			case op == "add" && has:
				msg = fmt.Sprintf(l.dup, mention)
			case op == "add":
				*p = append(*p, roleID)
				msg = fmt.Sprintf(l.added, mention)
			case !has:
				msg = fmt.Sprintf(l.missing, mention)
			default:
				*p = slices.DeleteFunc(*p, func(r string) bool { return r == roleID })
				msg = fmt.Sprintf(l.removed, mention)
			}
			return nil
		})
		return msg, err
	case "clr":
		_, err := st.UpdateSettings(ctx, guildID, func(s *Settings) error { *l.field(s) = []string{}; return nil })
		return l.cleared, err
	}
	s, err := st.Settings(ctx, guildID)
	if err != nil {
		return "", err
	}
	var ids []string
	if s != nil {
		ids = *l.field(s)
	}
	if len(ids) == 0 {
		return l.empty, nil
	}
	lines := make([]string, len(ids))
	for k, r := range ids {
		lines[k] = fmt.Sprintf("• <@&%s>（`%s`）", r, r)
	}
	return fmt.Sprintf(l.list, joinLines(lines)), nil
}

// listApplyPerm TPB /赛事-设置申请权限：添加＝替换成这一个（TPB 的「设置」）。
func (m *Module) listApplyPerm(ctx context.Context, rt *core.Runtime, guildID, op, roleID string) (string, error) {
	st := m.store(rt)
	s, err := st.Settings(ctx, guildID)
	if err != nil {
		return "", err
	}
	configured := false
	if s != nil {
		for _, t := range s.Tracks {
			if t.ReviewForumID != "" && t.ContestCategoryID != "" {
				configured = true
			}
		}
	}
	if !configured {
		return "❌ 请先使用 `/管理 赛事 入口` 设置赛事申请入口。", nil
	}
	switch op {
	case "add":
		if roleID == "" {
			return "❌ 请选择「身份组」。", nil
		}
		_, err := st.UpdateSettings(ctx, guildID, func(s *Settings) error { s.ApplicationPermissionRoles = []string{roleID}; return nil })
		return fmt.Sprintf("✅ 全服赛事申请前置身份组已设为 <@&%s>（ID：`%s`）。所有轨道及已有入口立即生效，管理员申请时也必须持有该身份组。", roleID, roleID), err
	case "rm", "clr":
		_, err := st.UpdateSettings(ctx, guildID, func(s *Settings) error { s.ApplicationPermissionRoles = []string{}; return nil })
		return "✅ 已清除全服赛事申请前置身份组，所有成员均可申请赛事。", err
	}
	if len(s.ApplicationPermissionRoles) == 0 {
		return "全服赛事申请当前不限制前置身份组，所有成员均可申请。", nil
	}
	lines := make([]string, len(s.ApplicationPermissionRoles))
	for k, r := range s.ApplicationPermissionRoles {
		lines[k] = fmt.Sprintf("• <@&%s>（ID：`%s`）", r, r)
	}
	return "**全服赛事申请前置身份组**（持有任一身份组即可；管理员也需满足）：\n" + joinLines(lines) + "\n失效身份组不会自动清除，请使用本指令重新设置或清除。", nil
}

func (m *Module) needSettings(ctx context.Context, rt *core.Runtime, guildID string) (*Settings, string, error) {
	s, err := m.store(rt).Settings(ctx, guildID)
	if err != nil {
		return nil, "", err
	}
	if s == nil {
		return nil, "❌ 请先使用 `/管理 赛事 入口` 命令初始化赛事系统。", nil
	}
	return s, "", nil
}

// listForums TPB /赛事-管理许可论坛（改的是顶层的 allowedForumIds，投稿时查的就是它）。
func (m *Module) listForums(ctx context.Context, rt *core.Runtime, guildID, op, forumID string) (string, error) {
	s, why, err := m.needSettings(ctx, rt, guildID)
	if s == nil {
		return why, err
	}
	st := m.store(rt)
	name := "<#" + forumID + ">"
	switch op {
	case "add", "rm":
		if forumID == "" {
			return "❌ 请选择「论坛」。", nil
		}
		var msg string
		_, err := st.UpdateSettings(ctx, guildID, func(s *Settings) error {
			has := slices.Contains(s.AllowedForumIDs, forumID)
			switch {
			case op == "add" && has:
				msg = fmt.Sprintf("❌ 论坛 %s 已经在许可列表中了。", name)
			case op == "add":
				s.AllowedForumIDs = append(s.AllowedForumIDs, forumID)
				msg = fmt.Sprintf("✅ 已将论坛 %s 添加到许可列表中。\n\n当前许可论坛数量：%d 个", name, len(s.AllowedForumIDs))
			case !has:
				msg = fmt.Sprintf("❌ 论坛 %s 不在许可列表中。", name)
			default:
				s.AllowedForumIDs = slices.DeleteFunc(s.AllowedForumIDs, func(x string) bool { return x == forumID })
				status := fmt.Sprintf("当前许可论坛数量：%d 个", len(s.AllowedForumIDs))
				if len(s.AllowedForumIDs) == 0 {
					status = "现在允许所有论坛投稿。"
				}
				msg = fmt.Sprintf("✅ 已将论坛 %s 从许可列表中移除。\n\n%s", name, status)
			}
			return nil
		})
		return msg, err
	case "clr":
		_, err := st.UpdateSettings(ctx, guildID, func(s *Settings) error { s.AllowedForumIDs = []string{}; return nil })
		return "✅ 已清空所有许可论坛设置。\n\n🌐 现在允许用户从任何论坛投稿作品。", err
	}
	if len(s.AllowedForumIDs) == 0 {
		return "📝 **当前许可论坛设置：**\n\n🌐 **允许所有论坛投稿**\n\n用户可以从任何论坛投稿作品。", nil
	}
	var lines []string
	for _, id := range s.AllowedForumIDs {
		if c, err := rt.Channel(ctx, id); err == nil && c != nil {
			lines = append(lines, fmt.Sprintf("• %s (ID: `%s`)", c.Name, id))
		} else {
			lines = append(lines, fmt.Sprintf("• ❌ 无法访问 (ID: `%s`)", id))
		}
	}
	return fmt.Sprintf("📝 **当前许可论坛设置：**\n\n🔒 **仅允许以下论坛投稿：**\n%s\n\n共 %d 个论坛。", joinLines(lines), len(lines)), nil
}

// listServers TPB /赛事-管理外部服务器（分服和外部服务器两张名单）。
func (m *Module) listServers(ctx context.Context, rt *core.Runtime, guildID, op, id string, sub *bool) (string, error) {
	s, why, err := m.needSettings(ctx, rt, guildID)
	if s == nil {
		return why, err
	}
	st := m.store(rt)
	switch op {
	case "add":
		if !snowflake.MatchString(id) {
			return "❌ 无效的服务器ID格式。服务器ID应该是17-20位的数字。", nil
		}
		if id == guildID {
			return "❌ 不能添加本服务器作为外部服务器。本服务器默认允许投稿。", nil
		}
		name := guildName(rt, id)
		isSub := sub != nil && *sub
		var msg string
		_, err := st.UpdateSettings(ctx, guildID, func(s *Settings) error {
			switch {
			case slices.Contains(s.SubServers, id):
				msg = fmt.Sprintf("❌ 服务器 `%s` 已经在**分服务器**列表中了。", id)
			case slices.Contains(s.AllowedExternalServers, id):
				msg = fmt.Sprintf("❌ 服务器 `%s` 已经在**外部服务器**列表中了。", id)
			case isSub:
				s.SubServers = append(s.SubServers, id)
				msg = fmt.Sprintf("✅ 已将服务器 **%s** (`%s`) 添加为**分服务器**。\n\n🔗 分服务器可绕过\"允许外部投稿\"开关，始终向本服务器赛事投稿，且内容会被自动验证。\n\n当前分服务器数量：%d 个", name, id, len(s.SubServers))
			default:
				s.AllowedExternalServers = append(s.AllowedExternalServers, id)
				msg = fmt.Sprintf("✅ 已将服务器 **%s** (`%s`) 添加到**外部服务器**列表中。\n\n当前外部服务器数量：%d 个", name, id, len(s.AllowedExternalServers))
			}
			return nil
		})
		return msg, err
	case "rm":
		if id == "" {
			return "❌ 请填写「id」（服务器ID）。", nil
		}
		var msg string
		_, err := st.UpdateSettings(ctx, guildID, func(s *Settings) error {
			inSub, inExt := slices.Contains(s.SubServers, id), slices.Contains(s.AllowedExternalServers, id)
			if !inSub && !inExt {
				msg = fmt.Sprintf("❌ 服务器 `%s` 不在分服务器或外部服务器列表中。", id)
				return nil
			}
			label := "外部服务器"
			if inSub {
				label = "分服务器"
			}
			drop := func(x string) bool { return x == id }
			s.SubServers = slices.DeleteFunc(s.SubServers, drop)
			s.AllowedExternalServers = slices.DeleteFunc(s.AllowedExternalServers, drop)
			msg = fmt.Sprintf("✅ 已将服务器 **%s** (`%s`) 从**%s**列表中移除。", guildName(rt, id), id, label)
			return nil
		})
		return msg, err
	case "clr":
		_, err := st.UpdateSettings(ctx, guildID, func(s *Settings) error {
			s.SubServers, s.AllowedExternalServers = []string{}, []string{}
			return nil
		})
		return "✅ 已清空所有分服务器和外部服务器设置。\n\n🏠 现在仅允许用户从本服务器投稿作品。", err
	}
	if len(s.SubServers) == 0 && len(s.AllowedExternalServers) == 0 {
		return "📝 **当前外部服务器设置：**\n\n🏠 **仅允许本服务器投稿**\n\n用户只能从本服务器的论坛投稿作品。", nil
	}
	line := func(id string) string { return fmt.Sprintf("• %s (ID: `%s`)", guildName(rt, id), id) }
	var b strings.Builder
	b.WriteString("📝 **当前外部服务器设置：**\n\n")
	if len(s.SubServers) > 0 {
		b.WriteString("🔗 **分服务器（内容验证，始终可投稿）：**\n")
		for _, id := range s.SubServers {
			b.WriteString(line(id) + "\n")
		}
		b.WriteString("\n")
	}
	if len(s.AllowedExternalServers) > 0 {
		b.WriteString("🌐 **外部服务器（链接模式）：**\n")
		for _, id := range s.AllowedExternalServers {
			b.WriteString(line(id) + "\n")
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "共 %d 个分服务器，%d 个外部服务器。", len(s.SubServers), len(s.AllowedExternalServers))
	return b.String(), nil
}

// listExclusions TPB /赛事-同步排除。
func (m *Module) listExclusions(ctx context.Context, rt *core.Runtime, guildID, op, id string) (string, error) {
	st := m.store(rt)
	titleOf := func(id string) string {
		if c, _ := st.Channel(ctx, id); c != nil && c.ContestTitle != "" {
			return c.ContestTitle
		}
		return "(本地无记录)"
	}
	switch op {
	case "add", "rm":
		if !regexp.MustCompile(`^\d{5,}$`).MatchString(id) {
			return "❌ 请提供有效的「频道id」（赛事频道ID，纯数字）。可在 `/赛事 书单 操作:书单列表` 里复制对应书单的频道ID。", nil
		}
		if op == "add" {
			added, err := st.AddExclusion(ctx, guildID, id)
			if err != nil || !added {
				return fmt.Sprintf("ℹ️ `%s` 已在排除名单中，无需重复添加。", id), err
			}
			return fmt.Sprintf("✅ 已将 **%s**（`%s`）加入排除名单。\n之后 `/赛事 书单 操作:同步书单` 将跳过它，不再重建其书单。\n\n💡 如需删除它已有的书单，请用 `/赛事 书单 操作:删除书单 频道id:%s`。", titleOf(id), id, id), nil
		}
		removed, err := st.RemoveExclusion(ctx, guildID, id)
		if err != nil || !removed {
			return fmt.Sprintf("ℹ️ `%s` 不在排除名单中。", id), err
		}
		return fmt.Sprintf("✅ 已将 **%s**（`%s`）移出排除名单。\n之后 `/赛事 书单 操作:同步书单` 会重新纳入它。", titleOf(id), id), nil
	case "clr":
		list, err := st.Exclusions(ctx, guildID)
		if err != nil {
			return "", err
		}
		for _, x := range list {
			if _, err := st.RemoveExclusion(ctx, guildID, x); err != nil {
				return "", err
			}
		}
		return fmt.Sprintf("✅ 已清空排除名单（%d 项）。", len(list)), nil
	}
	list, err := st.Exclusions(ctx, guildID)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "ℹ️ 当前排除名单为空。同步书单时不会跳过任何赛事。", nil
	}
	lines := make([]string, len(list))
	for k, id := range list {
		lines[k] = fmt.Sprintf("• **%s** — 频道ID: `%s`", titleOf(id), id)
	}
	return cut(fmt.Sprintf("🚫 **同步排除名单（%d 项）**\n这些赛事在 `/赛事 书单 操作:同步书单` 时会被跳过：\n\n%s", len(list), joinLines(lines)), 2000), nil
}

// ---- 管理：外部投稿开关、工具 ----

// cmdExternal TPB /赛事-设置外部投稿开关。
func (m *Module) cmdExternal(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o opts) {
	st := m.store(rt)
	on := o.flag("开启")
	if on == nil {
		s, err := st.Settings(ctx, i.GuildID)
		if err != nil {
			editText(rt, i, "❌ 处理命令时出现错误："+err.Error())
			return
		}
		if s == nil {
			s = &Settings{}
		}
		status := "❌ 已关闭"
		if s.AllowExternalSubmissionOptIn {
			status = "✅ 已开启"
		}
		preview := ""
		if n := len(s.AllowedExternalServers); n > 0 {
			var l []string
			for _, id := range s.AllowedExternalServers[:min(n, 10)] {
				l = append(l, "• `"+id+"`")
			}
			preview = "示例（最多显示10项）：\n" + joinLines(l) + "\n"
		}
		editText(rt, i, fmt.Sprintf("📝 **外部投稿全局开关状态：** %s\n\n🌐 **外部服务器白名单数量：** %d\n%s\n说明：\n• 开关仅影响“审核通过后新建频道”的阶段是否允许主办人选择开启外部投稿。\n• 关闭后不影响此前已经开启外部投稿的赛事频道。\n• 外部投稿依然需要外部服务器在白名单中才允许。",
			status, len(s.AllowedExternalServers), preview))
		return
	}
	if _, err := st.UpdateSettings(ctx, i.GuildID, func(s *Settings) error { s.AllowExternalSubmissionOptIn = *on; return nil }); err != nil {
		editText(rt, i, "❌ 处理命令时出现错误："+err.Error())
		return
	}
	if *on {
		editText(rt, i, "✅ **已开启外部投稿开关**\n\n后续新建的赛事频道在“确认建立频道”步骤将显示“是否允许外部服务器投稿”的选择。\n外部投稿仍需满足外部服务器白名单的约束。")
	} else {
		editText(rt, i, "✅ **已关闭外部投稿开关**\n\n后续新建的赛事频道在“确认建立频道”步骤将不再显示“是否允许外部服务器投稿”的选择，并默认不允许外部投稿。\n此前已开启外部投稿的赛事频道不受影响。")
	}
	rt.Log.Info("赛事外部投稿开关", "on", *on, "by", userID(i))
}

// cmdTool TPB /赛事-初始化赛事标签、/赛事-查看缓存统计（本 bot 不缓存，改成看数据库里的条数）。
func (m *Module) cmdTool(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o opts) {
	st := m.store(rt)
	if o.str("操作") == "stats" {
		n, err := st.counts(ctx)
		if err != nil {
			editText(rt, i, "❌ 获取统计时出现错误。")
			return
		}
		editText(rt, i, fmt.Sprintf("**📊 比赛系统数据统计**\n\n**服务器设置：** %d 个\n**赛事申请：** %d 个\n**赛事频道：** %d 个\n**投稿记录：** %d 个\n**同步排除：** %d 个\n\n本 bot 不缓存赛事数据，每次都直接读数据库。",
			n.Settings, n.Applications, n.Channels, n.Submissions, n.Exclusions))
		return
	}
	forumID := o.id("论坛")
	s, err := st.Settings(ctx, i.GuildID)
	if err != nil {
		editText(rt, i, "❌ 初始化标签时出错："+err.Error())
		return
	}
	if forumID == "" {
		if s != nil && s.Tracks[s.DefaultTrackID] != nil {
			forumID = s.Tracks[s.DefaultTrackID].ReviewForumID
		}
		if forumID == "" {
			editText(rt, i, "❌ 没有指定论坛频道，且赛事系统尚未配置。请先使用 `/管理 赛事 入口` 配置系统，或在此命令中指定论坛频道。")
			return
		}
	}
	edit(rt, i, "⏳ 正在初始化论坛标签...", nil, nil)
	tagMap, err := ensureTags(ctx, rt, forumID)
	if err != nil {
		editText(rt, i, "❌ 初始化论坛标签时出现错误："+core.ExplainError(err)+"\n\n请确保：\n• 机器人有管理帖子的权限\n• 论坛频道存在且可访问\n• 论坛频道的可用标签数量未达到上限")
		return
	}
	if s != nil {
		if _, err := st.UpdateSettings(ctx, i.GuildID, func(s *Settings) error {
			for _, t := range s.Tracks {
				if t.ReviewForumID == forumID {
					t.TagMap = tagMap
				}
			}
			return nil
		}); err != nil {
			rt.Log.Warn("保存赛事标签失败", "err", err)
		}
	}
	var lines []string
	for _, t := range statusTags {
		lines = append(lines, "• "+t.Name)
	}
	editText(rt, i, fmt.Sprintf("✅ **论坛标签初始化完成！**\n\n**论坛频道：** <#%s>\n**已创建/确认的标签数量：** %d\n\n**审核状态标签：**\n%s\n\n现在可以正常使用赛事申请系统了。这些标签将用于管理申请的审核状态，避免频繁修改帖子标题。",
		forumID, len(tagMap), joinLines(lines)))
}

// ---- 书单（TPB /赛事-书单列表、/赛事-同步书单、/赛事-删除书单）----

const blDelPrefix = "contest:bldel:"

func (m *Module) cmdBooklist(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o opts) {
	settings, _ := m.store(rt).Settings(ctx, i.GuildID)
	if !isReviewer(ctx, rt, i, settings) {
		reply(rt, i, msgReviewDenied)
		return
	}
	switch op := o.str("操作"); op {
	case "exls", "ex", "unex":
		// 排除名单只改本地数据库，书单同步没开也能用
		deferEph(rt, i)
		lop := map[string]string{"exls": "ls", "ex": "add", "unex": "rm"}[op]
		id := strings.Trim(o.str("频道id"), "<#>")
		if id == "" {
			id = o.id("频道")
		}
		text, err := m.listExclusions(ctx, rt, i.GuildID, lop, id)
		if err != nil {
			text = "❌ 操作时出错：" + err.Error()
		}
		editText(rt, i, text)
		return
	}
	f, err := m.forum(rt)
	if err != nil {
		reply(rt, i, "❌ "+err.Error())
		return
	}
	switch o.str("操作") {
	case "ls":
		deferEph(rt, i)
		m.listBooklists(ctx, rt, i, f)
	case "sync":
		m.syncBooklists(rt, i, f, o.id("频道"))
	case "rm":
		m.confirmDeleteBooklist(ctx, rt, i, f, o)
	default:
		reply(rt, i, "❌ 未知的操作。")
	}
}

func (m *Module) listBooklists(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, f *forumClient) {
	bls, err := f.listGuildBooklists(ctx, m, rt, i.GuildID)
	if err != nil {
		editText(rt, i, "❌ 获取书单列表时出错："+err.Error())
		return
	}
	if len(bls) == 0 {
		editText(rt, i, "ℹ️ 本服在索引页上暂无任何赛事书单。")
		return
	}
	orphans := 0
	var rows []string
	for _, bl := range bls {
		var flags []string
		if _, err := rt.Channel(ctx, bl.ChannelID); err != nil {
			orphans++
			flags = append(flags, "⚠️频道已删除")
		}
		if bl.Excluded {
			flags = append(flags, "🚫已排除")
		}
		ft := ""
		if len(flags) > 0 {
			ft = "  " + strings.Join(flags, " / ")
		}
		rows = append(rows, fmt.Sprintf("• **%s** — %d 帖%s\n　└ 频道ID: `%s`", bl.Title, bl.ItemCount, ft, bl.ChannelID))
	}
	header := fmt.Sprintf("📚 **本服赛事书单（共 %d 个", len(bls))
	if orphans > 0 {
		header += fmt.Sprintf("，其中 %d 个疑似孤儿", orphans)
	}
	header += "）**\n"
	if orphans > 0 {
		header += "\n⚠️ 标记「频道已删除」的是孤儿书单：原频道已不存在。可用 `/赛事 书单 操作:添加排除` 加入排除名单（避免同步时被重建），再用 `/赛事 书单 操作:删除` 按频道ID删除。\n"
	}
	header += "\n"
	chunks := chunkRows(header, rows, 1900)
	editText(rt, i, chunks[0])
	for _, c := range chunks[1:] {
		followup(rt, i, c, nil, nil, true)
	}
}

// chunkRows 拼成不超过 limit 字的几段。
func chunkRows(header string, rows []string, limit int) []string {
	var out []string
	buf := header
	for _, r := range rows {
		if len([]rune(buf+r+"\n\n")) > limit && buf != "" {
			out = append(out, buf)
			buf = ""
		}
		buf += r + "\n\n"
	}
	if strings.TrimSpace(buf) != "" {
		out = append(out, buf)
	}
	if len(out) == 0 {
		out = []string{header}
	}
	return out
}

func progressBar(done, total, width int) string {
	if total == 0 {
		return strings.Repeat("▱", width)
	}
	filled := min(width, (done*width+total/2)/total)
	return strings.Repeat("▰", filled) + strings.Repeat("▱", width-filled)
}

func syncEmbed(scope, who string, p syncStats, current string, done bool) *discordgo.MessageEmbed {
	processed := p.Synced + len(p.Errors)
	pct := 0
	if p.Total > 0 {
		pct = processed * 100 / p.Total
	}
	head, color := "🔄 **正在同步…**\n", 0xFEE75C
	if done {
		head, color = "✅ **同步完成**\n", 0x57F287
	}
	lines := []string{head, "**范围：** " + scope, "**发起人：** " + who, "",
		fmt.Sprintf("%s  **%d/%d** 场（%d%%）", progressBar(processed, p.Total, 18), processed, p.Total, pct),
		fmt.Sprintf("➕ 新增投稿：**%d** 条", p.Added), fmt.Sprintf("⏭️ 跳过帖子：**%d** 条", p.Skipped)}
	if len(p.Errors) > 0 {
		lines = append(lines, fmt.Sprintf("⚠️ 失败赛事：**%d** 场", len(p.Errors)))
	}
	if !done && current != "" {
		lines = append(lines, "\n*当前："+current+"*")
	}
	e := &discordgo.MessageEmbed{Title: "📚 赛事书单同步", Color: color, Description: strings.Join(lines, "\n")}
	if done {
		note := ""
		if p.Excluded > 0 {
			note += fmt.Sprintf("🚫 跳过排除名单中的 **%d** 场\n", p.Excluded)
		}
		if len(p.Errors) > 0 {
			note += "⚠️ **失败赛事：**\n"
			for _, er := range p.Errors[:min(10, len(p.Errors))] {
				note += "• " + er.Title + "：" + er.Err + "\n"
			}
			if len(p.Errors) > 10 {
				note += fmt.Sprintf("…等共 %d 场", len(p.Errors))
			}
		}
		if note != "" {
			e.Fields = []*discordgo.MessageEmbedField{{Name: "备注", Value: cut(strings.TrimSpace(note), 1024)}}
		}
	}
	return e
}

// syncBooklists 后台同步，进度发在频道里的一条公开消息上（和 TPB 一样）。
func (m *Module) syncBooklists(rt *core.Runtime, i *discordgo.InteractionCreate, f *forumClient, target string) {
	scope := "全部赛事"
	if target != "" {
		scope = "<#" + target + ">"
	}
	who := "<@" + userID(i) + ">"
	reply(rt, i, "✅ 已开始同步 "+scope+" 的书单，进度见本频道的同步消息。")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		defer cancel()
		msg, err := rt.S.ChannelMessageSendComplex(i.ChannelID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{syncEmbed(scope, who, syncStats{}, "", false)},
			AllowedMentions: noMentions})
		if err != nil {
			msg = nil
		}
		var last time.Time
		progress := func(p syncStats, cur string) {
			if msg == nil || time.Since(last) < 2500*time.Millisecond {
				return
			}
			last = time.Now()
			embeds := []*discordgo.MessageEmbed{syncEmbed(scope, who, p, cur, false)}
			_, _ = rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: msg.ChannelID, ID: msg.ID, Embeds: &embeds})
		}
		stats, err := f.retroSync(ctx, m, rt, i.GuildID, target, progress)
		if err != nil {
			stats.Errors = append(stats.Errors, syncError{Title: "同步中断", Err: err.Error()})
		}
		rt.Log.Info("赛事书单同步完成", "total", stats.Total, "synced", stats.Synced, "added", stats.Added, "errors", len(stats.Errors), "by", userID(i))
		if msg != nil {
			embeds := []*discordgo.MessageEmbed{syncEmbed(scope, who, stats, "", true)}
			if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: msg.ChannelID, ID: msg.ID, Embeds: &embeds}); err == nil {
				editText(rt, i, "✅ "+scope+" 同步完成，详情见频道消息。")
				return
			}
		}
		editText(rt, i, fmt.Sprintf("✅ **书单同步完成**\n\n📦 共处理 **%d** 场赛事\n✔️ 成功同步 **%d** 场\n➕ 新增投稿 **%d** 条\n⏭️ 跳过 **%d** 条（失败 %d 场）",
			stats.Total, stats.Synced, stats.Added, stats.Skipped, len(stats.Errors)))
	}()
}

func (m *Module) confirmDeleteBooklist(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, f *forumClient, o opts) {
	chosen := o.id("频道")
	raw := strings.Trim(o.str("频道id"), "<#>")
	all := o.flag("全部") != nil && *o.flag("全部")
	n := 0
	for _, x := range []bool{chosen != "", raw != "", all} {
		if x {
			n++
		}
	}
	if n > 1 {
		reply(rt, i, "❌ 「频道」「频道id」「全部」只能指定其中一个。")
		return
	}
	if n == 0 {
		reply(rt, i, "❌ 请指定要删除书单的「频道」或「频道id」，或勾选「全部」。")
		return
	}
	if raw != "" && !regexp.MustCompile(`^\d{5,}$`).MatchString(raw) {
		reply(rt, i, "❌ 「频道id」格式不对，应为纯数字。可从 `/赛事 书单 操作:书单列表` 复制。")
		return
	}
	deferEph(rt, i)
	target := chosen + raw
	var text, label string
	if all {
		target, label = "all", "确认删除全部"
		bls, err := f.listGuildBooklists(ctx, m, rt, i.GuildID)
		if err != nil {
			editText(rt, i, "❌ 删除时出现错误："+err.Error())
			return
		}
		if len(bls) == 0 {
			editText(rt, i, "ℹ️ 本服在索引页上没有任何赛事书单，无需删除。")
			return
		}
		var l []string
		for _, b := range bls[:min(15, len(bls))] {
			l = append(l, fmt.Sprintf("• %s（%d 项）", b.Title, b.ItemCount))
		}
		more := ""
		if len(bls) > 15 {
			more = fmt.Sprintf("\n…等共 %d 个", len(bls))
		}
		text = fmt.Sprintf("**删除本服全部赛事书单？**共 **%d** 个：\n%s%s\n\n删了可以用 `/赛事 书单 操作:同步书单` 重建。",
			len(bls), joinLines(l), more)
	} else {
		label = "确认删除"
		text = fmt.Sprintf("**删除这个赛事书单？**\n频道：<#%s>（ID: `%s`）\n\n删了可以用 `/赛事 书单 操作:同步书单` 重建。", target, target)
	}
	edit(rt, i, text, []*discordgo.MessageEmbed{}, []discordgo.MessageComponent{row(
		button(blDelPrefix+target, label, discordgo.DangerButton, false),
		button(blDelPrefix+"cancel", "取消", discordgo.SecondaryButton, false))})
}

// onBooklistDelete 删除书单的确认按钮。
func (m *Module) onBooklistDelete(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, target string) {
	if target == "cancel" {
		updateMsg(rt, i, "✅ 已取消，未删除任何书单。", nil)
		return
	}
	settings, _ := m.store(rt).Settings(ctx, i.GuildID)
	if !isReviewer(ctx, rt, i, settings) {
		reply(rt, i, msgReviewDenied)
		return
	}
	f, err := m.forum(rt)
	if err != nil {
		reply(rt, i, "❌ "+err.Error())
		return
	}
	updateMsg(rt, i, "⏳ 正在删除，请稍候...", nil)
	if target != "all" {
		if err := f.deleteTournament(ctx, target); err != nil {
			editText(rt, i, "❌ 删除失败："+err.Error()+"\n（该频道可能在索引页上没有对应书单）")
			return
		}
		editText(rt, i, fmt.Sprintf("🗑️ 已删除 <#%s>（`%s`）的赛事书单。", target, target))
		rt.Log.Info("赛事书单删除", "channel", target, "by", userID(i))
		return
	}
	bls, err := f.listGuildBooklists(ctx, m, rt, i.GuildID)
	if err != nil {
		editText(rt, i, "❌ 删除时出现错误："+err.Error())
		return
	}
	deleted := 0
	var errs []string
	for _, b := range bls {
		if err := f.deleteTournament(ctx, b.ChannelID); err != nil {
			errs = append(errs, "• "+b.Title+"："+err.Error())
			continue
		}
		deleted++
	}
	text := fmt.Sprintf("🗑️ **批量删除完成**\n\n📦 共 **%d** 个书单\n✔️ 成功删除 **%d** 个", len(bls), deleted)
	if len(errs) > 0 {
		text += fmt.Sprintf("\n\n⚠️ **失败 %d 个：**\n%s", len(errs), joinLines(errs))
	}
	editText(rt, i, cut(text, 2000))
	rt.Log.Info("赛事书单全部删除", "total", len(bls), "deleted", deleted, "by", userID(i))
}
