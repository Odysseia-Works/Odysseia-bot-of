package roles

// 身份组领取分三类：
//
//	荣誉（honor）：名单在 /管理 身份组 荣誉名单（admin 管）。不能自己退出、没有任期和到期、领取卸下不公示；
//	               第一次拿到就记一条永久记录，之后丢了组、退服回来，在荣誉面板「找回我的荣誉」直接领回。
//	分区通行（zone）：分类是「分区」的组（深渊之钥等），点一下进、再点一下退。管理组管。
//	事务（duty）：其余的组（答疑协管、中层、蛙人、临时通行…）。管理组管。
//
// 面板按类型发：/领取面板 发布 类型:荣誉/事务/分区，面板登记成 *honor / *duty / *zone，面板上的组按类型实时算。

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
	kindHonorType = "honor"
	kindDutyType  = "duty"
	kindZoneType  = "zone"

	zoneCategory = "分区"

	honorRestore    = "rp:rc"  // 荣誉面板「找回我的荣誉」
	honorRestoreDo  = "rp:rc:" // 找回某个组：rp:rc:<身份组ID>
	dutyQuit        = "rp:q"   // 事务面板「卸任」
	dutyQuitSelect  = "rp:qs"  // 卸任下拉
	honorScanKey    = "honor_scan:"
	honorScanPeriod = 6 * time.Hour
	honorScanDelay  = 2 * time.Minute
)

// panelMark 面板登记的「按类型」标记。
func panelMark(kind string) string { return "*" + kind }

// kindName 类型的中文名。
func kindName(kind string) string {
	switch kind {
	case kindHonorType:
		return "荣誉身份组"
	case kindZoneType:
		return "分区通行"
	case kindDutyType:
		return "事务身份组"
	}
	return "全部"
}

// roleKind 一个组属于哪一类。
func roleKind(rt *core.Runtime, roleID string, rule *config.RoleApply) string {
	if rt.IsHonor(context.Background(), roleID) {
		return kindHonorType
	}
	if rule != nil && (rule.CategoryOf() == zoneCategory || rule.Toggle) {
		return kindZoneType
	}
	return kindDutyType
}

// rolesOfKind 全部有领取规则、属于这一类的组（按分类、显示名排序）。
func rolesOfKind(rt *core.Runtime, guildID, kind string) []string {
	var out []string
	for _, id := range allApplyRoles(rt, guildID) {
		if roleKind(rt, id, ruleOf(rt, id)) == kind {
			out = append(out, id)
		}
	}
	return out
}

// ---- 面板外观（三类都用 A 方案） ----

type panelLook struct {
	Title, Desc string
	Color       int
}

func lookOf(kind string) panelLook {
	switch kind {
	case kindHonorType:
		return panelLook{Title: "🏅 荣誉身份组", Color: 0xF1C40F,
			Desc: "表彰在社区长期付出的成员。拿到后永久保留：退服再回来等情况丢了，可以点「找回我的荣誉」直接领回；有的荣誉组被管理摘掉后不能自己找回。\n点「申请荣誉」选一个组，就能看到它的条件和你现在是否满足。"}
	case kindZoneType:
		return panelLook{Title: "🚪 分区通行", Color: 0x992D22,
			Desc: "这些分区含敏感内容，进入即表示你已满 18 岁并愿意访问。\n点下面对应的按钮进入；已经进入的，再点一次就是离开。"}
	case kindDutyType:
		return panelLook{Title: "🛠️ 事务身份组", Color: 0x5865F2,
			Desc: "参与社区管理和运营的岗位，有任期，可以随时卸任。\n点「申请岗位」选一个岗位，就能看到条件和你现在是否满足；点「卸任」可以退出你现在的岗位。"}
	}
	return panelLook{Title: "身份组申请", Color: 0x5865F2,
		Desc: "点击下方的「申请身份组」，选一个身份组就能看到它的申请条件和你现在是否满足。\n已经有的组，在菜单里再选它可以退出。"}
}

// kindButtons 各类面板的按钮。
func kindButtons(kind, label string, zoneRoles []string, name func(string) string) []discordgo.MessageComponent {
	row := func(bs ...discordgo.MessageComponent) []discordgo.MessageComponent {
		return []discordgo.MessageComponent{discordgo.ActionsRow{Components: bs}}
	}
	switch kind {
	case kindHonorType:
		if label == "" {
			label = "申请荣誉"
		}
		return row(
			discordgo.Button{Label: truncate(label, 80), Style: discordgo.SuccessButton, CustomID: applyOpen, Emoji: &discordgo.ComponentEmoji{Name: "🏅"}},
			discordgo.Button{Label: "找回我的荣誉", Style: discordgo.SecondaryButton, CustomID: honorRestore},
		)
	case kindDutyType:
		if label == "" {
			label = "申请岗位"
		}
		return row(
			discordgo.Button{Label: truncate(label, 80), Style: discordgo.PrimaryButton, CustomID: applyOpen},
			discordgo.Button{Label: "卸任", Style: discordgo.DangerButton, CustomID: dutyQuit},
		)
	case kindZoneType:
		// 面板是所有人共用的一条消息，按钮颜色没法按人变；按钮文字写清「进入 / 离开」，点了以后私密回复结果。
		var rows []discordgo.MessageComponent
		var cur []discordgo.MessageComponent
		for _, id := range zoneRoles {
			cur = append(cur, discordgo.Button{Label: truncate(name(id)+"（进入 / 离开）", 80), Style: discordgo.SecondaryButton, CustomID: togglePrefix + id})
			if len(cur) == 5 {
				rows = append(rows, discordgo.ActionsRow{Components: cur})
				cur = nil
			}
		}
		if len(cur) > 0 {
			rows = append(rows, discordgo.ActionsRow{Components: cur})
		}
		return rows
	}
	return panelButtons(label)
}

// zoneLines 分区面板：每个分区一行说明。
func zoneLines(rt *core.Runtime, guildID string, roleIDs []string) string {
	var b strings.Builder
	for _, id := range roleIDs {
		r := ruleOf(rt, id)
		b.WriteString("**" + roleName(rt, guildID, id) + "**")
		if r != nil && r.Paused {
			b.WriteString("（⏸️ 暂停领取）")
		}
		b.WriteString("\n")
		if r != nil && strings.TrimSpace(r.Description) != "" {
			b.WriteString(strings.TrimSpace(r.Description) + "\n")
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return "（当前没有分区）"
	}
	return strings.TrimRight(b.String(), "\n")
}

// honorStatusEmbed 荣誉面板的第二块：每个组的条件和已获得人数（按永久记录算）。
func honorStatusEmbed(ctx context.Context, rt *core.Runtime, guildID string, roleIDs []string, now time.Time) *discordgo.MessageEmbed {
	var b strings.Builder
	name := func(id string) string { return roleName(rt, guildID, id) }
	for _, id := range roleIDs {
		rule := ruleOf(rt, id)
		n, _ := rt.Store.CountHonors(ctx, guildID, id)
		line := fmt.Sprintf("• <@&%s>：已获得 **%d** 人", id, n)
		if rule != nil && rule.Paused {
			line += "（⏸️ 暂停申请）"
		}
		b.WriteString(line + "\n  - " + ruleSummary(rule, name) + "\n")
	}
	desc := strings.TrimRight(b.String(), "\n")
	if desc == "" {
		desc = "（当前没有荣誉身份组）"
	}
	return &discordgo.MessageEmbed{Title: statusTitle, Description: truncate(desc, 4000), Color: lookOf(kindHonorType).Color,
		Footer: &discordgo.MessageEmbedFooter{Text: "最后刷新：" + now.In(beijing).Format("2006-01-02 15:04")}}
}

// kindStatusEmbed 面板第二块（按类型）。分区面板没有第二块。
func kindStatusEmbed(ctx context.Context, rt *core.Runtime, guildID, kind string, roleIDs []string, now time.Time) *discordgo.MessageEmbed {
	if kind == kindHonorType {
		return honorStatusEmbed(ctx, rt, guildID, roleIDs, now)
	}
	e := statusEmbed(ctx, rt, guildID, roleIDs, now)
	e.Color = lookOf(kind).Color
	return e
}

// ---- 永久记录 ----

var honorSeen sync.Map // guild:user:role → 已记过（省掉每次成员更新都写库）

// recordHonors 成员现在身上的荣誉组都记一条永久记录（已经有就不动）。
func recordHonors(ctx context.Context, rt *core.Runtime, guildID, userID string, roles []string, source string) {
	honor := rt.HonorRoles(ctx)
	for _, id := range roles {
		if !slices.Contains(honor, id) {
			continue
		}
		key := guildID + ":" + userID + ":" + id
		if _, ok := honorSeen.Load(key); ok {
			continue
		}
		if _, err := rt.Store.RecordHonor(ctx, guildID, userID, id, source, time.Now()); err != nil {
			rt.Log.Warn("记荣誉记录失败", "user", userID, "role", id, "err", err)
			continue
		}
		honorSeen.Store(key, true)
	}
}

// restorable 这个人能找回的荣誉组：有记录、没被撤销、没被禁止领取、现在还是荣誉组、身上没有。
func restorable(ctx context.Context, rt *core.Runtime, guildID string, m *discordgo.Member) ([]string, error) {
	list, err := rt.Store.UserHonors(ctx, guildID, m.User.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range list {
		if r.Revoked() || slices.Contains(m.Roles, r.RoleID) || !rt.IsHonor(ctx, r.RoleID) {
			continue
		}
		ban, err := rt.Store.ClaimBanOf(ctx, guildID, m.User.ID, r.RoleID)
		if err != nil {
			return nil, err
		}
		if ban == nil {
			out = append(out, r.RoleID)
		}
	}
	return out, nil
}

// onHonorRestore 点了「找回我的荣誉」：列出能找回的组，每个一个按钮。
func onHonorRestore(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	ack(rt, i)
	if why := honorAuditBeforeRestore(ctx, rt, i.GuildID); why != "" {
		show(rt, i, why, nil, nil)
		return
	}
	ids, err := restorable(ctx, rt, i.GuildID, i.Member)
	if err != nil {
		show(rt, i, "❌ 查记录失败，请稍后再试。", nil, nil)
		return
	}
	if len(ids) == 0 {
		show(rt, i, "ℹ️ 没有可以找回的荣誉身份组：你拿到过的荣誉组现在都在你身上，或者还没有拿到过。被管理摘掉后不能自己找回的、被禁止领取的，要找管理处理。", nil, nil)
		return
	}
	var btns []discordgo.MessageComponent
	var rows []discordgo.MessageComponent
	for _, id := range ids {
		btns = append(btns, discordgo.Button{Label: truncate("找回 "+roleName(rt, i.GuildID, id), 80), Style: discordgo.SuccessButton, CustomID: honorRestoreDo + id})
		if len(btns) == 5 {
			rows = append(rows, discordgo.ActionsRow{Components: btns})
			btns = nil
		}
		if len(rows) == 5 {
			break
		}
	}
	if len(btns) > 0 && len(rows) < 5 {
		rows = append(rows, discordgo.ActionsRow{Components: btns})
	}
	show(rt, i, "🏅 你拿到过这些荣誉身份组，点一下直接找回（不用再审核）：\n"+mentionAll(ids), nil, rows)
}

// onHonorRestoreDo 找回一个荣誉组：实时再查一遍记录和身份组，直接加回去。
func onHonorRestoreDo(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, roleID string) {
	ack(rt, i)
	if rt.Paused(ctx) {
		show(rt, i, "⏸️ bot 现在暂停了写操作，请稍后再试。", nil, nil)
		return
	}
	if why := honorAuditBeforeRestore(ctx, rt, i.GuildID); why != "" {
		show(rt, i, why, nil, nil)
		return
	}
	m, err := rt.Member(ctx, i.GuildID, i.Member.User.ID)
	if err != nil || m == nil {
		show(rt, i, "❌ 查不到你的成员信息，请稍后再试。", nil, nil)
		return
	}
	ids, err := restorable(ctx, rt, i.GuildID, m)
	if err != nil || !slices.Contains(ids, roleID) {
		show(rt, i, "ℹ️ <@&"+roleID+"> 现在不能找回（已经在你身上，或者没有记录、资格被撤销、被禁止领取了）。", nil, nil)
		return
	}
	reason := core.AuditReason("找回荣誉身份组（永久记录） 本人 " + m.User.ID)
	if err := rt.S.GuildMemberRoleAdd(i.GuildID, m.User.ID, roleID, discordgo.WithContext(ctx), reason); err != nil {
		show(rt, i, "❌ 找回失败："+core.ExplainError(err), nil, nil)
		return
	}
	rt.Audit(i.GuildID, fmt.Sprintf("🏅 <@%s> 按永久记录找回了 <@&%s>", m.User.ID, roleID))
	pokePanels()
	show(rt, i, "✅ 已找回 <@&"+roleID+">。", nil, nil)
}

// ---- 事务面板「卸任」 ----

// onDutyQuit 列出这块面板上、自己现在有、能自己退出的岗位。
func onDutyQuit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Message == nil {
		respond(rt, i, "⚠️ 该面板已被停用或已过期，请联系管理员重新创建。", nil)
		return
	}
	roleIDs, err := panelRoles(ctx, rt, i.GuildID, i.Message.ID)
	if err != nil {
		respond(rt, i, "❌ 读面板失败，请稍后再试。", nil)
		return
	}
	var opts []discordgo.SelectMenuOption
	for _, id := range roleIDs {
		r := ruleOf(rt, id)
		if !slices.Contains(i.Member.Roles, id) || (r != nil && r.NoExit) {
			continue
		}
		if len(opts) == 25 {
			break
		}
		opts = append(opts, discordgo.SelectMenuOption{Label: truncate(applyLabel(rt, i.GuildID, id, r), 100), Value: id})
	}
	if len(opts) == 0 {
		respond(rt, i, "ℹ️ 你现在没有可以卸任的岗位。", nil)
		return
	}
	menu := discordgo.SelectMenu{CustomID: dutyQuitSelect, Placeholder: "选要卸任的岗位...", Options: opts}
	respond(rt, i, "选一个要卸任的岗位，选了以后会让你再确认一次：", []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{menu}}})
}

// ---- 上线补记录：bot 的发放记录 + 全服扫描一次 ----

// honorScanLoop 启动后过一会儿、之后每 6 小时看一次：荣誉名单里有没扫过的组，就把全服成员列一遍补记录。
func (m *Module) honorScanLoop(ctx context.Context, rt *core.Runtime) {
	if !core.Sleep(ctx, honorScanDelay) {
		return
	}
	for {
		for _, g := range rt.Cfg.Guilds {
			if ctx.Err() != nil {
				return
			}
			m.honorScanGuild(ctx, rt, g.ID)
		}
		if !core.Sleep(ctx, honorScanPeriod) {
			return
		}
	}
}

// unscanned 名单里还没扫过的组。
func unscanned(honor, done []string) []string {
	var out []string
	for _, id := range honor {
		if !slices.Contains(done, id) {
			out = append(out, id)
		}
	}
	return out
}

func (m *Module) honorScanGuild(ctx context.Context, rt *core.Runtime, guildID string) {
	defer func() {
		if r := recover(); r != nil {
			rt.Log.Error("荣誉补记录出错", "guild", guildID, "panic", r)
		}
	}()
	raw, _ := rt.Store.Get(ctx, honorScanKey+guildID)
	var done []string
	if raw != "" {
		done = strings.Split(raw, ",")
	}
	todo := unscanned(rt.HonorRoles(ctx), done)
	if len(todo) == 0 || rt.Paused(ctx) {
		return
	}
	// 1. bot 自己的发放记录（含从 TPB 导入的）
	fromGrants := 0
	if grants, err := rt.Store.GrantsOfRoles(ctx, guildID, todo); err == nil {
		for _, g := range grants {
			if ok, _ := rt.Store.RecordHonor(ctx, guildID, g.UserID, g.RoleID, "grant", g.GrantedAt); ok {
				fromGrants++
			}
		}
	}
	// 2. 全服列一遍，谁身上现在有就记
	scanned, fromScan, after := 0, 0, ""
	for {
		if ctx.Err() != nil || rt.Paused(ctx) {
			return // 没扫完不标记，下次重来
		}
		page, err := rt.MembersPage(ctx, guildID, after)
		if err != nil {
			rt.Log.Warn("荣誉补记录：列成员失败", "guild", guildID, "err", err)
			return
		}
		scanned += len(page)
		now := time.Now()
		for _, mem := range page {
			if mem == nil || mem.User == nil {
				continue
			}
			for _, id := range mem.Roles {
				if slices.Contains(todo, id) {
					if ok, _ := rt.Store.RecordHonor(ctx, guildID, mem.User.ID, id, "scan", now); ok {
						fromScan++
					}
				}
			}
		}
		if len(page) < core.MemberPageSize || page[len(page)-1].User == nil {
			break
		}
		after = page[len(page)-1].User.ID
		if !core.Sleep(ctx, sweepPagePace) {
			return
		}
	}
	_ = rt.Store.Set(ctx, honorScanKey+guildID, strings.Join(append(done, todo...), ","))
	rt.Audit(guildID, fmt.Sprintf("🏅 荣誉身份组补记录完成：%s；从发放记录补 %d 条，全服扫描 %d 人补 %d 条。",
		mentionAll(todo), fromGrants, scanned, fromScan))
}

// expandPanelRoles 面板登记的组：* 是全部；*honor / *duty / *zone 单独一项是这一类的全部（实时算）；
// 「*类型」后面跟着组 ID 是按类型发、只放这几个组（不同的组发不同的频道）；否则就是登记的那几个。
func expandPanelRoles(rt *core.Runtime, guildID string, stored []string) []string {
	if k := panelKind(stored); k != "" {
		if len(stored) > 1 {
			return stored[1:]
		}
		return rolesOfKind(rt, guildID, k)
	}
	if len(stored) == 1 && stored[0] == allRolesMark {
		return allApplyRoles(rt, guildID)
	}
	return stored
}

// panelKind 面板登记的类型（第一项是「*类型」）；不是按类型发的返回空串。
func panelKind(stored []string) string {
	if len(stored) > 0 {
		for _, k := range []string{kindHonorType, kindDutyType, kindZoneType} {
			if stored[0] == panelMark(k) {
				return k
			}
		}
	}
	return ""
}

// pickKindRoles 发布时指定了组：只留属于这一类的；有不属于的就报出来。没指定就是这一类全部。
func pickKindRoles(rt *core.Runtime, guildID, kind string, picked []string) (roles []string, bad []string) {
	all := rolesOfKind(rt, guildID, kind)
	if len(picked) == 0 {
		return all, nil
	}
	for _, id := range picked {
		if slices.Contains(all, id) {
			roles = append(roles, id)
		} else {
			bad = append(bad, id)
		}
	}
	return roles, bad
}

// publishKindPanel /领取面板 发布 类型:xx —— 按类型发面板（外观 A 方案）。荣誉面板只有 admin 能发。
func publishKindPanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts, kind string) {
	if kind == kindHonorType && !rt.HonorAdmin(core.SubjectOf(i.Member)) {
		rt.ReplyEphemeral(i, "❌ 荣誉身份组面板只有 admin 能发。")
		return
	}
	look := lookOf(kind)
	if t := strings.TrimSpace(o.String("标题")); t != "" {
		look.Title = t
	}
	if d := strings.ReplaceAll(strings.TrimSpace(o.String("说明")), `\n`, "\n"); d != "" {
		look.Desc = d
	}
	var picked []string
	for n := 1; n <= maxPanelRoles; n++ {
		if id := o.ID(fmt.Sprintf("身份组%d", n)); id != "" && !slices.Contains(picked, id) {
			picked = append(picked, id)
		}
	}
	// 按类型发：能发面板（role_panel）就行，不再逐组对 role_panel 的 roles 名单——那份名单只管不带类型的旧式选组面板；
	// 选的组必须属于这一类（下面检查），荣誉类另要 admin（上面已查）。
	if !rt.CheckOnly(ctx, i, &core.Action{Kind: kindPanel}) {
		return
	}
	roleIDs, bad := pickKindRoles(rt, i.GuildID, kind, picked)
	if len(bad) > 0 {
		rt.ReplyEphemeral(i, "❌ 这些组不属于「"+kindName(kind)+"」（或没有领取规则）："+mentionAll(bad)+"\n换个类型，或者先在 /领取面板 设置 里配好。")
		return
	}
	if len(roleIDs) == 0 {
		rt.ReplyEphemeral(i, "❌ 现在没有属于「"+kindName(kind)+"」的组，先在 /领取面板 设置 里配好。")
		return
	}
	name := func(id string) string { return roleName(rt, i.GuildID, id) }
	head := &discordgo.MessageEmbed{Title: look.Title, Description: look.Desc, Color: look.Color}
	send := &discordgo.MessageSend{
		Embeds:          []*discordgo.MessageEmbed{head, kindStatusEmbed(ctx, rt, i.GuildID, kind, roleIDs, time.Now())},
		Components:      kindButtons(kind, strings.TrimSpace(o.String("按钮文字")), roleIDs, name),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
	if o.Bool(optActivityBtn) {
		send.Components = withActivity(send.Components)
	}
	if kind == kindZoneType { // 分区：一块说明，每个分区一个按钮；按钮跟着发布时的分区，不定时刷新
		head.Description = look.Desc + "\n\n" + zoneLines(rt, i.GuildID, roleIDs)
		send.Embeds = []*discordgo.MessageEmbed{head}
	}
	onePanel(send)
	msg, err := rt.S.ChannelMessageSendComplex(i.ChannelID, send)
	if err != nil {
		rt.ReplyEphemeral(i, "发面板失败："+core.ExplainError(err))
		return
	}
	stored := []string{panelMark(kind)}
	if len(picked) > 0 || kind == kindZoneType { // 指定了组、或分区面板：按钮跟着发布时的组
		stored = append(stored, roleIDs...)
	}
	if err := rt.Store.SaveRolePanel(ctx, msg.ID, i.GuildID, i.ChannelID, i.Member.User.ID, stored); err != nil {
		_ = rt.S.ChannelMessageDelete(i.ChannelID, msg.ID)
		rt.ReplyEphemeral(i, "保存面板失败："+err.Error())
		return
	}
	rt.Audit(i.GuildID, fmt.Sprintf("**发布%s面板** · 发起 <@%s> · %s · <#%s> · https://discord.com/channels/%s/%s/%s",
		kindName(kind), i.Member.User.ID, mentionAll(roleIDs), i.ChannelID, i.GuildID, i.ChannelID, msg.ID))
	rt.ReplyEphemeral(i, "✅ 「"+kindName(kind)+"」面板已发布。旧的统一面板可以直接删掉那条消息。")
}

// recordHonorsAsync 成员更新、加入事件里调：身上有荣誉组才去写库（不在事件线程里等）。
func recordHonorsAsync(ctx context.Context, rt *core.Runtime, guildID, userID string, roles []string) {
	honor := rt.HonorRoles(ctx)
	for _, id := range roles {
		if slices.Contains(honor, id) {
			go func() {
				defer func() { _ = recover() }()
				recordHonors(ctx, rt, guildID, userID, roles, "event")
			}()
			return
		}
	}
}

// honorTimeErr 荣誉组不能设到期收回和任期（荣誉没有期限）。
func honorTimeErr(honor bool, r *config.RoleApply) string {
	if honor && (r.ExpireAfter > 0 || r.Term != nil) {
		return "荣誉身份组没有期限，不能设「发放后自动收回」和任期"
	}
	return ""
}
