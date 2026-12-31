package voting

// 通知身份组自助面板（TPB 投票模块里的「投票-设置通知身份组」）：
//
//	管理员 /投票 通知身份组入口（TPB 的 /投票-设置通知身份组 创建入口）→ 频道里出现「🔔 管理我的通知设置」按钮
//	→ 成员点按钮，在只有自己看得到的多选菜单里勾选想要的通知身份组，bot 按勾选加减。
//
// 和 TPB 不同的地方：哪些身份组可以自助领取写在配置文件的 notify_roles 里
// （TPB 的「添加身份组」「移除身份组」子指令改成改配置文件），发入口和成员自助都走能力表。
//
// 入口指令带「身份组」参数时发单个组的专用面板：只讲这一个组，一个按钮，点一下领取、再点一次取消。
//
// 入口按钮和菜单的 custom_id 和 TPB 一样，TPB 发的旧入口切换后还能用。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	subNotifyEntry  = "通知身份组入口"
	subNotifyView   = "查看通知配置"
	kindNotifyPanel = "notify_panel"
	kindNotifySelf  = "notify_role"

	btnNotifyEntry  = "notification_roles_entry"
	selNotifyChoose = "notification_roles_select"
	btnNotifyToggle = "notification_role_toggle:" // 单个组专用面板的按钮，后面接身份组 ID

	optNotifyRole = "身份组"
	extraSingle   = "single" // 从专用面板点的，回复只讲这一个组
)

// notifyOptions 是 /投票 下面通知身份组的两个子指令。
func notifyOptions() []*discordgo.ApplicationCommandOption {
	return []*discordgo.ApplicationCommandOption{
		{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subNotifyEntry, Description: "发通知身份组领取面板", Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionRole, Name: optNotifyRole, Description: "只放一个组"},
		}},
		{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subNotifyView, Description: "查看当前的通知身份组配置"},
	}
}

func roleLabel(rt *core.Runtime, guildID, roleID string) string {
	if rt.S != nil && rt.S.State != nil {
		if r, err := rt.S.State.Role(guildID, roleID); err == nil && r != nil {
			return r.Name
		}
	}
	return rt.Cfg.Name(roleID)
}

// notifyRoleOf 配置里的这个通知身份组，没有返回 nil。
func notifyRoleOf(cfg *config.Config, roleID string) *config.NotifyRole {
	for n := range cfg.NotifyRoles {
		if cfg.NotifyRoles[n].Role == roleID {
			return &cfg.NotifyRoles[n]
		}
	}
	return nil
}

func handleNotifyCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	sub, o := core.Options(i)
	switch sub {
	case subNotifyEntry:
		if len(rt.Cfg.NotifyRoles) == 0 {
			rt.ReplyEphemeral(i, "❌ 请先添加至少一个通知身份组（写在配置文件的 notify_roles 里）")
			return
		}
		role := o.ID(optNotifyRole)
		if role != "" && notifyRoleOf(rt.Cfg, role) == nil {
			rt.ReplyEphemeral(i, "❌ 这个组不是通知身份组（要先写进配置文件的 notify_roles）")
			return
		}
		rt.Propose(ctx, i, &core.Action{Kind: kindNotifyPanel, RoleID: role})
	case subNotifyView:
		if !rt.CheckOnly(ctx, i, &core.Action{Kind: kindNotifyPanel}) {
			return
		}
		embeds := []*discordgo.MessageEmbed{notifyConfigEmbed(rt, i.GuildID)}
		empty := ""
		if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &empty, Embeds: &embeds,
			AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
			rt.Log.Warn("回应交互失败", "err", err)
		}
	default:
		rt.ReplyEphemeral(i, "❌ 操作失败，请稍后重试")
	}
}

func notifyConfigEmbed(rt *core.Runtime, guildID string) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{Title: "📊 通知身份组配置", Color: colorOpen, Timestamp: time.Now().Format(time.RFC3339)}
	if len(rt.Cfg.NotifyRoles) == 0 {
		e.Description = "❌ 暂未配置任何通知身份组"
		return e
	}
	var parts []string
	for n, r := range rt.Cfg.NotifyRoles {
		parts = append(parts, fmt.Sprintf("%d. **%s** (ID: %s)\n   📝 %s", n+1, roleLabel(rt, guildID, r.Role), r.Role, r.Description))
	}
	e.Description = truncate(strings.Join(parts, "\n\n"), 4000)
	e.Fields = []*discordgo.MessageEmbedField{{Name: "📈 统计信息", Value: fmt.Sprintf("总身份组数量: %d\n要增减请改配置文件的 notify_roles。", len(rt.Cfg.NotifyRoles))}}
	return e
}

// notifyPanelHandler 是 notify_panel：在频道里发通知身份组入口。
type notifyPanelHandler struct{}

func (notifyPanelHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain}, nil
}

func (notifyPanelHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	if a.RoleID != "" {
		return []string{fmt.Sprintf("在 <#%s> 发 <@&%s> 的专用领取面板（只有这一个组）", a.ChannelID, a.RoleID)}
	}
	return []string{fmt.Sprintf("在 <#%s> 创建通知身份组获取入口（%d 个身份组）", a.ChannelID, len(rt.Cfg.NotifyRoles))}
}

// singlePanel 单个通知身份组的专用面板。
func singlePanel(name string, r *config.NotifyRole) *discordgo.MessageSend {
	return &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{
			Title:       truncate("🔔 "+name, 256),
			Description: truncate(r.Description, 3900) + "\n\n点下面的按钮领取，再点一次取消。",
			Color:       colorResult,
		}},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "🔔 领取 / 取消", Style: discordgo.SuccessButton, CustomID: btnNotifyToggle + r.Role},
		}}},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
}

func (notifyPanelHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if a.RoleID != "" {
		r := notifyRoleOf(rt.Cfg, a.RoleID)
		if r == nil {
			return "", errors.New("这个组不是通知身份组（notify_roles）")
		}
		if _, err := rt.S.ChannelMessageSendComplex(a.ChannelID, singlePanel(roleLabel(rt, a.GuildID, r.Role), r), discordgo.WithContext(ctx)); err != nil {
			return "", fmt.Errorf("发面板失败：%w", err)
		}
		return "专用领取面板已经发在这个频道了", nil
	}
	if len(rt.Cfg.NotifyRoles) == 0 {
		return "", errors.New("配置文件里还没有通知身份组（notify_roles）")
	}
	var lines []string
	for _, r := range rt.Cfg.NotifyRoles {
		lines = append(lines, fmt.Sprintf("• **%s** - %s", roleLabel(rt, a.GuildID, r.Role), r.Description))
	}
	_, err := rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{
			Title:       "🔔 通知身份组自助获取",
			Description: "点击下方按钮来选择您想要接收的通知类型",
			Color:       colorResult,
			Fields:      []*discordgo.MessageEmbedField{{Name: "📋 可选择的通知身份组", Value: truncate(strings.Join(lines, "\n"), 1024)}},
			Footer:      &discordgo.MessageEmbedFooter{Text: "您可以随时更改您的通知设置"},
			Timestamp:   time.Now().Format(time.RFC3339),
		}},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "🔔 管理我的通知设置", Style: discordgo.SuccessButton, CustomID: btnNotifyEntry},
		}}},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("发入口失败：%w", err)
	}
	return "通知身份组入口已创建在当前频道", nil
}

// handleNotifyComponent 处理入口按钮和多选菜单。不是这里的返回 false。
func handleNotifyComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) bool {
	if roleID, ok := strings.CutPrefix(id, btnNotifyToggle); ok {
		toggleNotify(ctx, rt, i, roleID)
		return true
	}
	switch id {
	case btnNotifyEntry:
		openNotify(rt, i)
	case selNotifyChoose:
		chooseNotify(ctx, rt, i)
	default:
		return false
	}
	return true
}

func openNotify(rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	list := rt.Cfg.NotifyRoles
	if len(list) == 0 {
		rt.ReplyEphemeral(i, "❌ 暂时没有可选择的通知身份组")
		return
	}
	if len(list) > 25 {
		list = list[:25] // 下拉菜单最多 25 项
	}
	zero := 0
	menu := discordgo.SelectMenu{CustomID: selNotifyChoose, Placeholder: "选择您想要的通知身份组...", MinValues: &zero, MaxValues: len(list)}
	var mine []string
	for _, r := range list {
		has := slices.Contains(i.Member.Roles, r.Role)
		name := roleLabel(rt, i.GuildID, r.Role)
		if has {
			mine = append(mine, "• "+name)
		}
		menu.Options = append(menu.Options, discordgo.SelectMenuOption{
			Label: truncate(name, 100), Description: truncate(r.Description, 100), Value: r.Role, Default: has,
		})
	}
	e := &discordgo.MessageEmbed{
		Title:       "🔔 管理您的通知设置",
		Description: "**选择您想要接收通知的身份组：**\n您可以随时在下方菜单中修改您的选择。",
		Color:       colorOpen,
		Timestamp:   time.Now().Format(time.RFC3339),
	}
	if len(mine) > 0 {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "✅ 您当前拥有的通知身份组", Value: truncate(strings.Join(mine, "\n"), 1024)})
	} else {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "📭 通知状态", Value: "您当前没有任何通知身份组"})
	}
	e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "💡 使用提示",
		Value: "• 选择多个身份组来接收不同类型的通知\n• 取消选择某个身份组将停止接收该类型通知\n• 您的设置会立即生效"})
	respond(rt, i, &discordgo.InteractionResponseData{
		Embeds:     []*discordgo.MessageEmbed{e},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{menu}}},
	})
}

// notifyDiff 按勾选结果算出要加、要减的通知身份组。只动配置里的通知身份组，别的组不碰。
func notifyDiff(cfg []config.NotifyRole, current, selected []string) (add, remove []string) {
	for _, r := range cfg {
		has, want := slices.Contains(current, r.Role), slices.Contains(selected, r.Role)
		switch {
		case want && !has:
			add = append(add, r.Role)
		case has && !want:
			remove = append(remove, r.Role)
		}
	}
	return add, remove
}

func chooseNotify(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	add, remove := notifyDiff(rt.Cfg.NotifyRoles, i.Member.Roles, i.MessageComponentData().Values)
	if len(add) == 0 && len(remove) == 0 {
		rt.ReplyEphemeral(i, "🔔 通知设置\n没有进行任何变更")
		return
	}
	rt.Propose(ctx, i, &core.Action{
		Kind:    kindNotifySelf,
		Targets: []string{i.Member.User.ID},
		Extra:   map[string]string{"add": strings.Join(add, ","), "remove": strings.Join(remove, ",")},
	})
}

// toggleAction 专用面板的按钮：没有这个组就领，有了就取消。
func toggleAction(userID, roleID string, current []string) *core.Action {
	change := "add"
	if slices.Contains(current, roleID) {
		change = "remove"
	}
	return &core.Action{Kind: kindNotifySelf, Targets: []string{userID}, Extra: map[string]string{change: roleID, extraSingle: "1"}}
}

func toggleNotify(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	if notifyRoleOf(rt.Cfg, roleID) == nil {
		rt.ReplyEphemeral(i, "❌ 这个通知身份组现在不能领了")
		return
	}
	rt.Propose(ctx, i, toggleAction(i.Member.User.ID, roleID, i.Member.Roles))
}

func splitIDs(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// notifySelfHandler 是 notify_role：成员给自己加减通知身份组。
type notifySelfHandler struct{}

func notifyChanges(rt *core.Runtime, a *core.Action) (add, remove []string, err error) {
	add, remove = splitIDs(a.Extra["add"]), splitIDs(a.Extra["remove"])
	if len(a.Targets) != 1 || a.Targets[0] != a.ActorID {
		return nil, nil, errors.New("只能改自己的通知身份组")
	}
	for _, id := range append(append([]string{}, add...), remove...) {
		ok := false
		for _, r := range rt.Cfg.NotifyRoles {
			ok = ok || r.Role == id
		}
		if !ok {
			return nil, nil, fmt.Errorf("<@&%s> 不是通知身份组", id)
		}
	}
	return add, remove, nil
}

func (notifySelfHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	if _, _, err := notifyChanges(rt, a); err != nil {
		return policy.Request{}, err
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	// 对象就是发起人自己，不放进 Targets（能力表不让对自己做一般的操作）
	return policy.Request{Channels: chain}, nil
}

func mentionRoles(ids []string) string {
	out := make([]string, len(ids))
	for k, id := range ids {
		out[k] = "<@&" + id + ">"
	}
	return strings.Join(out, " ")
}

func (notifySelfHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	var lines []string
	if s := splitIDs(a.Extra["add"]); len(s) > 0 {
		lines = append(lines, "给自己加上："+mentionRoles(s))
	}
	if s := splitIDs(a.Extra["remove"]); len(s) > 0 {
		lines = append(lines, "给自己摘掉："+mentionRoles(s))
	}
	return lines
}

func (notifySelfHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	add, remove, err := notifyChanges(rt, a)
	if err != nil {
		return "", err
	}
	uid := a.ActorID
	opts := []discordgo.RequestOption{discordgo.WithContext(ctx), core.AuditReason("自助通知身份组 操作编号 " + a.ID)}
	var changes []string
	failed := 0
	for _, id := range add {
		if err := rt.S.GuildMemberRoleAdd(a.GuildID, uid, id, opts...); err != nil {
			failed++
			changes = append(changes, fmt.Sprintf("❌ 添加失败：<@&%s>（%s）", id, core.ExplainError(err)))
			continue
		}
		changes = append(changes, fmt.Sprintf("✅ 添加：<@&%s>", id))
	}
	for _, id := range remove {
		if err := rt.S.GuildMemberRoleRemove(a.GuildID, uid, id, opts...); err != nil {
			failed++
			changes = append(changes, fmt.Sprintf("❌ 移除失败：<@&%s>（%s）", id, core.ExplainError(err)))
			continue
		}
		changes = append(changes, fmt.Sprintf("➖ 移除：<@&%s>", id))
	}
	if failed == len(add)+len(remove) {
		return "", errors.New(strings.Join(changes, "\n"))
	}
	if a.Extra[extraSingle] != "" {
		if len(add) > 0 {
			return "已领取 " + mentionRoles(add) + "，再点一次按钮可以取消。", nil
		}
		return "已取消 " + mentionRoles(remove) + "，之后不再提醒你。", nil
	}
	return "🔔 通知设置已更新\n**变更情况：**\n" + strings.Join(changes, "\n"), nil
}
