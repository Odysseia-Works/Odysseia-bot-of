// Package botmsg 是「机器人消息」模块：让管理组以 bot 的名义正式发言，
// 并维护 bot 发出的常驻消息（规则、公告、置顶说明）。
//
//	/机器人消息 编辑｜发送｜发帖｜替换｜撤销｜历史｜呼叫所有人｜推送通知（呼叫所有人见 call.go，原 /呼叫所有人；推送通知见 push.go）
//
// 右键消息 →「编辑机器人消息」和 /机器人消息 编辑（贴消息链接）是同一个功能：都只能改这个 bot 自己发的消息，
// 都看能力表的 botmsg_edit。（Discord 以前每个 bot 最多 5 个消息右键菜单，所以原来没放右键；现在上限是 15 个。）
//
//   - 谁能用写在能力表里（botmsg_send / botmsg_send_ping / botmsg_edit）；
//   - 每次发送、改动都走统一流程，日志频道留一条记录（谁让 bot 发了什么、改动前后的内容）；
//   - 改动历史存在 bot 的数据库里，TPB 的历史可以导进来（见 Start）。
package botmsg

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	cmdMain     = "机器人消息"
	MenuEdit    = "编辑机器人消息" // 消息右键菜单
	subEdit     = "编辑"
	subSend     = "发送"
	subThread   = "发帖"
	subReplace  = "替换"
	subUndo     = "撤销"
	subHistory  = "历史"
	optMessage  = "消息"
	optChannel  = "频道"
	optLink     = "帖子或频道"
	optMode     = "形式"
	optSource   = "来源消息"
	optMention  = "允许提及"
	optForum    = "论坛"
	optTitle    = "标题"
	optTags     = "标签"
	optTarget   = "目标消息"
	modeText    = "text"
	modeEmbed   = "embed"
	modeCopy    = "copy"
	idPrefix    = "botmsg_"
	mEditText   = "botmsg_m_content"    // :<频道>:<消息>
	mEditEmbed  = "botmsg_m_embed"      // :<频道>:<消息>:<序号或 new>
	mSendText   = "botmsg_m_send_text"  // :<频道>:<0或1 允许提及>
	mSendEmbed  = "botmsg_m_send_embed" // 同上
	mForumText  = "botmsg_m_forum_text" // :<暂存的键>
	mForumEmbed = "botmsg_m_forum_embed"
	bPickText   = "botmsg_b_content" // :<频道>:<消息>
	bPickEmbed  = "botmsg_b_embed"   // :<频道>:<消息>:<序号或 new>
	bCancel     = "botmsg_b_cancel"

	// 发帖的标题和标签放不进表单的 custom_id，弹表单期间先记在内存里。
	forumStateTTL = 20 * time.Minute
	// 启动时如果设了这个环境变量，就把 TPB 的 botMessage.sqlite 里的改动记录导进来（导过的会跳过）。
	envImport = "TPB_BOTMSG_DB"

	msgOptionDesc = "消息链接或消息ID"
)

type forumState struct {
	ForumID string
	Title   string
	Tags    []string
	Ping    bool
	At      time.Time
}

type Module struct {
	core.Base
	mu     sync.Mutex
	forums map[string]forumState
}

func New() *Module { return &Module{forums: map[string]forumState{}} }

func (m *Module) Name() string { return "botmsg" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	str := func(name, desc string, required bool) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: name, Description: desc, Required: required}
	}
	modes := []*discordgo.ApplicationCommandOptionChoice{
		{Name: "纯文本（弹窗输入）", Value: modeText},
		{Name: "嵌入卡片（弹窗输入）", Value: modeEmbed},
		{Name: "复制另一条消息的内容", Value: modeCopy},
	}
	mode := func(desc string) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optMode, Description: desc, Choices: modes}
	}
	textTypes := []discordgo.ChannelType{discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews,
		discordgo.ChannelTypeGuildPublicThread, discordgo.ChannelTypeGuildPrivateThread, discordgo.ChannelTypeGuildNewsThread}
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	title := str(optTitle, "帖子标题，最长 100 字", true)
	title.MaxLength = limitTitle
	tags := str(optTags, "帖子标签，可多选（逗号分隔）。部分论坛强制要求标签", false)
	tags.Autocomplete = true
	return []*discordgo.ApplicationCommand{
		{
			Name:        cmdMain,
			Description: "管理机器人发出的常驻消息（编辑正文 / 发送 / 替换 / 撤销），呼叫所有人",
			// 只是让普通成员菜单里看不到；真正能不能用由能力表决定
			DefaultMemberPermissions: core.Perm(discordgo.PermissionManageMessages),
			Options: []*discordgo.ApplicationCommandOption{
				sub(subEdit, "修改机器人已发出消息的文字内容", str(optMessage, msgOptionDesc, true)),
				sub(subSend, "用机器人在指定频道或论坛帖/子区发一条新消息",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: optChannel,
						Description: "要发送到的频道（论坛帖/子区请改用下面的「帖子或频道」）", ChannelTypes: textTypes},
					str(optLink, "论坛帖/子区的链接或ID", false),
					mode("默认：弹窗写纯文本"),
					str(optSource, "形式选择「复制另一条消息」时必填：草稿消息的链接", false),
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: optMention,
						Description: "是否允许真正 @ 到人/身份组（默认否，只显示不推送）"},
				),
				sub(subThread, "用机器人在论坛频道开一个新帖（之后可随时编辑）",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: optForum, Description: "要发帖的论坛频道", Required: true,
						ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildForum, discordgo.ChannelTypeGuildMedia}},
					title, tags,
					mode("默认：弹窗写纯文本首楼"),
					str(optSource, "形式选择「复制另一条消息」时必填：草稿消息的链接", false),
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: optMention,
						Description: "首楼是否允许真正 @ 到人/身份组（默认否）"},
				),
				sub(subReplace, "用一条草稿消息的内容，整体覆盖机器人已发出的消息",
					str(optTarget, "要被修改的机器人消息。"+msgOptionDesc, true),
					str(optSource, "内容取自哪条消息（只复制文字与卡片）", true)),
				sub(subUndo, "把机器人消息回退到上一次改动之前的版本", str(optMessage, msgOptionDesc, true)),
				sub(subHistory, "查看某条机器人消息的改动记录", str(optMessage, msgOptionDesc, true)),
				callOption(),
				pushOption(),
			},
		},
		{Type: discordgo.MessageApplicationCommand, Name: MenuEdit},
	}
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	st := storeOf(rt)
	if err := st.init(); err != nil {
		rt.Log.Error("机器人消息建表失败", "err", err)
		return
	}
	if path := os.Getenv(envImport); path != "" {
		n, err := st.importTPB(ctx, path, func(g string) bool { return rt.Cfg.Guild(g) != nil })
		if err != nil {
			rt.Log.Warn("搬 TPB 的机器人消息历史失败", "path", path, "imported", n, "err", err)
		} else {
			rt.Log.Info("已搬 TPB 的机器人消息历史", "count", n)
		}
	}
}

// ---- 小工具 ----

func member(rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return false
	}
	return true
}

// may 粗查这个人有没有其中一个动作（弹表单、读消息前先挡一下）。真正的检查在 Propose 里。
func may(rt *core.Runtime, i *discordgo.InteractionCreate, kinds ...string) bool {
	if !member(rt, i) {
		return false
	}
	actor := core.SubjectOf(i.Member)
	for _, k := range kinds {
		if rt.Policy.Can(actor, k) {
			return true
		}
	}
	rt.ReplyEphemeral(i, "❌ **权限不足**\n\n你没有权限使用「机器人消息」相关指令。")
	return false
}

func sendKind(ping bool) string {
	if ping {
		return kindSendPing
	}
	return kindSend
}

func respond(rt *core.Runtime, i *discordgo.InteractionCreate, typ discordgo.InteractionResponseType, data *discordgo.InteractionResponseData) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: typ, Data: data}); err != nil {
		rt.Log.Warn("回应交互失败", "err", core.ExplainError(err))
	}
}

func input(id, label string, style discordgo.TextInputStyle, placeholder, value string, required bool, maxLen int) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.TextInput{CustomID: id, Label: label, Style: style, Placeholder: placeholder, Value: value, Required: required, MaxLength: maxLen},
	}}
}

func showModal(rt *core.Runtime, i *discordgo.InteractionCreate, id, title string, rows ...discordgo.MessageComponent) {
	respond(rt, i, discordgo.InteractionResponseModal, &discordgo.InteractionResponseData{CustomID: id, Title: title, Components: rows})
}

func modalValues(i *discordgo.InteractionCreate) map[string]string {
	out := map[string]string{}
	for _, row := range i.ModalSubmitData().Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if ti, ok := c.(*discordgo.TextInput); ok {
				out[ti.CustomID] = ti.Value
			}
		}
	}
	return out
}

func formOf(v map[string]string) embedForm {
	return embedForm{Title: strings.TrimSpace(v["title"]), Description: v["description"], Color: v["color"],
		Footer: strings.TrimSpace(v["footer"]), Image: strings.TrimSpace(v["image"])}
}

func embedRows(e *discordgo.MessageEmbed, editing bool) []discordgo.MessageComponent {
	f := embedForm{}
	if e != nil {
		f = embedForm{Title: e.Title, Description: e.Description, Color: colorToHex(e.Color)}
		if e.Footer != nil {
			f.Footer = e.Footer.Text
		}
		if e.Image != nil {
			f.Image = e.Image.URL
		}
	}
	imageLabel, hint := "大图链接", ""
	if editing {
		imageLabel, hint = "大图链接（标题/描述/图片全空=删除本卡片）", "留空表示不显示"
	}
	return []discordgo.MessageComponent{
		input("title", "标题", discordgo.TextInputShort, hint, f.Title, false, limitEmbedTitle),
		input("description", "描述正文", discordgo.TextInputParagraph, "卡片的主体文字，支持 Markdown", f.Description, false, limitModalInput),
		input("color", "左侧色条（如 #5865F2）", discordgo.TextInputShort, hint, f.Color, false, 20),
		input("footer", "页脚文字", discordgo.TextInputShort, hint, f.Footer, false, limitEmbedFooter),
		input("image", imageLabel, discordgo.TextInputShort, "https://...", f.Image, false, 1024),
	}
}

const mentionHint = "支持 Markdown。提及要写成 <@用户ID> 或 <@&身份组ID>，最多 2000 字"

// fetch 按「消息」参数取消息，并检查服务器、操作人看不看得到。editable 要求是 bot 自己发的。
// 出问题时第二个返回值是给人看的原因。
func fetch(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, in string, editable bool) (*discordgo.Message, string) {
	ref, ok := parseMessageRef(in, i.ChannelID)
	if !ok {
		return nil, "❌ 无法识别消息定位信息。\n\n**支持的填写方式：**\n• 消息链接：`https://discord.com/channels/服务器ID/频道ID/消息ID`（右键消息 → 复制消息链接）\n" +
			"• `频道ID-消息ID`（开启开发者模式后右键消息 → 复制消息ID）\n• 纯消息ID（会在当前频道查找）"
	}
	if ref.GuildID != "" && ref.GuildID != i.GuildID {
		return nil, "❌ 这条消息不在本服务器，出于安全考虑不允许跨服务器操作。"
	}
	ch, err := rt.Channel(ctx, ref.ChannelID)
	if err != nil || ch == nil || ch.GuildID != i.GuildID {
		return nil, fmt.Sprintf("❌ 找不到频道 `%s`，或机器人没有权限访问它。", ref.ChannelID)
	}
	if !visibleTo(ctx, rt, ch, i.Member.User.ID, i.Member.Roles) {
		return nil, fmt.Sprintf("❌ 你没有查看 <#%s> 的权限，不能操作该频道内的消息。", ch.ID)
	}
	msg, err := rt.S.ChannelMessage(ch.ID, ref.MessageID, discordgo.WithContext(ctx))
	if err != nil {
		return nil, fmt.Sprintf("❌ 在 <#%s> 里找不到消息 `%s`（可能已被删除，或链接里的频道不对）。", ch.ID, ref.MessageID)
	}
	msg.GuildID, msg.ChannelID = i.GuildID, ch.ID
	if editable {
		if why := notOurs(rt, msg); why != "" {
			return nil, why
		}
		// 留档频道下面的子区、帖子也不能改：整条上级链逐级查，上级查不到时宁可不让改
		chain, _, err := rt.ChannelChain(ctx, ch.ID)
		if err != nil {
			return nil, fmt.Sprintf("❌ 没查到 <#%s> 的上级频道，确认不了它是不是留档频道，先不让编辑。过一会儿再试。", ch.ID)
		}
		if id, name := protectedHere(rt, i.GuildID, chain); name != "" {
			return nil, fmt.Sprintf("❌ %s，里面的 bot 消息是留档记录，不能编辑。", protectedWhere(ch.ID, id, name))
		}
	}
	return msg, ""
}

func notOurs(rt *core.Runtime, msg *discordgo.Message) string {
	if rt.S.State != nil && rt.S.State.User != nil && msg.Author != nil && msg.Author.ID == rt.S.State.User.ID {
		return ""
	}
	return "❌ 这条消息不是由本机器人发出的，无法编辑。\n\nDiscord 只允许机器人编辑自己发出的消息。若消息由其他机器人 / Webhook / 用户发出，只能由对方修改。"
}

func editReply(rt *core.Runtime, i *discordgo.InteractionCreate, text string, comps []discordgo.MessageComponent, embeds []*discordgo.MessageEmbed) {
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	if embeds == nil {
		embeds = []*discordgo.MessageEmbed{}
	}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Components: &comps, Embeds: &embeds,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("回应交互失败", "err", core.ExplainError(err))
	}
}

// propose 提交操作。交互所在的帖子如果是为了这次操作临时解除归档的，而操作没被受理（被拒绝），就归档回去；
// 受理了的由执行那一步归档回去。
func propose(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, a *core.Action, p payload) {
	a.Extra = p.extra()
	a.ID = core.NewID()
	rt.Propose(ctx, i, a)
	if p.Rearchive {
		if _, err := rt.Store.GetAction(ctx, a.ID); err != nil {
			rearchiveLater(rt, i.ChannelID)
		}
	}
}

// ---- 指令入口 ----

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	data := i.ApplicationCommandData()
	if i.Type == discordgo.InteractionApplicationCommandAutocomplete {
		if data.Name != cmdMain {
			return false
		}
		autocompleteTags(ctx, rt, i)
		return true
	}
	switch {
	case data.CommandType == discordgo.MessageApplicationCommand:
		if data.Name != MenuEdit {
			return false
		}
		m.editByID(ctx, rt, i, data.TargetID)
	case data.Name == cmdMain:
		sub, o := core.Options(i)
		switch sub {
		case subEdit:
			m.cmdEdit(ctx, rt, i, o)
		case subSend:
			m.cmdSend(ctx, rt, i, o)
		case subThread:
			m.cmdThread(ctx, rt, i, o)
		case subReplace:
			m.cmdReplace(ctx, rt, i, o)
		case subUndo:
			m.cmdUndo(ctx, rt, i, o)
		case subHistory:
			m.cmdHistory(ctx, rt, i, o)
		case subCall:
			handleCall(ctx, rt, i)
		case subPush:
			handlePush(ctx, rt, i)
		default:
			rt.ReplyEphemeral(i, "❌ 未知的子指令。")
		}
	default:
		return false
	}
	return true
}

// picker 「要改哪一部分」的选择面板。
func picker(msg *discordgo.Message) (string, []discordgo.MessageComponent) {
	rich := richEmbeds(msg.Embeds)
	body := "（空）"
	if msg.Content != "" {
		body = fmt.Sprintf("%d 字", utf8.RuneCountInString(msg.Content))
	}
	lines := []string{
		fmt.Sprintf("**目标消息：** [点击跳转](%s)　（<#%s>）", messageLink(msg.GuildID, msg.ChannelID, msg.ID), msg.ChannelID),
		fmt.Sprintf("**当前构成：** 正文 %s　|　嵌入卡片 %d 个", body, len(rich)),
		"", "请选择要修改的部分：",
	}
	if auto := len(msg.Embeds) - len(rich); auto > 0 {
		lines = append(lines, "", fmt.Sprintf("ℹ️ 这条消息还有 %d 个由 Discord 自动生成的链接预览，它们跟随正文里的链接变化，不在可编辑范围内。", auto))
	}
	if len(msg.Components) > 0 {
		lines = append(lines, "", "ℹ️ 这条消息带按钮，是功能面板的话，面板刷新时可能会盖掉你改的字。")
	}
	ref := msg.ChannelID + ":" + msg.ID
	btns := []discordgo.MessageComponent{
		discordgo.Button{Label: "编辑正文", Emoji: &discordgo.ComponentEmoji{Name: "📝"}, Style: discordgo.PrimaryButton, CustomID: bPickText + ":" + ref},
	}
	for n := range rich {
		if n >= 8 {
			break
		}
		btns = append(btns, discordgo.Button{Label: fmt.Sprintf("嵌入卡片 #%d", n+1), Emoji: &discordgo.ComponentEmoji{Name: "🗂️"},
			Style: discordgo.SecondaryButton, CustomID: fmt.Sprintf("%s:%s:%d", bPickEmbed, ref, n)})
	}
	if len(rich) < limitEmbeds {
		btns = append(btns, discordgo.Button{Label: "新增嵌入卡片", Emoji: &discordgo.ComponentEmoji{Name: "➕"},
			Style: discordgo.SuccessButton, CustomID: bPickEmbed + ":" + ref + ":new"})
	}
	btns = append(btns, discordgo.Button{Label: "取消", Style: discordgo.SecondaryButton, CustomID: bCancel})
	var rows []discordgo.MessageComponent
	for n := 0; n < len(btns); n += 5 {
		rows = append(rows, discordgo.ActionsRow{Components: btns[n:min(n+5, len(btns))]})
	}
	return strings.Join(lines, "\n"), rows
}

func (m *Module) cmdEdit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	m.editByID(ctx, rt, i, o.String(optMessage))
}

// editByID 打开「要改哪一部分」的面板。ref 是消息链接或 ID；右键菜单传的是被点的那条消息的 ID（就在当前频道）。
func (m *Module) editByID(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ref string) {
	if !may(rt, i, kindEdit) {
		return
	}
	rt.Defer(i)
	msg, why := fetch(ctx, rt, i, ref, true)
	if why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	text, rows := picker(msg)
	editReply(rt, i, text, rows, nil)
}

func showTextModal(rt *core.Runtime, i *discordgo.InteractionCreate, msg *discordgo.Message) {
	showModal(rt, i, fmt.Sprintf("%s:%s:%s", mEditText, msg.ChannelID, msg.ID), "编辑机器人消息正文",
		input("content", "消息正文", discordgo.TextInputParagraph, "直接修改下面的文本，支持 Markdown。留空表示清空正文。", msg.Content, false, limitContent))
}

func showEmbedModal(rt *core.Runtime, i *discordgo.InteractionCreate, msg *discordgo.Message, index string) string {
	rich := richEmbeds(msg.Embeds)
	var old *discordgo.MessageEmbed
	title := "新增嵌入卡片"
	if index != "new" {
		n := atoi(index)
		if n < 0 || n >= len(rich) {
			return "❌ 找不到对应的嵌入卡片，消息可能已被改动，请重新执行指令。"
		}
		old, title = rich[n], fmt.Sprintf("编辑嵌入卡片 #%d", n+1)
		if l := utf8.RuneCountInString(old.Description); l > limitModalInput {
			return fmt.Sprintf("❌ 该嵌入卡片的描述有 %d 字，超过模态窗口 %d 字的上限，无法在弹窗里编辑。\n\n请改用：`/管理 机器人消息 替换 目标消息:<链接> 来源消息:<草稿消息链接>`（先在任意频道写好草稿消息，再整体替换）。", l, limitModalInput)
		}
	}
	showModal(rt, i, fmt.Sprintf("%s:%s:%s:%s", mEditEmbed, msg.ChannelID, msg.ID, index), title, embedRows(old, true)...)
	return ""
}

func atoi(s string) int {
	n := 0
	if s == "" {
		return -1
	}
	for _, c := range s {
		if c < '0' || c > '9' || n > 1000 {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// ---- 按钮和表单 ----

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	var id string
	modal := i.Type == discordgo.InteractionModalSubmit
	if modal {
		id = i.ModalSubmitData().CustomID
	} else {
		id = i.MessageComponentData().CustomID
	}
	if !strings.HasPrefix(id, idPrefix) {
		return false
	}
	parts := strings.Split(id, ":")
	arg := func(n int) string {
		if n < len(parts) {
			return parts[n]
		}
		return ""
	}
	switch {
	case !modal && id == bCancel:
		respond(rt, i, discordgo.InteractionResponseUpdateMessage, &discordgo.InteractionResponseData{Content: "已取消。", Components: []discordgo.MessageComponent{}})
	case !modal && (parts[0] == bPickText || parts[0] == bPickEmbed):
		m.onPick(ctx, rt, i, parts[0], arg(1), arg(2), arg(3))
	case modal && parts[0] == mEditText:
		m.submitText(ctx, rt, i, arg(1), arg(2))
	case modal && parts[0] == mEditEmbed:
		m.submitEmbed(ctx, rt, i, arg(1), arg(2), arg(3))
	case modal && (parts[0] == mSendText || parts[0] == mSendEmbed):
		m.submitSend(ctx, rt, i, parts[0] == mSendEmbed, arg(1), arg(2) == "1")
	case modal && (parts[0] == mForumText || parts[0] == mForumEmbed):
		m.submitForum(ctx, rt, i, parts[0] == mForumEmbed, arg(1))
	default:
		return false
	}
	return true
}

func (m *Module) onPick(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, kind, chID, msgID, index string) {
	if !may(rt, i, kindEdit) {
		return
	}
	msg, why := fetch(ctx, rt, i, chID+"-"+msgID, true)
	if why == "" && kind == bPickEmbed {
		why = showEmbedModal(rt, i, msg, index)
	} else if why == "" {
		showTextModal(rt, i, msg)
	}
	if why != "" {
		rt.ReplyEphemeral(i, why)
	}
}

// begin 表单提交后的开场：消息就在交互所在的帖子里、而帖子已归档时先解除归档（否则 Discord 连回复都不收），
// 再回「处理中」，然后取消息。返回 nil 表示已经回复过原因。
func begin(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, chID, msgID string) (*discordgo.Message, bool) {
	rearchive := false
	if chID == i.ChannelID {
		rearchive, _ = unarchive(ctx, rt, chID, "响应机器人消息编辑交互")
	}
	rt.Defer(i)
	msg, why := fetch(ctx, rt, i, chID+"-"+msgID, true)
	if why != "" {
		rt.ReplyEphemeral(i, why)
		if rearchive {
			rearchiveLater(rt, chID)
		}
		return nil, false
	}
	return msg, rearchive
}

// stop 不用改：回复原因，把临时解除归档的帖子归档回去。
func stop(rt *core.Runtime, i *discordgo.InteractionCreate, rearchive bool, text string) {
	rt.ReplyEphemeral(i, text)
	if rearchive {
		rearchiveLater(rt, i.ChannelID)
	}
}

func (m *Module) submitText(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, chID, msgID string) {
	if !may(rt, i, kindEdit) {
		return
	}
	msg, rearchive := begin(ctx, rt, i, chID, msgID)
	if msg == nil {
		return
	}
	content := modalValues(i)["content"]
	switch {
	case content == msg.Content:
		stop(rt, i, rearchive, "ℹ️ 正文没有变化，未做任何改动。")
		return
	case content == "" && len(richEmbeds(msg.Embeds)) == 0 && len(msg.Attachments) == 0:
		stop(rt, i, rearchive, "❌ 不能把消息改成完全空白（Discord 不允许既无正文、又无嵌入卡片和附件的消息）。")
		return
	}
	propose(ctx, rt, i, &core.Action{Kind: kindEdit, ChannelID: chID, Messages: []string{msgID}},
		payload{Op: opEdit, Act: actEditContent, Content: content, HasContent: true, Rearchive: rearchive})
}

func (m *Module) submitEmbed(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, chID, msgID, index string) {
	if !may(rt, i, kindEdit) {
		return
	}
	msg, rearchive := begin(ctx, rt, i, chID, msgID)
	if msg == nil {
		return
	}
	embeds := richEmbeds(msg.Embeds)
	isNew := index == "new"
	n := len(embeds)
	var old *discordgo.MessageEmbed
	if !isNew {
		if n = atoi(index); n < 0 || n >= len(embeds) {
			stop(rt, i, rearchive, "❌ 目标嵌入卡片已不存在，消息可能刚被改动，请重新执行指令。")
			return
		}
		old = embeds[n]
	} else if len(embeds) >= limitEmbeds {
		stop(rt, i, rearchive, fmt.Sprintf("❌ 一条消息最多只能有 %d 个嵌入卡片。", limitEmbeds))
		return
	}
	f := formOf(modalValues(i))
	color, _, err := f.validate()
	if err != nil {
		stop(rt, i, rearchive, err.Error())
		return
	}
	act := actEditEmbed
	switch {
	case f.wouldBeEmpty(old) && isNew:
		stop(rt, i, rearchive, "ℹ️ 所有字段都是空的，未新增卡片。")
		return
	case f.wouldBeEmpty(old):
		if len(embeds) == 1 && msg.Content == "" && len(msg.Attachments) == 0 {
			stop(rt, i, rearchive, "❌ 删除这张卡片后消息会变成完全空白，Discord 不允许。请先给消息补一段正文，或直接删除整条消息。")
			return
		}
		embeds, act = append(embeds[:n:n], embeds[n+1:]...), actDeleteEmbed
	case isNew:
		embeds, act = append(embeds, f.apply(nil, color)), actAddEmbed
	default:
		embeds[n] = f.apply(old, color)
	}
	propose(ctx, rt, i, &core.Action{Kind: kindEdit, ChannelID: chID, Messages: []string{msgID}},
		payload{Op: opEdit, Act: act, Embeds: embeds, HasEmbeds: true, Rearchive: rearchive, Note: fmt.Sprintf("嵌入卡片 #%d", n+1)})
}

// ---- 发送 ----

func textLike(t discordgo.ChannelType) bool {
	switch t {
	case discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews, discordgo.ChannelTypeGuildPublicThread,
		discordgo.ChannelTypeGuildPrivateThread, discordgo.ChannelTypeGuildNewsThread:
		return true
	}
	return false
}

// sendTarget 「发送」发到哪：帖子链接优先，其次频道选项，都不填就是执行指令的地方。
func sendTarget(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) (string, string) {
	id := i.ChannelID
	if link := strings.TrimSpace(o.String(optLink)); link != "" {
		g, ch, ok := parseChannelRef(link)
		if !ok {
			return "", "❌ 无法识别「帖子或频道」的填写内容。\n\n**支持的写法：**\n• 帖子/频道链接：右键论坛帖或子区 → 复制链接\n• `<#频道ID>` 形式的频道提及\n• 纯频道ID / 帖子ID（开发者模式下右键 → 复制ID）"
		}
		if g != "" && g != i.GuildID {
			return "", "❌ 目标不在本服务器，出于安全考虑不允许跨服务器发送。"
		}
		id = ch
	} else if c := o.ID(optChannel); c != "" {
		id = c
	}
	ch, err := rt.Channel(ctx, id)
	if err != nil || ch == nil || ch.GuildID != i.GuildID {
		return "", fmt.Sprintf("❌ 找不到频道或帖子 `%s`，可能已被删除，或机器人没有权限访问它。", id)
	}
	if !textLike(ch.Type) {
		return "", "❌ 目标必须是文字频道 / 子区。"
	}
	if !visibleTo(ctx, rt, ch, i.Member.User.ID, i.Member.Roles) {
		return "", fmt.Sprintf("❌ 你没有查看 <#%s> 的权限。", ch.ID)
	}
	return ch.ID, ""
}

// source 取「来源消息」的文字和卡片。
func source(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, in string) (snapshot, string, string) {
	if strings.TrimSpace(in) == "" {
		return snapshot{}, "", "❌ 形式选择了「复制另一条消息的内容」，请同时填写「来源消息」。"
	}
	src, why := fetch(ctx, rt, i, in, false)
	if why != "" {
		return snapshot{}, "", "来源消息读取失败：\n" + why
	}
	s := snapshotOf(src)
	if s.empty() {
		return s, "", "❌ 来源消息没有任何文字或嵌入卡片内容（纯附件/贴纸无法作为来源，附件不会被复制）。"
	}
	if l := utf8.RuneCountInString(s.Content); l > limitContent {
		return s, "", fmt.Sprintf("❌ 来源消息正文 %d 字，超过 %d 字上限。", l, limitContent)
	}
	note := "来源消息：" + messageLink(i.GuildID, src.ChannelID, src.ID)
	if n := len(src.Attachments); n > 0 {
		note += fmt.Sprintf("\n⚠️ 来源消息的 %d 个附件未被复制。", n)
	}
	return s, note, ""
}

func (m *Module) cmdSend(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	ping := o.Bool(optMention)
	if !may(rt, i, sendKind(ping)) {
		return
	}
	mode := o.String(optMode)
	if mode == modeCopy {
		rt.Defer(i)
	}
	chID, why := sendTarget(ctx, rt, i, o)
	if why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	flagPing := "0"
	if ping {
		flagPing = "1"
	}
	switch mode {
	case modeCopy:
		s, note, why := source(ctx, rt, i, o.String(optSource))
		if why != "" {
			rt.ReplyEphemeral(i, why)
			return
		}
		propose(ctx, rt, i, &core.Action{Kind: sendKind(ping), ChannelID: chID},
			payload{Op: opSend, Act: actSend, Content: s.Content, Embeds: s.Embeds, Note: note})
	case modeEmbed:
		showModal(rt, i, fmt.Sprintf("%s:%s:%s", mSendEmbed, chID, flagPing), "用机器人发送嵌入卡片", embedRows(nil, false)...)
	default:
		showModal(rt, i, fmt.Sprintf("%s:%s:%s", mSendText, chID, flagPing), "用机器人发送消息",
			input("content", "消息正文", discordgo.TextInputParagraph, mentionHint, "", true, limitContent))
	}
}

// body 从表单取要发的内容：纯文本或一张卡片。
func body(i *discordgo.InteractionCreate, embed bool, emptyText string) (payload, string) {
	v := modalValues(i)
	if !embed {
		if strings.TrimSpace(v["content"]) == "" {
			return payload{}, emptyText
		}
		return payload{Content: v["content"]}, ""
	}
	e, err := formOf(v).build()
	if err != nil {
		return payload{}, err.Error()
	}
	return payload{Embeds: []*discordgo.MessageEmbed{e}}, ""
}

func (m *Module) submitSend(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, embed bool, chID string, ping bool) {
	if !may(rt, i, sendKind(ping)) {
		return
	}
	p, why := body(i, embed, "❌ 消息正文不能为空。")
	if why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	p.Op, p.Act = opSend, actSend
	propose(ctx, rt, i, &core.Action{Kind: sendKind(ping), ChannelID: chID}, p)
}

// ---- 论坛发帖 ----

func (m *Module) stash(key string, s forumState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s.At = time.Now()
	m.forums[key] = s
	for k, v := range m.forums {
		if time.Since(v.At) > forumStateTTL {
			delete(m.forums, k)
		}
	}
}

func (m *Module) take(key string) (forumState, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.forums[key]
	delete(m.forums, key)
	return s, ok && time.Since(s.At) <= forumStateTTL
}

func isForum(ch *discordgo.Channel) bool {
	return ch != nil && (ch.Type == discordgo.ChannelTypeGuildForum || ch.Type == discordgo.ChannelTypeGuildMedia)
}

func (m *Module) cmdThread(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	ping := o.Bool(optMention)
	if !may(rt, i, sendKind(ping)) {
		return
	}
	mode := o.String(optMode)
	if mode == modeCopy {
		rt.Defer(i)
	}
	forum, err := rt.Channel(ctx, o.ID(optForum))
	if err != nil || !isForum(forum) || forum.GuildID != i.GuildID {
		rt.ReplyEphemeral(i, "❌ 目标必须是论坛频道或媒体频道。")
		return
	}
	if !visibleTo(ctx, rt, forum, i.Member.User.ID, i.Member.Roles) {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 你没有查看 <#%s> 的权限。", forum.ID))
		return
	}
	title := strings.TrimSpace(o.String(optTitle))
	if title == "" {
		rt.ReplyEphemeral(i, "❌ 帖子标题不能为空。")
		return
	}
	if l := utf8.RuneCountInString(title); l > limitTitle {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 帖子标题最长 %d 字，当前 %d 字。", limitTitle, l))
		return
	}
	tags, err := resolveTags(forum, o.String(optTags))
	if err != nil {
		rt.ReplyEphemeral(i, err.Error())
		return
	}
	switch mode {
	case modeCopy:
		s, note, why := source(ctx, rt, i, o.String(optSource))
		if why != "" {
			rt.ReplyEphemeral(i, why)
			return
		}
		propose(ctx, rt, i, &core.Action{Kind: sendKind(ping), ChannelID: forum.ID},
			payload{Op: opThread, Act: actThread, Content: s.Content, Embeds: s.Embeds, Title: title, Tags: tags, Note: note})
	case modeEmbed:
		m.stash(i.ID, forumState{ForumID: forum.ID, Title: title, Tags: tags, Ping: ping})
		showModal(rt, i, mForumEmbed+":"+i.ID, "发布论坛帖子（卡片）", embedRows(nil, false)...)
	default:
		m.stash(i.ID, forumState{ForumID: forum.ID, Title: title, Tags: tags, Ping: ping})
		showModal(rt, i, mForumText+":"+i.ID, "发布论坛帖子",
			input("content", "首楼正文", discordgo.TextInputParagraph, mentionHint, "", true, limitContent))
	}
}

func (m *Module) submitForum(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, embed bool, key string) {
	if !member(rt, i) {
		return
	}
	st, ok := m.take(key)
	if !ok {
		rt.ReplyEphemeral(i, "❌ 本次发帖会话已过期（超过 20 分钟，或 bot 重启过），请重新执行 `/管理 机器人消息 发帖`。")
		return
	}
	if !may(rt, i, sendKind(st.Ping)) {
		return
	}
	p, why := body(i, embed, "❌ 首楼正文不能为空。")
	if why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	p.Op, p.Act, p.Title, p.Tags = opThread, actThread, st.Title, st.Tags
	propose(ctx, rt, i, &core.Action{Kind: sendKind(st.Ping), ChannelID: st.ForumID}, p)
}

// autocompleteTags 「标签」的自动补全：列出所选论坛的标签。「已填A, 正在填B」只按最后一段匹配。
func autocompleteTags(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	var choices []*discordgo.ApplicationCommandOptionChoice
	sub, o := core.Options(i)
	if forumID := o.ID(optForum); sub == subThread && forumID != "" {
		if forum, err := rt.Channel(ctx, forumID); err == nil && isForum(forum) && forum.GuildID == i.GuildID {
			segs := tagSplit.Split(strings.ToLower(o.String(optTags)), -1)
			cur := strings.TrimSpace(segs[len(segs)-1])
			var done []string
			for _, s := range segs[:len(segs)-1] {
				if s = strings.TrimSpace(s); s != "" {
					done = append(done, s)
				}
			}
		next:
			for _, t := range forum.AvailableTags {
				name := strings.ToLower(t.Name)
				if len(choices) >= 25 || (cur != "" && !strings.Contains(name, cur)) {
					continue
				}
				for _, d := range done {
					if d == name {
						continue next
					}
				}
				v := strings.Join(append(append([]string{}, done...), t.Name), ", ")
				if utf8.RuneCountInString(v) > 100 {
					v = t.Name
				}
				choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: v, Value: v})
			}
		}
	}
	respond(rt, i, discordgo.InteractionApplicationCommandAutocompleteResult, &discordgo.InteractionResponseData{Choices: choices})
}

// ---- 替换、撤销、历史 ----

func (m *Module) cmdReplace(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	if !may(rt, i, kindEdit) {
		return
	}
	rt.Defer(i)
	target, why := fetch(ctx, rt, i, o.String(optTarget), true)
	if why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	if ref, ok := parseMessageRef(o.String(optSource), i.ChannelID); ok && ref.MessageID == target.ID {
		rt.ReplyEphemeral(i, "❌ 目标消息和来源消息是同一条。")
		return
	}
	s, note, why := source(ctx, rt, i, o.String(optSource))
	if why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	propose(ctx, rt, i, &core.Action{Kind: kindEdit, ChannelID: target.ChannelID, Messages: []string{target.ID}},
		payload{Op: opEdit, Act: actReplace, Content: s.Content, HasContent: true, Embeds: s.Embeds, HasEmbeds: true, Note: note})
}

func (m *Module) cmdUndo(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	if !may(rt, i, kindEdit) {
		return
	}
	rt.Defer(i)
	msg, why := fetch(ctx, rt, i, o.String(optMessage), true)
	if why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	last, err := storeOf(rt).latest(ctx, i.GuildID, msg.ID)
	switch {
	case err != nil:
		rt.ReplyEphemeral(i, "❌ 读改动记录失败："+err.Error())
		return
	case last == nil:
		rt.ReplyEphemeral(i, "ℹ️ 这条消息没有由本模块产生的改动记录，无法撤销。")
		return
	case !last.HasBefore:
		rt.ReplyEphemeral(i, "ℹ️ 这条消息是通过本模块发出的，还没有被编辑过，没有可回退的版本。")
		return
	case last.Before.empty() && len(msg.Attachments) == 0:
		rt.ReplyEphemeral(i, "❌ 上一版内容为空，无法回退（会得到一条完全空白的消息）。")
		return
	}
	propose(ctx, rt, i, &core.Action{Kind: kindEdit, ChannelID: msg.ChannelID, Messages: []string{msg.ID}},
		payload{Op: opEdit, Act: actUndo, Content: last.Before.Content, HasContent: true, Embeds: last.Before.Embeds, HasEmbeds: true,
			Note: fmt.Sprintf("回退的是 <@%s> 于 <t:%d:f> 执行的「%s」", last.EditorID, last.CreatedAt.Unix(), actLabel(last.Action))})
}

func (m *Module) cmdHistory(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	if !may(rt, i, kindEdit) {
		return
	}
	rt.Defer(i)
	msg, why := fetch(ctx, rt, i, o.String(optMessage), false)
	if why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	// 只读：按「编辑这条消息」的权限查一遍能力表（范围、暂停开关），不执行任何改动
	probe := &core.Action{ID: core.NewID(), Kind: kindEdit, ChannelID: msg.ChannelID, Messages: []string{msg.ID},
		Extra: payload{Op: opEdit, Act: "history", HasContent: true}.extra()}
	if !rt.CheckOnly(ctx, i, probe) {
		return
	}
	list, err := storeOf(rt).list(ctx, i.GuildID, msg.ID, 10)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 读改动记录失败："+err.Error())
		return
	}
	if len(list) == 0 {
		rt.ReplyEphemeral(i, "ℹ️ 这条消息还没有由本模块产生的操作记录。")
		return
	}
	e := &discordgo.MessageEmbed{
		Title:       "📜 消息改动记录",
		Color:       0x5865F2,
		Description: fmt.Sprintf("目标消息：[点击跳转](%s)　（最近 %d 条，从新到旧）", messageLink(i.GuildID, msg.ChannelID, msg.ID), len(list)),
		Footer:      &discordgo.MessageEmbedFooter{Text: "「/管理 机器人消息 撤销」只会回退最近一次改动"},
		Timestamp:   time.Now().Format(time.RFC3339),
	}
	for _, r := range list {
		before := "（无正文）"
		if r.Before.Content != "" {
			before = strings.ReplaceAll(truncate(r.Before.Content, 200), "```", "ˋˋˋ")
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{
			Name:  fmt.Sprintf("#%d　%s", r.ID, actLabel(r.Action)),
			Value: fmt.Sprintf("操作人：<@%s>　时间：<t:%d:f>\n改动前正文：```\n%s\n```", r.EditorID, r.CreatedAt.Unix(), before),
		})
	}
	editReply(rt, i, "", nil, []*discordgo.MessageEmbed{e})
}
