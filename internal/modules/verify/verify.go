// Package verify 是答题验证。
//
// 成员这边只有面板按钮：验证面板（中文、英文各一条）上点「开始答题」答题，全对发「缓冲区」
// （buffer_mode）或「已验证」；状态查询面板上点「查看我的状态」看缓冲区还剩多久，期满就自助升级。
// 缓冲区期满由后台每小时自动升级为已验证。连续答错到上限后要冷却一段时间才能再答。
//
// 管理只有一条斜杠指令 /验证（子指令名沿用 Main）。设置和题库写在配置文件的 verify 里。
// 新成员没有任何身份组，能力表认不出他们，所以答对发组、到期升级和 roles 模块的自动收回一样由 bot 直接做，
// 写操作日志（oplog），暂停开关打开时不做。管理指令走能力表：verify_admin、verify_query、verify_reset。
// 「答题处罚」不在这里（由另外的 bot 处理）。
package verify

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	cmdName = "验证"

	subCreateQuiz   = "创建答题按钮"
	subCreateStatus = "创建状态查询按钮"
	subUpStatus     = "自动升级状态"
	subUpPause      = "暂停自动升级"
	subUpResume     = "恢复自动升级"
	subQuery        = "查询成员状态"
	subManual       = "手动升级检查"
	subBank         = "查看题库"
	subReset        = "重置成员"

	optChannel = "频道"
	optMember  = "成员"
	optPage    = "页码"
	optReason  = "原因"

	kindAdmin = "verify_admin"
	kindQuery = "verify_query"
	kindReset = "verify_reset"

	// 每次自动升级最多查多少人（每人要实时查一次成员）
	upgradeBatch = 1000
	bankPerPage  = 8
)

func init() {
	core.Register(kindAdmin, checkHandler{desc: "管理答题验证"})
	core.Register(kindQuery, checkHandler{desc: "查询成员答题状态"})
	core.Register(kindReset, resetHandler{})
}

type Module struct{ core.Base }

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "verify" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	member := &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: optMember, Description: "要查询的成员", Required: true}
	return []*discordgo.ApplicationCommand{{
		Name:                     cmdName,
		Description:              "答题验证相关命令",
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageRoles),
		Options: []*discordgo.ApplicationCommandOption{
			sub(subCreateQuiz, "在指定频道创建答题引导消息和按钮", &discordgo.ApplicationCommandOption{
				Type: discordgo.ApplicationCommandOptionChannel, Name: optChannel, Description: "要创建按钮的频道", Required: true,
				ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText},
			}),
			sub(subCreateStatus, "在当前频道创建一个状态查询按钮，用户可自助查看缓冲区剩余时间"),
			sub(subUpStatus, "查看本服务器自动升级功能状态"),
			sub(subUpPause, "暂停本服务器的自动升级功能"),
			sub(subUpResume, "恢复本服务器的自动升级功能"),
			sub(subQuery, "查询指定成员的答题状态和缓冲区剩余时间", member),
			sub(subManual, "立即执行一次自动升级检查"),
			sub(subBank, "查看答题验证题库", &discordgo.ApplicationCommandOption{
				Type: discordgo.ApplicationCommandOptionInteger, Name: optPage, Description: "第几页，默认第 1 页", MinValue: ptr(1.0),
			}),
			sub(subReset, "清除成员的答题冷却和连续答错次数", &discordgo.ApplicationCommandOption{
				Type: discordgo.ApplicationCommandOptionUser, Name: optMember, Description: "要重置的成员", Required: true,
			}, &discordgo.ApplicationCommandOption{
				Type: discordgo.ApplicationCommandOptionString, Name: optReason, Description: "原因（写进日志）", MaxLength: 200,
			}),
		},
	}}
}

func ptr[T any](v T) *T { return &v }

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand || i.ApplicationCommandData().Name != cmdName {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "❌ 只能在服务器中使用此命令")
		return true
	}
	sub, o := core.Options(i)
	v := rt.Cfg.VerifySettings(i.GuildID)
	if sub == subReset {
		if v == nil {
			rt.ReplyEphemeral(i, "❌ 这个服务器没有开答题验证（配置文件里没有 verify）。")
			return true
		}
		target := o.ID(optMember)
		rt.Propose(ctx, i, &core.Action{Kind: kindReset, Targets: []string{target}, Reason: strings.TrimSpace(o.String(optReason))})
		return true
	}
	kind := kindAdmin
	if sub == subQuery {
		kind = kindQuery
	}
	if !rt.CheckOnly(ctx, i, &core.Action{ID: core.NewID(), Kind: kind}) {
		return true
	}
	if v == nil {
		rt.ReplyEphemeral(i, "❌ 这个服务器没有开答题验证（配置文件里没有 verify）。")
		return true
	}
	switch sub {
	case subCreateQuiz:
		createQuizPanel(rt, i, v, o.ID(optChannel))
	case subCreateStatus:
		createStatusPanel(rt, i)
	case subUpStatus:
		upgradeStatus(ctx, rt, i, v)
	case subUpPause:
		setUpgrade(ctx, rt, i, false)
	case subUpResume:
		setUpgrade(ctx, rt, i, true)
	case subQuery:
		queryMember(ctx, rt, i, v, o.ID(optMember))
	case subManual:
		manualUpgrade(ctx, rt, i, v)
	case subBank:
		showBank(rt, i, v, int(o.Int(optPage)))
	default:
		rt.ReplyEphemeral(i, "❌ 未知的子指令。")
	}
	return true
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	switch i.Type {
	case discordgo.InteractionMessageComponent:
		id := i.MessageComponentData().CustomID
		switch {
		case id == btnStartZH:
			startQuiz(ctx, rt, i, config.LangZH)
		case id == btnStartEN:
			startQuiz(ctx, rt, i, config.LangEN)
		case id == btnStatus:
			statusCheck(ctx, rt, i)
		case strings.HasPrefix(id, quizPrefix):
			sid, op, arg, ok := parseQuizID(id)
			if !ok {
				updateExpired(rt, i)
				return true
			}
			onQuizButton(ctx, rt, i, sid, op, arg)
		default:
			return false
		}
	case discordgo.InteractionModalSubmit:
		sid, ok := strings.CutPrefix(i.ModalSubmitData().CustomID, modalPrefix)
		if !ok {
			return false
		}
		onFillSubmit(ctx, rt, i, sid)
	default:
		return false
	}
	return true
}

// Start 建表，并启动自动升级（Main 的 _auto_upgrade_task，默认每小时一次）。
func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if err := EnsureSchema(ctx, rt.Store.DB()); err != nil {
		rt.Log.Error("verify 建表失败", "err", err)
		return
	}
	v := &rt.Cfg.Verify
	if !v.Enabled() {
		return
	}
	t := time.NewTicker(v.UpgradeInterval.D())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			autoUpgradeTick(ctx, rt, v)
		}
	}
}

func autoUpgradeTick(ctx context.Context, rt *core.Runtime, v *config.Verify) {
	defer func() {
		if r := recover(); r != nil {
			rt.Log.Error("自动升级时崩溃", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	db := rt.Store.DB()
	_ = purgeSessions(ctx, db, time.Now().Add(-24*time.Hour))
	on, err := autoUpgradeEnabled(ctx, db, v.Guild)
	if err != nil || !on {
		return
	}
	if rt.Paused(ctx) {
		rt.Log.Info("bot 已暂停，跳过自动升级")
		return
	}
	r := runUpgrade(ctx, rt, v, "自动升级：缓冲区期满")
	if r.Upgraded > 0 || r.Failed > 0 {
		rt.Audit(v.Guild, fmt.Sprintf("🔄 **答题验证自动升级** · 升级 %d 人 · 失败 %d 人 · 检查 %d 人", r.Upgraded, r.Failed, r.Checked))
	}
}

type upgradeResult struct{ Checked, Upgraded, Failed int }

// runUpgrade 把缓冲区期满的人升级为已验证。只看本 bot（或导入的 Main 记录）发过缓冲区、还没处理完的人，
// 每人动手前实时查一次身份组。
func runUpgrade(ctx context.Context, rt *core.Runtime, v *config.Verify, reason string) upgradeResult {
	var res upgradeResult
	db, now := rt.Store.DB(), time.Now()
	rows, err := pendingUpgrades(ctx, db, v.Guild, now.Add(-minUpgradeAfter(v)), upgradeBatch)
	if err != nil {
		rt.Log.Error("自动升级：查待升级的人失败", "err", err)
		return res
	}
	for _, p := range rows {
		if ctx.Err() != nil {
			break
		}
		res.Checked++
		mem, err := rt.Member(ctx, v.Guild, p.UserID)
		if err != nil {
			rt.Log.Warn("自动升级：查成员失败", "user", p.UserID, "err", err)
			continue
		}
		if mem == nil {
			_ = clearPending(ctx, db, v.Guild, p.UserID) // 已经不在服务器里
			continue
		}
		inBuf, due := upgradeCheck(v, mem.Roles, now.Sub(p.LastSuccess))
		if !inBuf {
			_ = clearPending(ctx, db, v.Guild, p.UserID) // 已经不在缓冲区（比如管理手动改了）
			continue
		}
		if !due {
			continue
		}
		if err := upgrade(ctx, rt, v, p.UserID, mem.Roles, reason); err != nil {
			res.Failed++
			rt.Log.Warn("自动升级失败", "user", p.UserID, "err", err)
			continue
		}
		res.Upgraded++
	}
	return res
}

// upgrade 加上已验证，摘掉缓冲区和高级缓冲区（Main 的顺序）。
func upgrade(ctx context.Context, rt *core.Runtime, v *config.Verify, uid string, roles []string, reason string) error {
	id := core.NewID()
	opt := core.AuditReason(reason + " 编号 " + id)
	detail := map[string]any{"guild_id": v.Guild, "user_id": uid, "reason": reason}
	err := func() error {
		if !slices.Contains(roles, v.VerifiedRole) {
			if err := rt.S.GuildMemberRoleAdd(v.Guild, uid, v.VerifiedRole, discordgo.WithContext(ctx), opt); err != nil {
				return err
			}
		}
		for _, r := range []string{v.BufferRole, v.UpperBufferRole} {
			if r != "" && slices.Contains(roles, r) {
				if err := rt.S.GuildMemberRoleRemove(v.Guild, uid, r, discordgo.WithContext(ctx), opt); err != nil {
					return err
				}
			}
		}
		return nil
	}()
	if err != nil {
		detail["error"] = err.Error()
		_ = rt.Store.Log(ctx, id, "", "verify_upgrade_failed", detail)
		return errors.New(core.ExplainError(err))
	}
	_ = clearPending(ctx, rt.Store.DB(), v.Guild, uid)
	_ = rt.Store.Log(ctx, id, "", "verify_upgrade", detail)
	return nil
}

// ---- 面板 ----

func quizPanels() []*discordgo.MessageSend {
	return []*discordgo.MessageSend{
		{
			Embeds: []*discordgo.MessageEmbed{{Title: "🎯 答题验证", Color: colorBlue,
				Description: "看完上面的规则，点下面的按钮开始答题。\n答太久按钮失灵的话，再点一次就会换一套新题。"}},
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.Button{Label: "🎯 开始答题", Style: discordgo.PrimaryButton, CustomID: btnStartZH}}}},
		},
		{
			Embeds: []*discordgo.MessageEmbed{{Title: "🎯 Quiz Verification", Color: colorGreen,
				Description: "Read the rules above, then press the button below to start.\nIf the buttons stop working after a while, press it again for a fresh set of questions."}},
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.Button{Label: "🎯 Start Quiz", Style: discordgo.SuccessButton, CustomID: btnStartEN}}}},
		},
	}
}

func statusPanel() *discordgo.MessageSend {
	return &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{Title: "📋 查看我的验证进度", Color: colorBlue,
			Description: "点下面的按钮，看你在缓冲区还要待多久。\n条件已经够了的话，会顺手帮你升级。"}},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "📋 查看我的状态", Style: discordgo.PrimaryButton, CustomID: btnStatus}}}},
	}
}

func createQuizPanel(rt *core.Runtime, i *discordgo.InteractionCreate, v *config.Verify, channelID string) {
	if len(v.Questions) == 0 {
		rt.ReplyEphemeral(i, "❌ 题库没读出来")
		return
	}
	for _, msg := range quizPanels() {
		if _, err := rt.S.ChannelMessageSendComplex(channelID, msg); err != nil {
			rt.ReplyEphemeral(i, "❌ 发送失败："+core.ExplainError(err))
			return
		}
	}
	rt.Audit(i.GuildID, fmt.Sprintf("**发布答题验证面板** · 发起 <@%s> · <#%s>", i.Member.User.ID, channelID))
	rt.ReplyEphemeral(i, fmt.Sprintf("✅ 已在 <#%s> 创建答题按钮", channelID))
}

func createStatusPanel(rt *core.Runtime, i *discordgo.InteractionCreate) {
	if _, err := rt.S.ChannelMessageSendComplex(i.ChannelID, statusPanel()); err != nil {
		rt.ReplyEphemeral(i, "❌ 发送失败："+core.ExplainError(err))
		return
	}
	rt.Audit(i.GuildID, fmt.Sprintf("**发布验证状态查询面板** · 发起 <@%s> · <#%s>", i.Member.User.ID, i.ChannelID))
	rt.ReplyEphemeral(i, "✅ 已在当前频道创建状态查询按钮")
}

// ---- 状态 ----

func replyEmbed(rt *core.Runtime, i *discordgo.InteractionCreate, e *discordgo.MessageEmbed) {
	empty := ""
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &empty, Embeds: &[]*discordgo.MessageEmbed{e},
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("答题验证：回复失败", "err", err)
	}
}

// roleLines 「当前身份组」一栏。
func roleLines(v *config.Verify, roles []string) string {
	var out []string
	if slices.Contains(roles, v.VerifiedRole) {
		out = append(out, fmt.Sprintf("✅ <@&%s>", v.VerifiedRole))
	}
	if v.UpperBufferRole != "" && slices.Contains(roles, v.UpperBufferRole) {
		out = append(out, fmt.Sprintf("🟡 <@&%s>（高级缓冲区）", v.UpperBufferRole))
	}
	if v.BufferRole != "" && slices.Contains(roles, v.BufferRole) {
		out = append(out, fmt.Sprintf("🟠 <@&%s>（缓冲区）", v.BufferRole))
	}
	if len(out) == 0 {
		return "无相关身份组"
	}
	return strings.Join(out, "\n")
}

func field(name, value string, inline bool) *discordgo.MessageEmbedField {
	return &discordgo.MessageEmbedField{Name: name, Value: value, Inline: inline}
}

func successField(t time.Time) *discordgo.MessageEmbedField {
	return field("⏰ 最后答题成功时间", fmt.Sprintf("<t:%d:F> (<t:%d:R>)", t.Unix(), t.Unix()), false)
}

func remainField(label string, after, since time.Duration, done string) *discordgo.MessageEmbedField {
	if since >= after {
		return field(fmt.Sprintf("%s（%s）", label, days(after)), done, true)
	}
	return field(fmt.Sprintf("%s剩余时间（%s）", label, days(after)), formatTD(after-since), true)
}

// memberStatusEmbed 管理查询用（Main 的 /验证 查询成员状态）。
func memberStatusEmbed(v *config.Verify, uid string, roles []string, u userData, now time.Time) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{Title: "📋 成员状态查询", Description: fmt.Sprintf("查询成员：<@%s>", uid), Color: colorBlue}
	e.Fields = append(e.Fields, field("🎭 当前身份组", roleLines(v, roles), false))
	if !u.LastSuccess.IsZero() {
		since := now.Sub(u.LastSuccess)
		e.Fields = append(e.Fields, successField(u.LastSuccess),
			remainField("🟠 缓冲区", v.BufferUpgradeAfter.D(), since, "✅ 已达到升级条件"))
		if v.UpperBufferRole != "" {
			e.Fields = append(e.Fields, remainField("🟡 高级缓冲区", v.UpperBufferUpgradeAfter.D(), since, "✅ 已达到升级条件"))
		}
		e.Fields = append(e.Fields, field("📅 距离答题成功已过", formatTD(since), false))
	} else {
		e.Fields = append(e.Fields, field("⏰ 答题记录", "该成员暂无答题成功记录", false))
	}
	if u.Total > 0 {
		e.Fields = append(e.Fields, field("📊 答题统计", fmt.Sprintf("总尝试次数：%d\n成功：%d | 失败：%d", u.Total, u.Successes, u.Total-u.Successes), false))
	}
	if m := minutesLeft(u.CooldownUntil, now); m > 0 {
		e.Fields = append(e.Fields, field("⏳ 答题冷却", fmt.Sprintf("还要 %d 分钟（可用 /管理 验证 重置成员 清除）", m), false))
	}
	return e
}

func queryMember(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, v *config.Verify, uid string) {
	u, err := getUser(ctx, rt.Store.DB(), i.GuildID, uid)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 查答题记录失败："+err.Error())
		return
	}
	var roles []string
	if mem, err := rt.Member(ctx, i.GuildID, uid); err == nil && mem != nil {
		roles = mem.Roles
	}
	replyEmbed(rt, i, memberStatusEmbed(v, uid, roles, u, time.Now()))
}

// statusCheck 成员点「查看我的状态」（Main 的 _handle_status_check）：在缓冲区且期满就当场升级。
func statusCheck(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	v := rt.Cfg.VerifySettings(i.GuildID)
	if v == nil || i.Member == nil || i.Member.User == nil {
		ephemeral(rt, i, "❌ 系统错误")
		return
	}
	respond(rt, i, discordgo.InteractionResponseDeferredChannelMessageWithSource, &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral})
	uid, roles, now := i.Member.User.ID, i.Member.Roles, time.Now()
	u, err := getUser(ctx, rt.Store.DB(), i.GuildID, uid)
	if err != nil {
		rt.Log.Error("答题验证：查答题记录失败", "err", err)
	}
	e := &discordgo.MessageEmbed{Title: "📋 我的验证状态", Color: colorBlue}
	e.Fields = append(e.Fields, field("🎭 当前身份组", roleLines(v, roles), false))
	if u.LastSuccess.IsZero() {
		e.Fields = append(e.Fields, field("⏰ 答题记录", "暂无答题成功记录", false))
		replyEmbed(rt, i, e)
		return
	}
	since := now.Sub(u.LastSuccess)
	e.Fields = append(e.Fields, successField(u.LastSuccess))
	hasUpper := v.UpperBufferRole != "" && slices.Contains(roles, v.UpperBufferRole)
	hasBuf := v.BufferRole != "" && slices.Contains(roles, v.BufferRole)
	upgraded := false
	tryUpgrade := func(label string, after time.Duration) {
		if since < after {
			e.Fields = append(e.Fields, field(fmt.Sprintf("%s剩余时间（%s）", label, days(after)), formatTD(after-since), false))
			return
		}
		e.Fields = append(e.Fields, field(fmt.Sprintf("%s（%s）", label, days(after)), "✅ 已满足升级条件，正在升级...", false))
		if rt.Paused(ctx) {
			e.Fields = append(e.Fields, field("⚠️ 升级失败", "bot 已暂停，请稍后再试", false))
			return
		}
		if err := upgrade(ctx, rt, v, uid, roles, "自助状态查询升级：缓冲区期满"); err != nil {
			e.Fields = append(e.Fields, field("⚠️ 升级失败", "升级时出错: "+err.Error(), false))
			return
		}
		e.Fields = append(e.Fields, field("🎉 升级成功", "恭喜！您已从缓冲区升级为正式成员！", false))
		e.Color = colorGreen
		upgraded = true
	}
	switch {
	case hasUpper:
		tryUpgrade("🟡 高级缓冲区", v.UpperBufferUpgradeAfter.D())
	case hasBuf:
		tryUpgrade("🟠 缓冲区", v.BufferUpgradeAfter.D())
	default:
		e.Fields = append(e.Fields, remainField("🟠 缓冲区", v.BufferUpgradeAfter.D(), since, "✅ 已达到条件"))
		if v.UpperBufferRole != "" {
			e.Fields = append(e.Fields, remainField("🟡 高级缓冲区", v.UpperBufferUpgradeAfter.D(), since, "✅ 已达到条件"))
		}
	}
	if !upgraded {
		e.Fields = append(e.Fields, field("📅 距离答题成功已过", formatTD(since), false))
	}
	replyEmbed(rt, i, e)
}

// ---- 自动升级开关 ----

func upgradeStatus(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, v *config.Verify) {
	on, err := autoUpgradeEnabled(ctx, rt.Store.DB(), i.GuildID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	name := guildName(rt, i.GuildID)
	e := &discordgo.MessageEmbed{Title: "🔄 自动升级功能状态"}
	if on {
		e.Description, e.Color = fmt.Sprintf("服务器：**%s**\n当前状态：**启用**", name), colorGreen
		e.Fields = []*discordgo.MessageEmbedField{field("📋 功能说明", upgradeExplain(v, "自动升级功能已启用，"), false)}
	} else {
		e.Description, e.Color = fmt.Sprintf("服务器：**%s**\n当前状态：**暂停**", name), colorRed
		e.Fields = []*discordgo.MessageEmbedField{field("⚠️ 功能暂停", "自动升级功能已暂停，用户不会被自动升级。可使用 `/管理 验证 恢复自动升级` 命令重新启用。", false)}
	}
	if n, err := countPending(ctx, rt.Store.DB(), i.GuildID); err == nil {
		e.Fields = append(e.Fields, field("👥 待升级", fmt.Sprintf("%d 人（本 bot 发过缓冲区、还没升级的）", n), false))
	}
	replyEmbed(rt, i, e)
}

func upgradeExplain(v *config.Verify, prefix string) string {
	s := fmt.Sprintf("%s系统会每%s检查缓冲区用户，将答题成功%s后的用户自动升级为正式成员。",
		prefix, strings.TrimPrefix(config.HumanDuration(v.UpgradeInterval.D()), "1 "), days(v.BufferUpgradeAfter.D()))
	if v.UpperBufferRole != "" {
		s += fmt.Sprintf("高级缓冲区为%s。", days(v.UpperBufferUpgradeAfter.D()))
	}
	return s
}

func setUpgrade(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, on bool) {
	db := rt.Store.DB()
	cur, err := autoUpgradeEnabled(ctx, db, i.GuildID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	if cur == on {
		if on {
			rt.ReplyEphemeral(i, "❌ 本服务器的自动升级功能已经在运行中")
		} else {
			rt.ReplyEphemeral(i, "❌ 本服务器的自动升级功能已经是暂停状态")
		}
		return
	}
	if err := setAutoUpgrade(ctx, db, i.GuildID, on); err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	name := guildName(rt, i.GuildID)
	v := rt.Cfg.VerifySettings(i.GuildID)
	var e *discordgo.MessageEmbed
	if on {
		e = &discordgo.MessageEmbed{Title: "▶️ 自动升级功能已恢复", Color: colorGreen,
			Description: fmt.Sprintf("**%s** 的自动升级功能已重新启用，系统将继续自动升级符合条件的用户。", name),
			Fields:      []*discordgo.MessageEmbedField{field("📋 功能说明", upgradeExplain(v, ""), false)}}
	} else {
		e = &discordgo.MessageEmbed{Title: "⏸️ 自动升级功能已暂停", Color: colorOrange,
			Description: fmt.Sprintf("**%s** 的自动升级功能已被暂停，用户将不会被自动升级。", name),
			Fields:      []*discordgo.MessageEmbedField{field("💡 提示", "如需重新启用，请使用 `/管理 验证 恢复自动升级` 命令", false)}}
	}
	what := "暂停"
	if on {
		what = "恢复"
	}
	rt.Audit(i.GuildID, fmt.Sprintf("**%s答题验证自动升级** · 发起 <@%s>", what, i.Member.User.ID))
	replyEmbed(rt, i, e)
}

func manualUpgrade(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, v *config.Verify) {
	on, _ := autoUpgradeEnabled(ctx, rt.Store.DB(), i.GuildID)
	r := runUpgrade(ctx, rt, v, "自动升级：缓冲区期满")
	e := &discordgo.MessageEmbed{Title: "✅ 手动升级检查完成", Color: colorGreen, Fields: []*discordgo.MessageEmbedField{
		field("升级用户数", fmt.Sprint(r.Upgraded), true),
		field("检查用户数", fmt.Sprint(r.Checked), true),
		field("检查时间", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"), false),
	}}
	if r.Failed > 0 {
		e.Fields = append(e.Fields, field("⚠️ 失败", fmt.Sprintf("%d 人升级失败（多半是 bot 身份组不够高），详情见 bot 日志", r.Failed), false))
	}
	if r.Upgraded > 0 {
		e.Fields = append(e.Fields, field("📋 说明", fmt.Sprintf("成功升级了 %d 名用户从缓冲区到正式成员。", r.Upgraded), false))
	} else {
		e.Fields = append(e.Fields, field("📋 说明", fmt.Sprintf("没有找到符合升级条件的用户（答题成功%s以上）。", days(minUpgradeAfter(v))), false))
	}
	if !on {
		e.Description = "⚠️ 本服务器的自动升级功能已暂停，但仍执行此次检查"
	}
	if r.Upgraded > 0 || r.Failed > 0 {
		rt.Audit(i.GuildID, fmt.Sprintf("🔄 **答题验证手动升级检查** · 发起 <@%s> · 升级 %d 人 · 失败 %d 人", i.Member.User.ID, r.Upgraded, r.Failed))
	}
	replyEmbed(rt, i, e)
}

// ---- 题库 ----

var typeLabels = map[string]string{config.QSingle: "单选", config.QMultiple: "多选", config.QFill: "填空"}

// bankEmbed 题库一页（Main 题库管理的列表样式，只读）。
func bankEmbed(v *config.Verify, page int) *discordgo.MessageEmbed {
	total := len(v.Questions)
	pages := max(1, (total+bankPerPage-1)/bankPerPage)
	page = min(max(page, 1), pages)
	e := &discordgo.MessageEmbed{Title: "📚 题库", Color: colorGold,
		Description: fmt.Sprintf("共 **%d** 道题目　|　第 **%d** / **%d** 页　|　每次抽 %d 道\n题库写在配置文件里，改完重启 bot 生效。", total, page, pages, v.QuestionsPerQuiz)}
	for k := (page - 1) * bankPerPage; k < min(total, page*bankPerPage); k++ {
		q := v.Questions[k]
		text := []rune(q.ZhCN.Question)
		if len(text) > 50 {
			text = append(text[:47], []rune("...")...)
		}
		e.Fields = append(e.Fields, field(fmt.Sprintf("#%d  [%s]  答案: %s", k+1, typeLabels[q.QType()], q.Answer), string(text), false))
	}
	return e
}

func showBank(rt *core.Runtime, i *discordgo.InteractionCreate, v *config.Verify, page int) {
	replyEmbed(rt, i, bankEmbed(v, page))
}

func guildName(rt *core.Runtime, guildID string) string {
	if rt.S.State != nil {
		if g, err := rt.S.State.Guild(guildID); err == nil && g != nil {
			return g.Name
		}
	}
	return guildID
}

// ---- 动作 ----

// checkHandler 只用来让管理子指令走能力表检查。
type checkHandler struct{ desc string }

func (checkHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain}, nil
}
func (h checkHandler) Describe(*core.Runtime, *core.Action) []string { return []string{h.desc} }
func (checkHandler) Execute(context.Context, *core.Runtime, *core.Action) (string, error) {
	return "", nil
}

// resetHandler 清除成员的答题冷却、连续答错次数和进行中的答题。
type resetHandler struct{}

func (resetHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	if len(a.Targets) != 1 || a.Targets[0] == "" {
		return policy.Request{}, errors.New("要指定一个成员")
	}
	if rt.Cfg.VerifySettings(a.GuildID) == nil {
		return policy.Request{}, errors.New("这个服务器没有开答题验证")
	}
	t, err := rt.Subject(ctx, a.GuildID, a.Targets[0])
	if err != nil {
		return policy.Request{}, fmt.Errorf("查成员失败：%w", err)
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Targets: []policy.Subject{t}, Channels: chain, Reason: a.Reason}, nil
}

func (resetHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	return []string{fmt.Sprintf("重置 <@%s> 的答题验证：清除答题冷却和连续答错次数（答题记录保留）", a.Targets[0])}
}

func (resetHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if err := resetUser(ctx, rt.Store.DB(), a.GuildID, a.Targets[0], time.Now()); err != nil {
		return "", err
	}
	return fmt.Sprintf("已重置 <@%s> 的答题冷却和连续答错次数，现在可以重新答题。", a.Targets[0]), nil
}
