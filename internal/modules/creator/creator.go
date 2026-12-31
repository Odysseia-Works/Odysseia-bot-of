// Package creator 是创作者审核的入口和「作品条件」的 Discord 论坛实现。
//
// 创作者审核已经并进统一的「身份组领取」：创作者身份组在 role_apply 里配 creator 作品条件，
// 成员在 /领取面板 的面板上选它、填作品链接，和别的组走同一套申请流程（roles 模块）。
// 这里留下两样：
//
//   - /创作者审核 入口 设置、删除：发、删 TPB 样式的「🔍 提交审核」入口消息（发、删走能力表 creator_entry）。
//     入口上的按钮（open_review_form）和 TPB 留下的表单（review_submission）由 roles 模块接住，走统一申请流程。
//   - ForumSource：作品来源「Discord 论坛帖子」（worksource.Source），判断帖子是不是本人发的、
//     在不在白名单论坛、发布满没满、首楼不重复反应够不够。以后别的平台另写一个 Source。
package creator

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/roles"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/worksource"
)

const (
	cmdName   = "创作者审核"
	grpEntry  = "入口"
	subSetup  = "设置"
	subDelete = "删除"
	optMsgID  = "消息id"

	kindEntry = "creator_entry" // 发、删审核入口消息

	// custom_id 沿用 TPB 的，这样 TPB 留下的入口消息不用重发（点了由 roles 模块处理）
	btnOpen = roles.CreatorEntryButton

	// 每个表情最多取这么多个点了反应的人（TPB 也是只取第一页 100 个）
	reactionPage = 100
)

func init() {
	core.Register(kindEntry, entryHandler{})
	worksource.Register(config.WorkSourceForum, ForumSource{})
}

type Module struct{ core.Base }

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "creator" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	return []*discordgo.ApplicationCommand{{
		Name:        cmdName,
		Description: "帖子反应审核系统：管理审核提交入口",
		// 只是让普通成员菜单里看不到；真正能不能用由能力表决定
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageRoles),
		Options: []*discordgo.ApplicationCommandOption{{
			Type: discordgo.ApplicationCommandOptionSubCommandGroup, Name: grpEntry, Description: "管理审核提交入口消息",
			Options: []*discordgo.ApplicationCommandOption{
				{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subSetup, Description: "在当前频道创建审核提交入口"},
				{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subDelete, Description: "删除审核入口消息", Options: []*discordgo.ApplicationCommandOption{
					{Type: discordgo.ApplicationCommandOptionString, Name: optMsgID, Description: "要删除的审核入口消息ID（要在入口所在的频道里用）", Required: true},
				}},
			},
		}},
	}}
}

// entryInfo 入口消息上写的反应数和身份组：取领取规则里带作品条件的那个组。没有返回 ok=false。
func entryInfo(rt *core.Runtime, guildID string) (need int, roleID string, ok bool) {
	g := rt.Cfg.PrimaryGuild()
	if g == nil || g.ID != guildID {
		return 0, "", false
	}
	roleID, rule, ok := roles.CreatorRule(rt)
	if !ok {
		return 0, "", false
	}
	return rule.Creator.Reactions, roleID, true
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand || i.ApplicationCommandData().Name != cmdName {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "❌ 此指令只能在服务器中使用，不能在私信中使用。")
		return true
	}
	sub, o := core.Options(i)
	if !rt.CheckOnly(ctx, i, &core.Action{ID: core.NewID(), Kind: kindEntry}) {
		return true
	}
	need, roleID, ok := entryInfo(rt, i.GuildID)
	if !ok {
		rt.ReplyEphemeral(i, "❌ 这个服务器没有开创作者审核（领取规则里没有带 creator 作品条件的身份组，或者这里不是主服务器）。")
		return true
	}
	switch sub {
	case grpEntry + " " + subSetup:
		setupEntry(rt, i, need, roleID)
	case grpEntry + " " + subDelete:
		deleteEntry(rt, i, strings.TrimSpace(o.String(optMsgID)))
	default:
		rt.ReplyEphemeral(i, "❌ 未知的子指令。")
	}
	return true
}

// withVoterRule 在说明后面加上哪些人的反应才算数，免得看到的反应数和 bot 数的对不上。
func withVoterRule(rt *core.Runtime, guildID, text string) string {
	if r := rt.VoterRuleText(guildID); r != "" {
		return text + "\n\n反应" + r
	}
	return text
}

func entryButtons() []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "🔍 提交审核", Style: discordgo.PrimaryButton, CustomID: btnOpen},
	}}}
}

func setupEntry(rt *core.Runtime, i *discordgo.InteractionCreate, need int, roleID string) {
	msg, err := rt.S.ChannelMessageSendComplex(i.ChannelID, &discordgo.MessageSend{
		Content: withVoterRule(rt, i.GuildID, entryText(need, roleID)), Components: entryButtons(),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 发送审核入口消息失败，请检查机器人权限。错误信息："+core.ExplainError(err))
		return
	}
	rt.Audit(i.GuildID, fmt.Sprintf("**发布创作者审核入口** · 发起 <@%s> · <#%s> · https://discord.com/channels/%s/%s/%s",
		i.Member.User.ID, i.ChannelID, i.GuildID, i.ChannelID, msg.ID))
	rt.ReplyEphemeral(i, entryDone(i.ChannelID, need, roleID, msg.ID))
}

// isEntry 这条消息是不是审核入口（带「提交审核」按钮）。
func isEntry(m *discordgo.Message) bool {
	for _, row := range m.Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if b, ok := c.(*discordgo.Button); ok && b.CustomID == btnOpen {
				return true
			}
		}
	}
	return false
}

func deleteEntry(rt *core.Runtime, i *discordgo.InteractionCreate, messageID string) {
	msg, err := rt.S.ChannelMessage(i.ChannelID, messageID)
	if err != nil || msg == nil {
		rt.ReplyEphemeral(i, "❌ 找不到指定的消息，请检查消息ID是否正确。")
		return
	}
	if rt.S.State == nil || rt.S.State.User == nil || msg.Author == nil || msg.Author.ID != rt.S.State.User.ID {
		rt.ReplyEphemeral(i, "❌ 只能删除机器人发送的审核入口消息。")
		return
	}
	if !isEntry(msg) {
		rt.ReplyEphemeral(i, "❌ 指定的消息不是审核入口消息。")
		return
	}
	if err := rt.S.ChannelMessageDelete(i.ChannelID, messageID, core.AuditReason("删除创作者审核入口 发起人 "+i.Member.User.ID)); err != nil {
		rt.ReplyEphemeral(i, "❌ 执行出错："+core.ExplainError(err))
		return
	}
	rt.Audit(i.GuildID, fmt.Sprintf("**删除创作者审核入口** · 发起 <@%s> · <#%s> · 消息 `%s`", i.Member.User.ID, i.ChannelID, messageID))
	rt.ReplyEphemeral(i, "✅ 审核入口已成功删除。")
}

// ForumSource 是作品来源「Discord 论坛帖子」：成员提交自己发的论坛帖子链接（帖子整体或首楼），
// 按顺序检查：链接格式 → 服务器在白名单 → bot 在那个服务器 → 是论坛帖子 → 论坛在白名单 →
// 链接指向首楼 → 帖主是本人 → 发布满 min_post_age → 首楼不重复反应够数。
type ForumSource struct{}

func (ForumSource) Check(ctx context.Context, rt *core.Runtime, userID, link string, spec *config.ApplyCreator, now time.Time) (w worksource.Work, deny string) {
	if spec == nil {
		return w, msgNoSettings
	}
	pl, ok := parseLink(link)
	if !ok {
		return w, msgBadLink
	}
	if !spec.GuildAllowed(pl.GuildID) {
		return w, msgGuildDenied
	}
	gName, ok := guildName(rt, pl.GuildID)
	if !ok {
		return w, msgNoGuild
	}
	// 帖子可能已经归档，不在网关缓存里，直接查接口拿最新的
	th, err := rt.S.Channel(pl.ChannelID, discordgo.WithContext(ctx))
	if err != nil || th == nil {
		return w, msgNoChannel
	}
	if th.Type != discordgo.ChannelTypeGuildPublicThread || th.ParentID == "" || th.GuildID != pl.GuildID {
		return w, msgNotForumPost
	}
	forum, err := rt.Channel(ctx, th.ParentID)
	if err != nil || forum == nil || forum.Type != discordgo.ChannelTypeGuildForum {
		return w, msgNotForumPost
	}
	p := post{GuildName: gName, ForumName: forum.Name, Name: th.Name, Link: pl.URL()}
	w = worksource.Work{Link: p.Link, Title: th.Name, Place: gName, SourceGuildID: pl.GuildID, ForumID: forum.ID, ThreadID: th.ID, Required: spec.Reactions}
	if !spec.ForumAllowed(pl.GuildID, forum.ID) {
		return w, msgForumDenied(p)
	}
	// 只认发帖人：带消息 ID 的链接必须指向首楼（首楼的消息 ID 和帖子 ID 相同）
	if pl.MessageID != "" && pl.MessageID != th.ID {
		return w, msgNotStarter
	}
	if th.OwnerID == "" || th.OwnerID != userID {
		return w, msgNotOwner
	}
	created, err := discordgo.SnowflakeTimestamp(th.ID)
	if err != nil {
		return w, msgFailed
	}
	p.CreatedAt, w.CreatedAt = created, created
	if !ageOK(created, now, spec.MinPostAge.D()) {
		return w, msgTooNew(p, spec.MinPostAge.D(), now)
	}
	w.Reactions = uniqueReactors(ctx, rt, th.GuildID, th.ID, th.OwnerID)
	if w.Reactions < spec.Reactions {
		return w, withVoterRule(rt, th.GuildID, msgNotEnough(p, w.Reactions, spec.Reactions))
	}
	w.Passed = passedText(p, w.Reactions, spec.Reactions)
	return w, ""
}

// Verify 发身份组前再实时确认一次：帖子还在、还是本人的。
func (ForumSource) Verify(ctx context.Context, rt *core.Runtime, userID string, w worksource.Work) string {
	th, err := rt.S.Channel(w.ThreadID, discordgo.WithContext(ctx))
	if err != nil || th == nil || th.OwnerID != userID {
		return "帖子已经不存在，或者不是你发的"
	}
	return ""
}

// uniqueReactors 帖子首楼有多少个不重复的人点过反应（bot 和作者本人不算，只算有计票资格的成员：已验证、入服满 N 天）。
// 首楼没了或查不到算 0（和 TPB 一样）。
func uniqueReactors(ctx context.Context, rt *core.Runtime, guildID, threadID, authorID string) int {
	msg, err := rt.S.ChannelMessage(threadID, threadID, discordgo.WithContext(ctx))
	if err != nil || msg == nil {
		return 0
	}
	var all [][]string
	for _, r := range msg.Reactions {
		if r == nil || r.Emoji == nil {
			continue
		}
		users, err := rt.S.MessageReactions(threadID, threadID, r.Emoji.APIName(), reactionPage, "", "", discordgo.WithContext(ctx))
		if err != nil {
			rt.Log.Warn("查反应用户失败", "thread", threadID, "emoji", r.Emoji.Name, "err", err)
			continue
		}
		var ids []string
		for _, u := range users {
			if u != nil && !u.Bot {
				ids = append(ids, u.ID)
			}
		}
		all = append(all, ids)
	}
	return rt.FilterVoters(ctx, guildID, uniqueSet(all), authorID)
}

func guildName(rt *core.Runtime, guildID string) (string, bool) {
	if rt.S.State != nil {
		if g, err := rt.S.State.Guild(guildID); err == nil && g != nil {
			return g.Name, true
		}
	}
	g, err := rt.S.Guild(guildID)
	if err != nil || g == nil {
		return "", false
	}
	return g.Name, true
}

// ---- 动作 ----

// entryHandler 只用来让 /创作者审核 入口 走能力表检查（发、删入口消息本身不改任何人的身份组）。
type entryHandler struct{}

func (entryHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain}, nil
}
func (entryHandler) Describe(*core.Runtime, *core.Action) []string {
	return []string{"发布或删除创作者审核入口"}
}
func (entryHandler) Execute(context.Context, *core.Runtime, *core.Action) (string, error) {
	return "", nil
}
