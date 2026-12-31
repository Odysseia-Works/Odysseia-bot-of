// Package forumtitle 是论坛标题导出（/论坛标题）：
//
//	/论坛标题 添加 论坛:#xxx 或 论坛id:123 — 把论坛加进导出列表（论坛 ID 可以是 bot 所在别的服务器的论坛）
//	/论坛标题 移除 论坛id:123            — 从列表移除
//	/论坛标题 列表                       — 看已登记的论坛
//	/论坛标题 导出                       — 所有已登记论坛的帖子标题（活动 + 已归档）导出成 Excel
//	/论坛标题 导出标签                   — 所有已登记论坛的 Tag 列表导出成 Excel
//
// 列表存在 bot 的数据库里（键值表 forumtitle:forums，全局一份，不分服务器）。
// 添加、移除改的是 bot 自己的数据，走 rt.Propose（动作 forum_title_edit）；列表、导出只读（动作 forum_title_export），
// 和数据统计一样直接查能力表、写一条 query 日志，结果只有自己看得到。
package forumtitle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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
	cmdName    = "论坛标题"
	kindExport = "forum_title_export"
	kindEdit   = "forum_title_edit"

	subAdd       = "添加"
	subRemove    = "移除"
	subList      = "列表"
	subExport    = "导出"
	subExportTag = "导出标签"

	optForum   = "论坛"
	optForumID = "论坛id"

	storeKey = "forumtitle:forums"

	// 导出要翻所有已归档的帖子，单独给 12 分钟（交互的回复令牌 15 分钟内有效）
	exportTimeout = 12 * time.Minute
)

func init() { core.Register(kindEdit, editHandler{}) }

type Module struct {
	core.Base
}

func New() *Module             { return &Module{} }
func (m *Module) Name() string { return "forumtitle" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	return []*discordgo.ApplicationCommand{{
		Name:         cmdName,
		Description:  "（管理员）管理论坛标题导出列表并导出 Excel",
		DMPermission: &core.False,
		Options: []*discordgo.ApplicationCommandOption{
			sub(subAdd, "通过频道选择器或论坛 ID 加入导出列表",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: optForum,
					Description: "从当前服务器选择一个 Forum Channel", ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildForum}},
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optForumID,
					Description: "直接输入 Forum Channel ID，可添加 Bot 所在其他服务器的论坛"}),
			sub(subRemove, "按论坛 ID 从导出列表移除",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optForumID,
					Description: "要移除的 Forum Channel ID，可从“列表”中查看", Required: true}),
			sub(subList, "查看当前已登记的论坛"),
			sub(subExport, "导出所有已登记论坛的帖子标题为 Excel"),
			sub(subExportTag, "导出所有已登记论坛的 Tag 列表为 Excel"),
		},
	}}
}

// ---- 已登记的论坛 ----

// 改列表时加锁，防止两个人同时添加互相覆盖（只有一个进程跑这个模块，见模块锁）。
var listMu sync.Mutex

type exportConfig struct {
	ForumIDs []string `json:"forumIds"`
}

func uniqueIDs(ids []string) []string {
	var out []string
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func parseConfig(raw string) (exportConfig, error) {
	var c exportConfig
	if strings.TrimSpace(raw) == "" {
		return c, nil
	}
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return c, fmt.Errorf("读取论坛导出列表失败：%w", err)
	}
	c.ForumIDs = uniqueIDs(c.ForumIDs)
	return c, nil
}

func loadConfig(ctx context.Context, rt *core.Runtime) (exportConfig, error) {
	raw, err := rt.Store.Get(ctx, storeKey)
	if err != nil {
		return exportConfig{}, fmt.Errorf("读取论坛导出列表失败：%w", err)
	}
	return parseConfig(raw)
}

func saveConfig(ctx context.Context, rt *core.Runtime, c exportConfig) error {
	c.ForumIDs = uniqueIDs(c.ForumIDs)
	if c.ForumIDs == nil {
		c.ForumIDs = []string{}
	}
	b, _ := json.Marshal(c)
	return rt.Store.Set(ctx, storeKey, string(b))
}

var reMention = regexp.MustCompile(`^<#(\d+)>$`)
var reDigits = regexp.MustCompile(`^\d+$`)

// normalizeForumID 去掉空白，<#频道ID> 取出 ID。
func normalizeForumID(v string) string {
	v = strings.TrimSpace(v)
	if m := reMention.FindStringSubmatch(v); m != nil {
		return m[1]
	}
	return v
}

// ---- 指令 ----

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand || i.ApplicationCommandData().Name != cmdName {
		return false
	}
	if i.GuildID == "" || i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "❌ 此命令只能在服务器中使用。")
		return true
	}
	sub, o := core.Options(i)
	switch sub {
	case subAdd:
		onAdd(ctx, rt, i, o)
	case subRemove:
		onRemove(ctx, rt, i, o)
	case subList, subExport, subExportTag:
		rt.Defer(i)
		if !canRead(ctx, rt, i) {
			return true
		}
		switch sub {
		case subList:
			onList(ctx, rt, i)
		case subExport:
			onExport(ctx, rt, i)
		default:
			onExportTags(ctx, rt, i)
		}
	default:
		rt.ReplyEphemeral(i, "❌ 未知子命令。")
	}
	return true
}

// canRead 只读的子命令：不走确认卡，直接查能力表（同 /数据统计）。没权限时已经回复过。
func canRead(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	chain, _, err := rt.ChannelChain(ctx, i.ChannelID)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了：查频道失败："+core.ExplainError(err))
		return false
	}
	if d := rt.Policy.Check(policy.Request{Action: kindExport, Actor: core.SubjectOf(i.Member), Channels: chain}); !d.Allowed {
		rt.ReplyEphemeral(i, "❌ "+d.Reason)
		return false
	}
	return true
}

func logQuery(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, sub string, extra map[string]any) {
	data := map[string]any{"kind": kindExport, "sub": sub, "guild_id": i.GuildID}
	for k, v := range extra {
		data[k] = v
	}
	_ = rt.Store.Log(ctx, core.NewID(), i.Member.User.ID, "query", data)
}

// guildNames 查服务器名字（一次导出里缓存）。
type guildNames struct {
	rt *core.Runtime
	m  map[string]string
}

func (g *guildNames) get(ctx context.Context, id string) string {
	if n, ok := g.m[id]; ok {
		return n
	}
	n := id
	if gd, err := g.rt.S.State.Guild(id); err == nil && gd != nil && gd.Name != "" {
		n = gd.Name
	} else if gd, err := g.rt.S.Guild(id, discordgo.WithContext(ctx)); err == nil && gd != nil && gd.Name != "" {
		n = gd.Name
	}
	if g.m == nil {
		g.m = map[string]string{}
	}
	g.m[id] = n
	return n
}

func isForum(c *discordgo.Channel) bool { return c != nil && c.Type == discordgo.ChannelTypeGuildForum }

func onAdd(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	selected, rawID := o.ID(optForum), o.String(optForumID)
	switch {
	case selected == "" && strings.TrimSpace(rawID) == "":
		rt.ReplyEphemeral(i, "❌ 请选择一个论坛，或填写论坛 ID。")
		return
	case selected != "" && strings.TrimSpace(rawID) != "":
		rt.ReplyEphemeral(i, "❌ “论坛”和“论坛id”二选一即可，不要同时填写。")
		return
	}
	if !rt.Policy.Can(core.SubjectOf(i.Member), kindEdit) {
		rt.ReplyEphemeral(i, "❌ 你没有「"+config.ActionLabel(kindEdit)+"」的权限")
		return
	}
	rt.Defer(i)
	id := selected
	if id == "" {
		id = normalizeForumID(rawID)
		if !reDigits.MatchString(id) {
			rt.ReplyEphemeral(i, "❌ 论坛 ID 格式不正确。请填写纯数字频道 ID（也支持 `<#频道ID>`）。")
			return
		}
	}
	forum, err := rt.Channel(ctx, id)
	if err != nil || !isForum(forum) {
		if selected != "" && err == nil {
			rt.ReplyEphemeral(i, "❌ 请选择 Forum Channel。")
			return
		}
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 无法读取论坛 `%s`。请确认它是 Forum Channel，并且 Bot 已加入对应服务器且拥有查看该频道的权限。", id))
		return
	}
	gn := (&guildNames{rt: rt}).get(ctx, forum.GuildID)
	c, err := loadConfig(ctx, rt)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	if slices.Contains(c.ForumIDs, forum.ID) {
		rt.ReplyEphemeral(i, fmt.Sprintf("ℹ️ **%s / %s**（`%s`）已经在导出列表中。", gn, forum.Name, forum.ID))
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindEdit, Extra: map[string]string{
		"op": "add", "forum": forum.ID, "forum_name": forum.Name, "forum_guild": forum.GuildID, "guild_name": gn,
	}})
}

func onRemove(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	id := strings.TrimSpace(o.String(optForumID))
	if !rt.Policy.Can(core.SubjectOf(i.Member), kindEdit) {
		rt.ReplyEphemeral(i, "❌ 你没有「"+config.ActionLabel(kindEdit)+"」的权限")
		return
	}
	rt.Defer(i)
	c, err := loadConfig(ctx, rt)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	if !slices.Contains(c.ForumIDs, id) {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 导出列表中没有论坛 ID `%s`。", id))
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindEdit, Extra: map[string]string{"op": "remove", "forum": id}})
}

// ---- 添加、移除（rt.Propose） ----

type editHandler struct{}

func (editHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	op := a.Extra["op"]
	if (op != "add" && op != "remove") || a.Extra["forum"] == "" {
		return policy.Request{}, errors.New("要指定论坛")
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain, Reason: a.Reason}, nil
}

func (editHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	x := a.Extra
	if x["op"] == "remove" {
		return []string{"操作：从论坛标题导出列表移除", fmt.Sprintf("论坛 ID：`%s`", x["forum"])}
	}
	return []string{"操作：加入论坛标题导出列表", fmt.Sprintf("论坛：**%s / %s**（`%s`）", x["guild_name"], x["forum_name"], x["forum"])}
}

func (editHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	listMu.Lock()
	defer listMu.Unlock()
	c, err := loadConfig(ctx, rt)
	if err != nil {
		return "", err
	}
	next, msg, err := applyEdit(c, a.Extra)
	if err != nil {
		return "", err
	}
	if !slices.Equal(next.ForumIDs, c.ForumIDs) {
		if err := saveConfig(ctx, rt, next); err != nil {
			return "", fmt.Errorf("保存论坛导出列表失败：%w", err)
		}
	}
	return msg, nil
}

// applyEdit 算出改完的列表和给发起人看的结果。
func applyEdit(c exportConfig, x map[string]string) (exportConfig, string, error) {
	id := x["forum"]
	next := exportConfig{ForumIDs: slices.Clone(c.ForumIDs)}
	if x["op"] == "remove" {
		if !slices.Contains(next.ForumIDs, id) {
			return c, "", fmt.Errorf("导出列表中没有论坛 ID `%s`。", id)
		}
		next.ForumIDs = slices.DeleteFunc(next.ForumIDs, func(v string) bool { return v == id })
		return next, fmt.Sprintf("已移除论坛 `%s`。当前剩余 **%d** 个论坛。", id, len(next.ForumIDs)), nil
	}
	if slices.Contains(next.ForumIDs, id) {
		return c, fmt.Sprintf("**%s / %s**（`%s`）已经在导出列表中。", x["guild_name"], x["forum_name"], id), nil
	}
	next.ForumIDs = append(next.ForumIDs, id)
	return next, fmt.Sprintf("已加入论坛 **%s / %s**（`%s`）。当前共 **%d** 个论坛。", x["guild_name"], x["forum_name"], id, len(next.ForumIDs)), nil
}

// ---- 列表 ----

func onList(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	c, err := loadConfig(ctx, rt)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	if len(c.ForumIDs) == 0 {
		rt.ReplyEphemeral(i, "当前还没有登记任何论坛。使用 `/论坛标题 添加`，可选择论坛或直接输入论坛 ID。")
		return
	}
	gn := &guildNames{rt: rt}
	var lines []string
	for _, id := range c.ForumIDs {
		ch, err := rt.Channel(ctx, id)
		switch {
		case err != nil || ch == nil:
			lines = append(lines, fmt.Sprintf("• ❌ `%s` — 无法访问或已删除", id))
		case !isForum(ch):
			lines = append(lines, fmt.Sprintf("• ⚠️ `%s` — 当前不是 Forum Channel", id))
		default:
			lines = append(lines, fmt.Sprintf("• **%s / %s** — `%s`", gn.get(ctx, ch.GuildID), ch.Name, ch.ID))
		}
	}
	logQuery(ctx, rt, i, subList, nil)
	rt.ReplyEphemeral(i, clip(fmt.Sprintf("当前已登记 **%d** 个论坛：\n%s", len(c.ForumIDs), strings.Join(lines, "\n")), 2000))
}

// ---- 导出 ----

// errorSummary 没导出成功的论坛。
func errorSummary(errs []string) string {
	if len(errs) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\n⚠️ 有 %d 个论坛未成功导出：\n%s", len(errs), bulletList(errs))
}

func bulletList(xs []string) string {
	var b strings.Builder
	for n, x := range xs {
		if n > 0 {
			b.WriteString("\n")
		}
		b.WriteString("• " + x)
	}
	return b.String()
}

// loadForums 读出已登记的论坛，逐个查频道。查不到、不是论坛的记进 errs。
func loadForums(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) (forums []*discordgo.Channel, ids []string, errs []string, ok bool) {
	c, err := loadConfig(ctx, rt)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return nil, nil, nil, false
	}
	if len(c.ForumIDs) == 0 {
		rt.ReplyEphemeral(i, "❌ 当前没有登记论坛。请先使用 `/论坛标题 添加`。")
		return nil, nil, nil, false
	}
	for _, id := range c.ForumIDs {
		ch, err := rt.Channel(ctx, id)
		switch {
		case err != nil || ch == nil:
			errs = append(errs, id+": 频道不存在或 Bot 无权访问")
		case !isForum(ch):
			errs = append(errs, id+": 不是 Forum Channel")
		default:
			forums = append(forums, ch)
		}
	}
	return forums, c.ForumIDs, errs, true
}

func onExport(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), exportTimeout)
	defer cancel()
	forums, ids, errs, ok := loadForums(ctx, rt, i)
	if !ok {
		return
	}
	gn := &guildNames{rt: rt}
	active := map[string][]*discordgo.Channel{} // 服务器 → 活动帖子（每个服务器只查一次）
	var rows []threadRow
	success := 0
	for _, forum := range forums {
		threads, err := fetchForumThreads(ctx, rt, forum, active)
		if err != nil {
			rt.Log.Warn("论坛标题导出：抓取论坛失败", "forum", forum.ID, "err", err)
			errs = append(errs, forum.ID+": 抓取失败（"+core.ExplainError(err)+"）")
			continue
		}
		name := gn.get(ctx, forum.GuildID)
		for _, th := range threads {
			rows = append(rows, toThreadRow(name, forum, th))
		}
		success++
		rt.Log.Info("论坛标题导出：完成一个论坛", "forum", forum.ID, "threads", len(threads))
	}
	if len(rows) == 0 {
		detail := ""
		if len(errs) > 0 {
			detail = "\n\n" + bulletList(errs)
		}
		rt.ReplyEphemeral(i, clip("❌ 没有抓取到任何帖子。"+detail, 2000))
		return
	}
	sortThreadRows(rows)
	data, err := buildThreadWorkbook(rows, time.Now())
	if err != nil {
		rt.ReplyEphemeral(i, "出错了：生成 Excel 失败："+err.Error())
		return
	}
	logQuery(ctx, rt, i, subExport, map[string]any{"forums": len(ids), "ok": success, "threads": len(rows)})
	msg := fmt.Sprintf("✅ 导出完成，共 **%d** 个帖子，成功读取 **%d/%d** 个论坛。", len(rows), success, len(ids)) + errorSummary(errs)
	sendFile(rt, i, msg, "forum-titles-"+fileStamp(time.Now())+".xlsx", data)
}

func onExportTags(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	forums, ids, errs, ok := loadForums(ctx, rt, i)
	if !ok {
		return
	}
	gn := &guildNames{rt: rt}
	var rows []tagRow
	tags := 0
	for _, forum := range forums {
		rows = append(rows, toTagRows(gn.get(ctx, forum.GuildID), forum)...)
		tags += len(forum.AvailableTags)
	}
	if len(rows) == 0 {
		detail := ""
		if len(errs) > 0 {
			detail = "\n\n" + bulletList(errs)
		}
		rt.ReplyEphemeral(i, clip("❌ 没有读取到任何论坛。"+detail, 2000))
		return
	}
	sortTagRows(rows)
	data, err := buildTagWorkbook(rows, time.Now())
	if err != nil {
		rt.ReplyEphemeral(i, "出错了：生成 Excel 失败："+err.Error())
		return
	}
	logQuery(ctx, rt, i, subExportTag, map[string]any{"forums": len(ids), "ok": len(forums), "tags": tags})
	msg := fmt.Sprintf("✅ Tag 导出完成，共 **%d** 个 Tag，成功读取 **%d/%d** 个论坛。", tags, len(forums), len(ids)) + errorSummary(errs)
	sendFile(rt, i, msg, "forum-tags-"+fileStamp(time.Now())+".xlsx", data)
}

const xlsxType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

func sendFile(rt *core.Runtime, i *discordgo.InteractionCreate, msg, name string, data []byte) {
	content := clip(msg, 2000)
	edit := &discordgo.WebhookEdit{Content: &content, AllowedMentions: &discordgo.MessageAllowedMentions{},
		Files: []*discordgo.File{{Name: name, ContentType: xlsxType, Reader: bytes.NewReader(data)}}}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, edit); err != nil {
		rt.Log.Warn("论坛标题导出：发文件失败", "err", err, "bytes", len(data))
		rt.ReplyEphemeral(i, fmt.Sprintf("出错了：发不出 Excel（%.1f MB）：%s", float64(len(data))/1e6, core.ExplainError(err)))
	}
}

// fileStamp 文件名里的时间：ISO 时间（UTC）把 : 和 . 换成 -。
func fileStamp(t time.Time) string {
	return strings.NewReplacer(":", "-", ".", "-").Replace(t.UTC().Format("2006-01-02T15:04:05.000Z"))
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
