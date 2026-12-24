package ticket

// 建工单：入口面板和平台举报共用这一条路。
//
//	自检权限（归档频道、工单分类）→ 占号 → 建私密频道 → 存元数据 → 发头部消息 → 发管理面板 → 通知
//
// 中间哪一步失败都往回退：删掉建出来的频道和元数据，把占的号还回去。

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// openReq 要开的一个工单。
type openReq struct {
	GuildID   string
	UserID    string // 投诉人
	Type      *config.TicketType
	Form      map[string]string
	En        bool
	Source    string
	ReportID  string // 平台举报的编号
	HandleURL string // 「在平台上处理」按钮的网址（可以没有）
}

// openError 建单失败，Msg 是可以直接给人看的话；Code 给平台收件协议用。
type openError struct {
	Code string
	Msg  string
}

func (e *openError) Error() string { return e.Msg }

const permSendInThreads int64 = discordgo.PermissionSendMessagesInThreads

// discordAPI 取号用的 Discord 操作。
type discordAPI struct{ rt *core.Runtime }

func (d discordAPI) Recent(ctx context.Context, channelID string, limit int) ([]*discordgo.Message, error) {
	return d.rt.S.ChannelMessages(channelID, limit, "", "", "", discordgo.WithContext(ctx))
}

func (d discordAPI) Send(ctx context.Context, channelID, content string) (*discordgo.Message, error) {
	return d.rt.S.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{Content: content, AllowedMentions: noMentions()}, discordgo.WithContext(ctx))
}

func (d discordAPI) Delete(ctx context.Context, channelID, messageID string) error {
	return d.rt.S.ChannelMessageDelete(channelID, messageID, discordgo.WithContext(ctx))
}

// botPermsIn bot 自己在这个频道实际有哪些权限（实时查频道和 bot 的身份组，不用缓存的成员）。
// 帖子、子区按它上级频道的权限覆盖算。
func (m *Module) botPermsIn(ctx context.Context, rt *core.Runtime, guildID, channelID string) (int64, *discordgo.Channel, error) {
	ch, err := rt.S.Channel(channelID, discordgo.WithContext(ctx))
	if err != nil {
		return 0, nil, err
	}
	if ch.GuildID != guildID {
		return 0, nil, errors.New("这个频道不在本服务器")
	}
	ows := ch.PermissionOverwrites
	if ch.IsThread() {
		parent, err := rt.S.Channel(ch.ParentID, discordgo.WithContext(ctx))
		if err != nil {
			return 0, nil, err
		}
		ows = parent.PermissionOverwrites
	}
	g, err := rt.S.State.Guild(guildID)
	if err != nil || g == nil || len(g.Roles) == 0 {
		if g, err = rt.S.Guild(guildID, discordgo.WithContext(ctx)); err != nil {
			return 0, nil, err
		}
	}
	botID := rt.S.State.User.ID
	me, err := rt.Member(ctx, guildID, botID)
	if err != nil {
		return 0, nil, err
	}
	if me == nil {
		return 0, nil, errors.New("查不到 bot 自己的成员信息")
	}
	perms := effectivePerms(guildID, g.OwnerID, botID, g.Roles, me.Roles, ows)
	if ch.IsThread() {
		// 帖子里发消息看的是「在子区发消息」
		if perms&permSendInThreads != 0 {
			perms |= discordgo.PermissionSendMessages
		} else {
			perms &^= discordgo.PermissionSendMessages
		}
	}
	return perms, ch, nil
}

// checkPerms 自检：bot 在 channelID 缺了 need 里的哪几项。全都有返回 nil。查不出来（接口报错）也返回 nil，
// 让后面真正的请求去报错。
func (m *Module) checkPerms(ctx context.Context, rt *core.Runtime, guildID, channelID string, need int64) []string {
	have, _, err := m.botPermsIn(ctx, rt, guildID, channelID)
	if err != nil {
		var re *discordgo.RESTError
		if errors.As(err, &re) && re.Message != nil && (re.Message.Code == 50001 || re.Message.Code == 10003) {
			return []string{"查看频道"} // 看都看不到
		}
		rt.Log.Warn("工单：查 bot 权限失败，跳过自检", "channel", channelID, "err", err)
		return nil
	}
	return missingNames(have, need)
}

// validHandleURL 平台给的处理页网址：只收 https、有主机名、不带账号密码、不太长的。
func validHandleURL(s string) bool {
	if s == "" || len(s) > 512 {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// open 开一个工单。失败返回 *openError（话可以直接给人看）。
func (m *Module) open(ctx context.Context, rt *core.Runtime, cfg *config.Ticket, req openReq) (*ticketRow, error) {
	en := req.En
	fail := func(code, msg string) (*ticketRow, error) { return nil, &openError{Code: code, Msg: msg} }
	if rt.Paused(ctx) && !rt.Cfg.IsSuper(req.UserID) {
		return fail("internal", tr(en, "paused"))
	}
	if cfg.ArchiveChannelID == "" {
		return fail("internal", tr(en, "create.no_archive"))
	}
	categoryID := cfg.CategoryFor(req.Type)
	if categoryID == "" {
		return fail("internal", tr(en, "create.no_category"))
	}
	// ---- 自检：缺权限就说清楚缺哪项，不让成员点了没反应 ----
	if miss := m.checkPerms(ctx, rt, req.GuildID, cfg.ArchiveChannelID, counterPerms); len(miss) > 0 {
		return fail("internal", tr(en, "create.archive_perms", "channel", cfg.ArchiveChannelID, "permissions", strings.Join(miss, "、")))
	}
	botHas, cat, err := m.botPermsIn(ctx, rt, req.GuildID, categoryID)
	if err != nil || cat == nil || cat.Type != discordgo.ChannelTypeGuildCategory {
		return fail("internal", tr(en, "create.no_category"))
	}
	if miss := missingNames(botHas, criticalPerms); len(miss) > 0 {
		return fail("internal", tr(en, "create.category_perms", "channel", categoryID, "permissions", strings.Join(miss, "、")))
	}

	// ---- 占号 ----
	api := discordAPI{rt}
	res, err := m.ctr.reserve(ctx, api, cfg.ArchiveChannelID)
	if errors.Is(err, errNoCounter) {
		return fail("internal", fmt.Sprintf("在归档频道 <#%s> 最近 %d 条消息里没有找到计数消息。\n请管理员在归档频道里手动发一条 `%s` 初始化编号。"+
			"如果里面明明有计数消息，说明 bot 读不到别人发的消息内容，请在 Discord 开发者后台给 bot 打开 Message Content Intent。",
			cfg.ArchiveChannelID, counterScan, counterText(0)))
	}
	if err != nil {
		return fail("internal", tr(en, "create.failed", "error", core.ExplainError(err)))
	}
	number := res.Number
	name := ticketName(number)
	undo := func(ch *discordgo.Channel, why error) (*ticketRow, error) {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if ch != nil {
			_ = m.st.remove(bg, ch.ID)
			if _, err := rt.S.ChannelDelete(ch.ID, discordgo.WithContext(bg), core.AuditReason("工单创建失败，回滚")); err != nil {
				rt.Log.Warn("工单：回滚时删频道失败", "channel", ch.ID, "err", err)
			}
		}
		if err := m.ctr.release(bg, api, res); err != nil {
			rt.Log.Warn("工单：回滚编号失败（这个号会被跳过）", "number", number, "err", err)
		}
		return fail("internal", tr(en, "create.failed", "error", core.ExplainError(why)))
	}

	// ---- 建频道 ----
	botID := rt.S.State.User.ID
	targets, pins := cfg.RoleIDs(req.Type.TargetRoleGroups), cfg.RoleIDs(req.Type.PinRoleGroups)
	ch, err := rt.S.GuildChannelCreateComplex(req.GuildID, discordgo.GuildChannelCreateData{
		Name: name, Type: discordgo.ChannelTypeGuildText, ParentID: categoryID,
		PermissionOverwrites: ticketOverwrites(req.GuildID, botID, req.UserID, targets, pins, botHas),
	}, discordgo.WithContext(ctx), core.AuditReason("创建工单频道 "+name))
	if err != nil {
		return undo(nil, err)
	}
	// 建好以后再收紧：不让有服务器级「管理权限」的普通成员改这个频道的权限覆盖。bot 没有「管理权限」就跳过。
	if botHas&discordgo.PermissionManageRoles != 0 {
		reason := core.AuditReason("工单频道权限收紧 " + name)
		err := rt.S.ChannelPermissionSet(ch.ID, botID, discordgo.PermissionOverwriteTypeMember,
			botPerms&botHas|discordgo.PermissionManageRoles, 0, discordgo.WithContext(ctx), reason)
		if err == nil {
			err = rt.S.ChannelPermissionSet(ch.ID, req.GuildID, discordgo.PermissionOverwriteTypeRole, 0,
				everyoneDeny|discordgo.PermissionManageRoles|discordgo.PermissionManageChannels, discordgo.WithContext(ctx), reason)
		}
		if err != nil {
			rt.Log.Warn("工单：频道权限收紧失败，保持默认", "channel", ch.ID, "err", err)
		}
	}

	t := &ticketRow{ChannelID: ch.ID, GuildID: req.GuildID, Number: number, ComplainantID: req.UserID, TypeID: req.Type.ID,
		Form: req.Form, Locale: localeOf(en), Source: req.Source, ReportID: req.ReportID, CreatedAt: time.Now()}
	if err := m.st.insert(ctx, t); err != nil {
		return undo(ch, err)
	}

	// ---- 头部消息（太长就分几条）；平台举报的最后一条下面带「在平台上处理」按钮 ----
	text, mentions := renderHeader(headerInput{Cfg: cfg, Type: req.Type, Complainant: req.UserID, Form: req.Form, Number: number, Unix: t.CreatedAt.Unix(), En: en})
	parts := splitMessage(text, msgLimit)
	for n, part := range parts {
		send := &discordgo.MessageSend{Content: part, AllowedMentions: mentions}
		if n == len(parts)-1 && validHandleURL(req.HandleURL) {
			send.Components = []discordgo.MessageComponent{btnRow(discordgo.Button{Label: tr(en, "platform.button"), Style: discordgo.LinkButton, URL: req.HandleURL})}
		}
		if _, err := rt.S.ChannelMessageSendComplex(ch.ID, send, discordgo.WithContext(ctx)); err != nil {
			return undo(ch, err)
		}
	}
	if _, err := rt.S.ChannelMessageSendComplex(ch.ID, managePanel(en), discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("工单：发管理面板失败（可以用 /工单 重发管理面板 补）", "channel", ch.ID, "err", err)
	}

	// 记操作日志（只进数据库，不发日志频道：弹劾这类工单不能让全体管理看到是谁提的）
	_ = rt.Store.Log(ctx, core.NewID(), req.UserID, "ticket_open", map[string]any{
		"channel": ch.ID, "number": number, "type": req.Type.ID, "source": req.Source, "report": req.ReportID})

	rt.Go("ticket:建单通知", func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		m.notifyCreated(bg, rt, cfg, req.Type, t, true)
	})
	return t, nil
}

func notifyEmbed(tp *config.TicketType, t *ticketRow, complainant string, en bool) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{Title: tr(en, "notify.title"), Color: colorInfo, Fields: []*discordgo.MessageEmbedField{
		{Name: tr(en, "notify.type"), Value: cut(tp.Name(en), 1000), Inline: true},
		{Name: tr(en, "notify.number"), Value: strconv.Itoa(t.Number), Inline: true},
		{Name: tr(en, "notify.complainant"), Value: cut(complainant, 1000), Inline: true},
		{Name: tr(en, "notify.channel"), Value: "<#" + t.ChannelID + ">", Inline: false},
	}}
}

// notifyCreated 建单（或转接到新类型）后的通知：类型配的通知频道；office=true 时还有办公厅通知和同名子区。
// 通知发不出去只记日志，不影响工单。
func (m *Module) notifyCreated(ctx context.Context, rt *core.Runtime, cfg *config.Ticket, tp *config.TicketType, t *ticketRow, office bool) {
	en := t.en()
	who := "<@" + t.ComplainantID + ">"
	if mem, _ := rt.Member(ctx, t.GuildID, t.ComplainantID); mem != nil {
		who = displayName(mem.User, mem) + "（" + who + "）"
	}
	if tp.NotifyChannelID != "" && strings.TrimSpace(tp.NotifyMessage) != "" {
		text, mentions := renderNotify(cfg, tp, t.Number, t.ComplainantID, t.ChannelID, en)
		if _, err := rt.S.ChannelMessageSendComplex(tp.NotifyChannelID, &discordgo.MessageSend{Content: cut(text, 1900),
			Embeds: []*discordgo.MessageEmbed{notifyEmbed(tp, t, who, en)}, AllowedMentions: mentions}, discordgo.WithContext(ctx)); err != nil {
			rt.Log.Warn("工单：通知发送失败", "number", t.Number, "channel", tp.NotifyChannelID, "err", err)
		}
	}
	if !office || !cfg.OfficeOn(tp) {
		return
	}
	// 办公厅通知用中文（给管理看的），不 @ 任何人；在这条消息下开同名子区
	msg, err := rt.S.ChannelMessageSendComplex(cfg.Office.ChannelID, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{notifyEmbed(tp, t, who, false)}, AllowedMentions: noMentions()}, discordgo.WithContext(ctx))
	if err != nil {
		rt.Log.Warn("工单：办公厅通知发送失败", "number", t.Number, "err", err)
		return
	}
	if _, err := rt.S.MessageThreadStartComplex(cfg.Office.ChannelID, msg.ID, &discordgo.ThreadStart{
		Name: ticketName(t.Number), AutoArchiveDuration: 10080}, discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("工单：办公厅子区创建失败", "number", t.Number, "err", err)
	}
}
