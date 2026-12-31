package contest

// 参赛身份组：审核员 / 管理员给赛事绑一个没有任何权限的装饰身份组，
// 主办人、审核员、管理员在面板上开关「投稿自动发放」、手动发放 / 移除、导出名单。
//
// 面板上的按钮 ID（role_manage_*）为了让旧面板还能点保留不改。手动发放 / 移除用持久的 contest:pick:* 按钮，
// 勾选状态存在内存里（5 分钟）。

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	pickPrefix  = "contest:pick:"
	pickPerPage = 25 // 下拉最多 25 项
	pickTTL     = 5 * time.Minute
)

// roleProblem 参赛身份组能不能由 bot 发：要存在、没有任何权限、排在 bot 最高身份组下面。返回空表示可以。
func roleProblem(ctx context.Context, rt *core.Runtime, guildID, roleID string) string {
	roles, err := rt.S.GuildRoles(guildID, discordgo.WithContext(ctx))
	if err != nil {
		return "读取身份组失败：" + core.ExplainError(err)
	}
	var role *discordgo.Role
	for _, r := range roles {
		if r.ID == roleID {
			role = r
		}
	}
	if role == nil {
		return "绑定的身份组似乎已被删除，请重新绑定一个新的身份组。"
	}
	if reservedRole(ctx, rt, roleID) {
		return fmt.Sprintf("❌ 身份组 `%s` 是职务组、能力表或领取规则里用到的身份组，不能用作参赛身份组。\n\n请选择一个专门的装饰身份组。", role.Name)
	}
	return roleProblemOf(role, roles, botRoles(ctx, rt, guildID))
}

// reservedRole：职务组（ranks）、能力表 grants 里的组、职务互斥/前置组、
// 申请规则（config role_apply 和库里的领取规则）里的组都不能绑成参赛身份组，
// 免得主办人借「手动移除参赛身份组」摘掉别人的职务组。
func reservedRole(ctx context.Context, rt *core.Runtime, roleID string) bool {
	if rt.Cfg != nil && reservedInConfig(rt.Cfg, roleID) {
		return true
	}
	if rt.Store != nil {
		if r, err := rt.Store.RoleRuleOf(ctx, roleID); err == nil && r != nil {
			return true
		}
	}
	return false
}

func reservedInConfig(c *config.Config, roleID string) bool {
	for _, rk := range c.Ranks {
		if slices.Contains(rk.Roles, roleID) {
			return true
		}
	}
	for _, g := range c.Grants {
		if slices.Contains(g.Roles, roleID) {
			return true
		}
	}
	for _, grp := range c.Offices.Exclusive {
		if slices.Contains(grp, roleID) {
			return true
		}
	}
	for k, v := range c.Offices.Prerequisites {
		if k == roleID || slices.Contains(v, roleID) {
			return true
		}
	}
	_, ok := c.RoleApply[roleID]
	return ok
}

func botRoles(ctx context.Context, rt *core.Runtime, guildID string) []string {
	if rt.S.State == nil || rt.S.State.User == nil {
		return nil
	}
	if mem, err := rt.S.State.Member(guildID, rt.S.State.User.ID); err == nil && mem != nil {
		return mem.Roles
	}
	if mem, err := rt.Member(ctx, guildID, rt.S.State.User.ID); err == nil && mem != nil {
		return mem.Roles
	}
	return nil
}

// roleProblemOf 纯函数版（便于测试）。botRoleIDs 为 nil 时不查层级（交给 Discord）。
func roleProblemOf(role *discordgo.Role, all []*discordgo.Role, botRoleIDs []string) string {
	if role.Permissions != 0 {
		return fmt.Sprintf("❌ **身份组权限错误**\n\n身份组 `%s` 包含权限，不能用作参赛者装饰身份组。\n\n请选择一个**没有任何权限**的身份组以确保安全。", role.Name)
	}
	if role.Managed || role.ID == "" {
		return fmt.Sprintf("❌ 身份组 `%s` 由集成管理，不能手动发放。", role.Name)
	}
	if botRoleIDs == nil {
		return ""
	}
	top := 0
	for _, r := range all {
		if slices.Contains(botRoleIDs, r.ID) && r.Position > top {
			top = r.Position
		}
	}
	if top <= role.Position {
		return fmt.Sprintf("❌ **身份组层级错误**\n\n我的身份组层级低于或等于 `%s`，无法管理此身份组。\n\n请在服务器设置中将我的身份组拖到 `%s` 之上。", role.Name, role.Name)
	}
	return ""
}

// bindRole /赛事 绑定身份组（TPB /赛事-绑定比赛身份组）：审核员、管理员。
func (m *Module) bindRole(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string) {
	deferEph(rt, i)
	st := m.store(rt)
	c, err := st.Channel(ctx, i.ChannelID)
	if err != nil {
		editText(rt, i, "❌ 出错了："+err.Error())
		return
	}
	if c == nil {
		editText(rt, i, msgNotContestChannel)
		return
	}
	settings, _ := st.Settings(ctx, i.GuildID)
	if !isReviewer(ctx, rt, i, settings) {
		editText(rt, i, msgRoleBindDenied)
		return
	}
	if why := roleProblem(ctx, rt, i.GuildID, roleID); why != "" {
		editText(rt, i, why)
		return
	}
	if _, err := st.UpdateChannel(ctx, c.ChannelID, func(c *Channel) { c.ParticipantRoleID = roleID }); err != nil {
		editText(rt, i, "❌ 绑定身份组时发生未知错误："+err.Error())
		return
	}
	editText(rt, i, fmt.Sprintf("✅ **绑定成功！**\n\n已将身份组 **<@&%s>** 绑定到本次比赛。\n\n现在您可以使用 `/%s 比赛身份组` 命令来管理身份组的发放。", roleID, CmdName))
	rt.Log.Info("赛事绑定参赛身份组", "channel", c.ChannelID, "role", roleID, "by", userID(i))
}

// rolePanel 管理面板（TPB buildManagementPanel）。
func rolePanel(c *Channel) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	color, mode, toggle := 0xF44336, "🔴 **已禁用** (需要手动发放)", "启用自动发放"
	if c.AutoGrantRole {
		color, mode, toggle = 0x4CAF50, "🟢 **已启用** (新投稿者将自动获得身份组)", "禁用自动发放"
	}
	r := c.ParticipantRoleID
	e := &discordgo.MessageEmbed{Title: "🏆 参赛者身份组管理面板", Color: color,
		Description: fmt.Sprintf("管理比赛的专属身份组的发放和移除。\n\n**当前绑定身份组：** <@&%s> (`%s`)", r, r),
		Fields:      []*discordgo.MessageEmbedField{{Name: "自动发放模式", Value: mode}},
		Footer:      &discordgo.MessageEmbedFooter{Text: "请使用下方按钮进行操作"}}
	return e, []discordgo.MessageComponent{
		row(button("role_manage_grant_list_"+r, "手动发放", discordgo.SuccessButton, false),
			button("role_manage_revoke_list_"+r, "手动移除", discordgo.DangerButton, false),
			button("role_manage_toggle_auto_"+r, toggle, discordgo.SecondaryButton, false)),
		row(button("role_manage_bulk_grant_guide_"+r, "批量发放指南", discordgo.PrimaryButton, false),
			button("role_manage_list_all_"+r, "导出参赛者名单", discordgo.SecondaryButton, false)),
	}
}

// roleChannel 当前频道的赛事记录 + 权限检查（主办人、审核员、管理员）。失败时已回复。
func (m *Module) roleChannel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, deferred bool) *Channel {
	fail := func(s string) {
		if deferred {
			editText(rt, i, s)
		} else {
			reply(rt, i, s)
		}
	}
	st := m.store(rt)
	c, err := st.Channel(ctx, i.ChannelID)
	if err != nil {
		fail("❌ 出错了：" + err.Error())
		return nil
	}
	if c == nil {
		fail(msgNotContestChannel)
		return nil
	}
	settings, _ := st.Settings(ctx, i.GuildID)
	if !canManageRole(ctx, rt, i, c, settings) {
		fail(msgRoleManageDenied)
		return nil
	}
	if c.ParticipantRoleID == "" {
		fail(fmt.Sprintf("❌ 此比赛尚未绑定参赛者身份组。请先使用 `/%s 绑定身份组` 进行绑定。", CmdName))
		return nil
	}
	return c
}

// openRolePanel /赛事 比赛身份组（TPB /赛事-管理比赛身份组）。
func (m *Module) openRolePanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	deferEph(rt, i)
	c := m.roleChannel(ctx, rt, i, true)
	if c == nil {
		return
	}
	if _, err := rt.S.State.Role(i.GuildID, c.ParticipantRoleID); err != nil {
		if roles, err := rt.S.GuildRoles(i.GuildID, discordgo.WithContext(ctx)); err == nil &&
			!slices.ContainsFunc(roles, func(r *discordgo.Role) bool { return r.ID == c.ParticipantRoleID }) {
			editText(rt, i, "❌ 绑定的身份组似乎已被删除，请重新绑定一个新的身份组。")
			return
		}
	}
	e, comps := rolePanel(c)
	edit(rt, i, "", []*discordgo.MessageEmbed{e}, comps)
}

// onRolePanel 面板上的按钮。
func (m *Module) onRolePanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	switch {
	case strings.HasPrefix(id, "role_manage_toggle_auto_"):
		c := m.roleChannel(ctx, rt, i, false)
		if c == nil {
			return
		}
		deferUpdate(rt, i)
		c, err := m.store(rt).UpdateChannel(ctx, c.ChannelID, func(c *Channel) { c.AutoGrantRole = !c.AutoGrantRole })
		if err != nil || c == nil {
			followup(rt, i, "❌ 保存失败。", nil, nil, true)
			return
		}
		e, comps := rolePanel(c)
		edit(rt, i, "", []*discordgo.MessageEmbed{e}, comps)
		rt.Log.Info("赛事参赛身份组自动发放", "channel", c.ChannelID, "on", c.AutoGrantRole, "by", userID(i))
	case strings.HasPrefix(id, "role_manage_grant_list_"):
		m.startPick(ctx, rt, i, "grant")
	case strings.HasPrefix(id, "role_manage_revoke_list_"):
		m.startPick(ctx, rt, i, "revoke")
	case strings.HasPrefix(id, "role_manage_bulk_grant_guide_"):
		replyEmbeds(rt, i, []*discordgo.MessageEmbed{bulkGuide()}, nil)
	case strings.HasPrefix(id, "role_manage_list_all_"):
		m.listParticipants(ctx, rt, i)
	default:
		reply(rt, i, "❌ 未知的操作。")
	}
}

func bulkGuide() *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{Title: "🏆 批量发放身份组指南", Color: 0x5865F2,
		Description: "为了防止误操作，我们移除了“一键发放”功能。您可以通过以下两种推荐的方法来安全地批量发放身份组：\n---",
		Fields: []*discordgo.MessageEmbedField{
			{Name: "方法一：使用本机器人的手动发放功能", Value: "1. 在管理面板上，点击 **`手动发放`** 按钮。\n" +
				"2. 机器人会列出**第一页**尚未拥有身份组的参赛者。\n" +
				"3. 点击下方的**下拉菜单**，选择本页所有您想发放身份组的用户（可以多选）。\n" +
				"4. 点击 **`确认发放`** 按钮。\n" +
				"5. **如果参与者多于一页**，请点击 **`下一页`** 按钮，然后重复第 3 和第 4 步，直到完成所有页面的发放。\n\n" +
				"**优点**：安全可控，无需任何额外权限或机器人。"},
			{Name: "方法二：使用专业的管理机器人（推荐）", Value: "如果参赛人数非常多，手动分页会很繁琐。更高效的方法是：\n\n" +
				"1. 在管理面板上，点击 **`导出参赛者名单`** 按钮，获取所有参赛者的用户ID。\n" +
				"2. 复制这些用户ID。\n" +
				"3. 使用服务器中的批量添加身份组命令（例如 `/管理 身份组 批量操作`）。\n" +
				"**优点**：效率最高，尤其适合参赛人数众多的情况。"},
		},
		Footer: &discordgo.MessageEmbedFooter{Text: "这是一个操作指南，点击此处的按钮不会执行任何实际操作。"}}
}

// participants 有效投稿的投稿人（去重，按投稿顺序），还在服务器里的。
func (m *Module) participants(ctx context.Context, rt *core.Runtime, guildID, ch string) ([]*discordgo.Member, error) {
	valid, err := m.validOf(ctx, rt, ch)
	if err != nil {
		return nil, err
	}
	var out []*discordgo.Member
	seen := map[string]bool{}
	for _, s := range valid {
		if seen[s.SubmitterID] || s.SubmitterID == "" {
			continue
		}
		seen[s.SubmitterID] = true
		if mem, err := rt.Member(ctx, guildID, s.SubmitterID); err == nil && mem != nil && mem.User != nil {
			out = append(out, mem)
		}
	}
	return out, nil
}

func userTag(u *discordgo.User) string {
	if u.Discriminator != "" && u.Discriminator != "0" {
		return u.Username + "#" + u.Discriminator
	}
	return u.Username
}

// listParticipants 导出参赛者名单（只有本人看得到；太长就发 txt）。
func (m *Module) listParticipants(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	deferEph(rt, i)
	c := m.roleChannel(ctx, rt, i, true)
	if c == nil {
		return
	}
	mems, err := m.participants(ctx, rt, i.GuildID, c.ChannelID)
	if err != nil {
		editText(rt, i, "❌ 出错了："+err.Error())
		return
	}
	if len(mems) == 0 {
		editText(rt, i, "🤔 没有任何有效的参赛者。")
		return
	}
	lines := make([]string, len(mems))
	for k, mem := range mems {
		lines[k] = fmt.Sprintf("%d. %s (%s)", k+1, userTag(mem.User), mem.User.ID)
	}
	text := joinLines(lines)
	if len([]rune(text)) < 1900 {
		name := c.ContestTitle
		if ch, err := rt.Channel(ctx, c.ChannelID); err == nil && ch != nil {
			name = ch.Name
		}
		edit(rt, i, "", []*discordgo.MessageEmbed{{Title: cut("🏆 "+name+" - 参赛者名单 (私密)", 256), Description: text, Color: colorDisplay,
			Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("共 %d 人 | 此消息仅您可见", len(mems))}, Timestamp: nowStamp()}}, nil)
		return
	}
	content := fmt.Sprintf("✅ 参赛者名单过长（共 %d 人），已为您生成文本文件。此消息仅您可见。", len(mems))
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &content, AllowedMentions: noMentions,
		Files: []*discordgo.File{{Name: "participants-" + c.ChannelID + ".txt", ContentType: "text/plain", Reader: strings.NewReader(text)}}}); err != nil {
		rt.Log.Warn("赛事导出参赛者名单失败", "err", err)
	}
}

// ---- 手动发放 / 移除 ----

type pickState struct {
	mu       sync.Mutex
	targets  []*discordgo.Member
	page     int
	selected map[string]bool
	at       time.Time
}

func pickKey(user, ch, mode string) string { return user + "|" + ch + "|" + mode }

func pickID(mode, ch, act string) string { return pickPrefix + mode + ":" + ch + ":" + act }

// parsePickID contest:pick:<mode>:<频道>:<动作>
func parsePickID(id string) (mode, ch, act string, ok bool) {
	p := strings.Split(strings.TrimPrefix(id, pickPrefix), ":")
	if len(p) != 3 || (p[0] != "grant" && p[0] != "revoke") || p[1] == "" {
		return "", "", "", false
	}
	return p[0], p[1], p[2], true
}

func (m *Module) startPick(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, mode string) {
	deferEph(rt, i)
	c := m.roleChannel(ctx, rt, i, true)
	if c == nil {
		return
	}
	if why := roleProblem(ctx, rt, i.GuildID, c.ParticipantRoleID); why != "" {
		editText(rt, i, why)
		return
	}
	all, err := m.participants(ctx, rt, i.GuildID, c.ChannelID)
	if err != nil {
		editText(rt, i, "❌ 出错了："+err.Error())
		return
	}
	var targets []*discordgo.Member
	for _, mem := range all {
		if slices.Contains(mem.Roles, c.ParticipantRoleID) == (mode == "revoke") {
			targets = append(targets, mem)
		}
	}
	if len(targets) == 0 {
		if mode == "grant" {
			editText(rt, i, "✅ 所有人都已有该身份组。")
		} else {
			editText(rt, i, "✅ 没人有该身份组。")
		}
		return
	}
	ps := &pickState{targets: targets, page: 1, selected: map[string]bool{}, at: time.Now()}
	m.picks.Store(pickKey(userID(i), c.ChannelID, mode), ps)
	e, comps := pickView(ps, mode, c.ChannelID)
	edit(rt, i, "", []*discordgo.MessageEmbed{e}, comps)
}

func pickView(ps *pickState, mode, ch string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	p := paginate(len(ps.targets), ps.page, pickPerPage)
	ps.page = p.Page
	page := ps.targets[p.Start:p.End]
	lines := make([]string, len(page))
	opts := make([]discordgo.SelectMenuOption, len(page))
	for k, mem := range page {
		mark := ""
		if ps.selected[mem.User.ID] {
			mark = "✅ "
		}
		lines[k] = fmt.Sprintf("%s%d. %s", mark, p.Start+k+1, userTag(mem.User))
		opts[k] = discordgo.SelectMenuOption{Label: cut(userTag(mem.User), 100), Value: mem.User.ID, Default: ps.selected[mem.User.ID]}
	}
	title, color, verb, st := "手动发放身份组", 0x57F287, "发放", discordgo.SuccessButton
	if mode == "revoke" {
		title, color, verb, st = "手动移除身份组", 0xED4245, "移除", discordgo.DangerButton
	}
	desc := joinLines(lines)
	if desc == "" {
		desc = "本页无数据"
	}
	minV := 0
	e := &discordgo.MessageEmbed{Title: title, Description: desc, Color: color,
		Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("已选择: %d 人 | 第 %d / %d 页", len(ps.selected), p.Page, p.TotalPages)}}
	return e, []discordgo.MessageComponent{
		row(discordgo.SelectMenu{CustomID: pickID(mode, ch, "sel"), Placeholder: "在本页选择用户 (可多选)...", MinValues: &minV,
			MaxValues: len(opts), Options: opts}),
		row(button(pickID(mode, ch, "prev"), "◀️ 上一页", discordgo.PrimaryButton, p.Page <= 1),
			button(pickID(mode, ch, "next"), "下一页 ▶️", discordgo.PrimaryButton, p.Page >= p.TotalPages),
			button(pickID(mode, ch, "ok"), fmt.Sprintf("确认%s (%d)", verb, len(ps.selected)), st, len(ps.selected) == 0)),
	}
}

// onPick 手动发放 / 移除面板上的下拉和按钮。
func (m *Module) onPick(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	mode, ch, act, ok := parsePickID(id)
	if !ok {
		reply(rt, i, "❌ 未知的操作。")
		return
	}
	key := pickKey(userID(i), ch, mode)
	v, ok := m.picks.Load(key)
	ps, _ := v.(*pickState)
	if !ok || ps == nil || time.Since(ps.at) > pickTTL {
		m.picks.Delete(key)
		updateMsg(rt, i, "⚠️ 操作已超时，请重新打开面板。", nil)
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.at = time.Now()
	switch act {
	case "sel":
		p := paginate(len(ps.targets), ps.page, pickPerPage)
		chosen := i.MessageComponentData().Values
		for _, mem := range ps.targets[p.Start:p.End] {
			if slices.Contains(chosen, mem.User.ID) {
				ps.selected[mem.User.ID] = true
			} else {
				delete(ps.selected, mem.User.ID)
			}
		}
	case "prev":
		ps.page--
	case "next":
		ps.page++
	case "ok":
		m.picks.Delete(key)
		m.applyPick(ctx, rt, i, ps, mode, ch)
		return
	}
	e, comps := pickView(ps, mode, ch)
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{e}, Components: comps}}); err != nil {
		rt.Log.Warn("赛事：更新勾选失败", "err", err)
	}
}

func (m *Module) applyPick(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ps *pickState, mode, ch string) {
	deferUpdate(rt, i)
	// 重新查权限（勾选期间可能被撤了），并确认身份组仍然安全
	c, err := m.store(rt).Channel(ctx, ch)
	if err != nil || c == nil || c.ParticipantRoleID == "" {
		editText(rt, i, "❌ 找不到绑定的身份组。")
		return
	}
	settings, _ := m.store(rt).Settings(ctx, i.GuildID)
	if !canManageRole(ctx, rt, i, c, settings) {
		editText(rt, i, msgRoleManageDenied)
		return
	}
	if why := roleProblem(ctx, rt, i.GuildID, c.ParticipantRoleID); why != "" {
		editText(rt, i, why)
		return
	}
	reason := core.AuditReason(fmt.Sprintf("赛事参赛身份组手动%s（%s，频道 %s）", map[string]string{"grant": "发放", "revoke": "移除"}[mode], userID(i), ch))
	okN, fail := 0, 0
	ids := make([]string, 0, len(ps.selected))
	for id := range ps.selected {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, uid := range ids {
		var err error
		if mode == "grant" {
			err = rt.S.GuildMemberRoleAdd(i.GuildID, uid, c.ParticipantRoleID, discordgo.WithContext(ctx), reason)
		} else {
			err = rt.S.GuildMemberRoleRemove(i.GuildID, uid, c.ParticipantRoleID, discordgo.WithContext(ctx), reason)
		}
		if err != nil {
			fail++
			rt.Log.Warn("赛事参赛身份组操作失败", "mode", mode, "user", uid, "err", err)
			continue
		}
		okN++
	}
	editText(rt, i, "✅ **操作完成**\n成功: "+strconv.Itoa(okN)+" 人\n失败: "+strconv.Itoa(fail)+" 人")
	rt.Log.Info("赛事参赛身份组手动操作", "mode", mode, "channel", ch, "ok", okN, "fail", fail, "by", userID(i))
}
