package threads

// 冲水面板：
//
//	/冲水 → 只有自己看得到的面板：选成员（可多选，也能「输入用户 ID」填已退服的人）、选频道或类别（最多 25 个）
//	或改成全服务器、排除哪些频道/类别/子区（下拉最多 25 个，另可在「输入用户 ID」里贴链接或 ID）、选时间范围、
//	是否包含子区，点「立即开始」弹表单填理由（自定义时间也在这里填）→ 面板原地变成确认卡（rt.Propose，动作 purge）
//	→ 确认后后台任务开始，同一条消息显示进度，可以暂停、继续、取消。已有任务在跑时「立即开始」换成「任务」，
//	点了回到那个任务的进度面板（关掉了原来那条消息也能找回来）。
//
// 面板选的东西太多（最多 25 个人 + 25 个频道），塞不进 custom_id，所以草稿放在内存里，
// custom_id 只带草稿编号：pf:<op>:<草稿ID>。草稿 30 分钟不动就丢掉，bot 重启也会丢，重新打开面板即可。

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	pfPrefix = "pf:"
	draftTTL = 30 * time.Minute
	// 面板里最多选几个人、几个频道（Discord 下拉框最多 25 个）
	panelMaxUsers    = 25
	panelMaxChannels = 25
	// 排除项（下拉 25 个 + 手填的）合计最多几个
	maxExcluded = 200
)

// 能选的频道类型。选类别＝类别下面的文字、公告、论坛、媒体、语音频道。
var purgeChannelTypes = []discordgo.ChannelType{
	discordgo.ChannelTypeGuildCategory, discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews, discordgo.ChannelTypeGuildForum, discordgo.ChannelTypeGuildMedia,
	discordgo.ChannelTypeGuildPublicThread, discordgo.ChannelTypeGuildPrivateThread, discordgo.ChannelTypeGuildNewsThread,
	discordgo.ChannelTypeGuildVoice,
}

// 时间范围选项。after/before 两项要在开始时填北京时间。
var purgeRanges = []struct {
	Value, Label, Desc string
	Dur                time.Duration
}{
	{"1h", "最近 1 小时", "只删 1 小时内的消息", time.Hour},
	{"24h", "最近 24 小时", "只删 24 小时内的消息", 24 * time.Hour},
	{"7d", "最近 7 天", "只删 7 天内的消息", 7 * 24 * time.Hour},
	{"30d", "最近 30 天", "只删 30 天内的消息", 30 * 24 * time.Hour},
	{"all", "全部历史", "删除任务开始前的全部消息（可能很慢）", 0},
	// 下面三项是「截止时间」：只删早于这个时间的消息（值以 b 开头）
	{"b1d", "早于一天前", "只删除早于一天前的消息", 24 * time.Hour},
	{"b7d", "早于七天前", "只删除早于七天前的消息", 7 * 24 * time.Hour},
	{"b30d", "早于三十天前", "只删除早于三十天前的消息", 30 * 24 * time.Hour},
	{"after", "某个时间之后（自定义）", "开始时填北京时间，删这之后的消息", 0},
	{"before", "某个时间之前（自定义截止时间）", "开始时填北京时间，删早于这个时间的消息", 0},
}

const defaultRange = "24h"

func rangeLabel(v string) string {
	for _, r := range purgeRanges {
		if r.Value == v {
			return r.Label
		}
	}
	return v
}

func rangeNeedsTime(v string) bool { return v == "after" || v == "before" }

// purgeWindow 算出要删的时间段 [after, before)。零值表示不限（before 为零时以任务开始时间为准）。
func purgeWindow(rng string, custom, now time.Time) (after, before time.Time) {
	switch rng {
	case "after":
		return custom, time.Time{}
	case "before":
		return time.Time{}, custom
	case "all":
		return time.Time{}, time.Time{}
	}
	for _, r := range purgeRanges {
		if r.Value == rng && r.Dur > 0 {
			if strings.HasPrefix(rng, "b") {
				return time.Time{}, now.Add(-r.Dur)
			}
			return now.Add(-r.Dur), time.Time{}
		}
	}
	return now.Add(-24 * time.Hour), time.Time{}
}

// ---- 北京时间解析 ----

var beijing = time.FixedZone("北京时间", 8*3600)

var (
	reDateTime = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})(?:[ T](\d{1,2}):(\d{2}))?$`)
	reUnixSec  = regexp.MustCompile(`^\d{10}$`)
	reUnixMs   = regexp.MustCompile(`^\d{13}$`)
)

// parseBeijingTime 支持北京时间 YYYY-MM-DD、YYYY-MM-DD HH:mm，以及 10 位秒、13 位毫秒的 Unix 时间戳。
// 只写日期时按当天 00:00。不能晚于现在 5 分钟以上。
func parseBeijingTime(raw string, now time.Time) (time.Time, error) {
	v := strings.TrimSpace(raw)
	bad := fmt.Errorf("时间看不懂，请写成 2026-11-20 或 2026-11-20 18:30（北京时间）")
	var t time.Time
	switch {
	case v == "":
		return t, fmt.Errorf("请填写时间（北京时间，如 2026-11-20 18:30）")
	case reUnixSec.MatchString(v):
		n, _ := strconv.ParseInt(v, 10, 64)
		t = time.Unix(n, 0)
	case reUnixMs.MatchString(v):
		n, _ := strconv.ParseInt(v, 10, 64)
		t = time.UnixMilli(n)
	default:
		m := reDateTime.FindStringSubmatch(v)
		if m == nil {
			return t, bad
		}
		num := func(s string) int { n, _ := strconv.Atoi(s); return n }
		y, mo, d, h, mi := num(m[1]), num(m[2]), num(m[3]), num(m[4]), num(m[5])
		t = time.Date(y, time.Month(mo), d, h, mi, 0, 0, beijing)
		// 防止 2 月 30 日这种被自动进位
		if t.Year() != y || int(t.Month()) != mo || t.Day() != d || t.Hour() != h || t.Minute() != mi {
			return time.Time{}, bad
		}
	}
	if t.Unix() <= discordEpoch/1000 {
		return time.Time{}, bad
	}
	if t.After(now.Add(5 * time.Minute)) {
		return time.Time{}, fmt.Errorf("时间不能晚于现在")
	}
	return t, nil
}

func formatBeijing(t time.Time) string { return t.In(beijing).Format("2006-01-02 15:04") }

// ---- 草稿 ----

type purgeDraft struct {
	ID        string
	GuildID   string
	ActorID   string
	Origin    string // 打开面板的频道，没选频道时就冲这里
	Users     []string
	Channels  []string
	Range     string
	NoThreads bool
	AllGuild  bool     // 全服务器（选的频道不用，子区固定包含）
	ExclSel   []string // 排除：下拉里选的
	ExclIDs   []string // 排除：「输入用户 ID」表单里贴的链接或 ID
	touched   time.Time
}

type draftStore struct {
	mu sync.Mutex
	m  map[string]*purgeDraft
}

var drafts = &draftStore{m: map[string]*purgeDraft{}}

func (s *draftStore) put(d *purgeDraft, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, x := range s.m {
		if now.Sub(x.touched) > draftTTL {
			delete(s.m, id)
		}
	}
	d.touched = now
	s.m[d.ID] = d
}

// get 返回草稿的副本（改完用 put 存回去）。
func (s *draftStore) get(id string, now time.Time) (purgeDraft, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.m[id]
	if !ok || now.Sub(d.touched) > draftTTL {
		delete(s.m, id)
		return purgeDraft{}, false
	}
	d.touched = now
	cp := *d
	cp.Users = slices.Clone(d.Users)
	cp.Channels = slices.Clone(d.Channels)
	cp.ExclSel = slices.Clone(d.ExclSel)
	cp.ExclIDs = slices.Clone(d.ExclIDs)
	return cp, true
}

func (s *draftStore) drop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
}

func (d purgeDraft) channels() []string {
	if d.AllGuild {
		return nil
	}
	if len(d.Channels) == 0 {
		return []string{d.Origin}
	}
	return d.Channels
}

// excluded 下拉选的和手填的排除项合在一起（去重）。
func (d purgeDraft) excluded() []string {
	return uniq(append(slices.Clone(d.ExclSel), d.ExclIDs...), maxExcluded+panelMaxChannels)
}

// threads 实际是否包含聊天频道的子区：全服务器固定包含。
func (d purgeDraft) threads() bool { return d.AllGuild || !d.NoThreads }

func pfID(op, draftID string) string { return pfPrefix + op + ":" + draftID }

func parsePfID(id string) (op, draftID string, ok bool) {
	if !strings.HasPrefix(id, pfPrefix) {
		return "", "", false
	}
	op, draftID, ok = strings.Cut(strings.TrimPrefix(id, pfPrefix), ":")
	return op, draftID, ok && op != "" && draftID != ""
}

// ---- 面板 ----

func channelMentions(ids []string, max int) string {
	var b strings.Builder
	for i, id := range ids {
		if i >= max {
			fmt.Fprintf(&b, " 等 %d 个", len(ids))
			break
		}
		if i > 0 {
			b.WriteString(" ")
		}
		fmt.Fprintf(&b, "<#%s>", id)
	}
	return b.String()
}

func panelContent(d purgeDraft, notice string) string {
	who := "❌ 未选择"
	if len(d.Users) > 0 {
		who = mentions(d.Users, 25)
	}
	where := "（未选择，默认当前频道）<#" + d.Origin + ">"
	if len(d.Channels) > 0 {
		where = channelMentions(d.Channels, 25)
	}
	if d.AllGuild {
		where = "🌐 全服务器（所有能访问的文字、公告、论坛、媒体、语音频道及其子区、帖子）"
	}
	threads := "✅ 包含活动及归档子区"
	switch {
	case d.AllGuild:
		threads = "✅ 全服务器模式固定包含"
	case d.NoThreads:
		threads = "⛔ 不包含（论坛帖子仍自动包含）"
	}
	excl := "无"
	if ex := d.excluded(); len(ex) > 0 {
		excl = channelMentions(ex, 25)
	}
	lines := []string{}
	if notice != "" {
		lines = append(lines, notice)
	}
	lines = append(lines,
		"## 🧹 冲水",
		"**要删谁的消息：** "+who,
		"**清理范围：** "+where,
		"**时间：** "+rangeLabel(d.Range),
		"**聊天频道子区：** "+threads,
		"**本次排除：** "+excl,
		"",
		"只会删除所选成员在上述范围、时间内、且不在排除项里的消息；标注过的消息和帖子首楼不删。",
		"点「立即开始」填理由后提交，按能力表确认后开始，进度显示在这条消息里，可以暂停、继续、取消。",
	)
	return truncateRunes(strings.Join(lines, "\n"), 1990)
}

// panelComponents 面板的下拉和按钮。busy：发起人已经有任务在跑，「立即开始」换成「任务」。
func panelComponents(d purgeDraft, busy bool) []discordgo.MessageComponent {
	zero := 0
	var userDefaults, chDefaults, exDefaults []discordgo.SelectMenuDefaultValue
	for _, u := range d.Users {
		userDefaults = append(userDefaults, discordgo.SelectMenuDefaultValue{ID: u, Type: discordgo.SelectMenuDefaultValueUser})
	}
	for _, c := range d.Channels {
		chDefaults = append(chDefaults, discordgo.SelectMenuDefaultValue{ID: c, Type: discordgo.SelectMenuDefaultValueChannel})
	}
	for _, c := range d.ExclSel {
		exDefaults = append(exDefaults, discordgo.SelectMenuDefaultValue{ID: c, Type: discordgo.SelectMenuDefaultValueChannel})
	}
	var rangeOpts []discordgo.SelectMenuOption
	for _, r := range purgeRanges {
		rangeOpts = append(rangeOpts, discordgo.SelectMenuOption{Label: r.Label, Value: r.Value, Description: r.Desc, Default: r.Value == d.Range})
	}
	threadsLabel, threadsStyle := "子区：包含", discordgo.SuccessButton
	if d.NoThreads && !d.AllGuild {
		threadsLabel, threadsStyle = "子区：不含", discordgo.SecondaryButton
	}
	guildLabel, guildStyle := "范围：改为全服", discordgo.SecondaryButton
	if d.AllGuild {
		guildLabel, guildStyle = "范围：全服务器", discordgo.SuccessButton
	}
	chPlaceholder := "2️⃣ 选择要清理的频道、论坛、类别或子区（最多 25 个，不选就是当前频道）"
	if d.AllGuild {
		chPlaceholder = "2️⃣ 已启用全服务器范围"
	}
	start := discordgo.Button{Label: "立即开始", Style: discordgo.DangerButton, CustomID: pfID("go", d.ID), Disabled: len(d.Users) == 0}
	if busy {
		start = discordgo.Button{Label: "任务", Style: discordgo.PrimaryButton, CustomID: pfID("job", d.ID)}
	}
	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			MenuType: discordgo.UserSelectMenu, CustomID: pfID("u", d.ID), Placeholder: "1️⃣ 选择要删谁的消息（可多选）",
			MinValues: &zero, MaxValues: panelMaxUsers, DefaultValues: userDefaults,
		}}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			MenuType: discordgo.ChannelSelectMenu, CustomID: pfID("c", d.ID), Placeholder: chPlaceholder,
			MinValues: &zero, MaxValues: panelMaxChannels, DefaultValues: chDefaults, ChannelTypes: purgeChannelTypes, Disabled: d.AllGuild,
		}}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			MenuType: discordgo.ChannelSelectMenu, CustomID: pfID("e", d.ID), Placeholder: "3️⃣ 可选：排除频道、子区、论坛帖子或类别",
			MinValues: &zero, MaxValues: panelMaxChannels, DefaultValues: exDefaults, ChannelTypes: purgeChannelTypes,
		}}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			CustomID: pfID("t", d.ID), Placeholder: "4️⃣ 选择时间范围", Options: rangeOpts,
		}}},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: threadsLabel, Style: threadsStyle, CustomID: pfID("th", d.ID), Disabled: d.AllGuild},
			discordgo.Button{Label: guildLabel, Style: guildStyle, CustomID: pfID("g", d.ID)},
			discordgo.Button{Label: "输入用户 ID", Style: discordgo.SecondaryButton, CustomID: pfID("id", d.ID)},
			start,
			discordgo.Button{Label: "取消", Style: discordgo.SecondaryButton, CustomID: pfID("x", d.ID)},
		}},
	}
}

// openPurgePanel 回一个只有发起人看得到的冲水面板。member 不为空时预先选好这个人。
func openPurgePanel(rt *core.Runtime, i *discordgo.InteractionCreate, member string) {
	actor, ok := actorOf(i)
	if !ok {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	if !rt.Policy.Can(actor, "purge") {
		rt.ReplyEphemeral(i, "❌ 你没有「批量删消息」的权限")
		return
	}
	d := &purgeDraft{ID: core.NewID(), GuildID: i.GuildID, ActorID: actor.UserID, Origin: i.ChannelID, Range: defaultRange}
	if member != "" {
		d.Users = []string{member}
	}
	drafts.put(d, time.Now())
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Content: panelContent(*d, ""), Components: panelComponents(*d, jobs.activeFor(d.ActorID) != nil),
			Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: &discordgo.MessageAllowedMentions{}},
	}); err != nil {
		rt.Log.Warn("发冲水面板失败", "err", err)
	}
}

func updatePanel(rt *core.Runtime, i *discordgo.InteractionCreate, d purgeDraft, notice string) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: panelContent(d, notice), Components: panelComponents(d, jobs.activeFor(d.ActorID) != nil),
			AllowedMentions: &discordgo.MessageAllowedMentions{}},
	}); err != nil {
		rt.Log.Warn("更新冲水面板失败", "err", err)
	}
}

// handlePurgePanel 处理面板的下拉框、按钮、表单。不是面板的返回 false。
func handlePurgePanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, customID string) bool {
	op, id, ok := parsePfID(customID)
	if !ok {
		return false
	}
	actor, okA := actorOf(i)
	now := time.Now()
	d, found := drafts.get(id, now)
	if !okA || !found {
		if i.Type == discordgo.InteractionMessageComponent {
			_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseUpdateMessage,
				Data: &discordgo.InteractionResponseData{Content: "这个面板已经失效了（超过 30 分钟没动或 bot 重启过），请重新用 /管理 冲水 打开。",
					Components: []discordgo.MessageComponent{}},
			})
		} else {
			rt.ReplyEphemeral(i, "这个面板已经失效了，请重新用 /管理 冲水 打开。")
		}
		return true
	}
	if d.ActorID != actor.UserID {
		rt.ReplyEphemeral(i, "这不是给你的面板哦～")
		return true
	}
	switch op {
	case "u":
		d.Users = uniq(i.MessageComponentData().Values, panelMaxUsers)
		drafts.put(&d, now)
		updatePanel(rt, i, d, "")
	case "c":
		d.Channels = uniq(i.MessageComponentData().Values, panelMaxChannels)
		drafts.put(&d, now)
		updatePanel(rt, i, d, "")
	case "t":
		if v := i.MessageComponentData().Values; len(v) > 0 {
			d.Range = v[0]
		}
		drafts.put(&d, now)
		updatePanel(rt, i, d, "")
	case "e":
		d.ExclSel = uniq(i.MessageComponentData().Values, panelMaxChannels)
		drafts.put(&d, now)
		updatePanel(rt, i, d, "")
	case "th":
		if !d.AllGuild {
			d.NoThreads = !d.NoThreads
		}
		drafts.put(&d, now)
		updatePanel(rt, i, d, "")
	case "g":
		d.AllGuild = !d.AllGuild
		drafts.put(&d, now)
		updatePanel(rt, i, d, "")
	case "id":
		// 已退服的人在成员下拉里选不到，用 ID 填；额外的排除项也在这里贴
		rows := []discordgo.MessageComponent{
			textRow("users", "要删谁的消息：用户 ID（可多个，退服的也行）", discordgo.TextInputParagraph, strings.Join(d.Users, "\n"),
				"每行一个，也认 <@提及>；留空＝保持现在选的", false, 1000),
			textRow("excl", "额外排除的频道/子区/论坛帖链接或 ID", discordgo.TextInputParagraph, strings.Join(d.ExclIDs, "\n"),
				"每行一个；再次打开可编辑或清空", false, 2000),
		}
		if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseModal,
			Data: &discordgo.InteractionResponseData{CustomID: pfID("im", d.ID), Title: "输入用户 ID", Components: rows},
		}); err != nil {
			rt.Log.Warn("弹出输入 ID 表单失败", "err", err)
		}
	case "im":
		f := modalFields(i.ModalSubmitData())
		if raw := f["users"]; raw != "" {
			ids := snowflakes(raw)
			if len(ids) == 0 {
				rt.ReplyEphemeral(i, "❌ 用户 ID 无效。用户 ID 是一串 17 到 20 位的数字。")
				return true
			}
			if len(ids) > panelMaxUsers {
				rt.ReplyEphemeral(i, fmt.Sprintf("❌ 最多 %d 人。", panelMaxUsers))
				return true
			}
			d.Users = ids
		}
		ex := scopeIDsFromText(f["excl"])
		if len(ex) > maxExcluded {
			rt.ReplyEphemeral(i, fmt.Sprintf("❌ 排除项最多 %d 个。", maxExcluded))
			return true
		}
		d.ExclIDs = ex
		drafts.put(&d, now)
		updatePanel(rt, i, d, "")
	case "job":
		j := jobs.activeFor(d.ActorID)
		if j == nil {
			updatePanel(rt, i, d, "现在没有进行中的冲水任务。")
			return true
		}
		drafts.drop(d.ID)
		showJob(rt, i, j, "")
	case "x":
		drafts.drop(d.ID)
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Content: "🚫 已取消。", Components: []discordgo.MessageComponent{}},
		})
	case "go":
		if len(d.Users) == 0 {
			updatePanel(rt, i, d, "❌ 请先选择要删谁的消息。")
			return true
		}
		rows := []discordgo.MessageComponent{}
		if rangeNeedsTime(d.Range) {
			rows = append(rows, textRow("time", rangeLabel(d.Range)+"（北京时间）", discordgo.TextInputShort, "",
				"如 2026-11-20 18:30 或 2026-11-20", true, 20))
		}
		rows = append(rows, textRow("reason", "理由（可选，会写进日志）", discordgo.TextInputShort, "", "比如：刷屏、本人申请清理", false, 200))
		if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseModal,
			Data: &discordgo.InteractionResponseData{CustomID: pfID("m", d.ID), Title: "开始冲水", Components: rows},
		}); err != nil {
			rt.Log.Warn("弹出冲水表单失败", "err", err)
		}
	case "m":
		submitPurgePanel(ctx, rt, i, d, now)
	default:
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新用 /管理 冲水 打开。")
	}
	return true
}

func uniq(in []string, max int) []string {
	var out []string
	for _, v := range in {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
		if len(out) >= max {
			break
		}
	}
	return out
}

// buildPanelAction 把面板的选择组成冲水操作。发起人自己的消息也能删，但不算「对象」（不比排位）。
func buildPanelAction(d purgeDraft, reason string, custom, now time.Time) *core.Action {
	p := purgeParams{Channels: d.channels(), Users: d.Users, Threads: d.threads(), AllGuild: d.AllGuild, Excluded: d.excluded()}
	p.After, p.Before = purgeWindow(d.Range, custom, now)
	main := d.Origin // 全服务器时按打开面板的频道查能力表（另外还要求能力表不限频道，见 purgeHandler.Request）
	if len(p.Channels) > 0 {
		main = p.Channels[0]
	}
	a := &core.Action{Kind: "purge", ID: core.NewID(), ChannelID: main, Reason: reason, Extra: map[string]string{}}
	for _, u := range d.Users {
		if u != d.ActorID {
			a.Targets = append(a.Targets, u)
		}
	}
	p.toExtra(a.Extra)
	a.Extra["range"] = rangeLabel(d.Range)
	if widePurge(p, now) && !selfOnlyPurge(d) {
		a.Extra[core.ExtraWidePurge] = "1"
	}
	return a
}

// selfOnlyPurge 只删发起人自己的消息（成员只选了自己一个）。这种不算大范围：删的是自己的东西，
// 不用别的管理同意，本人确认就行。勾了「全服务器」的照旧要别的管理同意。
func selfOnlyPurge(d purgeDraft) bool {
	return len(d.Users) == 1 && d.Users[0] == d.ActorID
}

// 范围多大的冲水和「全服务器」一样要别的管理同意（原来只有勾了全服才要，
// 一次选 25 个频道加全部历史也只要发起人自己确认）。选了类别的在 submitPurgePanel 里另判。
// 只删自己的消息不算（见 selfOnlyPurge）。
const (
	widePurgeChannels = 5                   // 频道超过这么多个
	widePurgeAge      = 31 * 24 * time.Hour // 往前删超过这么久（「全部历史」「早于…」「某个时间之前」没有起点，都算）
)

func widePurge(p purgeParams, now time.Time) bool {
	return len(p.Channels) > widePurgeChannels || p.After.IsZero() || now.Sub(p.After) > widePurgeAge
}

func submitPurgePanel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, d purgeDraft, now time.Time) {
	f := modalFields(i.ModalSubmitData())
	var custom time.Time
	if rangeNeedsTime(d.Range) {
		t, err := parseBeijingTime(f["time"], now)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return
		}
		custom = t
	}
	if jobs.activeFor(d.ActorID) != nil {
		rt.ReplyEphemeral(i, "❌ 你已经有一个冲水任务在进行，请等它结束或先取消（面板上点「任务」可以回到它）。")
		return
	}
	a := buildPanelAction(d, f["reason"], custom, now)
	// 选了类别（下面所有频道都删）也按大范围算
	for _, id := range d.channels() {
		if a.Extra[core.ExtraWidePurge] == "1" || selfOnlyPurge(d) {
			break
		}
		if ch, err := rt.Channel(ctx, id); err == nil && ch != nil && ch.Type == discordgo.ChannelTypeGuildCategory {
			a.Extra[core.ExtraWidePurge] = "1"
		}
	}
	drafts.drop(d.ID)
	// 记下这条面板消息，任务开始后在这里显示进度
	pendingPanels.Store(a.ID, i.Interaction)
	time.AfterFunc(20*time.Minute, func() { pendingPanels.Delete(a.ID) })
	rt.Propose(ctx, i, a)
}

// pendingPanels 操作编号 → 面板所在的交互（用来改那条私密消息显示进度）。只在内存里。
var pendingPanels sync.Map

var (
	reSnowflake   = regexp.MustCompile(`\d{17,20}`)
	reChannelLink = regexp.MustCompile(`(?i)(?:https?://)?(?:\w+\.)?discord(?:app)?\.com/channels/(?:@me|\d{17,20})/(\d{17,20})(?:/\d{17,20})?`)
)

// snowflakes 从文字里挑出所有用户 ID（也认 <@提及>），去重保序。
func snowflakes(raw string) []string {
	return uniq(reSnowflake.FindAllString(raw, -1), 1000)
}

// scopeIDsFromText 排除项：频道/帖子链接取频道 ID（链接里的消息 ID 不算），其余的数字当频道 ID。
func scopeIDsFromText(raw string) []string {
	var out []string
	rest := reChannelLink.ReplaceAllStringFunc(raw, func(m string) string {
		if sm := reChannelLink.FindStringSubmatch(m); len(sm) > 1 {
			out = append(out, sm[1])
		}
		return " "
	})
	out = append(out, reSnowflake.FindAllString(rest, -1)...)
	return uniq(out, 1000)
}
