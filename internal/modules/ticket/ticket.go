// Package ticket 工单：成员在入口面板点按钮 → 选类型 → 填表单 → 二次确认 → bot 建私密频道「工单-编号」，
// 处理组在里面处理，最后把整个频道导出成离线网页发到归档频道，再删掉频道。平台上的举报经「收件频道」转成工单。
//
// 行为参考 OdysseiaTicketBot（Creeper-of-Fire/OdysseiaTicketBot 的 complaint 模块，MIT 许可），代码是重写的；
// 编号和它共用归档频道里的「[投诉计数]已发布N」，两个 bot 可以同时跑、不会撞号。
//
// 权限：
//   - 成员提交工单不看能力表（没验证的人也要能投诉）；哪些人能提交哪种类型看工单配置的 submitter_role_groups。
//   - 管理操作都走统一流程和能力表（ticket_*）：发布入口、配置、召唤身份组、召唤用户、转接走确认卡（rt.Propose）；
//     关闭归档和删频道有自己的公开确认卡（两步确认、5 秒倒计时），点按钮那一刻按能力表再查一次（rt.RunApproved）。
//   - 「管理员」＝能力表里有 ticket_close 的人；处理组＝工单当前类型 target_role_groups 里的身份组，
//     只能在自己的工单里召唤用户、转接（见 perms.go 的权限矩阵）。
//
// 组件的 custom_id 都以 tk: 开头。常驻的（重启后还能点）：入口 tk:entry:<语言>，管理面板 tk:m:<操作>，
// 归档卡 tk:ar:<ok|no>、tk:del:<ask|keep|ok|no>。别的都把状态写在 custom_id 里，也不怕重启；
// 只有填完表单等二次确认的那一步放在内存里（重启就要重填）。
package ticket

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	cmdName = "工单"
	prefix  = "tk:"

	kindPanel      = "ticket_panel"
	kindConfig     = "ticket_config"
	kindSummonRole = "ticket_summon_role"
	kindSummonUser = "ticket_summon_user"
	kindTransfer   = "ticket_transfer"
	kindClose      = "ticket_close"
	kindDelete     = "ticket_delete"

	colorInfo    = 0x5865F2
	colorWarn    = 0xFEE75C
	colorDanger  = 0xED4245
	colorSuccess = 0x57F287

	pageSize   = 25
	maxSummon  = 10
	pendingTTL = 10 * time.Minute
)

// Module 工单模块。
type Module struct {
	core.Base
	file *config.Config // 启动时读的配置文件

	cur     atomic.Pointer[config.Ticket] // 现在生效的工单设置（配置文件里的，或者上传的）
	setupMu sync.Mutex
	ready   bool

	st      ticketStore
	ctr     counter
	pending sync.Map // 填完表单等二次确认的：编号 → *pendingForm
	uploads sync.Map // 等确认的上传配置：操作编号 → *pendingUpload

	archMu    sync.Mutex
	archBusy  map[string]bool // 正在归档的频道
	archCount int
	deleting  sync.Map // 倒计时中的删除：频道 → chan struct{}（关掉＝取消）

	intakeMu sync.Mutex
	http     *http.Client
}

// active 动作的执行函数要用到模块里的状态（配置、表、归档名额）。
var active atomic.Pointer[Module]

func New(cfg *config.Config) *Module {
	m := &Module{file: cfg, archBusy: map[string]bool{}, http: &http.Client{Timeout: 60 * time.Second}}
	m.ctr.settle = 600 * time.Millisecond
	if cfg != nil {
		t := cfg.Ticket
		m.cur.Store(&t)
	} else {
		m.cur.Store(&config.Ticket{})
	}
	active.Store(m)
	return m
}

func (*Module) Name() string { return "ticket" }

// enabled 配置文件里开没开（上传的配置改不了这一项）。
func (m *Module) enabled() bool { return m.file != nil && m.file.Ticket.Enabled }

// cfg 现在生效的工单设置。
func (m *Module) cfg() *config.Ticket { return m.cur.Load() }

// setup 建表、读上传过的配置。每个入口都先调一次（只做一遍）。
func (m *Module) setup(ctx context.Context, rt *core.Runtime) error {
	m.setupMu.Lock()
	defer m.setupMu.Unlock()
	if m.ready {
		return nil
	}
	m.st.db = rt.Store.DB()
	if err := m.st.init(); err != nil {
		return err
	}
	m.loadOverride(ctx, rt)
	m.ready = true
	return nil
}

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	if !m.enabled() {
		return nil
	}
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	return []*discordgo.ApplicationCommand{{
		Name: cmdName, Description: "工单：入口面板、配置、归档、召唤",
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageRoles),
		Options: []*discordgo.ApplicationCommandOption{
			sub("发布入口面板", "在当前频道发布工单入口面板",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "语言", Description: "面板语言，默认中文",
					Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "中文", Value: "zh"}, {Name: "English", Value: "en"}}}),
			sub("重载配置", "重新读服务器上配置文件里的工单设置",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: "丢弃上传版本", Description: "同时丢掉用「上传配置」传的版本，改回配置文件里写的"}),
			sub("下载配置", "下载现在生效的工单配置（YAML）和它的哈希"),
			sub("上传配置", "上传改好的工单配置，马上生效",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionAttachment, Name: "配置文件", Description: "改好的 YAML 文件", Required: true},
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "哈希", Description: "下载时给的 SHA-256，前 12 位就够（防止盖掉别人刚改的版本）", Required: true, MaxLength: 64}),
			sub("查看配置哈希", "查看现在生效的工单配置的 SHA-256"),
			sub("重发管理面板", "在当前工单频道重新发一个管理面板"),
			sub("强制归档", "在当前工单频道直接发起归档"),
			sub("召唤", "按用户 ID 或 @ 把人拉进当前工单频道",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "用户标识", Description: "用户 ID 或 @提及，多个用逗号隔开，一次最多 10 人", Required: true, MaxLength: 400}),
		},
	}}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.ApplicationCommandData().Name != cmdName {
		return false
	}
	if i.Type != discordgo.InteractionApplicationCommand {
		return true
	}
	if !m.usable(ctx, rt, i) {
		return true
	}
	sub, opts := core.Options(i)
	switch sub {
	case "发布入口面板":
		lang := "zh"
		if opts.String("语言") == "en" {
			lang = "en"
		}
		rt.Propose(ctx, i, &core.Action{Kind: kindPanel, Extra: map[string]string{"op": "entry", "lang": lang}})
	case "重发管理面板":
		if m.ticketHere(ctx, rt, i) == nil {
			return true
		}
		rt.Propose(ctx, i, &core.Action{Kind: kindPanel, Extra: map[string]string{"op": "manage"}})
	case "重载配置":
		a := &core.Action{Kind: kindConfig, Extra: map[string]string{"op": "reload"}}
		if opts.Bool("丢弃上传版本") {
			a.Extra["drop"] = "1"
		}
		rt.Propose(ctx, i, a)
	case "下载配置":
		m.onDownload(ctx, rt, i)
	case "查看配置哈希":
		m.onHash(ctx, rt, i)
	case "上传配置":
		m.onUpload(ctx, rt, i, opts.ID("配置文件"), opts.String("哈希"))
	case "强制归档":
		m.startArchiveCard(ctx, rt, i)
	case "召唤":
		m.onSummonCommand(ctx, rt, i, opts.String("用户标识"))
	}
	return true
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	id := ""
	if i.Type == discordgo.InteractionModalSubmit {
		id = i.ModalSubmitData().CustomID
	} else {
		id = i.MessageComponentData().CustomID
	}
	rest, ok := strings.CutPrefix(id, prefix)
	if !ok {
		return false
	}
	if !m.usable(ctx, rt, i) {
		return true
	}
	p := strings.Split(rest, ":")
	arg := func(n int) string {
		if n < len(p) {
			return p[n]
		}
		return ""
	}
	if i.Type == discordgo.InteractionModalSubmit {
		if p[0] == "form" {
			m.onForm(ctx, rt, i, arg(1) == "en", arg(2))
		}
		return true
	}
	switch p[0] {
	case "entry":
		m.onEntry(ctx, rt, i, arg(1) == "en")
	case "ts", "tp":
		m.onTypePage(ctx, rt, i, arg(1) == "en", arg(2), p[0] == "ts")
	case "tok":
		m.onTypeConfirm(ctx, rt, i, arg(1) == "en", arg(2))
	case "tno":
		updateEmbed(rt, i, okEmbed(arg(1) == "en", tr(arg(1) == "en", "type.cancelled")), nil)
	case "sub":
		m.onSubmit(ctx, rt, i, arg(1))
	case "subno":
		m.pending.Delete(arg(1))
		updateEmbed(rt, i, okEmbed(arg(2) == "en", tr(arg(2) == "en", "confirm.cancelled")), nil)
	case "m":
		m.onPanelButton(ctx, rt, i, arg(1))
	case "sr", "srp":
		m.onSummonRolePick(ctx, rt, i, arg(1), p[0] == "sr")
	case "su":
		m.onSummonUserPick(ctx, rt, i)
	case "xf", "xfp":
		m.onTransferPick(ctx, rt, i, arg(1), p[0] == "xf")
	case "ar":
		m.onArchiveButton(ctx, rt, i, arg(1))
	case "del":
		m.onDeleteButton(ctx, rt, i, arg(1))
	}
	return true
}

// usable 模块开着、在主服务器、是服务器里的人。不行的话回一句并返回 false。
func (m *Module) usable(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, tr(false, "not_in_guild"))
		return false
	}
	g := rt.Cfg.PrimaryGuild()
	if !m.enabled() || g == nil || g.ID != i.GuildID {
		rt.ReplyEphemeral(i, tr(false, "not_enabled"))
		return false
	}
	if err := m.setup(ctx, rt); err != nil {
		rt.Log.Error("工单建表失败", "err", err)
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return false
	}
	return true
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if !m.enabled() {
		return
	}
	if err := m.setup(ctx, rt); err != nil {
		rt.Log.Error("工单建表失败，不启用", "err", err)
		return
	}
	g := rt.Cfg.PrimaryGuild()
	if g == nil {
		return
	}
	// 平台收件：只认配置文件里写的收件频道和发送账号
	if f := &m.file.Ticket; f.IntakeOn() {
		core.On(rt, "ticket:收件", func(_ *discordgo.Session, ev *discordgo.MessageCreate) {
			if ev == nil || ev.Message == nil || ev.Author == nil || ev.GuildID != g.ID ||
				ev.ChannelID != f.IntakeChannelID || ev.Author.ID != f.IntakeSenderID {
				return
			}
			msg := ev.Message
			rt.Go("ticket:收件处理", func() { m.handleIntake(ctx, rt, g.ID, msg) })
		})
		rt.Go("ticket:补收", func() { m.catchUpIntake(ctx, rt, g.ID) })
	}
	// 定时清掉没人确认的表单和上传
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			m.pending.Range(func(k, v any) bool {
				if now.Sub(v.(*pendingForm).At) > pendingTTL {
					m.pending.Delete(k)
				}
				return true
			})
			m.uploads.Range(func(k, v any) bool {
				if now.Sub(v.(*pendingUpload).At) > time.Hour {
					m.uploads.Delete(k)
				}
				return true
			})
			if now.Minute() == 0 {
				m.st.pruneMessages(ctx, now.Add(-30*24*time.Hour))
			}
		}
	}
}

// ---- 回应交互的小工具 ----

func okEmbed(en bool, text string) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{Title: tr(en, "success_title"), Description: cut(text, 4000), Color: colorSuccess}
}

func errEmbed(en bool, text string) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{Title: tr(en, "error_title"), Description: cut(text, 4000), Color: colorDanger}
}

func btnRow(bs ...discordgo.Button) discordgo.ActionsRow {
	row := discordgo.ActionsRow{}
	for _, b := range bs {
		row.Components = append(row.Components, b)
	}
	return row
}

func embedsOf(e *discordgo.MessageEmbed) []*discordgo.MessageEmbed {
	if e == nil {
		return []*discordgo.MessageEmbed{}
	}
	return []*discordgo.MessageEmbed{e}
}

// replyEmbed 回一条只有自己看得到的消息。
func replyEmbed(rt *core.Runtime, i *discordgo.InteractionCreate, e *discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Embeds: embedsOf(e), Components: comps, Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: noMentions()},
	}); err != nil {
		rt.Log.Warn("工单：回应交互失败", "err", err)
	}
}

// updateEmbed 把按钮所在的那条消息原地换掉。
func updateEmbed(rt *core.Runtime, i *discordgo.InteractionCreate, e *discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Embeds: embedsOf(e), Components: comps, AllowedMentions: noMentions()},
	}); err != nil {
		rt.Log.Warn("工单：更新消息失败", "err", err)
	}
}

// editOriginal 已经回应过之后，再改那条回应。
func editOriginal(rt *core.Runtime, i *discordgo.InteractionCreate, e *discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	empty := ""
	es := embedsOf(e)
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &empty, Embeds: &es, Components: &comps, AllowedMentions: noMentions()}); err != nil {
		rt.Log.Warn("工单：改回应失败", "err", err)
	}
}

// ticketHere 当前频道的工单。不是工单频道就回一句并返回 nil。
func (m *Module) ticketHere(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) *ticketRow {
	t, err := m.st.get(ctx, i.ChannelID)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return nil
	}
	if t == nil || !t.DeletedAt.IsZero() {
		rt.ReplyEphemeral(i, tr(false, "manage.not_ticket"))
		return nil
	}
	return t
}

// isAdmin 工单管理员：能力表里有「关闭并归档」的人。
func isAdmin(rt *core.Runtime, mem *discordgo.Member) bool {
	return rt.Policy.Can(core.SubjectOf(mem), kindClose)
}

// handlerOf 这个人是不是这个工单当前处理组的。
func (m *Module) handlerOf(t *ticketRow, roles []string) bool {
	cfg := m.cfg()
	tp := cfg.Type(t.TypeID)
	if tp == nil {
		return false
	}
	return isHandler(roles, cfg.RoleIDs(tp.TargetRoleGroups))
}

// typeName 工单类型的显示名（类型被删了显示「未知」）。
func typeName(cfg *config.Ticket, id string, en bool) string {
	if tp := cfg.Type(id); tp != nil {
		return tp.Name(en)
	}
	return cfg.Templates.Emoji() + " " + cfg.Templates.UnknownType(en)
}
