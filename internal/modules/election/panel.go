package election

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// /募选管理 配置：配置中心 + 分类子面板。
// 切换分类只是换显示；每一处改动都组成 election_config 动作（改前 → 改后）交给 rt.Propose，确认后才保存。

const (
	cfgPrefix = prefix + "cfg:"

	cfgHub        = cfgPrefix + "hub"
	cfgCatChannel = cfgPrefix + "cat:ch"
	cfgCatRoles   = cfgPrefix + "cat:role"
	cfgCatRules   = cfgPrefix + "cat:rule"
	cfgCatNotify  = cfgPrefix + "cat:notify"
	cfgCatPool    = cfgPrefix + "cat:pool"

	cfgChEntry  = cfgPrefix + "ch:entry"
	cfgChPublic = cfgPrefix + "ch:public"
	cfgChResult = cfgPrefix + "ch:result"
	cfgChAdmin  = cfgPrefix + "ch:admin"

	cfgRoleActive = cfgPrefix + "role:active"
	cfgRoleAdmin  = cfgPrefix + "role:admin"
	cfgRoleNom    = cfgPrefix + "role:nom"
	cfgRoleVote   = cfgPrefix + "role:vote"

	cfgTogPublic  = cfgPrefix + "tog:public"
	cfgTogAdmin   = cfgPrefix + "tog:admin"
	cfgTogConfirm = cfgPrefix + "tog:confirm"
	cfgTogTie     = cfgPrefix + "tog:tie"
	cfgTogPoll    = cfgPrefix + "tog:poll"

	cfgWeights      = cfgPrefix + "w"
	cfgWeightsModal = cfgPrefix + "wm"
	cfgOldBot       = cfgPrefix + "oldbot"
	cfgConfigID     = cfgPrefix + "cid"
	cfgConfigIDForm = cfgPrefix + "cidm"
	cfgAPI          = cfgPrefix + "api"
	cfgAPIForm      = cfgPrefix + "apim"

	fWeightPublic = "w_public"
	fWeightAdmin  = "w_admin"
	fConfigID     = "config_id"
	fAPIBase      = "api_base"
	fAPIGuild     = "api_guild"
	fAPIField     = "api_field"
	fAPIInterval  = "api_interval"
)

func canConfig(rt *core.Runtime, actor policy.Subject) bool {
	return rt.Policy.Can(actor, KindConfig) || rt.Cfg.IsSuper(actor.UserID)
}

func summary(s Settings) string {
	token := "⛔ 未设置（将回退到解析频道名单）"
	if apiToken() != "" {
		token = "✅ Token 已设置（环境变量）"
	}
	base := "_由环境变量提供或未设置_"
	if s.APIBaseURL != "" {
		base = "`" + s.APIBaseURL + "`"
	} else if os.Getenv(envAPIBase) != "" {
		base = "_环境变量 " + envAPIBase + "_"
	}
	all := func(v string) string {
		if v == "" {
			return "全部"
		}
		return "`" + v + "`"
	}
	guild := ".env 或当前服务器"
	if s.APIGuildID != "" {
		guild = "`" + s.APIGuildID + "`"
	}
	poll := "关闭"
	if s.PollEnabled {
		poll = fmt.Sprintf("✅ 每 %d 分钟", s.PollIntervalMinutes)
	}
	old := "_未设置_"
	if s.OldBotID != "" {
		old = "<@" + s.OldBotID + ">"
	}
	return cut(strings.Join([]string{
		"## 🗳️ 募选配置", "",
		"**频道**",
		"• 入口（空位需求/自荐）：" + chMention(s.EntryChannelID),
		"• 大众投票：" + chMention(s.PublicVoteChannelID),
		"• 结果公示：" + chMention(s.ResultChannelID),
		"• 管理内投频道：" + chList(s.AdminVoteChannelIDs), "",
		"**身份组**",
		"• 大众投票资格：" + roleList(s.ActiveRoleIDs),
		"• 管理投票资格：" + roleList(s.AdminVoteRoleIDs),
		"• 募选管理权限：看配置文件的能力表（election_manage 等），这里不设", "",
		"**通知**",
		"• 自荐开放通知：" + roleList(s.NominateNotifyRoleIDs),
		"• 投票开始通知：" + roleList(s.VoteNotifyRoleIDs), "",
		"**规则**",
		fmt.Sprintf("• 大众投票：%s　管理投票：%s", onOff(s.EnablePublic, "✅ 启用", "⛔ 关闭"), onOff(s.EnableAdmin, "✅ 启用", "⛔ 关闭")),
		fmt.Sprintf("• 权重（大众:管理）：%s : %s", fmtWeight(s.WeightPublic), fmtWeight(s.WeightAdmin)),
		"• 结算二次确认：" + onOff(s.RequireConfirm, "✅ 需要", "否（自动公示）"),
		"• 并列规则：" + tieLabel(s.TieBreak), "",
		"**候选池对接**",
		"• 候选池 API：" + token,
		"• API 地址：" + base,
		"• config_id / 岗位：" + all(s.PoolConfigID) + " / " + all(s.APIFieldName),
		"• API guild：" + guild,
		"• 定时自动拉取：" + poll,
		"• 旧 bot（回退方案）：" + old, "",
		"_点下方分类按钮进入编辑；每次改动会先显示改前 → 改后，确认后生效。_",
	}, "\n"), 2000)
}

func btn(id, labelText string, style discordgo.ButtonStyle) discordgo.Button {
	return discordgo.Button{CustomID: id, Label: labelText, Style: style}
}

func hubComponents() []discordgo.MessageComponent {
	return []discordgo.MessageComponent{row(
		btn(cfgCatChannel, "📺 频道", discordgo.PrimaryButton),
		btn(cfgCatRoles, "👥 身份组", discordgo.PrimaryButton),
		btn(cfgCatRules, "⚙️ 规则", discordgo.PrimaryButton),
		btn(cfgCatNotify, "🔔 通知", discordgo.PrimaryButton),
		btn(cfgCatPool, "🔗 候选池", discordgo.PrimaryButton),
	)}
}

func backRow() discordgo.MessageComponent {
	return row(btn(cfgHub, "⬅️ 返回配置总览", discordgo.SecondaryButton))
}

func channelSelect(id, placeholder string, current []string, maxV int) discordgo.MessageComponent {
	zero := 0
	m := discordgo.SelectMenu{MenuType: discordgo.ChannelSelectMenu, CustomID: id, Placeholder: placeholder, MinValues: &zero, MaxValues: maxV,
		ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText}}
	for _, c := range current {
		if c != "" {
			m.DefaultValues = append(m.DefaultValues, discordgo.SelectMenuDefaultValue{ID: c, Type: discordgo.SelectMenuDefaultValueChannel})
		}
	}
	return row(m)
}

func roleSelect(id, placeholder string, current []string) discordgo.MessageComponent {
	zero := 0
	m := discordgo.SelectMenu{MenuType: discordgo.RoleSelectMenu, CustomID: id, Placeholder: placeholder, MinValues: &zero, MaxValues: 25}
	for _, r := range current {
		m.DefaultValues = append(m.DefaultValues, discordgo.SelectMenuDefaultValue{ID: r, Type: discordgo.SelectMenuDefaultValueRole})
	}
	return row(m)
}

type panelView struct {
	content string
	comps   []discordgo.MessageComponent
}

func one(id string) []string {
	if id == "" {
		return nil
	}
	return []string{id}
}

func channelsPanel(s Settings) panelView {
	return panelView{
		content: strings.Join([]string{
			"**📺 频道设置**（下面四个框从上到下依次是；留空=清除）",
			"1️⃣ 入口频道 —— 发布空位需求、放自荐入口",
			"2️⃣ 大众投票频道 —— 放大众投票器",
			"3️⃣ 结果公示频道 —— 公布当选结果",
			"4️⃣ 管理内投频道 —— 每场在这些频道各开一个子区投票（可多选）",
		}, "\n"),
		comps: []discordgo.MessageComponent{
			channelSelect(cfgChEntry, "1️⃣ 入口频道", one(s.EntryChannelID), 1),
			channelSelect(cfgChPublic, "2️⃣ 大众投票频道", one(s.PublicVoteChannelID), 1),
			channelSelect(cfgChResult, "3️⃣ 结果公示频道", one(s.ResultChannelID), 1),
			channelSelect(cfgChAdmin, "4️⃣ 管理内投频道（可多选）", s.AdminVoteChannelIDs, 25),
			backRow(),
		},
	}
}

func rolesPanel(s Settings) panelView {
	return panelView{
		content: strings.Join([]string{
			"**👥 身份组设置**（下面两个框从上到下，按编号对应）",
			"1️⃣ 大众投票资格 —— 谁能投「大众票」。设成有资格投票的身份组",
			"2️⃣ 管理投票资格 —— 谁能投「管理内部票」。设成管理身份组。",
			"（谁能操作募选看配置文件的能力表，不在这里设。）",
		}, "\n"),
		comps: []discordgo.MessageComponent{
			roleSelect(cfgRoleActive, "1️⃣ 大众投票资格", s.ActiveRoleIDs),
			roleSelect(cfgRoleAdmin, "2️⃣ 管理投票资格", s.AdminVoteRoleIDs),
			backRow(),
		},
	}
}

func notifyPanel(s Settings) panelView {
	return panelView{
		content: strings.Join([]string{
			"**🔔 通知设置**（留空=不通知；会真的 @ 到这些身份组）",
			"1️⃣ 自荐开放通知 —— 发起募选时，在入口频道额外发一条 @ 这些身份组，告知有空位可自荐。",
			"2️⃣ 投票开始通知 —— 大众投票开始时，在投票频道额外 @ 这些身份组。",
		}, "\n"),
		comps: []discordgo.MessageComponent{
			roleSelect(cfgRoleNom, "1️⃣ 自荐开放通知", s.NominateNotifyRoleIDs),
			roleSelect(cfgRoleVote, "2️⃣ 投票开始通知", s.VoteNotifyRoleIDs),
			backRow(),
		},
	}
}

func toggleStyle(on bool) discordgo.ButtonStyle {
	if on {
		return discordgo.SuccessButton
	}
	return discordgo.SecondaryButton
}

func rulesPanel(s Settings) panelView {
	tie := "大众"
	if s.TieBreak == TieAdmin {
		tie = "管理"
	}
	return panelView{
		content: "**⚙️ 规则设置**\n两票都启用时按各自得票率加权；只启用一种则该种占 100%。",
		comps: []discordgo.MessageComponent{
			row(btn(cfgTogPublic, "大众投票："+onOff(s.EnablePublic, "开", "关"), toggleStyle(s.EnablePublic)),
				btn(cfgTogAdmin, "管理投票："+onOff(s.EnableAdmin, "开", "关"), toggleStyle(s.EnableAdmin))),
			row(btn(cfgTogConfirm, "结算二次确认："+onOff(s.RequireConfirm, "需要", "否"), toggleStyle(s.RequireConfirm)),
				btn(cfgTogTie, "并列优先："+tie, discordgo.SecondaryButton),
				btn(cfgWeights, fmt.Sprintf("权重 %s:%s", fmtWeight(s.WeightPublic), fmtWeight(s.WeightAdmin)), discordgo.PrimaryButton)),
			backRow(),
		},
	}
}

func poolPanel(s Settings) panelView {
	zero := 0
	user := discordgo.SelectMenu{MenuType: discordgo.UserSelectMenu, CustomID: cfgOldBot, Placeholder: "选择旧募选 bot（用于校验名单来源）", MinValues: &zero, MaxValues: 1}
	if s.OldBotID != "" {
		user.DefaultValues = []discordgo.SelectMenuDefaultValue{{ID: s.OldBotID, Type: discordgo.SelectMenuDefaultValueUser}}
	}
	return panelView{
		content: "**🔗 候选池对接**\n" +
			"推荐用 **候选池 API**：在环境变量 `" + envAPIToken + "` 里设好 Token 后，`/募选管理 导入候选池` 直接联网拉名单；发起募选时也会自动拉一次。\n" +
			"「定时拉取」开启后，会按设定间隔用默认 config_id 定期同步（默认关）。\n" +
			"下方「旧 bot」是**回退方案**：未配置 API 时改为解析该 bot 在频道发的名单。",
		comps: []discordgo.MessageComponent{
			row(user),
			row(btn(cfgAPI, "🔌 候选池 API / 间隔", discordgo.PrimaryButton),
				btn(cfgConfigID, "✏️ 默认 config_id", discordgo.SecondaryButton),
				btn(cfgTogPoll, "⏱️ 定时拉取："+onOff(s.PollEnabled, "开", "关"), toggleStyle(s.PollEnabled))),
			backRow(),
		},
	}
}

func openConfig(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	if !canConfig(rt, core.SubjectOf(i.Member)) {
		rt.ReplyEphemeral(i, "❌ 你没有「修改募选配置」的权限")
		return
	}
	s, err := storeOf(rt).settings(ctx, i.GuildID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 读配置失败："+err.Error())
		return
	}
	_ = rt.Store.Log(ctx, core.NewID(), i.Member.User.ID, "query", map[string]any{"kind": KindConfig, "guild": i.GuildID})
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Content: summary(s), Components: hubComponents(), Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: none},
	}); err != nil {
		rt.Log.Warn("发募选配置面板失败", "err", err)
	}
}

func showPanel(rt *core.Runtime, i *discordgo.InteractionCreate, v panelView) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: v.content, Components: v.comps, AllowedMentions: none},
	}); err != nil {
		rt.Log.Warn("切换募选配置面板失败", "err", err)
	}
}

func showModal(rt *core.Runtime, i *discordgo.InteractionCreate, id, title string, inputs ...discordgo.TextInput) {
	var comps []discordgo.MessageComponent
	for _, in := range inputs {
		comps = append(comps, row(in))
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{CustomID: id, Title: title, Components: comps},
	}); err != nil {
		rt.Log.Warn("弹募选配置表单失败", "err", err)
	}
}

func formValues(i *discordgo.InteractionCreate) map[string]string {
	out := map[string]string{}
	for _, c := range i.ModalSubmitData().Components {
		if r, ok := c.(*discordgo.ActionsRow); ok {
			for _, x := range r.Components {
				if ti, ok := x.(*discordgo.TextInput); ok {
					out[ti.CustomID] = strings.TrimSpace(ti.Value)
				}
			}
		}
	}
	return out
}

func first(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

func handleConfigComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	if !canConfig(rt, core.SubjectOf(i.Member)) {
		rt.ReplyEphemeral(i, "❌ 你没有「修改募选配置」的权限")
		return
	}
	before, err := storeOf(rt).settings(ctx, i.GuildID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 读配置失败："+err.Error())
		return
	}
	after := before
	var values []string
	if i.Type == discordgo.InteractionMessageComponent {
		values = i.MessageComponentData().Values
	}
	switch id {
	case cfgHub:
		showPanel(rt, i, panelView{content: summary(before), comps: hubComponents()})
		return
	case cfgCatChannel:
		showPanel(rt, i, channelsPanel(before))
		return
	case cfgCatRoles:
		showPanel(rt, i, rolesPanel(before))
		return
	case cfgCatRules:
		showPanel(rt, i, rulesPanel(before))
		return
	case cfgCatNotify:
		showPanel(rt, i, notifyPanel(before))
		return
	case cfgCatPool:
		showPanel(rt, i, poolPanel(before))
		return
	case cfgWeights:
		showModal(rt, i, cfgWeightsModal, "设置加权比例",
			discordgo.TextInput{CustomID: fWeightPublic, Label: "大众权重（如 0.7）", Style: discordgo.TextInputShort, Value: fmtWeight(before.WeightPublic), Required: true, MaxLength: 10},
			discordgo.TextInput{CustomID: fWeightAdmin, Label: "管理权重（如 0.3）", Style: discordgo.TextInputShort, Value: fmtWeight(before.WeightAdmin), Required: true, MaxLength: 10})
		return
	case cfgConfigID:
		showModal(rt, i, cfgConfigIDForm, "设置 config_id",
			discordgo.TextInput{CustomID: fConfigID, Label: "配置id（旧 bot 命令要填的值）", Style: discordgo.TextInputShort, Value: before.PoolConfigID, MaxLength: 100})
		return
	case cfgAPI:
		showModal(rt, i, cfgAPIForm, "候选池 API 设置",
			discordgo.TextInput{CustomID: fAPIBase, Label: "API 基址（环境变量未填时必填）", Style: discordgo.TextInputShort, Value: before.APIBaseURL, MaxLength: 200},
			discordgo.TextInput{CustomID: fAPIGuild, Label: "guild_id（留空用当前服务器）", Style: discordgo.TextInputShort, Value: before.APIGuildID, MaxLength: 30},
			discordgo.TextInput{CustomID: fAPIField, Label: "岗位名 field_name（可选，精确匹配）", Style: discordgo.TextInputShort, Value: before.APIFieldName, MaxLength: 100},
			discordgo.TextInput{CustomID: fAPIInterval, Label: "定时拉取间隔（分钟，最低 10）", Style: discordgo.TextInputShort, Value: strconv.Itoa(before.PollIntervalMinutes), MaxLength: 6})
		return

	case cfgChEntry:
		after.EntryChannelID = first(values)
	case cfgChPublic:
		after.PublicVoteChannelID = first(values)
	case cfgChResult:
		after.ResultChannelID = first(values)
	case cfgChAdmin:
		after.AdminVoteChannelIDs = dedupe(values)
	case cfgRoleActive:
		after.ActiveRoleIDs = dedupe(values)
	case cfgRoleAdmin:
		after.AdminVoteRoleIDs = dedupe(values)
	case cfgRoleNom:
		after.NominateNotifyRoleIDs = dedupe(values)
	case cfgRoleVote:
		after.VoteNotifyRoleIDs = dedupe(values)
	case cfgOldBot:
		after.OldBotID = first(values)
	case cfgTogPublic:
		after.EnablePublic = !before.EnablePublic
	case cfgTogAdmin:
		after.EnableAdmin = !before.EnableAdmin
	case cfgTogConfirm:
		after.RequireConfirm = !before.RequireConfirm
	case cfgTogTie:
		after.TieBreak = TieAdmin
		if before.TieBreak == TieAdmin {
			after.TieBreak = TiePublic
		}
	case cfgTogPoll:
		after.PollEnabled = !before.PollEnabled
	case cfgWeightsModal:
		f := formValues(i)
		wp, wa, err := ParseWeights(f[fWeightPublic], f[fWeightAdmin])
		if err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return
		}
		after.WeightPublic, after.WeightAdmin = wp, wa
	case cfgConfigIDForm:
		after.PoolConfigID = formValues(i)[fConfigID]
	case cfgAPIForm:
		f := formValues(i)
		after.APIBaseURL, after.APIGuildID, after.APIFieldName = f[fAPIBase], f[fAPIGuild], f[fAPIField]
		// 间隔不合法或空着就保持原值
		if n, err := strconv.Atoi(f[fAPIInterval]); err == nil && n >= MinPollMinutes {
			after.PollIntervalMinutes = n
		}
	default:
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新打开 `/募选管理 配置`。")
		return
	}
	proposeConfig(ctx, rt, i, before, after)
}

func proposeConfig(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, before, after Settings) {
	after = after.normalized()
	d := diffSettings(before, after)
	if len(d) == 0 {
		rt.ReplyEphemeral(i, "ℹ️ 和现在的配置一样，没有要改的。")
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: KindConfig, Extra: map[string]string{
		"before": EncodeSettings(before),
		"after":  EncodeSettings(after),
		"diff":   strings.Join(d, "\n"),
		"detail": cut(strings.Join(d, "；"), 900),
	}})
}

// ---- election_config 动作 ----

type configHandler struct{}

func (configHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	req := policy.Request{Channels: chain}
	cur, err := storeOf(rt).settings(ctx, a.GuildID)
	if err != nil {
		return req, err
	}
	if EncodeSettings(cur) != a.Extra["before"] {
		return req, errors.New("募选配置在你提交之后被别人改过了，请重新打开 `/募选管理 配置`")
	}
	after := DecodeSettings(a.Extra["after"])
	if _, _, err := ParseWeights(fmtWeight(after.WeightPublic), fmtWeight(after.WeightAdmin)); err != nil {
		return req, err
	}
	if u := after.APIBaseURL; u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return req, errors.New("API 基址要 http(s):// 开头")
	}
	return req, nil
}

func (configHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	lines := []string{"修改募选配置（改前 → 改后）："}
	for _, l := range strings.Split(a.Extra["diff"], "\n") {
		lines = append(lines, "• "+l)
	}
	return []string{cut(strings.Join(lines, "\n"), 3500)}
}

func (configHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	after := DecodeSettings(a.Extra["after"])
	if err := storeOf(rt).saveSettings(ctx, a.GuildID, after); err != nil {
		return "", err
	}
	_ = rt.Store.Log(ctx, a.ID, a.ActorID, "election_config_saved", map[string]any{"guild": a.GuildID, "settings": EncodeSettings(after), "at": time.Now().Unix()})
	return "已更新募选配置，马上生效：" + strings.ReplaceAll(a.Extra["diff"], "\n", "；") + "\n（点面板上的「⬅️ 返回配置总览」刷新显示。）", nil
}
