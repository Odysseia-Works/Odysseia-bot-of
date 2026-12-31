// Package selfmod 是「搬石公投」（成员自助管理）：
// 成员发起投票，大家在目标消息或投票公告上点 ⚠️ / 🚫，够票后 bot 删除搬屎消息、在频道里禁言搬屎用户，
// 或对极端不适发言的用户做严肃禁言（时长按近 15 天次数递增）。
//
//	/搬石公投 发起删除｜发起禁言｜发起极端不适禁言｜我的冷却｜归档查看权限｜配置｜黑名单
//	右键消息 →「搬石公投」，再选删除、禁言还是极端不适
//
// 门槛、时长写死在 logic.go。另外：
//   - 谁能发起写在能力表（selfmod_delete / selfmod_mute 的 roles），归档频道写在配置文件 self_moderation 里；
//   - 能在哪些频道用、冷却、消息时间限制：配置文件（能力表 scope、self_moderation）只是初始值，
//     管理组在「配置」子指令的面板里改，存在数据库里（settings.go）；
//   - 投票通过后的删除、禁言走 rt.RunApproved（投票通过即批准，执行前再查一次发起人的权限、暂停开关）；
//   - 投票、冷却、黑名单、禁言到期时间都存在数据库里，重启后照样数票、到期照样解禁。
package selfmod

import (
	"context"
	"fmt"
	"os"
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
	CmdName  = "搬石公投"
	MenuName = "搬石公投"

	subDelete   = "发起删除"
	subMute     = "发起禁言"
	subSerious  = "发起极端不适禁言"
	subCooldown = "我的冷却"
	subView     = "归档查看权限"
	subConfig   = "配置"
	subBan      = "黑名单"

	optLink    = "消息链接"
	optEarly   = "是否提前删除消息"
	optDesc    = "原消息描述"
	optOp      = "操作"
	optUser    = "用户"
	optDays    = "时长"
	optReason  = "原因"
	envImport  = "SELFMOD_IMPORT_TPB" // TPB 的 data 目录，启动时把黑名单、冷却、进行中的投票和禁言导进来
	idPrefix   = "selfmod"            // 新旧 custom_id 都以它开头（TPB 的是 selfmod_…）
	idPick     = "selfmod:p:"         // 右键后选类型：selfmod:p:<d|m|s>:<频道>:<消息>
	idCancel   = "selfmod:x"
	idTPBDel   = "selfmod_delete_message" // 旧面板按钮，为了识别旧消息保留
	idTPBMute  = "selfmod_mute_user"
	idTPBModal = "selfmod_modal_"            // TPB 旧弹窗：selfmod_modal_delete / selfmod_modal_mute
	idSerious  = "selfmod_modal_seriousctx_" // 极端不适弹窗（和 TPB 一样）：…<频道>_<消息>
)

type Module struct{ core.Base }

// starting 正在发起投票的（服务器:用户:类型）。
var starting sync.Map

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "selfmod" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	link := func() *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optLink,
			Description: "目标消息链接（右键消息 -> 复制消息链接）", Required: true}
	}
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	return []*discordgo.ApplicationCommand{
		{
			Name:        CmdName,
			Description: "搬石公投：发起删除搬屎消息、禁言搬屎用户、禁言极端不适发言用户的投票",
			Options: []*discordgo.ApplicationCommandOption{
				sub(subDelete, "发起删除搬屎消息的投票", link()),
				sub(subMute, "发起禁言搬屎用户的投票", link()),
				sub(subSerious, "发起对极端不适用户的禁言投票", link(),
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: optEarly,
						Description: "达到5个🚫时是否立即删除原消息（默认是）"},
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optDesc,
						Description: "在投票公告中展示的对原消息的简要描述（选择提前删除时必填）", MaxLength: 200}),
				sub(subCooldown, "查看您当前的自助管理功能冷却状态"),
				sub(subView, "自助获取或移除查看归档频道的权限",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optOp, Description: "获取或移除归档查看权限", Required: true,
						Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "获取权限", Value: opAdd}, {Name: "移除权限", Value: opRemove}}}),
				sub(subConfig, "（管理组）查看、修改搬石公投的频道和冷却"),
				sub(subBan, "（管理组）管理自助管理功能的用户黑名单",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optOp, Description: "要做什么", Required: true,
						Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "添加", Value: "add"}, {Name: "移除", Value: "remove"},
							{Name: "查看", Value: "list"}, {Name: "清理过期", Value: "clean"}}},
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: optUser, Description: "添加、移除时：哪个用户"},
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: optDays, Description: "添加时：封禁时长（天数，0或不填表示永久）", MinValue: ptr(0.0)},
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optReason, Description: "添加时：封禁原因（可选）", MaxLength: 200}),
			},
		},
		{Name: MenuName, Type: discordgo.MessageApplicationCommand},
	}
}

func ptr[T any](v T) *T { return &v }

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	st := storeOf(rt)
	if err := st.init(); err != nil {
		rt.Log.Error("搬石公投建表失败", "err", err)
		return
	}
	startSettings(ctx, rt)
	if dir := os.Getenv(envImport); dir != "" {
		n, err := importTPB(ctx, st, dir, func(g string) bool { return rt.Cfg.Guild(g) != nil }, time.Now())
		if err != nil {
			rt.Log.Warn("搬 TPB 的搬石公投数据失败", "dir", dir, "err", err)
		} else {
			rt.Log.Info("已搬 TPB 的搬石公投数据", "count", n)
		}
	}
	m.checkLoop(ctx, rt)
}

// ---- 指令 ----

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	data := i.ApplicationCommandData()
	if data.Name != CmdName {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "❌ 此指令只能在服务器中使用，不能在私信中使用。")
		return true
	}
	if data.CommandType == discordgo.MessageApplicationCommand {
		m.onMenu(ctx, rt, i)
		return true
	}
	sub, o := core.Options(i)
	switch sub {
	case subDelete:
		m.submit(ctx, rt, i, typeDelete, o.String(optLink), true, "")
	case subMute:
		m.submit(ctx, rt, i, typeMute, o.String(optLink), true, "")
	case subSerious:
		early := true // 不填默认是
		if o.Has(optEarly) {
			early = o.Bool(optEarly)
		}
		m.submit(ctx, rt, i, typeSerious, o.String(optLink), early, o.String(optDesc))
	case subCooldown:
		m.cmdCooldown(ctx, rt, i)
	case subView:
		m.cmdArchiveView(ctx, rt, i, o.String(optOp))
	case subConfig:
		openSettings(ctx, rt, i)
	case subBan:
		m.cmdBlacklist(ctx, rt, i, o)
	default:
		rt.ReplyEphemeral(i, "❌ 未知的子指令。")
	}
	return true
}

// menuChoices 右键后可以选的投票类型：只列出有权限的。
func menuChoices(can func(kind string) bool) []string {
	var out []string
	if can(kindDelete) {
		out = append(out, typeDelete)
	}
	if can(kindMute) {
		out = append(out, typeMute, typeSerious)
	}
	return out
}

var typeCode = map[string]string{typeDelete: "d", typeMute: "m", typeSerious: "s"}

func typeFromCode(c string) string {
	for t, v := range typeCode {
		if v == c {
			return t
		}
	}
	return ""
}

var typeButton = map[string]string{typeDelete: "删除此搬屎消息", typeMute: "禁言此搬屎用户", typeSerious: "禁言此极端不适发言用户"}

// pickComponents 右键「搬石公投」后的选择按钮。
func pickComponents(types []string, channelID, messageID string) []discordgo.MessageComponent {
	row := discordgo.ActionsRow{}
	styles := map[string]discordgo.ButtonStyle{typeDelete: discordgo.PrimaryButton, typeMute: discordgo.PrimaryButton, typeSerious: discordgo.DangerButton}
	emoji := map[string]string{typeDelete: "⚠️", typeMute: "🚫", typeSerious: "🚨"}
	for _, t := range types {
		row.Components = append(row.Components, discordgo.Button{Label: typeButton[t], Style: styles[t], Emoji: &discordgo.ComponentEmoji{Name: emoji[t]},
			CustomID: idPick + typeCode[t] + ":" + channelID + ":" + messageID})
	}
	row.Components = append(row.Components, discordgo.Button{Label: "取消", Style: discordgo.SecondaryButton, CustomID: idCancel})
	return []discordgo.MessageComponent{row}
}

func (m *Module) onMenu(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	data := i.ApplicationCommandData()
	actor := core.SubjectOf(i.Member)
	types := menuChoices(func(k string) bool { return rt.Policy.Can(actor, k) })
	if len(types) == 0 {
		rt.ReplyEphemeral(i, deniedText(typeDelete))
		return
	}
	text := fmt.Sprintf("**搬石公投**\n目标消息：%s\n\n请选择要发起的投票：", messageLink(i.GuildID, i.ChannelID, data.TargetID))
	respond(rt, i, discordgo.InteractionResponseChannelMessageWithSource, &discordgo.InteractionResponseData{
		Content: text, Components: pickComponents(types, i.ChannelID, data.TargetID), Flags: discordgo.MessageFlagsEphemeral,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
}

// ---- 按钮和弹窗 ----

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
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "❌ 此指令只能在服务器中使用，不能在私信中使用。")
		return true
	}
	if strings.HasPrefix(id, idCfg) {
		handleSettings(ctx, rt, i, id)
		return true
	}
	switch {
	case !modal && id == idCancel:
		respond(rt, i, discordgo.InteractionResponseUpdateMessage, &discordgo.InteractionResponseData{Content: "已取消。", Components: []discordgo.MessageComponent{}})
	case !modal && strings.HasPrefix(id, idPick):
		parts := strings.Split(strings.TrimPrefix(id, idPick), ":")
		if len(parts) != 3 || typeFromCode(parts[0]) == "" {
			rt.ReplyEphemeral(i, "❌ 按钮已失效，请重新右键发起。")
			return true
		}
		m.onPick(ctx, rt, i, typeFromCode(parts[0]), parts[1], parts[2])
	case !modal && (id == idTPBDel || id == idTPBMute):
		typ := typeDelete
		if id == idTPBMute {
			typ = typeMute
		}
		showLinkModal(rt, i, typ)
	case modal && strings.HasPrefix(id, idSerious):
		parts := strings.Split(strings.TrimPrefix(id, idSerious), "_")
		if len(parts) != 2 {
			rt.ReplyEphemeral(i, "❌ 无法定位目标消息，请重试。")
			return true
		}
		vals := modalValues(i)
		early, ok := parseEarlyDelete(vals["early_delete"])
		if !ok {
			rt.ReplyEphemeral(i, fmt.Sprintf("❌ 「是否提前删除消息」填写的内容无法识别（%s），请填「是」或「否」，或留空使用默认值「是」。", vals["early_delete"]))
			return true
		}
		m.submit(ctx, rt, i, typeSerious, messageLink(i.GuildID, parts[0], parts[1]), early, vals["original_description"])
	case modal && (id == idTPBModal+typeDelete || id == idTPBModal+typeMute):
		m.submit(ctx, rt, i, strings.TrimPrefix(id, idTPBModal), modalValues(i)["message_url"], true, "")
	default:
		return false
	}
	return true
}

func (m *Module) onPick(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, typ, channelID, messageID string) {
	if typ != typeSerious {
		m.submit(ctx, rt, i, typ, messageLink(i.GuildID, channelID, messageID), true, "")
		return
	}
	// 弹窗必须是第一个回应，所以先做不用查 Discord 的检查（提交后还会完整再查一次）
	if why := m.preCheck(ctx, rt, i, typ); why != "" {
		respond(rt, i, discordgo.InteractionResponseUpdateMessage, &discordgo.InteractionResponseData{Content: why, Components: []discordgo.MessageComponent{}})
		return
	}
	respond(rt, i, discordgo.InteractionResponseModal, &discordgo.InteractionResponseData{
		CustomID: idSerious + channelID + "_" + messageID, Title: "禁言极端不适发言用户",
		Components: []discordgo.MessageComponent{
			discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{CustomID: "original_description", Label: "原消息描述",
				Style: discordgo.TextInputParagraph, MaxLength: 200, Placeholder: "在投票公告中展示的对原消息的简要描述（选择提前删除时必填）"}}},
			discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{CustomID: "early_delete", Label: "是否提前删除消息（是 / 否）",
				Style: discordgo.TextInputShort, MaxLength: 4, Placeholder: "留空默认为「是」：达到5个🚫时立即删除原消息"}}},
		},
	})
}

func showLinkModal(rt *core.Runtime, i *discordgo.InteractionCreate, typ string) {
	respond(rt, i, discordgo.InteractionResponseModal, &discordgo.InteractionResponseData{
		CustomID: idTPBModal + typ, Title: actionName(typ),
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
			CustomID: "message_url", Label: "消息链接", Style: discordgo.TextInputShort, Required: true,
			Placeholder: "请粘贴要处理的消息链接（右键消息 -> 复制消息链接）"}}}},
	})
}

func modalValues(i *discordgo.InteractionCreate) map[string]string {
	out := map[string]string{}
	for _, row := range i.ModalSubmitData().Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if t, ok := c.(*discordgo.TextInput); ok {
				out[t.CustomID] = t.Value
			}
		}
	}
	return out
}

// ---- 发起投票 ----

func deniedText(typ string) string {
	return fmt.Sprintf("❌ **权限不足**\n\n您没有权限使用 `/%s` 指令。", actionName(typ))
}

func blacklistText(e *banEntry) string {
	s := "❌ **您已被禁止使用自助管理功能**\n\n"
	if e.Reason != "" {
		s += "**封禁原因：** " + e.Reason + "\n\n"
	}
	if e.ExpiresAt.IsZero() {
		s += "**解除时间：** 永久封禁\n\n"
	} else {
		s += fmt.Sprintf("**解除时间：** <t:%d:F> (<t:%d:R>)\n\n", e.ExpiresAt.Unix(), e.ExpiresAt.Unix())
	}
	return s + "如有疑问，请联系服务器管理员。"
}

func cooldownOf(c config.SelfModCooldowns, typ string) time.Duration {
	switch typ {
	case typeDelete:
		return c.Delete.D()
	case typeSerious:
		return c.SeriousMute.D()
	}
	return c.Mute.D()
}

// preCheck 不查 Discord 的前置检查，按顺序：配置 → 暂停 → 权限 → 黑名单 → 冷却。
func (m *Module) preCheck(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, typ string) string {
	cfg := rt.Cfg.SelfMod
	if !cfg.Enabled() || cfg.Guild != i.GuildID {
		return "❌ 该服务器未配置自助管理功能，请联系管理员设置。"
	}
	uid := i.Member.User.ID
	if rt.Paused(ctx) && !rt.Cfg.IsSuper(uid) {
		return "❌ bot 已被暂停，现在不能做写操作"
	}
	if !rt.Policy.Can(core.SubjectOf(i.Member), kindFor(typ)) {
		return deniedText(typ)
	}
	st := storeOf(rt)
	now := time.Now()
	if e, err := st.banned(ctx, i.GuildID, uid, now); err != nil {
		return "❌ 处理请求时出现错误，请稍后重试。"
	} else if e != nil {
		return blacklistText(e)
	}
	last, err := st.lastUsed(ctx, i.GuildID, uid, typ)
	if err != nil {
		return "❌ 处理请求时出现错误，请稍后重试。"
	}
	if left := cooldownLeft(cooldownOf(settingsOf(rt, i.GuildID).Cooldowns(), typ), last, now); left > 0 {
		return fmt.Sprintf("❌ 您的%s功能正在冷却中，请等待 **%s** 后再试。", cooldownLabel(typ), hm(left))
	}
	return ""
}

// check 用能力表判断「这个人现在能不能在这个频道对这些人发起」（不执行）。
func check(ctx context.Context, rt *core.Runtime, actor policy.Subject, kind, guildID, channelID string, targets []string) (policy.Decision, error) {
	a := &core.Action{Kind: kind, GuildID: guildID, ChannelID: channelID, ActorID: actor.UserID, Targets: targets, Extra: map[string]string{"op": opCheck}}
	req, err := handler{kind: kind}.Request(ctx, rt, a, actor)
	if err != nil {
		return policy.Decision{}, err
	}
	req.Action, req.Actor = kind, actor
	return rt.Policy.Check(req), nil
}

func channelTypeText(t discordgo.ChannelType) string {
	switch t {
	case discordgo.ChannelTypeGuildText:
		return "文字频道"
	case discordgo.ChannelTypeGuildNews:
		return "公告频道"
	case discordgo.ChannelTypeGuildNewsThread:
		return "公告帖子"
	case discordgo.ChannelTypeGuildPublicThread:
		return "公开帖子"
	case discordgo.ChannelTypeGuildPrivateThread:
		return "私有帖子"
	case discordgo.ChannelTypeGuildForum:
		return "论坛频道"
	case discordgo.ChannelTypeGuildVoice:
		return "语音频道"
	}
	return "频道"
}

// submit 发起（或合并）一次投票。
func (m *Module) submit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, typ, rawLink string, early bool, desc string) {
	deferReply(rt, i)
	say := func(text string) { editReply(rt, i, text) }
	if why := m.preCheck(ctx, rt, i, typ); why != "" {
		say(why)
		return
	}
	if typ == typeSerious && early && strings.TrimSpace(desc) == "" {
		say("❌ 选择了提前删除，需要提供原消息的简单描述。")
		return
	}
	kind := kindFor(typ)
	actor := core.SubjectOf(i.Member)
	// 同一个人同一类投票一次只处理一个：冷却是发起成功后才记的，中间隔着好几次 Discord 请求，
	// 不挡的话同时点几下都能过冷却检查
	lock := i.GuildID + ":" + actor.UserID + ":" + typ
	if _, busy := starting.LoadOrStore(lock, true); busy {
		say("❌ 你有一个同类投票正在发起，等它完成再试。")
		return
	}
	defer starting.Delete(lock)
	if last, err := storeOf(rt).lastUsed(ctx, i.GuildID, actor.UserID, typ); err == nil {
		if left := cooldownLeft(cooldownOf(settingsOf(rt, i.GuildID).Cooldowns(), typ), last, time.Now()); left > 0 {
			say(fmt.Sprintf("❌ 你的%s还在冷却，**%s** 后再来吧。", cooldownLabel(typ), hm(left)))
			return
		}
	}
	// 当前频道要在能力表的范围里
	if d, err := check(ctx, rt, actor, kind, i.GuildID, i.ChannelID, nil); err != nil {
		say("❌ 处理请求时出现错误，请稍后重试。")
		return
	} else if !d.Allowed {
		say("❌ 此频道不允许使用自助管理功能。请在管理员设置的允许频道中使用此指令。")
		return
	}
	g, chID, msgID, ok := parseLink(rawLink)
	if !ok {
		say("❌ 消息链接格式无效，请确保链接是完整的Discord消息链接。")
		return
	}
	if g != i.GuildID {
		say("❌ 只能处理本服务器内的消息。")
		return
	}
	ch, err := rt.Channel(ctx, chID)
	if err != nil {
		say("❌ 找不到目标频道，可能已被删除或机器人无权访问。")
		return
	}
	msg, err := rt.S.ChannelMessage(chID, msgID, discordgo.WithContext(ctx))
	if err != nil {
		say("❌ 找不到目标消息，可能已被删除。")
		return
	}
	now := time.Now()
	switch {
	case protected(msg, ch):
		say("❌ " + protectedText)
		return
	case msg.Author == nil || msg.Author.Bot:
		say("❌ 不能对机器人发送的消息执行自助管理操作。")
		return
	case msg.Author.ID == actor.UserID:
		say("❌ 不能对自己的消息发起投票。")
		return
	}
	maxAge := settingsOf(rt, i.GuildID).MessageMaxAge()
	if old, hours := tooOld(maxAge, msg.Timestamp, now); old {
		say(fmt.Sprintf("❌ 该消息发送时间超过了限制（%d小时前），只能对过去%s内的消息进行投票。", hours, limitText(maxAge)))
		return
	}
	// 目标消息所在频道也要在范围里
	if d, err := check(ctx, rt, actor, kind, i.GuildID, chID, nil); err != nil || !d.Allowed {
		say(fmt.Sprintf("❌ 目标消息所在的%s <#%s> 不允许使用自助管理功能。\n\n**权限要求：**\n• 使用指令的频道必须被授权 ✅\n• 目标消息所在的频道也必须被授权 ❌\n\n", channelTypeText(ch.Type), chID))
		return
	}
	// 对象：排位、是不是 bot（能力表）
	if d, err := check(ctx, rt, actor, kind, i.GuildID, chID, []string{msg.Author.ID}); err != nil {
		say("❌ 处理请求时出现错误，请稍后重试。")
		return
	} else if !d.Allowed {
		say("❌ " + d.Reason)
		return
	}
	text, isNew := m.createOrMerge(ctx, rt, i, typ, msg, chID, early, desc, now)
	if isNew {
		if err := storeOf(rt).setUsed(ctx, i.GuildID, actor.UserID, typ, now); err != nil {
			rt.Log.Warn("记搬石公投冷却失败", "err", err)
		}
	}
	say(text)
}

// createOrMerge 同一条消息同类投票已有：同一人发起过就提示，不同人就合并（结束了的也算）。
func (m *Module) createOrMerge(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, typ string, msg *discordgo.Message,
	chID string, early bool, desc string, now time.Time) (string, bool) {
	st := storeOf(rt)
	uid := i.Member.User.ID
	id := voteID(i.GuildID, msg.ID, typ)
	old, err := st.vote(ctx, id)
	if err != nil {
		return "❌ 处理请求时出现错误，请稍后重试。", false
	}
	if old != nil {
		switch old.Status {
		case statusCompleted:
			return "❌ 这条消息的同类投票已经结束了，同一条消息只能投一次。", false
		case statusFailed:
			return "❌ 这条消息投过同类投票，但当时没执行成，不能再投了；需要处理请联系管理组。", false
		}
		if old.InitiatorID == uid || slices.Contains(old.Initiators, uid) {
			return "✅ 您已经对这个消息发起过相同的投票了。", false
		}
		if err := st.addInitiator(ctx, old, uid); err != nil {
			return "❌ 处理请求时出现错误，请稍后重试。", false
		}
		return "✅ 已合并到现有的投票中。", false
	}
	r := rulesOf(rt)
	v := &Vote{
		ID: id, GuildID: i.GuildID, ChannelID: i.ChannelID, TargetChannelID: chID, TargetMessageID: msg.ID, TargetUserID: msg.Author.ID,
		Type: typ, InitiatorID: uid, Initiators: []string{uid}, StartAt: now, EndAt: now.Add(r.voteDuration()), Status: statusActive,
		TargetExists: true, AnnChannelID: i.ChannelID,
	}
	if typ == typeSerious {
		v.EarlyDelete, v.OriginalDesc = early, strings.TrimSpace(desc)
		v.SeriousBase = r.seriousBase(now) // 门槛和近 15 天次数在发起时冻结
		v.InitialPrev, _ = st.seriousCount(ctx, i.GuildID, msg.Author.ID, id, now)
	}
	if err := st.insertVote(ctx, v); err != nil {
		return "❌ 处理请求时出现错误，请稍后重试。", false
	}
	_ = rt.Store.Log(ctx, v.ID, uid, "selfmod_vote_started", map[string]string{"type": typ, "target": msg.Author.ID, "message": v.URL()})
	m.announce(ctx, rt, v, now)
	return "✅ 投票已启动。", true
}

func (m *Module) announce(ctx context.Context, rt *core.Runtime, v *Vote, now time.Time) {
	users := map[string]bool{}
	_, _ = reactors(ctx, rt, v.TargetChannelID, v.TargetMessageID, v.Type, users)
	count := filterVoters(ctx, rt, v, users, now)
	conflict := ""
	if others, _ := storeOf(rt).activeOn(ctx, v.GuildID, v.TargetMessageID); len(others) > 0 {
		for _, o := range others {
			if (v.Type == typeDelete) != (o.Type == typeDelete) {
				conflict = o.Type
			}
		}
	}
	e := rulesOf(rt).startEmbed(v, count, conflict, now)
	e.Footer.Text += rt.VoterRuleText(v.GuildID)
	msg, err := rt.S.ChannelMessageSendComplex(v.ChannelID, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{e}, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx))
	if err != nil {
		rt.Log.Warn("发搬石公投公告失败", "vote", v.ID, "err", core.ExplainError(err))
		return
	}
	if err := rt.S.MessageReactionAdd(msg.ChannelID, msg.ID, voteEmoji(v.Type)); err != nil {
		rt.Log.Warn("给搬石公投公告加反应失败", "err", core.ExplainError(err))
	}
	v.AnnChannelID, v.AnnMessageID = msg.ChannelID, msg.ID
	if err := storeOf(rt).saveVote(ctx, v); err != nil {
		rt.Log.Warn("保存搬石公投公告失败", "vote", v.ID, "err", err)
	}
}

// ---- 我的冷却 ----

func (m *Module) cmdCooldown(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	rt.Defer(i)
	st := storeOf(rt)
	now := time.Now()
	var b strings.Builder
	b.WriteString("**🕐 您的冷却状态**\n\n")
	for _, row := range []struct{ typ, icon string }{{typeDelete, "🗑️"}, {typeMute, "🔇"}, {typeSerious, "🚨"}} {
		cd := cooldownOf(settingsOf(rt, i.GuildID).Cooldowns(), row.typ)
		last, _ := st.lastUsed(ctx, i.GuildID, i.Member.User.ID, row.typ)
		b.WriteString(cooldownLine(row.icon, cooldownLabel(row.typ), cd, last, now))
	}
	rt.ReplyEphemeral(i, b.String())
}

func cooldownLine(icon, label string, cd time.Duration, last, now time.Time) string {
	if cd <= 0 {
		return fmt.Sprintf("%s **%s：** 无冷却限制\n", icon, label)
	}
	if left := cooldownLeft(cd, last, now); left > 0 {
		return fmt.Sprintf("%s **%s：** ❌ 冷却中，还需等待 **%s**\n", icon, label, hm(left))
	}
	return fmt.Sprintf("%s **%s：** ✅ 可以使用\n", icon, label)
}

// ---- 归档查看权限 ----

func (m *Module) cmdArchiveView(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, op string) {
	role := rt.Cfg.SelfMod.ArchiveViewRole
	if role == "" || rt.Cfg.SelfMod.Guild != i.GuildID {
		rt.ReplyEphemeral(i, "❌ **未设置归档查看身份组**\n\n服务器管理员尚未设置归档查看身份组，请联系管理员进行设置。")
		return
	}
	if op != opAdd && op != opRemove {
		rt.ReplyEphemeral(i, "❌ 未知的操作。")
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindArchiveView, RoleID: role, Extra: map[string]string{"op": op}})
}

// ---- 配置 ----

// configText 配置面板的文字。set 是现在生效的可改设置（频道、冷却、时限）。
func configText(cfg *config.Config, set Settings, now time.Time) string {
	s := cfg.SelfMod
	if !s.Enabled() {
		return "❌ 该服务器未配置自助管理功能。"
	}
	r := rules{}
	if s.Test != nil {
		r = rules{Test: s.Test.Threshold, Duration: s.Test.VoteDuration.D()}
	}
	var b strings.Builder
	b.WriteString("**⚙️ 搬石公投配置**\n频道、冷却、消息时间限制可以用下面的选择器和按钮改，马上生效，BOT监控室会留记录；发起身份组、门槛写在配置文件里。\n\n")
	for _, k := range []string{kindDelete, kindMute} {
		roles, _ := grantSummary(cfg, k)
		fmt.Fprintf(&b, "**%s：** 身份组 %s\n", config.ActionLabel(k), orNone(roles, "<@&%s>"))
	}
	fmt.Fprintf(&b, "**冷却：** 删除 %s · 禁言 %s · 严肃禁言 %s\n", limitShort(set.Delete), limitShort(set.Mute), limitShort(set.Serious))
	if set.MaxAge > 0 {
		fmt.Fprintf(&b, "**消息时间限制：** %s\n", limitText(set.MessageMaxAge()))
	} else {
		b.WriteString("**消息时间限制：** 无\n")
	}
	fmt.Fprintf(&b, "**来源：** %s\n", sourceText(set))
	if s.ArchiveChannel != "" {
		fmt.Fprintf(&b, "**归档频道：** <#%s>\n", s.ArchiveChannel)
	} else {
		b.WriteString("**归档频道：** 未设置（被删的消息不归档）\n")
	}
	if s.ArchiveViewRole != "" {
		fmt.Fprintf(&b, "**归档查看身份组：** <@&%s>\n", s.ArchiveViewRole)
	}
	fmt.Fprintf(&b, "\n**门槛（%s）：** 删除 %d 个⚠️；禁言 %d 个🚫起（%d 分钟，每多 1 票 +%d 分钟）；严肃禁言 %d 个🚫，时长依次 3、6、12、24、48、72 小时；投票 %s\n",
		timeMode(now), r.deleteThreshold(now), r.muteThreshold(now), muteBaseMin, mutePerVoteMin, r.seriousBase(now), config.HumanDuration(r.voteDuration()))
	if s.Test != nil {
		b.WriteString("⚠️ 现在是测试模式（self_moderation.test），门槛不是线上的值。\n")
	}
	// 频道放最后：名单长了只截掉频道，不截掉上面的设置
	b.WriteString("\n")
	if len(configScope(cfg)) == 0 {
		b.WriteString("**频道：** 全服（能力表没限频道，下面的名单不起作用）\n")
	} else if len(set.Channels) == 0 {
		b.WriteString("**频道：** ⚠️ 名单是空的，哪个频道都不能发起\n")
	} else {
		fmt.Fprintf(&b, "**频道（%d 个）：** %s\n", len(set.Channels), orNone(set.Channels, "<#%s>"))
	}
	return truncRunes(b.String(), 1900)
}

// grantSummary 能力表里哪些身份组有这个动作、限在哪些频道。
func grantSummary(cfg *config.Config, kind string) (roles, scope []string) {
	for _, g := range cfg.Grants {
		rule, ok := g.Actions[kind]
		if !ok {
			continue
		}
		for _, r := range g.Roles {
			if !slices.Contains(roles, r) {
				roles = append(roles, r)
			}
		}
		for _, c := range rule.Scope {
			if !slices.Contains(scope, c) {
				scope = append(scope, c)
			}
		}
	}
	return roles, scope
}

func orNone(ids []string, f string) string {
	if len(ids) == 0 {
		return "无"
	}
	out := make([]string, len(ids))
	for n, id := range ids {
		out[n] = fmt.Sprintf(f, id)
	}
	return strings.Join(out, " ")
}

// ---- 黑名单 ----

func (m *Module) cmdBlacklist(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	if !rt.CheckOnly(ctx, i, &core.Action{ID: core.NewID(), Kind: kindConfig}) {
		return
	}
	st := storeOf(rt)
	now := time.Now()
	uid := o.ID(optUser)
	me := i.Member.User.ID
	switch o.String(optOp) {
	case "add":
		if uid == "" {
			rt.ReplyEphemeral(i, "❌ 请填「用户」。")
			return
		}
		if u := resolvedUser(i, uid); u != nil && u.Bot {
			rt.ReplyEphemeral(i, "❌ 不能将机器人添加到黑名单。")
			return
		}
		if uid == me {
			rt.ReplyEphemeral(i, "❌ 不能将自己添加到黑名单。")
			return
		}
		days := int(o.Int(optDays))
		e := banEntry{UserID: uid, BannedAt: now, BannedBy: me, Reason: strings.TrimSpace(o.String(optReason))}
		if days > 0 {
			e.ExpiresAt = now.AddDate(0, 0, days)
		}
		if err := st.ban(ctx, i.GuildID, e); err != nil {
			rt.ReplyEphemeral(i, "❌ 添加用户到黑名单时出错，请稍后重试。")
			return
		}
		rt.AuditIn(i.GuildID, logKey, fmt.Sprintf("🚷 **搬石公投黑名单 添加** · <@%s> · 执行人 <@%s> · %s · 原因：%s", uid, me, banLength(days), orDash(e.Reason)))
		rt.ReplyEphemeral(i, addedText(uid, me, days, e))
	case "remove":
		if uid == "" {
			rt.ReplyEphemeral(i, "❌ 请填「用户」。")
			return
		}
		ok, err := st.unban(ctx, i.GuildID, uid)
		switch {
		case err != nil:
			rt.ReplyEphemeral(i, "❌ 从黑名单移除用户时出错，请稍后重试。")
		case !ok:
			rt.ReplyEphemeral(i, fmt.Sprintf("❌ 用户 <@%s> 不在黑名单中。", uid))
		default:
			rt.AuditIn(i.GuildID, logKey, fmt.Sprintf("✅ **搬石公投黑名单 移除** · <@%s> · 执行人 <@%s>", uid, me))
			rt.ReplyEphemeral(i, fmt.Sprintf("✅ **已将用户从自助管理黑名单移除**\n\n**用户：** <@%s> (%s)\n**执行人：** <@%s>\n\n该用户现在可以正常使用自助管理功能。", uid, uid, me))
		}
	case "list":
		list, err := st.blacklist(ctx, i.GuildID)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ 查看黑名单时出错，请稍后重试。")
			return
		}
		rt.ReplyEphemeral(i, listText(list, now))
	case "clean":
		n, err := st.cleanBlacklist(ctx, i.GuildID, now)
		switch {
		case err != nil:
			rt.ReplyEphemeral(i, "❌ 清理过期条目时出错，请稍后重试。")
		case n > 0:
			rt.ReplyEphemeral(i, fmt.Sprintf("✅ 已清理 %d 个过期的黑名单条目。", n))
		default:
			rt.ReplyEphemeral(i, "✅ 没有需要清理的过期条目。")
		}
	default:
		rt.ReplyEphemeral(i, "❌ 未知的操作。")
	}
}

func resolvedUser(i *discordgo.InteractionCreate, id string) *discordgo.User {
	d := i.ApplicationCommandData()
	if d.Resolved != nil && d.Resolved.Users != nil {
		return d.Resolved.Users[id]
	}
	return nil
}

func banLength(days int) string {
	if days > 0 {
		return fmt.Sprintf("%d 天", days)
	}
	return "永久"
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func addedText(uid, by string, days int, e banEntry) string {
	s := fmt.Sprintf("✅ **已将用户添加到自助管理黑名单**\n\n**用户：** <@%s> (%s)\n**执行人：** <@%s>\n", uid, uid, by)
	if days > 0 {
		s += fmt.Sprintf("**时长：** %d 天\n**解除时间：** <t:%d:F> (<t:%d:R>)\n", days, e.ExpiresAt.Unix(), e.ExpiresAt.Unix())
	} else {
		s += "**时长：** 永久\n"
	}
	if e.Reason != "" {
		s += "**原因：** " + e.Reason + "\n"
	}
	return s + "\n该用户将无法发起搬石公投（`/搬石公投` 和右键「搬石公投」）。\n\n该用户的投票（表情反应）也将不被计入统计。"
}

func listText(list []*banEntry, now time.Time) string {
	var b strings.Builder
	active, expired := 0, 0
	for _, e := range list {
		if !e.activeAt(now) {
			expired++
			continue
		}
		active++
		fmt.Fprintf(&b, "<@%s> (%s)\n  • 封禁时间: <t:%d:R>\n", e.UserID, e.UserID, e.BannedAt.Unix())
		if e.ExpiresAt.IsZero() {
			b.WriteString("  • 解除时间: 永久\n")
		} else {
			fmt.Fprintf(&b, "  • 解除时间: <t:%d:R>\n", e.ExpiresAt.Unix())
		}
		if e.Reason != "" {
			fmt.Fprintf(&b, "  • 原因: %s\n", e.Reason)
		}
		b.WriteString("\n")
	}
	if active == 0 && expired == 0 {
		return "✅ 当前服务器的自助管理黑名单为空。"
	}
	s := fmt.Sprintf("📋 **自助管理黑名单** (共 %d 人)\n\n", active) + b.String()
	if expired > 0 {
		s += fmt.Sprintf("\n💡 提示：有 %d 个已过期的条目，使用 `/管理 搬石公投 黑名单 操作:清理过期` 清理。", expired)
	}
	if utf8Len(s) > 1900 {
		s = truncRunes(s, 1900) + "\n\n... (列表过长，已截断)"
	}
	return s
}

func utf8Len(s string) int { return len([]rune(s)) }

// ---- 回应 ----

func respond(rt *core.Runtime, i *discordgo.InteractionCreate, typ discordgo.InteractionResponseType, data *discordgo.InteractionResponseData) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: typ, Data: data}); err != nil {
		rt.Log.Warn("回应交互失败", "err", core.ExplainError(err))
	}
}

// deferReply 先回「处理中」：只有自己看得到的选择面板上的按钮、从它弹出的表单，改那条面板；
// 指令、TPB 旧面板（公开消息）上的按钮和表单，新开一条只有自己看得到的。
func deferReply(rt *core.Runtime, i *discordgo.InteractionCreate) {
	typ := discordgo.InteractionResponseDeferredChannelMessageWithSource
	if i.Message != nil && i.Message.Flags&discordgo.MessageFlagsEphemeral != 0 &&
		(i.Type == discordgo.InteractionMessageComponent || i.Type == discordgo.InteractionModalSubmit) {
		typ = discordgo.InteractionResponseDeferredMessageUpdate
	}
	respond(rt, i, typ, &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral})
}

func editReply(rt *core.Runtime, i *discordgo.InteractionCreate, text string) {
	empty := []discordgo.MessageComponent{}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Components: &empty,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("改回复失败", "err", core.ExplainError(err))
	}
}
