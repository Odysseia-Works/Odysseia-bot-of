// Package wishboard 许愿区。
//
// 全体成员在入口面板点「许愿」填表，bot 在许愿论坛（配置 wish_board.forum）里替他发帖：一愿一帖，不预审、不投票。
//   - 待认领：帖子里只有 bot 和管理能发言，首楼有「认领」「修改」「管理」。第一次有人认领前许愿人可以改需求；没人在做时可以撤下。
//   - 执行中：有人认领就开放讨论，认领的人是这单的「冒险者」，可以有好几个。冒险者说明情况后可以退出，
//     没人继续做时退回待认领、重新关上讨论，已有的讨论保留。
//   - 已完成：许愿人点「结愿」，记下完成委托的冒险者，锁帖归档，释放名额。
//
// 「大型工程」只能由能力表里有 wish_claim_large 的人认领；其他愿望谁都能认领（许愿人自己除外）。
// 「管理」按钮按点的人给不同选项：许愿人撤下，冒险者退出，有 wish_manage 的人可以撤下、代为结愿、移出冒险者。
//
// 「只有 bot 和管理能发言」靠删消息，不锁帖：锁了的帖子普通成员连按钮都点不了。入口帖、待认领的帖子里，
// 除了 bot 和有 wish_manage 的人，其他人发的消息 bot 直接删掉（quiet 记着是哪些帖子）。已结束的帖子没有按钮，照旧锁帖归档。
//
// 先改库再改帖子：帖子没更新成功的（wishes.dirty）后台每 5 分钟重试。
// 组件 custom_id 以 wb: 开头；帖子里的按钮和表单都按所在帖子找愿望，不带 ID。
package wishboard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	cmdName     = "许愿区"
	actManage   = "wish_manage"
	actLarge    = "wish_claim_large"
	idNew       = "wb:new"
	idMine      = "wb:mine"
	idClaim     = "wb:claim"
	idEdit      = "wb:edit"
	idManage    = "wb:manage"
	idFinish    = "wb:finish"
	idWithdraw  = "wb:withdraw"
	idQuit      = "wb:quit"
	idRemove    = "wb:remove" // 选要移出的冒险者；表单是 wb:remove:<用户 ID>
	fKind       = "kind"
	fTitle      = "title"
	fWant       = "want"
	fOffer      = "offer"
	fNeed       = "need"
	fNote       = "note"
	auditReason = "许愿区"
	retryEvery  = 5 * time.Minute
)

type Module struct {
	core.Base
	on    bool // 配置文件里 wish_board.enabled
	st    wishStore
	locks sync.Map       // 帖子 ID、许愿人 ID → *sync.Mutex：同一个愿望（同一个人许愿）的操作排队做
	news  *core.Throttle // 每人许愿
	takes *core.Throttle // 每人认领（会 @ 许愿人）
	names *core.Throttle // 每个帖子改标题（Discord 限 10 分钟 2 次）
	quiet sync.Map       // 只许 bot 和管理发言的帖子 ID：入口帖、待认领的愿望
}

func New(cfg *config.Config) *Module {
	return &Module{on: cfg != nil && cfg.WishBoard.Enabled,
		news: core.NewThrottle(3, 5*time.Minute), takes: core.NewThrottle(5, 2*time.Minute), names: core.NewThrottle(2, 10*time.Minute)}
}

func (*Module) Name() string { return "wishboard" }

func (m *Module) lock(key string) func() {
	v, _ := m.locks.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	if !m.on {
		return nil
	}
	return []*discordgo.ApplicationCommand{{
		Name: cmdName, Description: "许愿区：发布入口面板",
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageThreads),
		Options: []*discordgo.ApplicationCommandOption{{
			Type: discordgo.ApplicationCommandOptionSubCommand, Name: "发布入口面板", Description: "发布许愿入口（默认在许愿论坛里发成置顶帖）",
			Options: []*discordgo.ApplicationCommandOption{{
				Type: discordgo.ApplicationCommandOptionChannel, Name: "频道", Description: "改发到这个文字频道（不填＝许愿论坛置顶帖）",
				ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText},
			}},
		}},
	}}
}

// ready 模块开着、在主服务器里用。
func (m *Module) ready(rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	g := rt.Cfg.PrimaryGuild()
	if !rt.Cfg.WishBoard.Enabled || g == nil || i.GuildID != g.ID || i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "许愿区没有启用。")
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
	if i.Type != discordgo.InteractionApplicationCommand || !m.ready(rt, i) {
		return true
	}
	rt.Defer(i)
	if !can(rt, i, actManage) {
		rt.ReplyEphemeral(i, "❌ 你没有管理许愿区的权限（能力表 wish_manage）。")
		return true
	}
	_, opts := core.Options(i)
	m.onPanel(ctx, rt, i, opts.ID("频道"))
	return true
}

func can(rt *core.Runtime, i *discordgo.InteractionCreate, action string) bool {
	return rt.Policy.Can(core.SubjectOf(i.Member), action)
}

func (m *Module) onPanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, channelID string) {
	c := &rt.Cfg.WishBoard
	if channelID != "" {
		if _, err := rt.S.ChannelMessageSendComplex(channelID, panelMessage(c), discordgo.WithContext(ctx)); err != nil {
			rt.ReplyEphemeral(i, "❌ 发布失败："+core.ExplainError(err))
			return
		}
		rt.ReplyEphemeral(i, "✅ 已发布到 <#"+channelID+">。")
		return
	}
	id, err := m.publish(ctx, rt)
	switch {
	case id == "":
		rt.ReplyEphemeral(i, "❌ 发布失败："+core.ExplainError(err))
	case err != nil:
		rt.ReplyEphemeral(i, "⚠️ 入口帖已发：<#"+id+">，但置顶失败，请手动处理（论坛只能有一个置顶帖）："+core.ExplainError(err))
	default:
		rt.ReplyEphemeral(i, "✅ 已在许愿论坛发布并置顶：<#"+id+">。")
	}
}

// panelKey 记下这个论坛发过的入口帖，免得每次启动都发。
func panelKey(forum string) string { return "wishboard_panel:" + forum }

// publish 在许愿论坛发入口帖并置顶。帖子发出去了就返回它的 ID，置顶失败时同时返回错误。
func (m *Module) publish(ctx context.Context, rt *core.Runtime) (string, error) {
	c := &rt.Cfg.WishBoard
	th, err := rt.S.ForumThreadStartComplex(c.Forum, &discordgo.ThreadStart{Name: "🌠 在这里许愿（点进来填表）", AutoArchiveDuration: 10080},
		panelMessage(c), discordgo.WithContext(ctx))
	if err != nil {
		return "", err
	}
	m.quiet.Store(th.ID, true)
	if err := rt.Store.Set(ctx, panelKey(c.Forum), th.ID); err != nil {
		rt.Log.Error("许愿区：记录入口帖失败，下次启动会再发一个", "thread", th.ID, "err", err)
	}
	pin := discordgo.ChannelFlagPinned
	_, err = rt.S.ChannelEditComplex(th.ID, &discordgo.ChannelEdit{Flags: &pin}, discordgo.WithContext(ctx), core.AuditReason(auditReason))
	return th.ID, err
}

// firstPanel 第一次启用时：补好标签，发入口帖。以后要重发用 /许愿区 发布入口面板。
// 已经发过的：解锁，内容换成现在的说明。
func (m *Module) firstPanel(ctx context.Context, rt *core.Runtime) {
	id, err := rt.Store.Get(ctx, panelKey(rt.Cfg.WishBoard.Forum))
	if err != nil {
		rt.Log.Warn("许愿区：读入口帖记录失败", "err", err)
		return
	}
	if id != "" {
		m.quiet.Store(id, true)
		if err := m.updatePanel(ctx, rt, id); err != nil && !core.IsNotFound(err) {
			rt.Log.Warn("许愿区：更新入口帖失败", "thread", id, "err", core.ExplainError(err))
		}
		return
	}
	if _, err := m.tags(ctx, rt); err != nil {
		rt.Log.Warn("许愿区：补标签失败", "err", core.ExplainError(err))
	}
	id, err = m.publish(ctx, rt)
	if err != nil {
		rt.Log.Warn("许愿区：自动发布入口帖没有完全成功", "thread", id, "err", core.ExplainError(err))
		return
	}
	rt.Log.Info("许愿区：已发布入口帖", "thread", id)
}

func (m *Module) updatePanel(ctx context.Context, rt *core.Runtime, id string) error {
	no := false
	if _, err := rt.S.ChannelEditComplex(id, &discordgo.ChannelEdit{Archived: &no, Locked: &no}, discordgo.WithContext(ctx), core.AuditReason(auditReason)); err != nil {
		return err
	}
	p := panelMessage(&rt.Cfg.WishBoard)
	_, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: id, ID: id, Embeds: &p.Embeds, Components: &p.Components,
		AllowedMentions: p.AllowedMentions}, discordgo.WithContext(ctx))
	return err
}

// shouldDelete 这条消息要不要删：只许 bot 和管理发言的帖子里，人发的普通消息和回复。系统提示不删。
// 发的人是不是管理由 onMessage 再查。
func (m *Module) shouldDelete(msg *discordgo.Message) bool {
	if msg == nil || msg.Author == nil || msg.Author.Bot || msg.WebhookID != "" ||
		(msg.Type != discordgo.MessageTypeDefault && msg.Type != discordgo.MessageTypeReply) {
		return false
	}
	_, ok := m.quiet.Load(msg.ChannelID)
	return ok
}

func (m *Module) onMessage(ctx context.Context, rt *core.Runtime, msg *discordgo.Message) {
	if !m.shouldDelete(msg) || rt.Paused(ctx) {
		return
	}
	var sub policy.Subject
	if msg.Member != nil {
		sub = core.SubjectOf(msg.Member)
		sub.UserID = msg.Author.ID // 消息事件里的 Member 不带 User
	} else {
		mem, err := rt.Member(ctx, msg.GuildID, msg.Author.ID)
		if err != nil || mem == nil {
			return // 查不到身份组时不删，免得误删管理的消息
		}
		sub = core.SubjectOf(mem)
	}
	if rt.Policy.Can(sub, actManage) {
		return
	}
	if err := rt.S.ChannelMessageDelete(msg.ChannelID, msg.ID, discordgo.WithContext(ctx), core.AuditReason(auditReason+"：认领前只有 bot 和管理组能发言")); err != nil && !core.IsNotFound(err) {
		rt.Log.Warn("许愿区：删消息失败", "thread", msg.ChannelID, "user", msg.Author.ID, "err", core.ExplainError(err))
	}
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	modal := i.Type == discordgo.InteractionModalSubmit
	var id string
	if modal {
		id = i.ModalSubmitData().CustomID
	} else {
		id = i.MessageComponentData().CustomID
	}
	if !strings.HasPrefix(id, "wb:") {
		return false
	}
	if !m.ready(rt, i) {
		return true
	}
	if modal {
		rt.DeferEphemeral(i) // 表单是从公开消息弹的，不能用 Defer（会把帖子首楼原地改掉）
		if rt.Paused(ctx) {
			rt.ReplyEphemeral(i, "bot 暂停中，请稍后再试。")
			return true
		}
		m.submit(ctx, rt, i, id)
		return true
	}
	m.click(ctx, rt, i, id)
	return true
}

// ---- 点按钮：检查完就弹表单（弹表单不能先回「处理中」，所以这里只查库，不调 Discord） ----

func (m *Module) click(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	uid := i.Member.User.ID
	switch id {
	case idNew:
		m.modal(rt, i, wishForm(idNew, "许愿", &wish{Kind: kindBuild}))
		return
	case idMine:
		m.onMine(ctx, rt, i)
		return
	}
	w, party, ok := m.load(ctx, rt, i)
	if !ok {
		return
	}
	mine := w.UserID == uid
	manager := can(rt, i, actManage)
	switch id {
	case idManage:
		m.onManage(rt, i, w, party, mine, manager)
		return
	case idRemove:
		vals := i.MessageComponentData().Values
		if len(vals) != 1 {
			return
		}
		if why := denied(rt, i, w, party, id); why != "" {
			rt.ReplyEphemeral(i, "❌ "+why)
			return
		}
		m.modal(rt, i, noteForm(idRemove+":"+vals[0], "移出冒险者", "理由", "会写在帖子里", true, maxNote))
		return
	}
	if why := denied(rt, i, w, party, id); why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return
	}
	switch id {
	case idClaim:
		m.modal(rt, i, noteForm(idClaim, "认领", "你负责哪一部分", "会写在首楼，让大家知道分工", true, maxPart))
	case idEdit:
		m.modal(rt, i, wishForm(idEdit, "修改愿望", w))
	case idFinish:
		m.modal(rt, i, noteForm(idFinish, "结愿", "想对冒险者说的话（可不填）", "提交后记录完成委托的冒险者，锁帖归档，不能撤回", false, maxNote))
	case idWithdraw:
		m.modal(rt, i, noteForm(idWithdraw, "撤下愿望", withdrawLabel(mine), "提交后锁帖归档，不计完成，不能撤回", !mine, maxNote))
	case idQuit:
		m.modal(rt, i, noteForm(idQuit, "退出委托", "说明一下情况", "会写在帖子里，方便别人接手", true, maxNote))
	}
}

func withdrawLabel(mine bool) string {
	if mine {
		return "原因（可不填）"
	}
	return "理由"
}

// denied 这个人现在能不能做这件事；能做返回空。点按钮和交表单时各查一次。
func denied(rt *core.Runtime, i *discordgo.InteractionCreate, w *wish, party []claim, id string) string {
	uid := i.Member.User.ID
	mine, manager := w.UserID == uid, can(rt, i, actManage)
	if !w.live() {
		return "这个愿望已经结束了。"
	}
	switch id {
	case idClaim:
		switch {
		case mine:
			return "不能认领自己的愿望。"
		case inParty(party, uid):
			return "你已经是这单的冒险者了。"
		case w.Kind == kindLarge && !can(rt, i, actLarge):
			return "这是「大型工程」，只能由有相应权限的负责人认领。"
		case len(party) >= maxParty:
			return fmt.Sprintf("这单的冒险者已经满%d人了。", maxParty)
		}
	case idEdit:
		if !mine {
			return "只有许愿人能修改愿望。"
		}
		if w.EverClaimed || w.Status != stOpen {
			return "已经有人认领过，不能再修改需求了。"
		}
	case idFinish:
		if !mine && !manager {
			return "只有许愿人能结愿。"
		}
		if w.Status != stDoing {
			return "还没有人认领，不能结愿。不想要了可以在「管理」里撤下。"
		}
	case idWithdraw:
		if !mine && !manager {
			return "只有许愿人能撤下愿望。"
		}
		if w.Status != stOpen && !manager {
			return "已经有冒险者在做了，不能撤下。需要的话请联系管理组。"
		}
	case idQuit:
		if !inParty(party, uid) {
			return "你不是这单的冒险者。"
		}
	case idRemove:
		if !manager {
			return "只有管理组能移出冒险者。"
		}
	default:
		return "不认识的操作。"
	}
	return ""
}

func inParty(party []claim, uid string) bool {
	return slices.ContainsFunc(party, func(c claim) bool { return c.UserID == uid })
}

// load 按所在帖子找愿望和冒险者；找不到时已经回过话了。
func (m *Module) load(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) (*wish, []claim, bool) {
	w, err := m.st.byThread(ctx, i.ChannelID)
	if err == nil && w == nil {
		rt.ReplyEphemeral(i, "❌ 这个帖子没有对应的愿望记录。")
		return nil, nil, false
	}
	var party []claim
	if err == nil {
		party, err = m.st.party(ctx, w)
	}
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return nil, nil, false
	}
	return w, party, true
}

func (m *Module) modal(rt *core.Runtime, i *discordgo.InteractionCreate, data *discordgo.InteractionResponseData) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: data}); err != nil {
		rt.Log.Warn("许愿区：弹表单失败", "err", err)
	}
}

// onManage 「管理」：按点的人能做的事给按钮，只有他自己看得到。
func (m *Module) onManage(rt *core.Runtime, i *discordgo.InteractionCreate, w *wish, party []claim, mine, manager bool) {
	var bs []discordgo.MessageComponent
	if denied(rt, i, w, party, idQuit) == "" {
		bs = append(bs, btn(idQuit, "退出委托", "🚪", discordgo.SecondaryButton))
	}
	if manager && !mine && denied(rt, i, w, party, idFinish) == "" {
		bs = append(bs, btn(idFinish, "代为结愿", "🎉", discordgo.SecondaryButton))
	}
	if denied(rt, i, w, party, idWithdraw) == "" {
		bs = append(bs, btn(idWithdraw, "撤下愿望", "🍂", discordgo.DangerButton))
	}
	text := "你可以做的操作："
	var comps []discordgo.MessageComponent
	if len(bs) > 0 {
		comps = append(comps, row(bs...))
	}
	if manager && len(party) > 0 {
		// 下拉框里显示不了 @，所以名单写在正文，下拉按序号选
		var opts []discordgo.SelectMenuOption
		for n, c := range party {
			text += fmt.Sprintf("\n%d. <@%s>：%s", n+1, c.UserID, c.Part)
			opts = append(opts, discordgo.SelectMenuOption{Label: fmt.Sprintf("%d号冒险者", n+1), Value: c.UserID, Description: c.Part})
		}
		comps = append(comps, row(discordgo.SelectMenu{CustomID: idRemove, Placeholder: "移出一名冒险者", Options: opts}))
	}
	if len(comps) == 0 {
		text = "你在这个愿望里没有可以管理的内容。"
		if mine && w.Status == stDoing {
			text = "已经有冒险者在做了，现在不能修改或撤下。做完后请点「结愿」；需要撤下请联系管理组。"
		}
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Content: text, Components: comps, Flags: discordgo.MessageFlagsEphemeral}}); err != nil {
		rt.Log.Warn("许愿区：管理菜单发送失败", "err", err)
	}
}

func (m *Module) onMine(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	uid := i.Member.User.ID
	mine, err := m.st.liveOf(ctx, uid)
	var doing []*wish
	var done int
	if err == nil {
		doing, err = m.st.claimedBy(ctx, uid)
	}
	if err == nil {
		done, err = m.st.doneCount(ctx, uid)
	}
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	var b strings.Builder
	list := func(ws []*wish) {
		for n, w := range ws {
			if n == 10 {
				fmt.Fprintf(&b, "……还有%d个\n", len(ws)-n)
				break
			}
			fmt.Fprintf(&b, "- %s <#%s>（%s）\n", tagEmoji[w.Status], w.ThreadID, tagNames[w.Status])
		}
	}
	fmt.Fprintf(&b, "**我的愿望**（占用%d/%d个名额）\n", len(mine), rt.Cfg.WishBoard.MaxOpenOrDefault())
	list(mine)
	fmt.Fprintf(&b, "**我正在做的委托**（%d个）\n", len(doing))
	list(doing)
	fmt.Fprintf(&b, "作为冒险者完成过%d个委托。", done)
	rt.ReplyEphemeral(i, b.String())
}

// ---- 交表单 ----

func value(i *discordgo.InteractionCreate, key string) string {
	for _, r := range i.ModalSubmitData().Components {
		if r, ok := r.(*discordgo.ActionsRow); ok {
			for _, c := range r.Components {
				if ti, ok := c.(*discordgo.TextInput); ok && ti.CustomID == key {
					return strings.TrimSpace(ti.Value)
				}
			}
		}
	}
	return ""
}

// fill 把表单内容填进 w；不合格返回说明。
func fill(i *discordgo.InteractionCreate, w *wish) string {
	w.Kind, w.Title = value(i, fKind), oneLine(value(i, fTitle))
	w.Want, w.Offer, w.Need = value(i, fWant), value(i, fOffer), value(i, fNeed)
	switch {
	case w.Kind != kindBuild && w.Kind != kindLarge:
		return "请选择类型。"
	case w.Title == "" || w.Want == "" || w.Offer == "" || w.Need == "":
		return "标题、想做什么、自己能做什么、还需要谁帮忙都要填。"
	case tooLong(body(w)):
		return "内容太长了，Discord一条消息放不下，请精简一些。"
	}
	return ""
}

func (m *Module) submit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	if id == idNew {
		m.create(ctx, rt, i)
		return
	}
	target := ""
	if t, ok := strings.CutPrefix(id, idRemove+":"); ok {
		id, target = idRemove, t
	}
	defer m.lock(i.ChannelID)()
	w, party, ok := m.load(ctx, rt, i)
	if !ok {
		return
	}
	if why := denied(rt, i, w, party, id); why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return
	}
	uid := i.Member.User.ID
	mine, now, note := w.UserID == uid, time.Now(), oneLine(value(i, fNote))
	if note == "" && (id == idClaim || id == idQuit || id == idRemove || (id == idWithdraw && !mine)) {
		rt.ReplyEphemeral(i, "❌ 这一项要填。")
		return
	}
	var err error
	var public, reply string
	ping := []string{w.UserID}
	name := "" // 要改的帖子标题
	switch id {
	case idClaim:
		if !m.takes.Allow(uid) {
			rt.ReplyEphemeral(i, "❌ 认领得太频繁了，过几分钟再试。")
			return
		}
		err = m.st.claim(ctx, w.ID, uid, note, now)
		public = fmt.Sprintf("⚔️ <@%s> 认领了这个愿望，成为冒险者。负责：%s\n<@%s> 可以在帖内和冒险者讨论分工了。", uid, note, w.UserID)
		reply = "✅ 认领成功，帖子里可以发言了，去和许愿人商量吧。做不下去时可以在「管理」里退出。"
	case idEdit:
		old := w.Title
		if why := fill(i, w); why != "" {
			rt.ReplyEphemeral(i, "❌ "+why)
			return
		}
		if w.Title != old {
			if !m.names.Allow(w.ThreadID) {
				rt.ReplyEphemeral(i, "❌ 标题改得太频繁了（Discord限制），请过10分钟再改标题；只改内容可以现在提交。")
				return
			}
			name = w.Title
		}
		err, reply = m.st.edit(ctx, w), "✅ 已修改。"
	case idFinish:
		err = m.st.close(ctx, w.ID, stDone, uid, note, now)
		var who []string
		for _, c := range party {
			who = append(who, "<@"+c.UserID+">")
			ping = append(ping, c.UserID)
		}
		by := ""
		if !mine {
			by = fmt.Sprintf("（由 <@%s> 代为结愿）", uid)
		}
		public = fmt.Sprintf("🎉 愿望达成%s！感谢冒险者 %s 完成委托。", by, strings.Join(who, "、"))
		reply = "✅ 已结愿，名额已释放。"
	case idWithdraw:
		err = m.st.close(ctx, w.ID, stWithdrawn, uid, note, now)
		for _, c := range party {
			ping = append(ping, c.UserID)
		}
		public = fmt.Sprintf("🍂 <@%s> 撤下了这个愿望。", uid)
		if note != "" {
			public += "原因：" + note
		}
		reply = "✅ 已撤下，名额已释放。"
	case idQuit, idRemove:
		how, who, verb := clQuit, uid, fmt.Sprintf("🚪 冒险者 <@%s> 退出了委托", uid)
		if id == idRemove {
			how, who, verb = clRemoved, target, fmt.Sprintf("🚪 <@%s> 把冒险者 <@%s> 移出了委托", uid, target)
			ping = append(ping, target)
		}
		var reopened bool
		reopened, err = m.st.leave(ctx, w.ID, who, how, uid, note, now)
		public = verb + "。说明：" + note
		if reopened {
			public += "\n现在没有人在做，退回待认领。已有的讨论会保留；再有人认领之前，成员新发的消息会自动删除。"
		}
		reply = "✅ 已处理。"
	}
	if err != nil {
		if !errors.Is(err, errChanged) {
			rt.Log.Error("许愿区：写库失败", "thread", w.ThreadID, "op", id, "err", err)
		}
		rt.ReplyEphemeral(i, "❌ 没有成功："+err.Error())
		return
	}
	m.setQuiet(ctx, rt, w.ThreadID) // 先开放发言再告诉他认领成功，免得他马上说的话被删
	rt.Log.Info("许愿区："+id, "thread", w.ThreadID, "by", uid)
	if id == idRemove || (!mine && (id == idFinish || id == idWithdraw)) {
		rt.Audit(i.GuildID, fmt.Sprintf("许愿区 <#%s>：%s", w.ThreadID, public))
	}
	rt.ReplyEphemeral(i, reply) // 先回话：帖子归档后就回不了了
	m.refresh(ctx, rt, w.ThreadID, name, public, ping)
}

func (m *Module) create(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	uid := i.Member.User.ID
	w := &wish{GuildID: i.GuildID, UserID: uid, Status: stOpen, CreatedAt: time.Now()}
	if why := fill(i, w); why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return
	}
	defer m.lock("u:" + uid)()
	limit := rt.Cfg.WishBoard.MaxOpenOrDefault()
	live, err := m.liveCount(ctx, rt, uid, limit)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+core.ExplainError(err))
		return
	}
	if live >= limit {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 你已经占用了%d个许愿名额，最多%d个。结愿或撤下一个之后再来。", live, limit))
		return
	}
	if !m.news.Allow(uid) {
		rt.ReplyEphemeral(i, "❌ 许愿太频繁了，过几分钟再试。")
		return
	}
	tags, err := m.tags(ctx, rt)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 许愿论坛的标签没准备好，请告诉管理组："+core.ExplainError(err))
		return
	}
	th, err := rt.S.ForumThreadStartComplex(rt.Cfg.WishBoard.Forum, &discordgo.ThreadStart{Name: w.Title, AutoArchiveDuration: 10080, AppliedTags: tagsFor(tags, w)},
		&discordgo.MessageSend{Content: body(w), Embeds: []*discordgo.MessageEmbed{statusEmbed(w, nil)}, Components: postButtons(w),
			AllowedMentions: &discordgo.MessageAllowedMentions{}}, discordgo.WithContext(ctx))
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 发帖失败："+core.ExplainError(err))
		return
	}
	w.ThreadID = th.ID
	if err := m.st.insert(ctx, w); err != nil {
		rt.Log.Error("许愿区：记录愿望失败，撤掉刚发的帖子", "thread", th.ID, "err", err)
		if _, err := rt.S.ChannelDelete(th.ID, core.AuditReason(auditReason+"：记录失败，撤回刚发的帖子")); err != nil {
			rt.Log.Error("许愿区：撤帖失败", "thread", th.ID, "err", core.ExplainError(err))
		}
		rt.ReplyEphemeral(i, "❌ 许愿没有成功，请稍后再试。")
		return
	}
	m.quiet.Store(th.ID, true)
	// 帖子是 bot 发的：把许愿人加进帖子，之后有动静他能收到
	if err := rt.S.ThreadMemberAdd(th.ID, uid, discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("许愿区：把许愿人加进帖子失败", "thread", th.ID, "err", core.ExplainError(err))
	}
	rt.Log.Info("许愿区：许愿", "thread", th.ID, "by", uid)
	rt.ReplyEphemeral(i, fmt.Sprintf("✅ 许愿成功：<#%s>。有人认领时会在帖子里 @ 你。\n现在占用%d/%d个名额。", th.ID, live+1, limit))
}

// loadQuiet 启动时把待认领的帖子都记成只许 bot 和管理发言。
func (m *Module) loadQuiet(ctx context.Context, rt *core.Runtime) {
	open, err := m.st.query(ctx, `status='open'`)
	if err != nil {
		rt.Log.Error("许愿区：读待认领的愿望失败，这些帖子里的消息暂时不会自动删", "err", err)
	}
	for _, w := range open {
		m.quiet.Store(w.ThreadID, true)
	}
}

// setQuiet 按库里的状态更新这个帖子是不是只许 bot 和管理发言。
func (m *Module) setQuiet(ctx context.Context, rt *core.Runtime, threadID string) {
	w, err := m.st.byThread(ctx, threadID)
	switch {
	case err != nil:
		rt.Log.Warn("许愿区：查愿望状态失败", "thread", threadID, "err", err)
		m.quiet.Delete(threadID) // 拿不准就不删消息
	case w != nil && w.Status == stOpen:
		m.quiet.Store(threadID, true)
	default:
		m.quiet.Delete(threadID)
	}
}

// liveCount 占用的名额。到上限时逐个核对帖子还在不在，被删掉的释放名额。
func (m *Module) liveCount(ctx context.Context, rt *core.Runtime, uid string, limit int) (int, error) {
	list, err := m.st.liveOf(ctx, uid)
	if err != nil || len(list) < limit {
		return len(list), err
	}
	n := 0
	for _, w := range list {
		if _, err := rt.S.Channel(w.ThreadID, discordgo.WithContext(ctx)); core.IsNotFound(err) {
			if err := m.st.close(ctx, w.ID, stGone, "", "帖子已删除", time.Now()); err != nil {
				return 0, err
			}
			continue
		}
		n++
	}
	return n, nil
}

// ---- 更新帖子 ----

// tags 许愿论坛的标签，缺的补上。
func (m *Module) tags(ctx context.Context, rt *core.Runtime) ([]discordgo.ForumTag, error) {
	defer m.lock("tags")()
	f, err := rt.S.Channel(rt.Cfg.WishBoard.Forum, discordgo.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	if f.Type != discordgo.ChannelTypeGuildForum {
		return nil, errors.New("wish_board.forum 不是论坛频道")
	}
	add := missingTags(f.AvailableTags)
	if len(add) == 0 {
		return f.AvailableTags, nil
	}
	if len(f.AvailableTags)+len(add) > 20 {
		return nil, fmt.Errorf("论坛标签不够用（Discord 最多 20 个，还要加 %d 个）", len(add))
	}
	all := append(slices.Clone(f.AvailableTags), add...)
	f, err = rt.S.ChannelEditComplex(f.ID, &discordgo.ChannelEdit{AvailableTags: &all}, discordgo.WithContext(ctx), core.AuditReason(auditReason+"：补状态标签"))
	if err != nil {
		return nil, err
	}
	return f.AvailableTags, nil
}

// refresh 让帖子跟上库里的状态，并在帖子里说一句 public（可空）。失败的留着 dirty，后台重试（那句话不重发）。
// 调用方持有这个帖子的锁。
func (m *Module) refresh(ctx context.Context, rt *core.Runtime, threadID, name, public string, ping []string) {
	w, err := m.st.byThread(ctx, threadID)
	if err == nil && w != nil {
		err = m.sync(ctx, rt, w, name, public, ping)
	}
	if err != nil {
		rt.Log.Warn("许愿区：更新帖子失败，稍后重试", "thread", threadID, "err", core.ExplainError(err))
	}
}

func (m *Module) sync(ctx context.Context, rt *core.Runtime, w *wish, name, public string, ping []string) error {
	party, err := m.st.party(ctx, w)
	if err != nil {
		return err
	}
	tags, err := m.tags(ctx, rt)
	if err != nil {
		return err
	}
	// 先取消归档（归档的帖子不能改首楼、不能发言），改完再按需要归档
	no, locked, applied := false, !w.live(), tagsFor(tags, w)
	why := core.AuditReason(auditReason + "：" + tagNames[w.Status])
	if _, err := rt.S.ChannelEditComplex(w.ThreadID, &discordgo.ChannelEdit{Name: name, Archived: &no, Locked: &locked, AppliedTags: &applied},
		discordgo.WithContext(ctx), why); err != nil {
		if core.IsNotFound(err) {
			if w.live() {
				return m.st.close(ctx, w.ID, stGone, "", "帖子已删除", time.Now())
			}
			return m.st.clean(ctx, w.ID)
		}
		return err
	}
	content, embeds, comps := body(w), []*discordgo.MessageEmbed{statusEmbed(w, party)}, postButtons(w)
	// 论坛帖首楼的消息 ID 和帖子 ID 相同
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: w.ThreadID, ID: w.ThreadID, Content: &content, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}, discordgo.WithContext(ctx)); err != nil && !core.IsNotFound(err) {
		return err
	}
	if public != "" {
		slices.Sort(ping)
		if _, err := rt.S.ChannelMessageSendComplex(w.ThreadID, &discordgo.MessageSend{Content: public,
			AllowedMentions: &discordgo.MessageAllowedMentions{Users: slices.Compact(ping)}}, discordgo.WithContext(ctx)); err != nil {
			rt.Log.Warn("许愿区：帖子里发通知失败", "thread", w.ThreadID, "err", core.ExplainError(err))
		}
	}
	if !w.live() {
		yes := true
		if _, err := rt.S.ChannelEditComplex(w.ThreadID, &discordgo.ChannelEdit{Archived: &yes, Locked: &yes}, discordgo.WithContext(ctx), why); err != nil {
			return err
		}
	}
	return m.st.clean(ctx, w.ID)
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if !rt.Cfg.WishBoard.Enabled {
		return
	}
	m.st.db = rt.Store.DB()
	if err := m.st.init(); err != nil {
		rt.Log.Error("许愿区：建表失败，不启用", "err", err)
		return
	}
	if err := m.unlockOld(ctx, rt); err != nil {
		rt.Log.Warn("许愿区：安排旧帖子解锁失败，下次启动再试", "err", err)
	}
	m.loadQuiet(ctx, rt)
	remove := core.On(rt, "wishboard:消息", func(_ *discordgo.Session, ev *discordgo.MessageCreate) { m.onMessage(ctx, rt, ev.Message) })
	defer remove()
	m.firstPanel(ctx, rt)
	t := time.NewTicker(retryEvery)
	defer t.Stop()
	for {
		m.retry(ctx, rt)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// unlockOld 只做一次：以前待认领的帖子是锁着的，标成待更新，由 retry 解锁。
func (m *Module) unlockOld(ctx context.Context, rt *core.Runtime) error {
	const key = "wishboard_unlocked"
	if v, err := rt.Store.Get(ctx, key); err != nil || v != "" {
		return err
	}
	if err := m.st.markOpen(ctx); err != nil {
		return err
	}
	return rt.Store.Set(ctx, key, "1")
}

// retry 把库里改了、帖子没跟上的补上。
func (m *Module) retry(ctx context.Context, rt *core.Runtime) {
	defer rt.Recover("wishboard:重试")
	list, err := m.st.dirty(ctx)
	if err != nil {
		rt.Log.Warn("许愿区：查待更新的帖子失败", "err", err)
		return
	}
	for _, w := range list {
		func() {
			defer m.lock(w.ThreadID)()
			m.refresh(ctx, rt, w.ThreadID, w.Title, "", nil)
		}()
	}
}
