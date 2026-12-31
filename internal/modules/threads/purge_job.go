package threads

// 冲水面板的后台任务：按频道逐页往回翻消息，挑出所选成员的消息删掉。
//
//   - 14 天内的消息成批删（每批 2～100 条），更早的只能逐条删（Discord 的限制，逐条删也更慢）。
//   - 限速由 discordgo 处理（遇到 429 会等）；暂停、取消在每页、每条之间生效。
//   - 已归档的子区里找到要删的消息时，先临时打开，删完再归档回去。
//   - 任务状态只在内存里，bot 重启后任务中断，要重新发起（已经删掉的不会恢复）。
//   - 范围：选的频道；选了类别＝类别下面的频道；全服务器＝服务器里所有文字、公告、论坛、媒体、语音频道。
//     排除项（频道、类别、子区、帖子）：排除了频道就不扫它和它的子区，排除了类别就不扫下面的频道和子区。
//
// 进度显示在面板那条私密消息里（custom_id：pg:<op>:<任务ID>，任务 ID 就是操作编号）。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	pgPrefix = "pg:"
	// Discord 时间起点（毫秒）
	discordEpoch = 1420070400000
	// 结束的任务在内存里留多久（还能点刷新看结果）
	jobKeep = time.Hour
)

// ---- 参数 ----

type purgeParams struct {
	Channels []string
	Users    []string
	Threads  bool
	AllGuild bool      // 全服务器（Channels 为空）
	Excluded []string  // 排除的频道、类别、子区、帖子
	After    time.Time // 零值 = 不限
	Before   time.Time // 零值 = 任务开始时
}

func unixOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return strconv.FormatInt(t.Unix(), 10)
}

func parseUnix(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(n, 0), nil
}

func (p purgeParams) toExtra(ex map[string]string) {
	ex["mode"] = "panel"
	ex["channels"] = strings.Join(p.Channels, ",")
	ex["users"] = strings.Join(p.Users, ",")
	ex["threads"] = "0"
	if p.Threads {
		ex["threads"] = "1"
	}
	ex["after"] = unixOrEmpty(p.After)
	ex["before"] = unixOrEmpty(p.Before)
	if p.AllGuild {
		ex["all_guild"] = "1"
	}
	if len(p.Excluded) > 0 {
		ex["exclude"] = strings.Join(p.Excluded, ",")
	}
}

func splitIDs(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func isPanelPurge(a *core.Action) bool { return a.Extra["mode"] == "panel" }

func paramsFromAction(a *core.Action) (purgeParams, error) {
	p := purgeParams{Channels: splitIDs(a.Extra["channels"]), Users: splitIDs(a.Extra["users"]), Threads: a.Extra["threads"] == "1",
		AllGuild: a.Extra["all_guild"] == "1", Excluded: splitIDs(a.Extra["exclude"])}
	if p.AllGuild {
		p.Channels, p.Threads = nil, true
	}
	if len(p.Channels) == 0 && !p.AllGuild {
		return p, errors.New("没有选频道")
	}
	if len(p.Users) == 0 {
		return p, errors.New("没有选成员")
	}
	var err1, err2 error
	p.After, err1 = parseUnix(a.Extra["after"])
	p.Before, err2 = parseUnix(a.Extra["before"])
	if err1 != nil || err2 != nil {
		return p, errors.New("时间范围不对")
	}
	return p, nil
}

// windowText 时间范围的说明。
func windowText(after, before time.Time) string {
	switch {
	case after.IsZero() && before.IsZero():
		return "全部历史（任务开始前）"
	case before.IsZero():
		return fmt.Sprintf("<t:%d:f>（北京时间 %s）之后", after.Unix(), formatBeijing(after))
	case after.IsZero():
		return fmt.Sprintf("早于 <t:%d:f>（北京时间 %s）", before.Unix(), formatBeijing(before))
	default:
		return fmt.Sprintf("<t:%d:f> 到 <t:%d:f>", after.Unix(), before.Unix())
	}
}

// snowflakeBefore 某个时刻对应的最小消息 ID：拿它当 before 参数，取到的就是严格早于这个时刻的消息。
func snowflakeBefore(t time.Time) string {
	ms := t.UnixMilli() - discordEpoch
	if ms < 0 {
		ms = 0
	}
	return strconv.FormatInt(ms<<22, 10)
}

func describePanelPurge(a *core.Action) []string {
	p, err := paramsFromAction(a)
	if err != nil {
		return []string{"参数有误：" + err.Error()}
	}
	scope := scopeText(p, 25)
	lines := []string{
		"方式：冲水面板（后台任务）",
		"范围：" + scope,
		"只删：" + mentions(p.Users, 25),
		"时间：" + windowText(p.After, p.Before),
	}
	if len(p.Excluded) > 0 {
		lines = append(lines, "排除："+channelMentions(p.Excluded, 25))
	}
	lines = append(lines, reasonLine(a)...)
	lines = append(lines,
		"（标注过的消息和帖子首楼不会删；超过 14 天的消息只能逐条删，会比较慢）",
		"开始后在面板里显示进度，可以暂停、继续、取消。")
	return lines
}

// scopeText 范围的说明。
func scopeText(p purgeParams, max int) string {
	if p.AllGuild {
		return "🌐 全服务器（含所有子区和帖子）"
	}
	s := channelMentions(p.Channels, max)
	if p.Threads {
		return s + "（包含子区）"
	}
	return s + "（不含聊天频道的子区，论坛帖子仍包含）"
}

// ---- 范围 ----

// scanTypes 全服务器、类别展开时要扫的频道类型（论坛、媒体频道本身没有消息，只扫它们的帖子）。
var scanTypes = map[discordgo.ChannelType]bool{
	discordgo.ChannelTypeGuildText: true, discordgo.ChannelTypeGuildNews: true, discordgo.ChannelTypeGuildForum: true,
	discordgo.ChannelTypeGuildMedia: true, discordgo.ChannelTypeGuildVoice: true,
}

// isExcluded ：频道本身、上级（帖子的论坛/频道，频道的类别）、帖子所在频道的类别（grandParent）在排除项里都算。
func isExcluded(ch *discordgo.Channel, excl map[string]bool, grandParent string) bool {
	if ch == nil {
		return true
	}
	return excl[ch.ID] || (ch.ParentID != "" && excl[ch.ParentID]) || (grandParent != "" && excl[grandParent])
}

// expandScope 把选的频道展开成要扫的频道（去重，按 all 里的顺序或选的顺序）：
// 全服务器＝all 里所有 scanTypes；类别＝all 里它下面的 scanTypes；其余照选的。排除项去掉。
// grandParent 返回某个频道的上级的上级（子区 → 所在频道的类别），用来判断直接选的子区是不是在排除的类别里。
func expandScope(picked, all []*discordgo.Channel, allGuild bool, excl map[string]bool, grandParent func(*discordgo.Channel) string) (out []*discordgo.Channel, skipped int) {
	seen := map[string]bool{}
	add := func(ch *discordgo.Channel) {
		if ch == nil || seen[ch.ID] {
			return
		}
		seen[ch.ID] = true
		gp := ""
		if ch.IsThread() && grandParent != nil {
			gp = grandParent(ch)
		}
		if isExcluded(ch, excl, gp) {
			skipped++
			return
		}
		out = append(out, ch)
	}
	if allGuild {
		for _, ch := range all {
			if ch != nil && scanTypes[ch.Type] {
				add(ch)
			}
		}
		return out, skipped
	}
	for _, ch := range picked {
		if ch == nil {
			continue
		}
		if ch.Type != discordgo.ChannelTypeGuildCategory {
			add(ch)
			continue
		}
		if excl[ch.ID] {
			skipped++
			continue
		}
		for _, c := range all {
			if c != nil && c.ParentID == ch.ID && scanTypes[c.Type] {
				add(c)
			}
		}
	}
	return out, skipped
}

// resolveScope 查出要扫的频道。
func (j *purgeJob) resolveScope(ctx context.Context, rt *core.Runtime, guildID string) []*discordgo.Channel {
	excl := map[string]bool{}
	for _, id := range j.p.Excluded {
		excl[id] = true
	}
	var picked []*discordgo.Channel
	needAll := j.p.AllGuild
	for _, id := range j.p.Channels {
		ch, err := rt.Channel(ctx, id)
		if err != nil {
			if ctx.Err() == nil {
				j.warn(fmt.Sprintf("查 <#%s> 失败：%s，已跳过", id, friendly(err)))
			}
			continue
		}
		if ch.Type == discordgo.ChannelTypeGuildCategory {
			needAll = true
		}
		picked = append(picked, ch)
	}
	var all []*discordgo.Channel
	if needAll {
		var err error
		all, err = rt.S.GuildChannels(guildID, discordgo.WithContext(ctx))
		if err != nil && ctx.Err() == nil {
			j.warn("拉取服务器频道列表失败：" + friendly(err).Error())
		}
	}
	parents := map[string]string{}
	for _, c := range all {
		parents[c.ID] = c.ParentID
	}
	gp := func(th *discordgo.Channel) string {
		if p, ok := parents[th.ParentID]; ok {
			return p
		}
		if c, err := rt.Channel(ctx, th.ParentID); err == nil && c != nil {
			return c.ParentID
		}
		return ""
	}
	out, skipped := expandScope(picked, all, j.p.AllGuild, excl, gp)
	if skipped > 0 {
		j.bump(func(st *purgeStats) { st.Excluded += skipped })
	}
	return out
}

// ---- 任务 ----

const (
	jobRunning  = "running"
	jobPaused   = "paused"
	jobCanceled = "canceled"
	jobDone     = "done"
	jobFailed   = "failed"
)

var jobStatusLabel = map[string]string{
	jobRunning:  "🔄 正在清理",
	jobPaused:   "⏸️ 已暂停",
	jobCanceled: "🚫 已取消",
	jobDone:     "✅ 已完成",
	jobFailed:   "❌ 失败",
}

type purgeStats struct {
	Total    int // 找到的频道/子区数（展开子区后会增加）
	Finished int // 已处理完的频道/子区
	Scanned  int // 读过的消息
	Matched  int // 所选成员的消息
	Deleted  int
	Skipped  int // 标注过的、帖子首楼
	Gone     int // 删的时候已经不在了
	Failed   int
	Excluded int // 因为排除项没扫的频道/子区
}

type purgeJob struct {
	a       *core.Action
	p       purgeParams
	users   map[string]bool
	started time.Time

	mu       sync.Mutex
	state    string
	resume   chan struct{} // 暂停时等它关闭
	cancel   context.CancelFunc
	inter    *discordgo.Interaction // 最近一次能改面板的交互
	stats    purgeStats
	current  string
	warnings []string
	finished time.Time
	version  int
	editFail bool

	proxy *proxyRun // 别的模块发起、要先备份再删的（见 purge_proxy.go），平常为空
}

type jobStore struct {
	mu sync.Mutex
	m  map[string]*purgeJob
}

var jobs = &jobStore{m: map[string]*purgeJob{}}

func (s *jobStore) get(id string) *purgeJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[id]
}

func (s *jobStore) add(j *purgeJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[j.a.ID] = j
}

func (s *jobStore) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
}

// activeFor 这个人正在跑（或暂停中）的任务。
func (s *jobStore) activeFor(actorID string) *purgeJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.m {
		if j.a.ActorID == actorID && j.proxy == nil && j.active() {
			return j
		}
	}
	return nil
}

func (j *purgeJob) active() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state == jobRunning || j.state == jobPaused
}

func (j *purgeJob) bump(f func(st *purgeStats)) {
	j.mu.Lock()
	f(&j.stats)
	j.version++
	j.mu.Unlock()
}

func (j *purgeJob) warn(s string) {
	j.mu.Lock()
	j.warnings = append(j.warnings, s)
	j.version++
	j.mu.Unlock()
}

func (j *purgeJob) setCurrent(id string) {
	j.mu.Lock()
	j.current = id
	j.version++
	j.mu.Unlock()
}

// control 暂停 / 继续 / 取消。返回给点按钮的人看的说明（空串表示成功）。
func (j *purgeJob) control(op string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch op {
	case "p":
		if j.state != jobRunning {
			return "任务现在不在运行。"
		}
		j.state = jobPaused
		j.resume = make(chan struct{})
	case "r":
		if j.state != jobPaused {
			return "任务没有暂停。"
		}
		j.state = jobRunning
		close(j.resume)
	case "c":
		if j.state != jobRunning && j.state != jobPaused {
			return "任务已经结束了。"
		}
		if j.state == jobPaused {
			close(j.resume)
		}
		j.state = jobCanceled
		j.cancel()
	}
	j.version++
	return ""
}

// waitRunning 暂停时等到继续；取消了返回 false。
func (j *purgeJob) waitRunning(ctx context.Context) bool {
	for {
		j.mu.Lock()
		st, ch := j.state, j.resume
		j.mu.Unlock()
		switch st {
		case jobRunning:
			return ctx.Err() == nil
		case jobPaused:
			select {
			case <-ch:
			case <-ctx.Done():
				return false
			}
		default:
			return false
		}
	}
}

// startPanelPurge 由 purge 动作的 Execute 调用：建任务、放到后台跑，马上返回。
func startPanelPurge(rt *core.Runtime, a *core.Action) (string, error) {
	p, err := paramsFromAction(a)
	if err != nil {
		return "", err
	}
	var proxy *proxyRun
	if a.Extra[extraProxy] != "" {
		v, ok := proxyRuns.Load(a.ID)
		if !ok {
			return "", errors.New("没有备份就不能删，请重新弹一张面板")
		}
		proxy = v.(*proxyRun)
	}
	if j := jobs.activeFor(a.ActorID); j != nil && proxy == nil {
		return "", fmt.Errorf("你已经有一个冲水任务在进行（编号 %s），请等它结束或先取消", j.a.ID)
	}
	if jobs.get(a.ID) != nil {
		return "", errors.New("这个任务已经开始了")
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &purgeJob{a: a, p: p, users: map[string]bool{}, started: time.Now(), state: jobRunning, cancel: cancel, proxy: proxy}
	for _, u := range p.Users {
		j.users[u] = true
	}
	if v, ok := pendingPanels.LoadAndDelete(a.ID); ok {
		j.inter, _ = v.(*discordgo.Interaction)
	}
	jobs.add(j)
	go j.run(ctx, rt)
	if proxy != nil {
		return "已开始备份并删消息", nil
	}
	go j.renderLoop(ctx, rt)
	if j.inter == nil {
		return fmt.Sprintf("冲水任务已在后台开始（编号 %s），结束后会私信你结果", a.ID), nil
	}
	return fmt.Sprintf("冲水任务已开始（编号 %s），进度见面板", a.ID), nil
}

func (j *purgeJob) run(ctx context.Context, rt *core.Runtime) {
	defer func() {
		if r := recover(); r != nil {
			rt.Log.Error("冲水任务崩溃", "action", j.a.ID, "panic", r)
			j.warn(fmt.Sprintf("任务出错：%v", r))
			j.finish(rt, jobFailed)
			return
		}
	}()
	before := j.p.Before
	if before.IsZero() {
		before = j.started
	}
	guilds := []string{j.a.GuildID}
	if j.proxy != nil {
		guilds = j.proxy.guilds
	}
	if j.proxy != nil && len(j.proxy.messages) > 0 {
		j.runMessages(ctx, rt)
	} else {
		for _, g := range guilds {
			j.runGuild(ctx, rt, g, before)
		}
	}
	j.mu.Lock()
	st := j.state
	j.mu.Unlock()
	if st == jobRunning {
		st = jobDone
	}
	j.finish(rt, st)
}

// runGuild 扫一个服务器里选的范围。
func (j *purgeJob) runGuild(ctx context.Context, rt *core.Runtime, guildID string, before time.Time) {
	scope := j.resolveScope(ctx, rt, guildID)
	j.bump(func(st *purgeStats) { st.Total += len(scope) })
	var active []*discordgo.Channel // 全服活动子区，用到时才查一次
	activeLoaded := false
	for _, ch := range scope {
		if !j.waitRunning(ctx) || j.stopScan() {
			break
		}
		forum := ch.Type == discordgo.ChannelTypeGuildForum || ch.Type == discordgo.ChannelTypeGuildMedia
		if !forum {
			j.scanChannel(ctx, rt, ch, before)
		}
		if !ch.IsThread() && (forum || j.p.Threads) {
			if !activeLoaded {
				activeLoaded = true
				if l, err := rt.S.GuildThreadsActive(guildID, discordgo.WithContext(ctx)); err == nil {
					active = l.Threads
				} else if ctx.Err() == nil {
					j.warn("查活动子区失败：" + friendly(err).Error())
				}
			}
			for _, th := range j.threadsOf(ctx, rt, ch, active, before) {
				if !j.waitRunning(ctx) || j.stopScan() {
					break
				}
				j.scanChannel(ctx, rt, th, before)
				j.bump(func(st *purgeStats) { st.Finished++ })
			}
		}
		j.bump(func(st *purgeStats) { st.Finished++ })
	}
}

// threadsOf 列出一个频道下要扫的子区：活动的 + 已归档的（公开、私密）。
// 归档时间早于时间范围起点的子区不会有范围内的消息，直接跳过；创建时间晚于终点的也跳过。
func (j *purgeJob) threadsOf(ctx context.Context, rt *core.Runtime, parent *discordgo.Channel, active []*discordgo.Channel, before time.Time) []*discordgo.Channel {
	var out []*discordgo.Channel
	seen := map[string]bool{}
	excl := map[string]bool{}
	for _, id := range j.p.Excluded {
		excl[id] = true
	}
	excluded := 0
	add := func(th *discordgo.Channel) {
		if th == nil || seen[th.ID] {
			return
		}
		if t, err := discordgo.SnowflakeTimestamp(th.ID); err == nil && !t.Before(before) {
			return
		}
		seen[th.ID] = true
		if isExcluded(th, excl, parent.ParentID) {
			excluded++
			return
		}
		out = append(out, th)
	}
	for _, th := range active {
		if th.ParentID == parent.ID {
			add(th)
		}
	}
	list := func(private bool) {
		var cursor *time.Time
		for ctx.Err() == nil {
			var l *discordgo.ThreadsList
			var err error
			if private {
				l, err = rt.S.ThreadsPrivateArchived(parent.ID, cursor, 100, discordgo.WithContext(ctx))
			} else {
				l, err = rt.S.ThreadsArchived(parent.ID, cursor, 100, discordgo.WithContext(ctx))
			}
			if err != nil {
				if !private && ctx.Err() == nil {
					j.warn(fmt.Sprintf("列出 <#%s> 的归档子区失败：%s", parent.ID, friendly(err)))
				}
				return
			}
			stop := false
			for _, th := range l.Threads {
				if th.ThreadMetadata != nil {
					ts := th.ThreadMetadata.ArchiveTimestamp
					if !j.p.After.IsZero() && ts.Before(j.p.After) {
						stop = true // 按归档时间从新到旧排，后面的更早
						break
					}
					cursor = &ts
				}
				add(th)
			}
			if stop || !l.HasMore || len(l.Threads) == 0 || cursor == nil {
				return
			}
		}
	}
	list(false)
	if parent.Type == discordgo.ChannelTypeGuildText || parent.Type == discordgo.ChannelTypeGuildNews {
		list(true)
	}
	j.bump(func(st *purgeStats) { st.Total += len(out); st.Excluded += excluded })
	return out
}

// pickTargets 一页消息里挑出要删的（新到旧）。遇到早于时间起点的就停（返回 stop）。
func pickTargets(msgs []*discordgo.Message, channelID string, users map[string]bool, after time.Time) (del []string, scanned, matched, skipped int, stop bool) {
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if !after.IsZero() {
			if t, err := discordgo.SnowflakeTimestamp(m.ID); err == nil && t.Before(after) {
				return del, scanned, matched, skipped, true
			}
		}
		scanned++
		if m.Author == nil || !users[m.Author.ID] {
			continue
		}
		matched++
		if m.Pinned || m.ID == channelID {
			skipped++
			continue
		}
		del = append(del, m.ID)
	}
	return del, scanned, matched, skipped, false
}

func (j *purgeJob) scanChannel(ctx context.Context, rt *core.Runtime, ch *discordgo.Channel, before time.Time) {
	j.setCurrent(ch.ID)
	cursor := snowflakeBefore(before)
	archived := ch.ThreadMetadata != nil && ch.ThreadMetadata.Archived
	reopened := false
	defer func() {
		if reopened {
			if _, err := rt.S.ChannelEdit(ch.ID, &discordgo.ChannelEdit{Archived: boolp(true)}, writeOpts(context.Background(), j.a)...); err != nil {
				j.warn(fmt.Sprintf("<#%s> 重新归档失败：%s", ch.ID, friendly(err)))
			}
		}
	}()
	for j.waitRunning(ctx) {
		msgs, err := rt.S.ChannelMessages(ch.ID, 100, cursor, "", "", discordgo.WithContext(ctx))
		if err != nil {
			if ctx.Err() == nil {
				j.warn(fmt.Sprintf("读取 <#%s> 失败：%s，已跳过", ch.ID, friendly(err)))
			}
			return
		}
		if len(msgs) == 0 {
			return
		}
		del, scanned, matched, skipped, stop := pickTargets(msgs, ch.ID, j.users, j.p.After)
		j.bump(func(st *purgeStats) { st.Scanned += scanned; st.Matched += matched; st.Skipped += skipped })
		cursor = msgs[len(msgs)-1].ID
		if len(del) > 0 {
			if del, err = j.backup(ctx, msgs, del); err != nil {
				j.backupFailed(rt, err)
				return
			}
		}
		if len(del) > 0 {
			if archived && !reopened {
				if _, err := rt.S.ChannelEdit(ch.ID, &discordgo.ChannelEdit{Archived: boolp(false)}, writeOpts(ctx, j.a)...); err != nil {
					j.warn(fmt.Sprintf("<#%s> 已归档，临时打开失败：%s，已跳过", ch.ID, friendly(err)))
					j.bump(func(st *purgeStats) { st.Failed += len(del) })
					return
				}
				reopened = true
			}
			if err := j.deleteIDs(ctx, rt, ch.ID, del); err != nil {
				j.warn(fmt.Sprintf("<#%s>：%s，已跳过", ch.ID, err))
				return
			}
		}
		if stop || len(msgs) < 100 || j.stopScan() {
			return
		}
	}
}

// deleteIDs 删一批消息：14 天内的成批删，其余逐条删。没权限时返回错误（整个频道跳过）。
func (j *purgeJob) deleteIDs(ctx context.Context, rt *core.Runtime, channelID string, ids []string) error {
	bulk, single := splitByAge(ids, time.Now())
	for _, chunk := range bulk {
		if !j.waitRunning(ctx) {
			return nil
		}
		err := rt.S.ChannelMessagesBulkDelete(channelID, chunk, writeOpts(ctx, j.a)...)
		if err == nil {
			n := len(chunk)
			j.bump(func(st *purgeStats) { st.Deleted += n })
			continue
		}
		if restCode(err) == 50013 {
			return friendly(err)
		}
		if ctx.Err() != nil {
			return nil
		}
		single = append(single, chunk...) // 批量失败（比如有一条已被删），改逐条
	}
	for _, id := range single {
		if !j.waitRunning(ctx) {
			return nil
		}
		err := rt.S.ChannelMessageDelete(channelID, id, writeOpts(ctx, j.a)...)
		switch {
		case err == nil:
			j.bump(func(st *purgeStats) { st.Deleted++ })
		case restCode(err) == 10008:
			j.bump(func(st *purgeStats) { st.Gone++ })
		case restCode(err) == 50013:
			return friendly(err)
		case ctx.Err() != nil:
			return nil
		default:
			j.bump(func(st *purgeStats) { st.Failed++ })
		}
	}
	return nil
}

func (j *purgeJob) finish(rt *core.Runtime, state string) {
	j.mu.Lock()
	if j.state == jobRunning || j.state == jobPaused || state == jobFailed {
		j.state = state
	}
	state = j.state
	j.finished = time.Now()
	j.version++
	stats := j.stats
	j.mu.Unlock()
	j.cancel()

	summary := fmt.Sprintf("%s：删除 %d 条（找到 %d 条，跳过 %d，已不在 %d，失败 %d），读了 %d 条消息、%d 个频道/子区",
		jobStatusLabel[state], stats.Deleted, stats.Matched, stats.Skipped, stats.Gone, stats.Failed, stats.Scanned, stats.Finished)
	bg := context.Background()
	_ = rt.Store.Log(bg, j.a.ID, j.a.ActorID, "purge_job_"+state, map[string]any{"stats": stats, "warnings": j.warningsCopy()})
	rt.AuditResult(j.a, "", "🧹 冲水任务结束 · "+summary)
	if j.proxy != nil {
		if j.proxy.capped {
			summary += fmt.Sprintf("。到了一次最多 %d 条的上限，剩下的没删", j.proxy.max)
		}
		j.proxy.done(PurgeOutcome{OK: state == jobDone, Deleted: stats.Deleted, Text: summary, Warnings: j.warningsCopy()})
	} else if !j.render(rt) {
		rt.DM(j.a.ActorID, fmt.Sprintf("你发起的冲水任务（编号 %s）%s", j.a.ID, summary))
	}
	time.AfterFunc(jobKeep, func() { jobs.remove(j.a.ID) })
}

func (j *purgeJob) warningsCopy() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.warnings)
}

// ---- 进度面板 ----

// jobSnapshot 渲染用的快照。
type jobSnapshot struct {
	ID, State, Current string
	Users              []string
	Channels           []string
	Excluded           []string
	AllGuild           bool
	Threads            bool
	After, Before      time.Time
	Stats              purgeStats
	Warnings           []string
	Started, Finished  time.Time
}

func (j *purgeJob) snapshot() jobSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	before := j.p.Before
	if before.IsZero() {
		before = j.started
	}
	return jobSnapshot{ID: j.a.ID, State: j.state, Current: j.current, Users: j.p.Users, Channels: j.p.Channels, Threads: j.p.Threads,
		Excluded: j.p.Excluded, AllGuild: j.p.AllGuild,
		After: j.p.After, Before: before, Stats: j.stats, Warnings: slices.Clone(j.warnings), Started: j.started, Finished: j.finished}
}

func jobView(s jobSnapshot) ([]*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	st := s.Stats
	lines := []string{
		"**状态：** " + jobStatusLabel[s.State],
		"**只删：** " + mentions(s.Users, 25),
		"**范围：** " + scopeText(purgeParams{Channels: s.Channels, AllGuild: s.AllGuild, Threads: s.Threads}, 10),
	}
	if len(s.Excluded) > 0 {
		lines = append(lines, "**排除：** "+channelMentions(s.Excluded, 10))
	}
	lines = append(lines,
		"**时间：** "+windowText(s.After, s.Before),
		fmt.Sprintf("**进度：** 频道/子区 %d/%d", min(st.Finished, st.Total), st.Total))
	if st.Excluded > 0 {
		lines[len(lines)-1] += fmt.Sprintf("（排除了 %d 个）", st.Excluded)
	}
	if s.Current != "" && (s.State == jobRunning || s.State == jobPaused) {
		lines = append(lines, fmt.Sprintf("**当前：** <#%s>", s.Current))
	}
	lines = append(lines,
		fmt.Sprintf("已读 %d 条 / 找到 %d 条 / **已删除 %d 条** / 跳过 %d / 已不在 %d / 失败 %d",
			st.Scanned, st.Matched, st.Deleted, st.Skipped, st.Gone, st.Failed),
		fmt.Sprintf("开始于 <t:%d:R>", s.Started.Unix()))
	if !s.Finished.IsZero() {
		lines[len(lines)-1] += fmt.Sprintf("，结束于 <t:%d:R>", s.Finished.Unix())
	}
	if n := len(s.Warnings); n > 0 {
		lines = append(lines, "", "**提示：**")
		from := max(0, n-5)
		if from > 0 {
			lines = append(lines, fmt.Sprintf("（前面还有 %d 条）", from))
		}
		for _, w := range s.Warnings[from:] {
			lines = append(lines, "· "+truncateRunes(w, 200))
		}
	}
	color := 0x3498DB
	switch s.State {
	case jobPaused:
		color = 0xF0A020
	case jobDone:
		color = 0x40A040
	case jobCanceled, jobFailed:
		color = 0x808080
	}
	embeds := []*discordgo.MessageEmbed{{
		Title: "🧹 冲水任务", Description: truncateRunes(strings.Join(lines, "\n"), 4000), Color: color,
		Footer: &discordgo.MessageEmbedFooter{Text: "操作编号 " + s.ID + " · 任务只在内存里，bot 重启会中断"},
	}}
	var btns []discordgo.MessageComponent
	switch s.State {
	case jobRunning:
		btns = append(btns, discordgo.Button{Label: "暂停", Style: discordgo.SecondaryButton, CustomID: pgPrefix + "p:" + s.ID})
	case jobPaused:
		btns = append(btns, discordgo.Button{Label: "继续", Style: discordgo.SuccessButton, CustomID: pgPrefix + "r:" + s.ID})
	}
	if s.State == jobRunning || s.State == jobPaused {
		btns = append(btns,
			discordgo.Button{Label: "取消任务", Style: discordgo.DangerButton, CustomID: pgPrefix + "c:" + s.ID},
			discordgo.Button{Label: "刷新", Style: discordgo.PrimaryButton, CustomID: pgPrefix + "f:" + s.ID})
	}
	comps := []discordgo.MessageComponent{}
	if len(btns) > 0 {
		comps = append(comps, discordgo.ActionsRow{Components: btns})
	}
	return embeds, comps
}

// render 把进度写到面板上。没有可用的交互或改失败返回 false。
func (j *purgeJob) render(rt *core.Runtime) bool {
	j.mu.Lock()
	in := j.inter
	j.mu.Unlock()
	if in == nil {
		return false
	}
	embeds, comps := jobView(j.snapshot())
	empty := ""
	_, err := rt.S.InteractionResponseEdit(in, &discordgo.WebhookEdit{Content: &empty, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
	j.mu.Lock()
	j.editFail = err != nil
	j.mu.Unlock()
	if err != nil {
		rt.Log.Debug("更新冲水进度失败", "action", j.a.ID, "err", err)
		return false
	}
	return true
}

// renderLoop 有变化就刷新面板（最多每 3 秒一次），没变化也每 15 秒刷一次。
// 第一次稍等一下：确认卡执行完会把这条消息改成结果文字，要在那之后再画进度。
func (j *purgeJob) renderLoop(ctx context.Context, rt *core.Runtime) {
	select {
	case <-time.After(1500 * time.Millisecond):
	case <-ctx.Done():
		return
	}
	last, lastAt := -1, time.Time{}
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		j.mu.Lock()
		v := j.version
		j.mu.Unlock()
		if v != last || time.Since(lastAt) > 15*time.Second {
			j.render(rt)
			last, lastAt = v, time.Now()
		}
		select {
		case <-ctx.Done():
			return // 结束时 finish 会画最后一次
		case <-t.C:
		}
	}
}

// handlePurgeControl 处理进度面板上的按钮。不是的返回 false。
func handlePurgeControl(rt *core.Runtime, i *discordgo.InteractionCreate, customID string) bool {
	if !strings.HasPrefix(customID, pgPrefix) {
		return false
	}
	op, id, _ := strings.Cut(strings.TrimPrefix(customID, pgPrefix), ":")
	j := jobs.get(id)
	if j == nil {
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{Content: "这个冲水任务已经不在了（bot 重启过，或任务结束超过一小时）。",
				Embeds: []*discordgo.MessageEmbed{}, Components: []discordgo.MessageComponent{}},
		})
		return true
	}
	actor, ok := actorOf(i)
	if !ok || actor.UserID != j.a.ActorID {
		rt.ReplyEphemeral(i, "只有发起人能操作这个任务。")
		return true
	}
	notice := ""
	if op != "f" {
		notice = j.control(op)
	}
	showJob(rt, i, j, notice)
	return true
}

// showJob 把点按钮的这条消息改成任务进度，之后进度也画在这里
// （交互令牌 15 分钟后失效，点一下就续上；冲水面板上的「任务」也走这里）。
func showJob(rt *core.Runtime, i *discordgo.InteractionCreate, j *purgeJob, notice string) {
	j.mu.Lock()
	j.inter = i.Interaction
	j.mu.Unlock()
	embeds, comps := jobView(j.snapshot())
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: notice, Embeds: embeds, Components: comps,
			AllowedMentions: &discordgo.MessageAllowedMentions{}},
	})
}
