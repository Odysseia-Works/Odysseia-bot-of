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
		return "绑定的身份组好像被删了，重新绑一个吧。"
	}
	if reservedRole(ctx, rt, roleID) {
		return fmt.Sprintf("❌ `%s` 是职务组，或者能力表、领取规则在用，不能拿来当参赛身份组。\n\n换一个专门用来装饰的身份组。", role.Name)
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
		return fmt.Sprintf("❌ **这个身份组带权限**\n\n`%s` 包含权限，不能当参赛装饰组。\n\n为了安全，换一个**什么权限都没有**的身份组。", role.Name)
	}
	if role.Managed || role.ID == "" {
		return fmt.Sprintf("❌ `%s` 归某个集成管，不能手动发。", role.Name)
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
		return fmt.Sprintf("❌ **层级不够**\n\nbot 的身份组不比 `%s` 高，管不了它。\n\n去服务器设置里把 bot 的身份组拖到 `%s` 上面。", role.Name, role.Name)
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
		editText(rt, i, "❌ 绑定身份组时出错了："+err.Error())
		return
	}
	editText(rt, i, fmt.Sprintf("✅ **绑好了**\n\n这次比赛的参赛身份组是 **<@&%s>**。\n\n之后用 `/%s 比赛身份组` 管理发放。", roleID, CmdName))
	rt.Log.Info("赛事绑定参赛身份组", "channel", c.ChannelID, "role", roleID, "by", userID(i))
}

// rolePanel 管理面板（TPB buildManagementPanel）。
func rolePanel(c *Channel) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	color, mode, toggle := 0xF44336, "🔴 **关着**（要手动发）", "打开自动发放"
	if c.AutoGrantRole {
		color, mode, toggle = 0x4CAF50, "🟢 **开着**（新投稿的人自动拿到）", "关掉自动发放"
	}
	r := c.ParticipantRoleID
	e := &discordgo.MessageEmbed{Title: "🏆 参赛身份组", Color: color,
		Description: fmt.Sprintf("给参赛的人发或收这次比赛的身份组。\n\n**绑定的身份组：** <@&%s>（`%s`）", r, r),
		Fields:      []*discordgo.MessageEmbedField{{Name: "投稿后自动发放", Value: mode}},
		Footer:      &discordgo.MessageEmbedFooter{Text: "用下面的按钮操作"}}
	return e, []discordgo.MessageComponent{
		row(button("role_manage_grant_list_"+r, "挑人发放", discordgo.SuccessButton, false),
			button("role_manage_revoke_list_"+r, "挑人收回", discordgo.DangerButton, false),
			button("role_manage_toggle_auto_"+r, toggle, discordgo.SecondaryButton, false)),
		row(button("role_manage_bulk_grant_guide_"+r, "人多怎么发", discordgo.PrimaryButton, false),
			button("role_manage_list_all_"+r, "导出参赛名单", discordgo.SecondaryButton, false)),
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
		fail(fmt.Sprintf("❌ 这次比赛还没绑参赛身份组，先用 `/%s 绑定身份组` 绑一个。", CmdName))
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
			editText(rt, i, "❌ 绑定的身份组好像被删了，重新绑一个吧。")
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
			followup(rt, i, "❌ 没存上。", nil, nil, true)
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
	return &discordgo.MessageEmbed{Title: "🏆 人多时怎么发身份组", Color: 0x5865F2,
		Description: "怕点错，这里没有「一键全发」。人多的时候可以用下面两种办法：\n---",
		Fields: []*discordgo.MessageEmbedField{
			{Name: "办法一：在面板上一页页挑", Value: "1. 点面板上的 **`挑人发放`**。\n" +
				"2. 会列出还没有这个身份组的参赛者（第一页）。\n" +
				"3. 在下拉框里把这一页要发的人都勾上（能多选）。\n" +
				"4. 点 **`确认发放`**。\n" +
				"5. **不止一页的话**，点 **`下一页`**，重复 3、4 步，直到发完。\n\n" +
				"**好处**：每一步都看得见，不用别的权限或 bot。"},
			{Name: "办法二：导出名单后批量加（推荐）", Value: "人特别多时一页页翻太累，可以这样：\n\n" +
				"1. 点面板上的 **`导出参赛名单`**，拿到所有参赛者的用户 ID。\n" +
				"2. 把这些 ID 复制下来。\n" +
				"3. 用服务器里批量加身份组的指令（例如 `/管理 身份组 批量操作`）一次加上。\n" +
				"**好处**：最快，参赛的人越多越省事。"},
		},
		Footer: &discordgo.MessageEmbedFooter{Text: "这里只是说明，不会执行任何操作。"}}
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
		editText(rt, i, "🤔 还没有有效的参赛者。")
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
		edit(rt, i, "", []*discordgo.MessageEmbed{{Title: cut("🏆 "+name+" · 参赛名单（只有你看得到）", 256), Description: text, Color: colorDisplay,
			Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("%d 人", len(mems))}, Timestamp: nowStamp()}}, nil)
		return
	}
	content := fmt.Sprintf("✅ 名单太长（%d 人），放在文本文件里了。只有你看得到。", len(mems))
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
			editText(rt, i, "✅ 大家都已经有这个身份组了。")
		} else {
			editText(rt, i, "✅ 没有人有这个身份组。")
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
	title, color, verb, st := "挑人发放身份组", 0x57F287, "发放", discordgo.SuccessButton
	if mode == "revoke" {
		title, color, verb, st = "挑人收回身份组", 0xED4245, "收回", discordgo.DangerButton
	}
	desc := joinLines(lines)
	if desc == "" {
		desc = "这一页没有人"
	}
	minV := 0
	e := &discordgo.MessageEmbed{Title: title, Description: desc, Color: color,
		Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("选了 %d 人 · 第 %d / %d 页", len(ps.selected), p.Page, p.TotalPages)}}
	return e, []discordgo.MessageComponent{
		row(discordgo.SelectMenu{CustomID: pickID(mode, ch, "sel"), Placeholder: "勾选这一页的人（可多选）…", MinValues: &minV,
			MaxValues: len(opts), Options: opts}),
		row(button(pickID(mode, ch, "prev"), "◀️ 上一页", discordgo.PrimaryButton, p.Page <= 1),
			button(pickID(mode, ch, "next"), "下一页 ▶️", discordgo.PrimaryButton, p.Page >= p.TotalPages),
			button(pickID(mode, ch, "ok"), fmt.Sprintf("确认%s（%d）", verb, len(ps.selected)), st, len(ps.selected) == 0)),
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
		updateMsg(rt, i, "⚠️ 超时了，重新打开面板吧。", nil)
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
		editText(rt, i, "❌ 找不到绑定的身份组了。")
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
	editText(rt, i, "✅ **做完了**\n成功 "+strconv.Itoa(okN)+" 人，失败 "+strconv.Itoa(fail)+" 人")
	rt.Log.Info("赛事参赛身份组手动操作", "mode", mode, "channel", ch, "ok", okN, "fail", fail, "by", userID(i))
}
