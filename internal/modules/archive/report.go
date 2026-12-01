package archive

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 报告照主服现在跑的 archive-bot 11-19 版（23c12ef）的「归档报告」：
// 归档策略、活跃池水位（清理前 ➔ 清理后 / 1000 和余量）、特殊帖占比、本次归档明细、巡检耗时，
// 字段：清理后可归档活跃帖时间分布 + Top 5 频道、本次归档跨度与样本、权限跳过提示、置顶帖消息审计。
// 失败另发一条红色嵌入。原 bot 每轮都发，这里也每轮都发。
// 和原 bot 不同的一处：样本里写上帖子名，报告频道里看不到那个帖子的人不会只看到「未知」。

var cst = time.FixedZone("UTC+8", 8*3600)

const (
	colorGreen  = 0x2ecc71
	colorOrange = 0xe67e22
	colorBlue   = 0x3498db
	colorGrey   = 0x95a5a6
	colorRed    = 0xe74c3c

	discordThreadLimit = 1000 // Discord 每个服务器活跃帖上限
)

func reportEmbed(g *config.Guild, res *result) *discordgo.MessageEmbed {
	if res == nil {
		return nil
	}
	p := res.plan
	now := time.Now()

	// 试运行时「成功」按计划算，好跟原 bot 的报告直接对照。
	done := res.archived
	if res.dryRun {
		done = p.Archive
	}
	byReason := map[Reason]int{}
	for _, x := range done {
		byReason[x.Reason]++
	}
	before := p.Total
	after := before - len(done)

	var d []string
	if before >= 950 {
		d = append(d, fmt.Sprintf("⚠️ **高水位预警**：清理前活跃帖达 **%d/%d**（仅余 %d 缓冲）！", before, discordThreadLimit, discordThreadLimit-before))
	}
	inactive := "关闭"
	if !res.set.InactiveOff {
		inactive = fmt.Sprintf("开启 (**%s**)", human(res.set.InactiveAfter.D()))
	}
	target := "不限"
	if res.capOn {
		target = fmt.Sprintf("**%d**", res.limit)
		if res.trigger > res.limit {
			target += fmt.Sprintf("（超过 **%d** 才清理）", res.trigger)
		}
	}
	d = append(d, fmt.Sprintf("> **归档策略**：不活跃归档 %s ｜ 全服目标 %s ｜ 单频道上限 未启用", inactive, target))
	if res.set.ProtectNew > 0 && len(res.set.Protected) > 0 {
		d = append(d, fmt.Sprintf("> **新帖保护**：%d 个频道，建帖 %s 内不归档", len(res.set.Protected), human(res.set.ProtectNew.D())))
	}
	if len(res.set.Priority) > 0 {
		d = append(d, fmt.Sprintf("> **优先归档频道**：%d 个", len(res.set.Priority)))
	}
	d = append(d, fmt.Sprintf("> **活跃池水位**：**%d** ➔ **%d** / %d（当前余量 **%d**）", before, after, discordThreadLimit, discordThreadLimit-after))
	special := fmt.Sprintf("> **特殊帖占比**：置顶 **%d** ｜ 锁定 **%d** ｜ 黑名单保护 **%d**", p.Pinned, p.Locked, p.Excluded)
	if p.Protected > 0 {
		special += fmt.Sprintf(" ｜ 新帖保护 **%d**", p.Protected)
	}
	if p.NoPerm > 0 {
		special += fmt.Sprintf(" ｜ 无权限跳过 **%d**", p.NoPerm)
	}
	d = append(d, special)
	verb := "成功"
	if res.dryRun {
		verb = "将会归档"
	}
	d = append(d, fmt.Sprintf("> **本次归档明细**：%s **%d** / 失败 **%d**（超时归档 **%d** ｜ 全服挤压 **%d**）",
		verb, len(done), len(res.archiveFail), byReason[ReasonInactive], byReason[ReasonOverCap]))
	if res.dryRun {
		d = append(d, fmt.Sprintf("> **置顶帖保活**：将会保活 **%d**", len(p.KeepAlive)))
	} else if len(res.keptAlive) > 0 || res.keepFail > 0 || res.unarchived > 0 || res.topLinks > 0 {
		line := fmt.Sprintf("> **置顶帖保活**：**%d**（失败 %d）｜ 恢复被归档的置顶帖 **%d**", len(res.keptAlive), res.keepFail, res.unarchived)
		if res.topLinks > 0 {
			line += fmt.Sprintf(" ｜ 回顶消息 **%d**", res.topLinks)
		}
		d = append(d, line)
	}
	d = append(d, fmt.Sprintf("> **巡检耗时**：**%.2fs**", res.elapsed.Seconds()))
	if res.manual {
		d = append(d, "-# (本次由管理员手动触发)")
	}

	title := "归档报告: " + g.Key
	color := colorBlue
	switch {
	case res.dryRun:
		title = "🧪 归档试运行: " + g.Key + "（只看不动手）"
		color = colorGrey
	case len(res.archiveFail) > 0 || res.keepFail > 0 || before >= 980:
		color = colorOrange
	case len(res.archived) > 0:
		color = colorGreen
	}

	e := &discordgo.MessageEmbed{
		Title:       title,
		Description: strings.Join(d, "\n"),
		Color:       color,
		Author:      &discordgo.MessageEmbedAuthor{Name: now.In(cst).Format("2006-01-02 15:04:05 UTC+8")},
	}
	if v := poolText(res, done, after, now); v != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "📊 当前活跃池分布（清理后）", Value: v})
	}
	if v := sampleText(done, max(res.limit, res.trigger), res.set, now); v != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: fmt.Sprintf("🗂️ 本次归档跨度与样本（共 %d 帖）", len(done)), Value: v})
	}
	if p.NoPerm > 0 {
		var ch []string
		for i, id := range res.noPermParents {
			if i == 10 {
				break
			}
			ch = append(ch, "<#"+id+">")
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "🔒 权限跳过提示", Value: truncate(fmt.Sprintf(
			"共跳过 **%d** 个缺少 `管理帖子/查看历史` 权限的活跃子区（涉及频道：%s）。\n"+
				"-# 如为投诉工单或管理内部频道，可加入排除名单；如需自动归档，请给 bot 管理帖子权限。", p.NoPerm, strings.Join(ch, ", ")), 1000)})
	}
	if res.pinnedDel > 0 {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "📌 置顶帖消息审计",
			Value: fmt.Sprintf("补查删除了 **%d** 条不该发在置顶帖里的消息", res.pinnedDel)})
	}
	return e
}

// errorEmbed 归档失败另发一条红色嵌入（原 bot：「错误: 部分帖子归档操作失败」，最多 15 条）。
func errorEmbed(res *result) *discordgo.MessageEmbed {
	if res == nil || len(res.archiveFail) == 0 {
		return nil
	}
	list := res.archiveFail
	if len(list) > 15 {
		list = list[:15]
	}
	return &discordgo.MessageEmbed{Title: "错误: 部分帖子归档操作失败", Description: truncate(strings.Join(list, "\n"), 4000), Color: colorRed}
}

// poolText 清理后剩下的可归档活跃帖（不含置顶、锁定、排除、没权限的）时间分布，加上全服剩余活跃帖 Top 5 频道。
func poolText(res *result, done []Planned, remaining int, now time.Time) string {
	gone := map[string]bool{}
	for _, x := range done {
		gone[x.ID] = true
	}
	var left []Thread
	for _, t := range res.plan.Candidates {
		if !gone[t.ID] {
			left = append(left, t)
		}
	}
	var lines []string
	if len(left) > 0 {
		dist := Distribute(left, now)
		parts := make([]string, len(dist))
		for i, n := range dist {
			parts[i] = fmt.Sprintf("`%s`: **%d**", DistBuckets[i].Label, n)
		}
		lines = append(lines, fmt.Sprintf("**可归档活跃帖时间分布**（共 %d 帖）：\n%s", len(left), strings.Join(parts, " ｜ ")))
	}
	count := map[string]int{}
	for _, t := range res.threads {
		if !gone[t.ID] && t.ParentID != "" {
			count[t.ParentID]++
		}
	}
	if len(count) > 0 && remaining > 0 {
		ids := make([]string, 0, len(count))
		for id := range count {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			if count[ids[i]] != count[ids[j]] {
				return count[ids[i]] > count[ids[j]]
			}
			return idLess(ids[i], ids[j])
		})
		if len(ids) > 5 {
			ids = ids[:5]
		}
		excl := toSet(res.set.Exclude)
		parts := make([]string, len(ids))
		for i, id := range ids {
			mark := ""
			if excl[id] {
				mark = " *(黑名单)*"
			}
			parts[i] = fmt.Sprintf("<#%s>: **%d** (%.1f%%)%s", id, count[id], float64(count[id])*100/float64(remaining), mark)
		}
		lines = append(lines, "**活跃帖 Top 5 频道**：\n"+strings.Join(parts, " ｜ "))
	}
	return truncate(strings.Join(lines, "\n"), 1024)
}

// sampleText 本次归档的最后活跃跨度（最老 ➔ 最新）和样本：不超过 8 个全列，否则前 4 + 后 4（原 bot 一样）。
func sampleText(done []Planned, limit int, set config.ArchiveSettings, now time.Time) string {
	if len(done) == 0 {
		return ""
	}
	list := append([]Planned{}, done...)
	sort.SliceStable(list, func(i, j int) bool { return list[i].LastActive.Before(list[j].LastActive) })
	days := func(t time.Time) float64 { return now.Sub(t).Hours() / 24 }
	oldest, newest := list[0].LastActive, list[len(list)-1].LastActive
	lines := []string{fmt.Sprintf("**最后活跃跨度**：最老 `%s` (**%.1f天前**) ➔ 最新 `%s` (**%.1f天前**)",
		oldest.In(cst).Format("2006-01-02 15:04"), days(oldest), newest.In(cst).Format("2006-01-02 15:04"), days(newest))}
	one := func(i int, x Planned) string {
		fb := ""
		if x.Fallback {
			fb = "(无消息按建帖)"
		}
		why := fmt.Sprintf(">%s未活跃", human(set.InactiveAfter.D()))
		if x.Reason == ReasonOverCap {
			why = fmt.Sprintf("全服超限挤压(>%d)", limit)
			if x.Priority {
				why += "·优先频道"
			}
		}
		// 帖子名也写上：报告频道里看不到这个帖子的人，<#id> 会显示成「未知」。
		return fmt.Sprintf("`#%d` <#%s> %s — `%s` (**%.1f天前**%s) [%s]", i, x.ID, truncate(x.Name, 30),
			x.LastActive.In(cst).Format("01-02 15:04"), days(x.LastActive), fb, why)
	}
	n := len(list)
	if n <= 8 {
		for i, x := range list {
			lines = append(lines, one(i+1, x))
		}
	} else {
		lines = append(lines, "*▼ 最早未活跃样本（前 4 条）：*")
		for i := 0; i < 4; i++ {
			lines = append(lines, one(i+1, list[i]))
		}
		lines = append(lines, fmt.Sprintf("*... 中间省略 %d 个归档帖 ...*", n-8))
		lines = append(lines, "*▲ 临界线附近最新样本（最后 4 条）：*")
		for i := n - 4; i < n; i++ {
			lines = append(lines, one(i+1, list[i]))
		}
	}
	return truncate(strings.Join(lines, "\n"), 1024)
}

func human(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d 天", int(d/(24*time.Hour)))
	}
	return d.String()
}

// sendReport 发到报告频道；没配就写进这个服务器的操作日志频道。
func sendReport(rt *core.Runtime, guildID, channelID string, es ...*discordgo.MessageEmbed) {
	for _, e := range es {
		if e == nil {
			continue
		}
		if channelID == "" {
			rt.Audit(guildID, e.Title+"\n"+e.Description)
			continue
		}
		if _, err := rt.S.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
			Embeds: []*discordgo.MessageEmbed{e}, AllowedMentions: &discordgo.MessageAllowedMentions{},
		}); err != nil {
			rt.Log.Warn("自动归档报告发送失败", "channel", channelID, "err", err)
		}
	}
}
