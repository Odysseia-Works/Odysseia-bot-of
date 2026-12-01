// Package stats 是数据统计（/数据统计），替代已停用的 Odysseia-Stats
// （它原来的 /全服数据 /频道数据 /论坛数据 /子区数据 /身份组数据 并成一条指令的五个子指令）。
//
// 数据是 bot 从开启那天起自己记的：每条成员消息在「哪天、哪个频道、谁」上 +1，
// 发消息时带着的每个身份组 +1，成员加入/离开、新帖各 +1。只存计数，不存消息内容。
// 只统计配置里 guilds 写了的服务器。更早的数据可以从 DC 消息备份离线导入（见 importer.go）。
//
// 只读：不改动任何人或服务器，所以不走确认卡；能不能用看能力表里的 stats_view，结果只有自己看得到。
package stats

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	cmdName  = "数据统计"
	kindView = "stats_view"

	subGuild   = "全服"
	subChannel = "频道"
	subForum   = "论坛"
	subThread  = "子区"
	subRole    = "身份组"

	optDays   = "天数"
	optCSV    = "导出csv"
	optTarget = "对象"
	optRole   = "身份组"

	flushEvery = time.Minute
	pruneEvery = 24 * time.Hour
	maxDays    = 400
	topN       = 10
)

type Module struct {
	core.Base
	mu    sync.Mutex
	rec   *recorder
	store *statsStore
}

func New() *Module             { return &Module{} }
func (m *Module) Name() string { return "stats" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	days := func(def string) *discordgo.ApplicationCommandOption {
		min := float64(1)
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: optDays,
			Description: "统计最近几天（含今天），默认 " + def, MinValue: &min, MaxValue: maxDays}
	}
	csvOpt := &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: optCSV,
		Description: "同时附上 CSV 文件（只有你看得到）"}
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc,
			Options: append(opts, csvOpt)}
	}
	return []*discordgo.ApplicationCommand{{
		Name:                     cmdName,
		Description:              "查看服务器数据统计（只有你看得到）",
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageRoles),
		DMPermission:             &core.False,
		Options: []*discordgo.ApplicationCommandOption{
			sub(subGuild, "全服：成员数、近 1/7/30 天发言、进出人数、最活跃频道", days("7（只影响最活跃频道）")),
			sub(subChannel, "某个频道（含其下子区）的发言、活跃成员、按天趋势",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: optTarget, Description: "频道", Required: true,
					ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews,
						discordgo.ChannelTypeGuildVoice, discordgo.ChannelTypeGuildStageVoice}},
				days("7")),
			sub(subForum, "某个论坛的发言、新帖数、活跃成员、按天趋势",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: optTarget, Description: "论坛", Required: true,
					ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildForum, discordgo.ChannelTypeGuildMedia}},
				days("7")),
			sub(subThread, "某个帖子/子区的发言、活跃成员、按天趋势",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: optTarget, Description: "帖子或子区（不填＝当前所在的帖子）",
					ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildPublicThread, discordgo.ChannelTypeGuildPrivateThread,
						discordgo.ChannelTypeGuildNewsThread}},
				days("7")),
			sub(subRole, "各身份组人数、近 N 天该组成员发言数",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: optRole, Description: "只看这一个身份组（不填＝全部）"},
				days("7")),
			activeSub(),
		},
	}}
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if !rt.Cfg.Stats.Enabled {
		return
	}
	st := m.storeFor(rt)
	if err := st.init(); err != nil {
		rt.Log.Error("数据统计建表失败，不记录", "err", err)
		return
	}
	rec := m.recorderFor(rt)
	remove := []func(){
		core.On(rt, "stats:消息", func(_ *discordgo.Session, ev *discordgo.MessageCreate) {
			if ev != nil {
				rec.message(ev.Message, time.Now())
			}
		}),
		core.On(rt, "stats:成员加入", func(_ *discordgo.Session, ev *discordgo.GuildMemberAdd) {
			if ev != nil && ev.Member != nil {
				rec.memberJoin(ev.GuildID, ev.User != nil && ev.User.Bot, time.Now())
			}
		}),
		core.On(rt, "stats:成员离开", func(_ *discordgo.Session, ev *discordgo.GuildMemberRemove) {
			if ev != nil && ev.Member != nil {
				rec.memberLeave(ev.GuildID, ev.User != nil && ev.User.Bot, time.Now())
			}
		}),
		core.On(rt, "stats:新帖", func(_ *discordgo.Session, ev *discordgo.ThreadCreate) {
			if ev != nil {
				rec.thread(ev.Channel, ev.NewlyCreated, time.Now())
			}
		}),
	}
	defer func() {
		for _, f := range remove {
			f()
		}
	}()
	m.prune(ctx, rt)
	flush := time.NewTicker(flushEvery)
	defer flush.Stop()
	prune := time.NewTicker(pruneEvery)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := rec.flush(c, st); err != nil {
				rt.Log.Warn("数据统计最后一次落库失败", "err", err)
			}
			cancel()
			return
		case <-flush.C:
			if err := rec.flush(ctx, st); err != nil {
				rt.Log.Warn("数据统计落库失败，下次再试", "err", err)
			}
		case <-prune.C:
			m.prune(ctx, rt)
		}
	}
}

func (m *Module) storeFor(rt *core.Runtime) *statsStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		m.store = newStatsStore(rt.Store.DB())
	}
	return m.store
}

func (m *Module) recorderFor(rt *core.Runtime) *recorder {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rec == nil {
		cache := &parentCache{}
		m.rec = newRecorder(
			func(g string) bool { return rt.Cfg.Guild(g) != nil },
			func(ctx context.Context, id string) string {
				if p, ok := cache.get(id); ok {
					return p
				}
				c, err := rt.Channel(ctx, id)
				if err != nil {
					return "" // 查不到这次先空着，不缓存，下次落库再查
				}
				p := threadParent(c)
				cache.put(id, p)
				return p
			})
	}
	return m.rec
}

func (m *Module) prune(ctx context.Context, rt *core.Runtime) {
	keep := rt.Cfg.Stats.RetentionOrDefault()
	before := dayOf(time.Now().Add(-keep))
	n, err := m.storeFor(rt).prune(ctx, before)
	if err != nil {
		rt.Log.Warn("数据统计清理旧数据失败", "err", err)
		return
	}
	if n > 0 {
		rt.Log.Info("数据统计清理了旧数据", "before", before, "rows", n)
	}
}

// ---- 指令 ----

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand || i.ApplicationCommandData().Name != cmdName {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "❌ 请在服务器里用。")
		return true
	}
	rt.Defer(i)
	// 只读：不走 core 的确认流程（那里暂停时会拒绝），直接查能力表。
	chain, _, err := rt.ChannelChain(ctx, i.ChannelID)
	if err != nil {
		rt.ReplyEphemeral(i, "出错了：查频道失败："+err.Error())
		return true
	}
	actor := core.SubjectOf(i.Member)
	if d := rt.Policy.Check(policy.Request{Action: kindView, Actor: actor, Channels: chain}); !d.Allowed {
		rt.ReplyEphemeral(i, "❌ "+d.Reason)
		return true
	}
	sub, o := core.Options(i)
	if sub == subActive {
		// 当场问 Discord，不用 bot 记的计数，所以不看 stats.enabled
		m.replyActive(ctx, rt, i, o)
		return true
	}
	if !rt.Cfg.Stats.Enabled || rt.Cfg.Guild(i.GuildID) == nil {
		rt.ReplyEphemeral(i, "❌ 这个服务器没有开数据统计（配置文件里 stats.enabled 没打开，或者服务器不在 guilds 里）。")
		return true
	}
	n := int(o.Int(optDays))
	if n <= 0 {
		n = 7
	}
	if n > maxDays {
		n = maxDays
	}
	if keep := int(rt.Cfg.Stats.RetentionOrDefault() / (24 * time.Hour)); n > keep {
		n = keep
	}
	st := m.storeFor(rt)
	// 先把内存里还没落库的计数写进去，查到的才是最新的
	if err := m.recorderFor(rt).flush(ctx, st); err != nil {
		rt.Log.Warn("数据统计落库失败", "err", err)
	}
	q := &query{rt: rt, st: st, guildID: i.GuildID, days: n, now: time.Now()}
	var res *result
	switch sub {
	case subGuild:
		res, err = q.guild(ctx)
	case subChannel:
		res, err = q.channel(ctx, o.ID(optTarget), subChannel)
	case subForum:
		res, err = q.channel(ctx, o.ID(optTarget), subForum)
	case subThread:
		id := o.ID(optTarget)
		if id == "" {
			if len(chain) > 0 {
				if c, _ := rt.Channel(ctx, chain[0]); c != nil && c.IsThread() {
					id = c.ID
				}
			}
			if id == "" {
				rt.ReplyEphemeral(i, "❌ 请选一个帖子/子区，或者在帖子里用这条指令。")
				return true
			}
		}
		res, err = q.channel(ctx, id, subThread)
	case subRole:
		res, err = q.roles(ctx, o.ID(optRole))
	default:
		rt.ReplyEphemeral(i, "❌ 未知的子指令。")
		return true
	}
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return true
	}
	_ = rt.Store.Log(ctx, core.NewID(), actor.UserID, "query", map[string]any{"kind": kindView, "sub": sub, "days": n, "guild_id": i.GuildID})
	m.reply(rt, i, res, o.Bool(optCSV))
	return true
}

func (m *Module) reply(rt *core.Runtime, i *discordgo.InteractionCreate, res *result, withCSV bool) {
	embed := &discordgo.MessageEmbed{Title: res.Title, Description: clip(res.Body, 4000), Color: 0x5865F2,
		Footer: &discordgo.MessageEmbedFooter{Text: res.Footer}}
	content := ""
	edit := &discordgo.WebhookEdit{Content: &content, Embeds: &[]*discordgo.MessageEmbed{embed},
		AllowedMentions: &discordgo.MessageAllowedMentions{}}
	if withCSV && res.CSV != nil {
		edit.Files = []*discordgo.File{{Name: res.CSVName, ContentType: "text/csv", Reader: bytes.NewReader(res.CSV)}}
	}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, edit); err != nil {
		rt.Log.Warn("数据统计回复失败", "err", err)
		rt.ReplyEphemeral(i, "出错了：发不出结果："+core.ExplainError(err))
	}
}

// replyActive /数据统计 活跃帖子：统计完回摘要，名单放附件。
func (m *Module) replyActive(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	n := int(o.Int(optDays))
	if n <= 0 {
		n = 7
	}
	n = min(n, maxActiveDays)
	// 帖子多时要逐个查楼主，单独给 10 分钟（交互的回复令牌 15 分钟内有效）
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	q := &query{rt: rt, guildID: i.GuildID, days: n, now: time.Now()}
	res, files, err := q.activePosts(ctx, o.ID(optActiveIn))
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	_ = rt.Store.Log(ctx, core.NewID(), i.Member.User.ID, "query", map[string]any{"kind": kindView, "sub": subActive, "days": n,
		"guild_id": i.GuildID, "channel": o.ID(optActiveIn)})
	embed := &discordgo.MessageEmbed{Title: res.Title, Description: clip(res.Body, 4000), Color: 0x5865F2,
		Footer: &discordgo.MessageEmbedFooter{Text: res.Footer}}
	content := ""
	edit := &discordgo.WebhookEdit{Content: &content, Embeds: &[]*discordgo.MessageEmbed{embed},
		AllowedMentions: &discordgo.MessageAllowedMentions{}}
	for _, f := range files {
		edit.Files = append(edit.Files, &discordgo.File{Name: f.Name, ContentType: f.Type, Reader: bytes.NewReader(f.Data)})
	}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, edit); err != nil {
		rt.Log.Warn("活跃帖子统计回复失败", "err", err)
		rt.ReplyEphemeral(i, "出错了：发不出结果："+core.ExplainError(err))
	}
}

// result 是一次查询的结果。
type result struct {
	Title   string
	Body    string
	Footer  string
	CSV     []byte
	CSVName string
}

type query struct {
	rt      *core.Runtime
	st      *statsStore
	guildID string
	days    int
	now     time.Time
}

func (q *query) footer(ctx context.Context) string {
	first, _ := q.st.firstDay(ctx, q.guildID)
	if first == "" {
		return "日期按北京时间；bot 还没记到数据"
	}
	return "日期按北京时间；bot 从 " + first + " 开始记录，更早的没有数据（除非离线导入过）"
}

func (q *query) channelName(id string) string {
	if c, err := q.rt.S.State.Channel(id); err == nil && c != nil {
		return c.Name
	}
	return ""
}

func (q *query) guild(ctx context.Context) (*result, error) {
	var b strings.Builder
	members := -1
	if g, err := q.rt.S.GuildWithCounts(q.guildID, discordgo.WithContext(ctx)); err == nil && g != nil {
		members = g.ApproximateMemberCount
	}
	fmt.Fprintf(&b, "**成员数**：%s\n\n", membersText(members))
	b.WriteString("```\n时间       发言数   发言人数   新加入   离开   新帖\n")
	header := []string{"时间", "发言数", "发言人数", "新加入", "离开", "新帖"}
	var rows [][]string
	for _, n := range []int{1, 7, 30} {
		from, to := window(q.now, n)
		t, err := q.st.totals(ctx, q.guildID, scope{Mode: scopeAll}, from, to)
		if err != nil {
			return nil, err
		}
		j, l, err := q.st.memberFlow(ctx, q.guildID, from, to)
		if err != nil {
			return nil, err
		}
		th, err := q.st.newThreads(ctx, q.guildID, "", from, to)
		if err != nil {
			return nil, err
		}
		label := fmt.Sprintf("近 %d 天", n)
		fmt.Fprintf(&b, "%-7s %9d %10d %8d %6d %6d\n", fmt.Sprintf("%dd", n), t.Messages, t.Speakers, j, l, th)
		rows = append(rows, []string{label, itoa(t.Messages), itoa(t.Speakers), itoa(j), itoa(l), itoa(th)})
	}
	b.WriteString("```\n")
	from, to := window(q.now, q.days)
	top, err := q.st.topChannels(ctx, q.guildID, from, to, topN)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(&b, "**最活跃频道 Top%d**（近 %d 天，帖子/子区并进所属论坛/频道）\n%s", topN, q.days, rankLines(top, channelMention, true))
	rows = append(rows, []string{}, []string{fmt.Sprintf("最活跃频道（近 %d 天）", q.days), "频道ID", "频道名", "发言数", "发言人数"})
	for i, r := range top {
		rows = append(rows, []string{itoa(i + 1), r.ID, q.channelName(r.ID), itoa(r.Messages), itoa(r.Speakers)})
	}
	return &result{Title: "📊 全服数据", Body: b.String(), Footer: q.footer(ctx),
		CSV: csvBytes(header, rows), CSVName: "全服数据-" + dayOf(q.now) + ".csv"}, nil
}

func (q *query) channel(ctx context.Context, id, kind string) (*result, error) {
	if id == "" {
		return nil, fmt.Errorf("没有选%s", kind)
	}
	c, err := q.rt.Channel(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("找不到这个%s：%s", kind, core.ExplainError(err))
	}
	if c.GuildID != q.guildID {
		return nil, fmt.Errorf("只能查本服务器的%s", kind)
	}
	sc := scope{Mode: scopeTree, Channel: id}
	threadParent := ""
	note := "含其下子区"
	switch kind {
	case subThread:
		sc.Mode = scopeExact
		note = ""
	case subForum:
		threadParent = id
		note = "所有帖子"
	default:
		threadParent = id // 文字频道下面开的子区也算「新帖」
	}
	days := dayRange(q.now, q.days)
	from, to := days[0], days[len(days)-1]
	t, err := q.st.totals(ctx, q.guildID, sc, from, to)
	if err != nil {
		return nil, err
	}
	top, err := q.st.topUsers(ctx, q.guildID, sc, from, to, topN)
	if err != nil {
		return nil, err
	}
	trend, err := q.st.daily(ctx, q.guildID, sc, days, threadParent)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s　近 %d 天", channelMention(id), q.days)
	if note != "" {
		b.WriteString("（" + note + "）")
	}
	fmt.Fprintf(&b, "\n**发言数**：%s　**发言人数**：%s", num(t.Messages), num(t.Speakers))
	threads := 0
	if threadParent != "" {
		for _, r := range trend {
			threads += r.Threads
		}
		label := "新子区数"
		if kind == subForum {
			label = "新帖数"
		}
		fmt.Fprintf(&b, "　**%s**：%s", label, num(threads))
	}
	fmt.Fprintf(&b, "\n\n**最活跃成员 Top%d**\n%s\n\n**按天趋势**", topN, rankLines(top, userMention, false))
	if len(trend) > trendMaxRows {
		fmt.Fprintf(&b, "（最近 %d 天，完整的请导出 CSV）", trendMaxRows)
	}
	b.WriteString("\n" + trendTable(trend, threadParent != ""))

	header := []string{"日期", "发言数", "发言人数", "新帖数"}
	var rows [][]string
	for _, r := range trend {
		rows = append(rows, []string{r.Day, itoa(r.Messages), itoa(r.Speakers), itoa(r.Threads)})
	}
	rows = append(rows, []string{}, []string{"最活跃成员", "用户ID", "发言数"})
	for i, r := range top {
		rows = append(rows, []string{itoa(i + 1), r.ID, itoa(r.Messages)})
	}
	name := c.Name
	if name == "" {
		name = id
	}
	return &result{Title: "📊 " + kind + "数据：" + name, Body: b.String(), Footer: q.footer(ctx),
		CSV: csvBytes(header, rows), CSVName: kind + "数据-" + id + "-" + dayOf(q.now) + ".csv"}, nil
}

func (q *query) roles(ctx context.Context, only string) (*result, error) {
	from, to := window(q.now, q.days)
	msgs, err := q.st.roleMessages(ctx, q.guildID, from, to)
	if err != nil {
		return nil, err
	}
	counts, countErr := roleMemberCounts(q.rt, q.guildID)
	var roles []*discordgo.Role
	if g, err := q.rt.S.State.Guild(q.guildID); err == nil && g != nil {
		roles = g.Roles
	}
	if len(roles) == 0 {
		roles, err = q.rt.S.GuildRoles(q.guildID, discordgo.WithContext(ctx))
		if err != nil {
			return nil, fmt.Errorf("查身份组失败：%s", core.ExplainError(err))
		}
	}
	rows := buildRoleRows(roles, q.guildID, counts, msgs, only)
	var b strings.Builder
	if countErr != nil {
		b.WriteString("⚠️ 取不到各组人数（" + countErr.Error() + "），人数一栏显示「—」。\n")
	}
	fmt.Fprintf(&b, "近 %d 天。发言数＝发消息时带着这个组的成员发的消息数（一条消息会算进他的每个组）。\n\n", q.days)
	shown := rows
	if only == "" && len(shown) > 25 {
		shown = shown[:25]
	}
	if len(shown) == 0 {
		b.WriteString("（没有身份组）")
	}
	for i, r := range shown {
		fmt.Fprintf(&b, "%d. <@&%s> — %s 人，发言 %s 条\n", i+1, r.ID, membersText(r.Members), num(r.Messages))
	}
	if len(rows) > len(shown) {
		fmt.Fprintf(&b, "…还有 %d 个身份组，完整的请导出 CSV", len(rows)-len(shown))
	}
	var csvRows [][]string
	for _, r := range rows {
		m := ""
		if r.Members >= 0 {
			m = itoa(r.Members)
		}
		csvRows = append(csvRows, []string{r.ID, r.Name, m, itoa(r.Messages)})
	}
	return &result{Title: "📊 身份组数据", Body: b.String(), Footer: q.footer(ctx),
		CSV: csvBytes([]string{"身份组ID", "名字", "人数", fmt.Sprintf("近%d天发言数", q.days)}, csvRows), CSVName: "身份组数据-" + dayOf(q.now) + ".csv"}, nil
}

// buildRoleRows 拼出身份组表：去掉 @everyone 和 bot 自带的组，only 不为空时只留这一个，按发言数排序。
func buildRoleRows(roles []*discordgo.Role, guildID string, counts map[string]int, msgs map[string]int, only string) []roleRow {
	var out []roleRow
	for _, r := range roles {
		if r == nil || r.ID == guildID || r.Managed {
			continue
		}
		if only != "" && r.ID != only {
			continue
		}
		n := -1
		if counts != nil {
			n = counts[r.ID]
		}
		out = append(out, roleRow{ID: r.ID, Name: r.Name, Members: n, Messages: msgs[r.ID]})
	}
	sortRoleRows(out)
	return out
}

func itoa(n int) string { return fmt.Sprint(n) }
