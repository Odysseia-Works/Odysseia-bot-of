package threads

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	// Discord 只允许批量删除 14 天内的消息。留一小时余量，避免边界上的消息让整批失败。
	bulkMaxAge = 14*24*time.Hour - time.Hour
	// 一次批量删除最多 100 条，至少 2 条。
	bulkMax = 100
	// 冲水指定成员时，最多往回翻这么多条消息找他的发言（翻太多会超过交互的 3 秒时限）。
	purgeScanLimit = 200
	// 确认卡上预览几条。
	previewCount = 3
)

func init() {
	core.Register("delete_message", deleteMessageHandler{})
	core.Register(kindDeleteFirstPost, deleteMessageHandler{})
	core.Register("purge", purgeHandler{})
	core.Register("message_pin", messagePinHandler{})
}

// ======== 删消息（右键菜单） ========

// kindDeleteFirstPost 删帖子首楼：首楼删了帖子就没了内容，和删帖一样要额外同意；
// 删别的消息是 delete_message。
const kindDeleteFirstPost = "delete_first_post"

// deleteKind 右键删的是哪种：帖子首楼的消息 ID 和帖子 ID 相同。
func deleteKind(channelID, msgID string) string {
	if msgID == channelID {
		return kindDeleteFirstPost
	}
	return "delete_message"
}

type deleteMessageHandler struct{}

func (deleteMessageHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	req, _, err := baseRequest(ctx, rt, a, a.ChannelID)
	return req, err
}

func (deleteMessageHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	return describeDeleteMessage(a)
}

func describeDeleteMessage(a *core.Action) []string {
	lines := []string{fmt.Sprintf("频道：<#%s>", a.ChannelID)}
	if a.Kind == kindDeleteFirstPost {
		lines = append(lines, "这是帖子首楼，删了不能恢复")
	}
	if len(a.Targets) > 0 {
		lines = append(lines, "对象："+mentions(a.Targets, 10))
	} else if a.Extra["author"] != "" {
		lines = append(lines, "作者："+a.Extra["author"])
	}
	for _, m := range a.Messages {
		lines = append(lines, "消息："+messageLink(a.GuildID, a.ChannelID, m))
	}
	if p := a.Extra["preview"]; p != "" {
		lines = append(lines, "内容："+p)
	}
	return append(lines, reasonLine(a)...)
}

func (deleteMessageHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if len(a.Messages) == 0 {
		return "", errors.New("没有要删的消息")
	}
	err := rt.S.ChannelMessageDelete(a.ChannelID, a.Messages[0], writeOpts(ctx, a)...)
	if err != nil {
		if restCode(err) == 10008 {
			return "消息已经不在了（可能已被删除）", nil
		}
		return "", friendly(err)
	}
	return "消息已删除", nil
}

func (m *Module) onDeleteMessage(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	data := i.ApplicationCommandData()
	msg := resolvedMessage(data)
	if msg == nil {
		rt.ReplyEphemeral(i, "找不到这条消息。")
		return
	}
	kind := deleteKind(i.ChannelID, msg.ID)
	if !selfPrecheck(ctx, rt, i, kind) {
		return
	}
	a := &core.Action{Kind: kind, ChannelID: i.ChannelID, Messages: []string{msg.ID}}
	ex := extra(a)
	ex["preview"] = messageSummaryText(msg, 80)
	if msg.WebhookID != "" {
		// webhook 发的消息没有真正的作者，不做排位检查
		name := "webhook"
		if msg.Author != nil {
			name = "webhook「" + msg.Author.Username + "」"
		}
		ex["author"] = name
	} else if msg.Author != nil {
		a.Targets = []string{msg.Author.ID}
	}
	rt.Propose(ctx, i, a)
}

func resolvedMessage(data discordgo.ApplicationCommandInteractionData) *discordgo.Message {
	if data.Resolved == nil || data.Resolved.Messages == nil {
		return nil
	}
	return data.Resolved.Messages[data.TargetID]
}

// ======== 标注 / 取消标注（右键菜单） ========

type messagePinHandler struct{}

func (messagePinHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	req, _, err := baseRequest(ctx, rt, a, a.ChannelID)
	return req, err
}

func (messagePinHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	return describeMessagePin(a)
}

func describeMessagePin(a *core.Action) []string {
	op := "取消标注"
	if a.Extra["pin"] == "1" {
		op = "标注"
	}
	lines := []string{"操作：" + op, fmt.Sprintf("频道：<#%s>", a.ChannelID)}
	for _, m := range a.Messages {
		lines = append(lines, "消息："+messageLink(a.GuildID, a.ChannelID, m))
	}
	if p := a.Extra["preview"]; p != "" {
		lines = append(lines, "内容："+p)
	}
	return lines
}

func (messagePinHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if len(a.Messages) == 0 {
		return "", errors.New("没有消息")
	}
	id := a.Messages[0]
	if a.Extra["pin"] == "1" {
		if err := rt.S.ChannelMessagePin(a.ChannelID, id, writeOpts(ctx, a)...); err != nil {
			return "", friendly(err)
		}
		return "已标注", nil
	}
	if err := rt.S.ChannelMessageUnpin(a.ChannelID, id, writeOpts(ctx, a)...); err != nil {
		return "", friendly(err)
	}
	return "已取消标注", nil
}

func (m *Module) onMessagePin(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if !selfPrecheck(ctx, rt, i, "message_pin") {
		return
	}
	msg := resolvedMessage(i.ApplicationCommandData())
	if msg == nil {
		rt.ReplyEphemeral(i, "找不到这条消息。")
		return
	}
	a := &core.Action{Kind: "message_pin", ChannelID: i.ChannelID, Messages: []string{msg.ID}}
	ex := extra(a)
	// 现在没标注就标注，已标注就取消（提出时决定，执行时按这个结果做，重复执行也不会反复横跳）
	if msg.Pinned {
		ex["pin"] = "0"
	} else {
		ex["pin"] = "1"
	}
	ex["preview"] = messageSummaryText(msg, 80)
	rt.Propose(ctx, i, a)
}

// ======== 冲水（批量删消息） ========

type purgeHandler struct{}

func (purgeHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	req, _, err := baseRequest(ctx, rt, a, a.ChannelID)
	if err != nil || !isPanelPurge(a) {
		return req, err
	}
	// 面板可以一次选多个频道：能力表的范围（scope、own_thread）要每个频道都满足。
	// 主频道由统一流程检查，其余的在这里逐个查。
	p, err := paramsFromAction(a)
	if err != nil {
		return req, err
	}
	if p.AllGuild {
		// 全服务器：不能有「只限某区」「只限自己的帖子」——按「不在任何频道」再查一次，限了范围的条目都不会通过
		sub := req
		sub.Action, sub.Actor, sub.Channels, sub.ThreadOwnerID = a.Kind, actor, nil, ""
		if d := rt.Policy.Check(sub); !d.Allowed {
			return req, fmt.Errorf("不能全服务器冲水：%s", d.Reason)
		}
	}
	for _, id := range p.Channels {
		if id == a.ChannelID {
			continue
		}
		chain, ch, err := rt.ChannelChain(ctx, id)
		if err != nil {
			return req, fmt.Errorf("查频道 <#%s> 失败：%w", id, err)
		}
		sub := req
		sub.Action, sub.Actor, sub.Channels, sub.ThreadOwnerID = a.Kind, actor, chain, ""
		if ch != nil && ch.IsThread() {
			sub.ThreadOwnerID = ch.OwnerID
		}
		if d := rt.Policy.Check(sub); !d.Allowed {
			return req, fmt.Errorf("不能在 <#%s> 冲水：%s", id, d.Reason)
		}
	}
	return req, nil
}

func (purgeHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	if isPanelPurge(a) {
		return describePanelPurge(a)
	}
	return describePurge(a)
}

func describePurge(a *core.Action) []string {
	lines := []string{
		fmt.Sprintf("频道：<#%s>", a.ChannelID),
		fmt.Sprintf("条数：%d 条", len(a.Messages)),
	}
	if mem := a.Extra["member"]; mem != "" {
		lines = append(lines, fmt.Sprintf("只删：<@%s>", mem))
	}
	if len(a.Targets) > 0 {
		lines = append(lines, fmt.Sprintf("涉及：%s（共 %d 人）", mentions(a.Targets, 10), len(a.Targets)))
	}
	if n, _ := strconv.Atoi(a.Extra["self"]); n > 0 {
		lines = append(lines, fmt.Sprintf("其中你自己的消息：%d 条", n))
	}
	if n, _ := strconv.Atoi(a.Extra["bots"]); n > 0 {
		lines = append(lines, fmt.Sprintf("其中 bot / webhook 消息：%d 条", n))
	}
	if n, _ := strconv.Atoi(a.Extra["old"]); n > 0 {
		lines = append(lines, fmt.Sprintf("超过 14 天的：%d 条（要逐条删，会慢一些）", n))
	}
	if p := a.Extra["preview"]; p != "" {
		lines = append(lines, "最近几条：")
		for _, l := range strings.Split(p, "\n") {
			lines = append(lines, "· "+l)
		}
	}
	lines = append(lines, reasonLine(a)...)
	lines = append(lines, "（标注过的消息和帖子首楼不会删）")
	return lines
}

func (purgeHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if isPanelPurge(a) {
		return startPanelPurge(rt, a)
	}
	bulk, single := splitByAge(a.Messages, time.Now())
	var res purgeResult
	for _, chunk := range bulk {
		if ctx.Err() != nil {
			res.left += len(chunk)
			continue
		}
		err := rt.S.ChannelMessagesBulkDelete(a.ChannelID, chunk, writeOpts(ctx, a)...)
		if err == nil {
			res.bulk += len(chunk)
			continue
		}
		if restCode(err) == 50013 {
			return "", friendly(err)
		}
		// 批量失败（例如其中有消息已被删），改成逐条删
		rt.Log.Warn("批量删除失败，改逐条删", "action", a.ID, "err", err)
		single = append(single, chunk...)
	}
	for _, id := range single {
		if ctx.Err() != nil {
			res.left++
			continue
		}
		err := rt.S.ChannelMessageDelete(a.ChannelID, id, writeOpts(ctx, a)...)
		switch {
		case err == nil:
			res.single++
		case restCode(err) == 10008 || core.IsNotFound(err):
			res.gone++
		case restCode(err) == 50013:
			return "", friendly(err)
		default:
			res.failed++
		}
	}
	if res.bulk+res.single == 0 && res.failed > 0 {
		return "", fmt.Errorf("一条都没删掉（%s）", res.String())
	}
	return res.String(), nil
}

type purgeResult struct {
	bulk, single, gone, failed, left int
}

func (r purgeResult) String() string {
	s := fmt.Sprintf("已删除 %d 条", r.bulk+r.single)
	if r.bulk > 0 && r.single > 0 {
		s += fmt.Sprintf("（批量 %d，逐条 %d）", r.bulk, r.single)
	}
	if r.gone > 0 {
		s += fmt.Sprintf("；%d 条已经不在了", r.gone)
	}
	if r.failed > 0 {
		s += fmt.Sprintf("；%d 条删除失败", r.failed)
	}
	if r.left > 0 {
		s += fmt.Sprintf("；%d 条因超时没删，请再冲一次", r.left)
	}
	return s
}

// splitByAge 把要删的消息分成「可批量删」的若干批（14 天内，每批 2～100 条）和「要逐条删」的。
// 认不出时间的 ID 也归到逐条删。
func splitByAge(ids []string, now time.Time) (bulk [][]string, single []string) {
	var recent []string
	for _, id := range ids {
		t, err := discordgo.SnowflakeTimestamp(id)
		if err != nil || now.Sub(t) >= bulkMaxAge {
			single = append(single, id)
			continue
		}
		recent = append(recent, id)
	}
	for len(recent) > 0 {
		n := min(bulkMax, len(recent))
		chunk := recent[:n]
		recent = recent[n:]
		if len(chunk) == 1 {
			single = append(single, chunk[0])
			continue
		}
		bulk = append(bulk, chunk)
	}
	return bulk, single
}

// pickPurge 从拉回来的消息（新到旧）里挑出要删的：跳过标注过的、帖子首楼；指定了成员就只要他的。
func pickPurge(msgs []*discordgo.Message, channelID, member string, n int) []*discordgo.Message {
	var out []*discordgo.Message
	for _, m := range msgs {
		if len(out) >= n {
			break
		}
		if m == nil || m.Pinned || m.ID == channelID {
			continue
		}
		if member != "" && (m.Author == nil || m.Author.ID != member) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// purgeAuthors 统计涉及的人（去重，按出现顺序）。发起人自己、bot、webhook 的消息不算「对象」，
// 只计数显示在确认卡上。
func purgeAuthors(msgs []*discordgo.Message, actorID string) (targets []string, self, bots int) {
	seen := map[string]bool{}
	for _, m := range msgs {
		switch {
		case m.WebhookID != "" || m.Author == nil || m.Author.Bot:
			bots++
		case m.Author.ID == actorID:
			self++
		default:
			if !seen[m.Author.ID] {
				seen[m.Author.ID] = true
				targets = append(targets, m.Author.ID)
			}
		}
	}
	return
}

// messageSummaryText 一条消息的简短内容。没开消息内容权限时内容可能是空的。
func messageSummaryText(m *discordgo.Message, n int) string {
	c := strings.Join(strings.Fields(m.Content), " ")
	if c != "" {
		c = truncateRunes(c, n)
	}
	var tags []string
	if len(m.Attachments) > 0 {
		tags = append(tags, fmt.Sprintf("[附件 %d 个]", len(m.Attachments)))
	}
	if len(m.Embeds) > 0 && c == "" {
		tags = append(tags, "[嵌入内容]")
	}
	if len(m.StickerItems) > 0 {
		tags = append(tags, "[贴纸]")
	}
	if c == "" && len(tags) == 0 {
		return "（看不到内容）"
	}
	return strings.TrimSpace(c + " " + strings.Join(tags, " "))
}

// purgePreview 确认卡上的预览：作者、时间、内容摘要。
func purgePreview(msgs []*discordgo.Message, k int) string {
	var lines []string
	for i, m := range msgs {
		if i >= k {
			break
		}
		who := "未知"
		if m.Author != nil {
			who = "<@" + m.Author.ID + ">"
		}
		when := ""
		if t, err := discordgo.SnowflakeTimestamp(m.ID); err == nil {
			when = fmt.Sprintf(" <t:%d:R>", t.Unix())
		}
		lines = append(lines, fmt.Sprintf("%s%s：%s", who, when, messageSummaryText(m, 40)))
	}
	return strings.Join(lines, "\n")
}

func (m *Module) onPurge(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	_, o := core.Options(i)
	// 不填条数就打开冲水面板；填了是原来的快捷用法（本频道最近 N 条）
	if !o.Has("条数") {
		openPurgePanel(rt, i, o.ID("成员"))
		return
	}
	n := int(o.Int("条数"))
	if n < 1 || n > 100 {
		rt.ReplyEphemeral(i, "条数要在 1～100 之间。")
		return
	}
	member := o.ID("成员")
	scan := n
	if member != "" {
		scan = purgeScanLimit
	}
	// 多拉一点，给标注消息、首楼留余量
	if scan < purgeScanLimit && n+10 <= purgeScanLimit {
		scan = n + 10
	}
	msgs, err := fetchRecent(ctx, rt, i.ChannelID, scan)
	if err != nil {
		rt.ReplyEphemeral(i, "读取消息失败："+friendly(err).Error())
		return
	}
	picked := pickPurge(msgs, i.ChannelID, member, n)
	if len(picked) == 0 {
		if member != "" {
			rt.ReplyEphemeral(i, fmt.Sprintf("最近 %d 条消息里没有 <@%s> 的发言。", len(msgs), member))
		} else {
			rt.ReplyEphemeral(i, "没有可以删的消息。")
		}
		return
	}
	actorID := ""
	if i.Member != nil && i.Member.User != nil {
		actorID = i.Member.User.ID
	}
	a := &core.Action{Kind: "purge", ChannelID: i.ChannelID, Reason: o.String("理由")}
	for _, pm := range picked {
		a.Messages = append(a.Messages, pm.ID)
	}
	targets, self, bots := purgeAuthors(picked, actorID)
	a.Targets = targets
	ex := extra(a)
	ex["member"] = member
	ex["self"] = strconv.Itoa(self)
	ex["bots"] = strconv.Itoa(bots)
	ex["old"] = strconv.Itoa(countOld(a.Messages, time.Now()))
	ex["preview"] = purgePreview(picked, previewCount)
	rt.Propose(ctx, i, a)
}

// countOld 数一下超过 14 天、只能逐条删的消息。
func countOld(ids []string, now time.Time) int {
	n := 0
	for _, id := range ids {
		if t, err := discordgo.SnowflakeTimestamp(id); err != nil || now.Sub(t) >= bulkMaxAge {
			n++
		}
	}
	return n
}

// fetchRecent 从新到旧拉最多 limit 条消息。
func fetchRecent(ctx context.Context, rt *core.Runtime, channelID string, limit int) ([]*discordgo.Message, error) {
	var out []*discordgo.Message
	before := ""
	for len(out) < limit {
		page := min(100, limit-len(out))
		ms, err := rt.S.ChannelMessages(channelID, page, before, "", "", discordgo.WithContext(ctx))
		if err != nil {
			return out, err
		}
		out = append(out, ms...)
		if len(ms) < page {
			break
		}
		before = ms[len(ms)-1].ID
	}
	return out, nil
}
