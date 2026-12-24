// Package proposalgate 提案入口通行。
//
// 提案提交面板（StellariaPact 的）挪进一个平时成员看不到的单独频道（配置 proposal_gate.entry_channel）。
// 想发起提案的人：
//  1. 先开「提案沟通」工单找管理组沟通（工单由工单 bot 或本 bot 的工单模块开，本模块不管开工单）；
//  2. 管理在工单频道（频道名「工单-编号」）里用 /提案许可 发放，给当事人发一张许可（一张许可只能进一次）；
//  3. 当事人在本 bot 的「提案入口」面板上点按钮、填工单号，核对通过就单独给他入口频道的查看权限；
//  4. 当事人的新提案出现在预审频道（proposal_gate.watch_channels），bot 收回权限，许可用掉。
//     进了频道一直没发提案的，过 access_ttl 自动收回；发了许可一直没用的，过 permit_ttl 作废。
//
// 不改别的 bot：提交、预审、投票仍是 StellariaPact 管，本模块只管谁能看到提交面板。
// 权限：发放、撤销、发布面板都看能力表里的 proposal_permit；成员填工单号不看能力表（只认发给他本人的许可）。
// 组件 custom_id 以 pg: 开头：入口按钮 pg:enter（常驻），表单 pg:form。
package proposalgate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	cmdName    = "提案许可"
	action     = "proposal_permit"
	idEnter    = "pg:enter"
	idForm     = "pg:form"
	fieldNum   = "ticket_number"
	colorInfo  = 0x5865F2
	colorOK    = 0x57F287
	auditGrant = "提案入口通行：凭工单许可进入提案提交频道"
	auditTake  = "提案入口通行：收回"
)

type Module struct {
	core.Base
	on bool // 配置文件里 proposal_gate.enabled
	st permitStore
	mu sync.Mutex // 发放、进入、收回串行做，避免连点两次给两次权限、或者收回和进入撞在一起
}

func New(cfg *config.Config) *Module {
	return &Module{on: cfg != nil && cfg.ProposalGate.Enabled}
}

func (*Module) Name() string { return "proposalgate" }

func gate(rt *core.Runtime) *config.ProposalGate { return &rt.Cfg.ProposalGate }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	if !m.on {
		return nil
	}
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	return []*discordgo.ApplicationCommand{{
		Name: cmdName, Description: "提案入口通行：在「提案沟通」工单里给当事人发许可",
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageRoles),
		Options: []*discordgo.ApplicationCommandOption{
			sub("发放", "在当前工单频道给当事人发一张提案许可（只能进一次提案入口）",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: "当事人", Description: "要发许可的人（工单 bot 开的工单必填）"}),
			sub("撤销", "撤销当前工单发出去、还没用掉的提案许可（已进入口的同时收回权限）"),
			sub("查看", "查看还没用掉的提案许可",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: "成员", Description: "不填＝全部"}),
			sub("发布入口面板", "在当前频道发布提案入口面板（成员在这里填工单号）"),
		},
	}}
}

// ready 模块开着、在主服务器里用。
func (m *Module) ready(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	g := rt.Cfg.PrimaryGuild()
	if !gate(rt).Enabled || g == nil || i.GuildID != g.ID || i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "提案入口通行没有启用。")
		return false
	}
	m.st.db = rt.Store.DB()
	if err := m.st.init(); err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return false
	}
	return true
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.ApplicationCommandData().Name != cmdName {
		return false
	}
	if i.Type != discordgo.InteractionApplicationCommand || !m.ready(ctx, rt, i) {
		return true
	}
	rt.Defer(i)
	if !rt.Policy.Can(core.SubjectOf(i.Member), action) {
		rt.ReplyEphemeral(i, "❌ 你没有发放提案许可的权限（能力表 proposal_permit）。")
		return true
	}
	sub, opts := core.Options(i)
	switch sub {
	case "发放":
		m.onGrant(ctx, rt, i, opts.ID("当事人"))
	case "撤销":
		m.onRevoke(ctx, rt, i)
	case "查看":
		m.onList(ctx, rt, i, opts.ID("成员"))
	case "发布入口面板":
		m.onPanel(ctx, rt, i)
	}
	return true
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	var id string
	if i.Type == discordgo.InteractionModalSubmit {
		id = i.ModalSubmitData().CustomID
	} else {
		id = i.MessageComponentData().CustomID
	}
	if !strings.HasPrefix(id, "pg:") {
		return false
	}
	if !m.ready(ctx, rt, i) {
		return true
	}
	switch {
	case id == idEnter && i.Type == discordgo.InteractionMessageComponent:
		m.openForm(rt, i)
	case id == idForm && i.Type == discordgo.InteractionModalSubmit:
		m.onForm(ctx, rt, i)
	}
	return true
}

// ---- 管理：发放、撤销、查看、发面板 ----

func (m *Module) onGrant(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, who string) {
	ch, err := rt.Channel(ctx, i.ChannelID)
	if err != nil || ch == nil {
		rt.ReplyEphemeral(i, "出错了：读不到当前频道")
		return
	}
	num, ok := ticketNumberOfChannel(ch.Name)
	if !ok {
		rt.ReplyEphemeral(i, "❌ 这里不是工单频道（频道名应该是「工单-编号」）。请在当事人的「提案沟通」工单里用。")
		return
	}
	if cats := gate(rt).TicketCategories; len(cats) > 0 && !slices.Contains(cats, ch.ParentID) {
		rt.ReplyEphemeral(i, "❌ 这个频道不在工单类别下，不能发提案许可。")
		return
	}
	if who == "" {
		// 本 bot 工单模块开的工单知道开单人；工单 bot 开的不知道，要管理自己选
		if t, err := m.st.ticket(ctx, i.ChannelID); err == nil && t != nil && t.Number == num {
			who = t.ComplainantID
		}
	}
	if who == "" {
		rt.ReplyEphemeral(i, "❌ 请在「当事人」里选上要发许可的人。")
		return
	}
	t := &ticketInfo{Number: num}
	m.mu.Lock()
	defer m.mu.Unlock()
	open, err := m.st.openOf(ctx, who)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	if len(open) > 0 {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ <@%s> 手上已经有一张还没用掉的许可（工单 %d）。要换就先在那个工单里撤销。", who, open[0].TicketNumber))
		return
	}
	now := time.Now()
	p := &permit{GuildID: i.GuildID, TicketChannelID: i.ChannelID, TicketNumber: t.Number, UserID: who,
		GrantedBy: i.Member.User.ID, Status: stIssued, CreatedAt: now}
	if err := m.st.insert(ctx, p); err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	g := gate(rt)
	exp := now.Add(g.PermitTTLOrDefault())
	text := fmt.Sprintf("✅ <@%s> 给 <@%s> 发了提案许可（工单 **%d**）。\n"+
		"请到提案入口面板点「我已拿到许可」，填工单号 **%d**，就能进入 <#%s> 提交提案。\n"+
		"许可只能用一次：新提案出现在预审区后权限自动收回。<t:%d:f> 前没用就作废；进入后 %s 内没发提案也会自动收回。",
		i.Member.User.ID, who, t.Number, t.Number, g.EntryChannel, exp.Unix(), humanDur(g.AccessTTLOrDefault()))
	if _, err := rt.S.ChannelMessageSendComplex(i.ChannelID, &discordgo.MessageSend{
		Embeds:          []*discordgo.MessageEmbed{{Title: "提案许可", Description: text, Color: colorOK}},
		AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{who}},
	}); err != nil {
		rt.Log.Warn("提案许可：工单里发通知失败", "channel", i.ChannelID, "err", core.ExplainError(err))
	}
	rt.Log.Info("提案许可：发放", "ticket", t.Number, "user", who, "by", i.Member.User.ID)
	rt.ReplyEphemeral(i, "✅ 已发放。")
}

func (m *Module) onRevoke(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	m.mu.Lock()
	defer m.mu.Unlock()
	open, err := m.st.openOfTicket(ctx, i.ChannelID)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	if len(open) == 0 {
		rt.ReplyEphemeral(i, "这个频道没有还没用掉的提案许可。")
		return
	}
	var done []string
	for _, p := range open {
		if err := m.closePermit(ctx, rt, p, stRevoked, i.Member.User.ID, ""); err != nil {
			rt.ReplyEphemeral(i, "❌ 撤销失败："+core.ExplainError(err))
			return
		}
		done = append(done, fmt.Sprintf("<@%s>（工单 %d）", p.UserID, p.TicketNumber))
	}
	_, _ = rt.S.ChannelMessageSendComplex(i.ChannelID, &discordgo.MessageSend{
		Content:         fmt.Sprintf("<@%s> 撤销了提案许可：%s。", i.Member.User.ID, strings.Join(done, "、")),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	rt.ReplyEphemeral(i, "✅ 已撤销。")
}

func (m *Module) onList(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, who string) {
	var list []*permit
	var err error
	if who != "" {
		list, err = m.st.openOf(ctx, who)
	} else {
		list, err = m.st.allOpen(ctx)
	}
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	if len(list) == 0 {
		rt.ReplyEphemeral(i, "没有还没用掉的提案许可。")
		return
	}
	var b strings.Builder
	for _, p := range list {
		state := "已发，未进入"
		if p.Status == stEntered {
			state = fmt.Sprintf("<t:%d:R> 已进入口", p.EnteredAt.Unix())
		}
		line := fmt.Sprintf("- <@%s> 工单 %d（<#%s>）：%s，<@%s> 发于 <t:%d:f>\n", p.UserID, p.TicketNumber, p.TicketChannelID, state, p.GrantedBy, p.CreatedAt.Unix())
		if b.Len()+len(line) > 1800 {
			b.WriteString("……（太多了，只列前面这些）\n")
			break
		}
		b.WriteString(line)
	}
	rt.ReplyEphemeral(i, b.String())
}

func panelMessage(g *config.ProposalGate) *discordgo.MessageSend {
	desc := "发起提案前，请先开 **「提案沟通」工单** 找管理组沟通你的提案。\n" +
		"管理组确认后会在工单里给你发一张 **提案许可**。\n\n" +
		"拿到许可后点下面的按钮，填你的工单号，就能进入提案提交频道 <#" + g.EntryChannel + ">。\n" +
		"- 一张许可只能进一次：你的新提案出现在预审区后，进入权限会自动收回。\n" +
		"- 进入后 " + humanDur(g.AccessTTLOrDefault()) + " 内没有提交，权限也会自动收回，需要再找管理组。\n" +
		"- 没有提前开工单沟通、取得许可就发起的提案会被直接否决。"
	return &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{Title: "📜 提案入口", Description: desc, Color: colorInfo}},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{CustomID: idEnter, Label: "我已拿到许可，填工单号", Style: discordgo.PrimaryButton, Emoji: &discordgo.ComponentEmoji{Name: "🎫"}},
		}}},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
}

func (m *Module) onPanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.ChannelID == gate(rt).EntryChannel {
		rt.ReplyEphemeral(i, "❌ 入口面板要发在成员都能看到的频道，不能发在提案提交频道里。")
		return
	}
	if _, err := rt.S.ChannelMessageSendComplex(i.ChannelID, panelMessage(gate(rt))); err != nil {
		rt.ReplyEphemeral(i, "❌ 发布失败："+core.ExplainError(err))
		return
	}
	rt.ReplyEphemeral(i, "✅ 已发布提案入口面板。")
}

// ---- 成员：填工单号进入 ----

func (m *Module) openForm(rt *core.Runtime, i *discordgo.InteractionCreate) {
	err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: idForm,
			Title:    "进入提案提交频道",
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
				CustomID: fieldNum, Label: "拿到许可的工单号", Placeholder: "例如 123 或 工单-123",
				Style: discordgo.TextInputShort, Required: true, MaxLength: 30,
			}}}},
		}})
	if err != nil {
		rt.Log.Warn("提案入口：弹表单失败", "err", err)
	}
}

func formValue(data discordgo.ModalSubmitInteractionData, key string) string {
	for _, row := range data.Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if ti, ok := c.(*discordgo.TextInput); ok && ti.CustomID == key {
				return ti.Value
			}
		}
	}
	return ""
}

func (m *Module) onForm(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	rt.DeferEphemeral(i) // 表单是从公开面板弹的，不能用 Defer（会把面板原地改掉）
	n, ok := parseTicketNumber(formValue(i.ModalSubmitData(), fieldNum))
	if !ok {
		rt.ReplyEphemeral(i, "❌ 没看懂这个工单号，请只填数字，例如 123。")
		return
	}
	uid := i.Member.User.ID
	g := gate(rt)
	m.mu.Lock()
	defer m.mu.Unlock()
	open, err := m.st.openOf(ctx, uid)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	var p *permit
	for _, x := range open {
		if x.TicketNumber == n {
			p = x
		}
	}
	if p == nil {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 没找到发给你的、工单 %d 的提案许可。\n可能是工单号填错了、许可已经用过或过期了，或者管理组还没在工单里发许可。请先开「提案沟通」工单找管理组。", n))
		return
	}
	ch, err := rt.S.Channel(g.EntryChannel, discordgo.WithContext(ctx))
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 找不到提案提交频道："+core.ExplainError(err))
		return
	}
	if p.Status == stIssued {
		allow, deny, had := findOverwrite(ch, uid)
		na, nd := withGate(allow, deny)
		if err := rt.S.ChannelPermissionSet(ch.ID, uid, discordgo.PermissionOverwriteTypeMember, na, nd,
			discordgo.WithContext(ctx), core.AuditReason(fmt.Sprintf("%s（工单 %d）", auditGrant, n))); err != nil {
			rt.ReplyEphemeral(i, "❌ 开权限失败（bot 可能缺这个频道的「管理权限」）："+core.ExplainError(err))
			return
		}
		if err := m.st.markEntered(ctx, p.ID, time.Now(), had, allow, deny); err != nil {
			rt.Log.Error("提案入口：记录进入失败（权限已开）", "permit", p.ID, "err", err)
		}
		m.note(rt, p, fmt.Sprintf("🎫 <@%s> 凭本工单的许可进入了提案提交频道 <#%s>。", uid, ch.ID))
		rt.Log.Info("提案入口：进入", "ticket", n, "user", uid)
	} else {
		// 已经进过、还在有效期内：再点一次只是重新补上权限（比如被别的操作覆盖掉了）
		allow, deny, _ := findOverwrite(ch, uid)
		na, nd := withGate(allow, deny)
		if na != allow || nd != deny {
			_ = rt.S.ChannelPermissionSet(ch.ID, uid, discordgo.PermissionOverwriteTypeMember, na, nd,
				discordgo.WithContext(ctx), core.AuditReason(fmt.Sprintf("%s（工单 %d，补权限）", auditGrant, n)))
		}
	}
	rt.ReplyEphemeral(i, fmt.Sprintf("✅ 许可有效。现在可以进入 <#%s> 提交提案了。\n提交后进入权限会自动收回；%s 内没有提交也会自动收回。", ch.ID, humanDur(g.AccessTTLOrDefault())))
}

// ---- 收回 ----

// closePermit 关掉一张许可；已进入口的先把频道权限还原。调用方持有 m.mu。
func (m *Module) closePermit(ctx context.Context, rt *core.Runtime, p *permit, status, by, ref string) error {
	if p.Status == stEntered {
		if err := m.restore(ctx, rt, p); err != nil {
			return err
		}
	}
	err := m.st.close(ctx, p.ID, status, by, ref, time.Now())
	if err == errChanged {
		return nil
	}
	return err
}

func (m *Module) restore(ctx context.Context, rt *core.Runtime, p *permit) error {
	entry := gate(rt).EntryChannel
	why := core.AuditReason(fmt.Sprintf("%s（工单 %d）", auditTake, p.TicketNumber))
	var err error
	if p.HadPrev {
		err = rt.S.ChannelPermissionSet(entry, p.UserID, discordgo.PermissionOverwriteTypeMember, p.PrevAllow, p.PrevDeny, discordgo.WithContext(ctx), why)
	} else {
		err = rt.S.ChannelPermissionDelete(entry, p.UserID, discordgo.WithContext(ctx), why)
	}
	if core.IsNotFound(err) {
		return nil
	}
	return err
}

// note 在发许可的工单频道里留一句（工单已归档删掉的就算了）。
func (m *Module) note(rt *core.Runtime, p *permit, text string) {
	if _, err := rt.S.ChannelMessageSendComplex(p.TicketChannelID, &discordgo.MessageSend{
		Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}); err != nil && !core.IsNotFound(err) {
		rt.Log.Warn("提案许可：工单里留言失败", "channel", p.TicketChannelID, "err", core.ExplainError(err))
	}
}

// onWatched 预审频道里出现了新消息 / 新帖：是正拿着入口权限的人的提案，就收回权限、许可用掉。
func (m *Module) onWatched(ctx context.Context, rt *core.Runtime, msg *discordgo.Message, threadOwner, link string) {
	cands := candidates(msg, threadOwner)
	if len(cands) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for uid := range cands {
		open, err := m.st.openOf(ctx, uid)
		if err != nil {
			rt.Log.Warn("提案入口：查许可失败", "err", err)
			return
		}
		for _, p := range open {
			if p.Status != stEntered {
				continue
			}
			if err := m.closePermit(ctx, rt, p, stUsed, "", link); err != nil {
				rt.Log.Error("提案入口：收回权限失败", "user", uid, "err", core.ExplainError(err))
				continue
			}
			m.note(rt, p, fmt.Sprintf("📨 <@%s> 的新提案已出现在预审区：%s\n提案提交频道的权限已收回，这张许可已用掉。", uid, link))
			rt.Log.Info("提案入口：提案已出现，收回", "user", uid, "ticket", p.TicketNumber, "ref", link)
		}
	}
}

// sweep 过期的许可：进了频道 access_ttl 没发提案的收回权限；发了 permit_ttl 没用的作废。
func (m *Module) sweep(ctx context.Context, rt *core.Runtime, now time.Time) {
	g := gate(rt)
	m.mu.Lock()
	defer m.mu.Unlock()
	open, err := m.st.allOpen(ctx)
	if err != nil {
		rt.Log.Warn("提案入口：查过期许可失败", "err", err)
		return
	}
	for _, p := range open {
		var why string
		switch {
		case p.Status == stEntered && now.Sub(p.EnteredAt) > g.AccessTTLOrDefault():
			why = fmt.Sprintf("⌛ <@%s> 进入提案提交频道已超过 %s 没有提交提案，权限已自动收回，这张许可作废。需要的话请重新发放。", p.UserID, humanDur(g.AccessTTLOrDefault()))
		case p.Status == stIssued && now.Sub(p.CreatedAt) > g.PermitTTLOrDefault():
			why = fmt.Sprintf("⌛ 发给 <@%s> 的提案许可 %s 内没有使用，已作废。需要的话请重新发放。", p.UserID, humanDur(g.PermitTTLOrDefault()))
		default:
			continue
		}
		if err := m.closePermit(ctx, rt, p, stExpired, "", ""); err != nil {
			rt.Log.Error("提案入口：过期收回失败", "user", p.UserID, "err", core.ExplainError(err))
			continue
		}
		m.note(rt, p, why)
	}
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	g := gate(rt)
	if !g.Enabled {
		return
	}
	m.st.db = rt.Store.DB()
	if err := m.st.init(); err != nil {
		rt.Log.Error("提案入口：建表失败，不启用", "err", err)
		return
	}
	guild := rt.Cfg.PrimaryGuild()
	if guild == nil {
		return
	}
	offMsg := core.On(rt, "proposalgate:预审消息", func(_ *discordgo.Session, ev *discordgo.MessageCreate) {
		if ev == nil || ev.Message == nil || ev.GuildID != guild.ID {
			return
		}
		msg := ev.Message
		rt.Go("proposalgate:看预审", func() {
			if on, err := m.st.anyEntered(ctx); err != nil || !on {
				return
			}
			parent, owner := "", ""
			if !inWatch(g.WatchChannels, msg.ChannelID, "") {
				ch, err := rt.Channel(ctx, msg.ChannelID)
				if err != nil || ch == nil {
					return
				}
				parent, owner = ch.ParentID, ch.OwnerID
				if !ch.IsThread() || !inWatch(g.WatchChannels, msg.ChannelID, parent) {
					return
				}
			}
			link := fmt.Sprintf("https://discord.com/channels/%s/%s/%s", guild.ID, msg.ChannelID, msg.ID)
			m.onWatched(ctx, rt, msg, owner, link)
		})
	})
	offThread := core.On(rt, "proposalgate:预审新帖", func(_ *discordgo.Session, ev *discordgo.ThreadCreate) {
		if ev == nil || ev.Channel == nil || ev.GuildID != guild.ID || !ev.NewlyCreated || !inWatch(g.WatchChannels, "", ev.ParentID) {
			return
		}
		th := ev.Channel
		rt.Go("proposalgate:看预审新帖", func() {
			if on, err := m.st.anyEntered(ctx); err != nil || !on {
				return
			}
			link := fmt.Sprintf("https://discord.com/channels/%s/%s", guild.ID, th.ID)
			m.onWatched(ctx, rt, nil, th.OwnerID, link)
		})
	})
	t := time.NewTicker(time.Minute)
	defer func() {
		t.Stop()
		offMsg()
		offThread()
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			m.sweep(ctx, rt, now)
		}
	}
}

func humanDur(d time.Duration) string {
	switch {
	case d >= 24*time.Hour && d%(24*time.Hour) == 0:
		return fmt.Sprintf("%d 天", int(d/(24*time.Hour)))
	case d >= time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	}
}
