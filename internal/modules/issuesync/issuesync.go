// Package issuesync 把开发服 bug 反馈论坛的帖子同步成 GitHub issue：
//
//   - 论坛有新帖：按论坛标签/关键词挑仓库（targets 里配的），开 issue（标题、首楼原文、DC 原帖链接、附图），
//     在原帖回一句「已记到 web#N」，下面带「改到前端/后端」「并到 #N（标题相近的）」按钮。
//   - 帖主后来的补充、别人被点了 📌 反应的补充，同步成 issue 评论；帖主改了首楼，issue 正文跟着改。
//   - issue 关掉（PR 写 Fixes 合并即关，或手动关）：在原帖回「已修复并上线」或「暂时不改：理由」。
//
// 不靠消息内容 intent：网关只用「有新帖」事件提早扫一次，内容一律走接口读；每 2 分钟扫一遍论坛的活跃帖子兜底。
// 图片存进私有仓库（assets_repo）再嵌进 issue，DC 的附件链接一天左右就失效。
// 开发服不在 guilds 里：只有 custom_id 以 issuesync: 开头的按钮会从开发服转进来（见 bot.dispatch）。
package issuesync

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

type Module struct {
	core.Base
	st  syncStore
	gh  *ghClient // 主 App：开 issue、评论、关闭、搬移
	ah  *ghClient // 存图 App：只往 assets_repo 写文件；没配＝图片只放 DC 链接
	cfg *config.IssueSync
	rt  *core.Runtime

	mu   sync.Mutex // 同一时间只有一处在改 GitHub（扫描、按钮）
	kick chan struct{}
	dl   *http.Client
}

func New() *Module {
	return &Module{kick: make(chan struct{}, 1), dl: &http.Client{Timeout: 2 * time.Minute}}
}

func (m *Module) Name() string { return "issuesync" }

// ComponentPrefix 开发服不在 guilds 里，bot 只把这个前缀的按钮转给本模块。
const ComponentPrefix = "issuesync:"

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if !rt.Cfg.IssueSync.Enabled() {
		return
	}
	m.cfg = &rt.Cfg.IssueSync
	m.rt = rt
	appID, key, err := loadAppCreds(mainApp)
	if err != nil {
		rt.Log.Error("issue 同步：GitHub App 私钥读不了，不启用", "err", err)
		return
	}
	if appID == "" || key == nil {
		rt.Log.Warn("issue 同步：没配 GitHub App（" + EnvAppID + " 和私钥），不启用")
		return
	}
	m.gh = newGH(appID, key)
	if m.cfg.AssetsRepo != "" {
		if aid, akey, err := loadAppCreds(assetsApp); err != nil {
			rt.Log.Warn("issue 同步：存图 App 私钥读不了，图片先只放 DC 链接", "err", err)
		} else if aid != "" && akey != nil {
			m.ah = newGH(aid, akey)
		} else {
			rt.Log.Warn("issue 同步：没配存图 App（" + assetsApp.EnvID + "），图片先只放 DC 链接")
		}
	}
	m.st.db = rt.Store.DB()
	if err := m.st.init(); err != nil {
		rt.Log.Error("issue 同步：建表失败，不启用", "err", err)
		return
	}
	since, err := m.since(ctx)
	if err != nil {
		rt.Log.Error("issue 同步：读起始时间失败，不启用", "err", err)
		return
	}
	rt.Log.Info("issue 同步已启用", "forum", m.cfg.Forum, "since", since.Format(time.RFC3339))

	remove := core.On(rt, "issuesync:新帖", func(_ *discordgo.Session, ev *discordgo.ThreadCreate) {
		if ev == nil || ev.Channel == nil || ev.GuildID != m.cfg.Guild || ev.ParentID != m.cfg.Forum {
			return
		}
		select {
		case m.kick <- struct{}{}:
		default:
		}
	})
	defer remove()

	if m.cfg.BackfillDays > 0 {
		m.backfill(ctx, since)
	}
	scan := time.NewTicker(m.cfg.PollEvery())
	closed := time.NewTicker(m.cfg.ClosePollEvery())
	defer scan.Stop()
	defer closed.Stop()
	m.scanForum(ctx, since)
	m.checkClosed(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.kick:
			// 新帖刚建时首楼和附件可能还没齐，等几秒再读
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			m.scanForum(ctx, since)
		case <-scan.C:
			m.scanForum(ctx, since)
		case <-closed.C:
			m.checkClosed(ctx)
		}
	}
}

// since 只同步这个时间以后的帖子：配置写了用配置，没写用模块第一次启动的时间（存库）。
func (m *Module) since(ctx context.Context) (time.Time, error) {
	if t := m.cfg.SinceTime(); !t.IsZero() {
		return t, nil
	}
	v, err := m.st.get(ctx, "since")
	if err != nil {
		return time.Time{}, err
	}
	if v != "" {
		n, _ := strconv.ParseInt(v, 10, 64)
		return time.Unix(n, 0), nil
	}
	now := time.Now()
	return now, m.st.set(ctx, "since", strconv.FormatInt(now.Unix(), 10))
}

// ---------- 扫论坛 ----------

type forumInfo struct {
	tags   map[string]string // 标签 ID → 名字
	byName map[string]string
}

func (m *Module) forum(ctx context.Context) (forumInfo, error) {
	ch, err := m.rt.S.Channel(m.cfg.Forum, discordgo.WithContext(ctx))
	if err != nil {
		return forumInfo{}, err
	}
	fi := forumInfo{tags: map[string]string{}, byName: map[string]string{}}
	for _, t := range ch.AvailableTags {
		fi.tags[t.ID] = t.Name
		fi.byName[strings.ToLower(strings.TrimSpace(t.Name))] = t.ID
	}
	return fi, nil
}

func (fi forumInfo) names(ids []string) []string {
	var out []string
	for _, id := range ids {
		if n, ok := fi.tags[id]; ok {
			out = append(out, n)
		}
	}
	return out
}

// namesAndIDs 标签名和标签 ID 都放进去：配置里写名字或 ID 都认（名字带 emoji，容易抄错）。
func (fi forumInfo) namesAndIDs(ids []string) []string {
	return append(fi.names(ids), ids...)
}

// tagID 按名字或 ID 找标签。
func (fi forumInfo) tagID(nameOrID string) (string, bool) {
	if _, ok := fi.tags[nameOrID]; ok {
		return nameOrID, true
	}
	id, ok := fi.byName[strings.ToLower(strings.TrimSpace(nameOrID))]
	return id, ok
}

func (m *Module) resolved(fi forumInfo, th *discordgo.Channel) bool {
	for _, n := range fi.namesAndIDs(th.AppliedTags) {
		for _, r := range m.cfg.ResolvedTags {
			if strings.EqualFold(strings.TrimSpace(r), strings.TrimSpace(n)) {
				return true
			}
		}
	}
	return false
}

func (m *Module) scanForum(ctx context.Context, since time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fi, err := m.forum(ctx)
	if err != nil {
		m.rt.Log.Warn("issue 同步：读论坛失败", "err", core.ExplainError(err))
		return
	}
	list, err := m.rt.S.GuildThreadsActive(m.cfg.Guild, discordgo.WithContext(ctx))
	if err != nil {
		m.rt.Log.Warn("issue 同步：读活跃帖子失败", "err", core.ExplainError(err))
		return
	}
	threads := make([]*discordgo.Channel, 0, len(list.Threads))
	for _, th := range list.Threads {
		if th.ParentID == m.cfg.Forum {
			threads = append(threads, th)
		}
	}
	sort.Slice(threads, func(a, b int) bool { return idLess(threads[a].ID, threads[b].ID) })
	for _, th := range threads {
		if ctx.Err() != nil {
			return
		}
		row, ok, err := m.st.thread(ctx, th.ID)
		if err != nil {
			m.rt.Log.Warn("issue 同步：读库失败", "err", err)
			return
		}
		if !ok {
			created, _ := discordgo.SnowflakeTimestamp(th.ID)
			if created.Before(since) {
				continue // 旧帖只在补开时处理
			}
			if err := m.open(ctx, fi, th); err != nil {
				m.rt.Log.Warn("issue 同步：开 issue 失败，下一轮再试", "thread", th.ID, "err", err)
			}
			continue
		}
		// 有新消息，或者 10 分钟没扫过（看有没有人新点了 📌、改了首楼）
		if th.LastMessageID != row.LastSeen || time.Since(row.LastScan) > 10*time.Minute {
			if err := m.scanThread(ctx, fi, th, row); err != nil {
				m.rt.Log.Warn("issue 同步：扫帖子失败", "thread", th.ID, "err", err)
			}
		}
	}
}

// backfill 补开 since 之前 backfill_days 天以内、还没解决的旧帖。只做一次（试运行每次启动都列一遍）。
func (m *Module) backfill(ctx context.Context, since time.Time) {
	if done, _ := m.st.get(ctx, "backfill_done"); done != "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	fi, err := m.forum(ctx)
	if err != nil {
		m.rt.Log.Warn("issue 同步：补开旧帖时读论坛失败", "err", core.ExplainError(err))
		return
	}
	cutoff := since.Add(-time.Duration(m.cfg.BackfillDays) * 24 * time.Hour)
	var cands []*discordgo.Channel
	seen := map[string]bool{}
	add := func(th *discordgo.Channel) {
		if th.ParentID != m.cfg.Forum || seen[th.ID] {
			return
		}
		seen[th.ID] = true
		created, _ := discordgo.SnowflakeTimestamp(th.ID)
		if created.Before(cutoff) || !created.Before(since) {
			return
		}
		if (th.ThreadMetadata != nil && th.ThreadMetadata.Locked) || m.resolved(fi, th) {
			return
		}
		cands = append(cands, th)
	}
	if list, err := m.rt.S.GuildThreadsActive(m.cfg.Guild, discordgo.WithContext(ctx)); err == nil {
		for _, th := range list.Threads {
			add(th)
		}
	} else {
		m.rt.Log.Warn("issue 同步：补开旧帖时读活跃帖子失败", "err", core.ExplainError(err))
		return
	}
	var before *time.Time
	for page := 0; page < 20; page++ {
		list, err := m.rt.S.ThreadsArchived(m.cfg.Forum, before, 100, discordgo.WithContext(ctx))
		if err != nil {
			m.rt.Log.Warn("issue 同步：补开旧帖时读已归档帖子失败", "err", core.ExplainError(err))
			return
		}
		oldest := time.Time{}
		for _, th := range list.Threads {
			add(th)
			if th.ThreadMetadata != nil && (oldest.IsZero() || th.ThreadMetadata.ArchiveTimestamp.Before(oldest)) {
				oldest = th.ThreadMetadata.ArchiveTimestamp
			}
		}
		if !list.HasMore || oldest.IsZero() || oldest.Before(cutoff) {
			break
		}
		before = &oldest
	}
	sort.Slice(cands, func(a, b int) bool { return idLess(cands[a].ID, cands[b].ID) })
	if m.cfg.BackfillDryRun {
		for _, th := range cands {
			if _, ok, _ := m.st.thread(ctx, th.ID); ok {
				continue
			}
			created, _ := discordgo.SnowflakeTimestamp(th.ID)
			target := classify(m.cfg, fi.namesAndIDs(th.AppliedTags), th.Name, "")
			m.rt.Log.Info("issue 同步试运行：会补开", "thread", th.ID, "title", th.Name, "created", created.Format("01-02 15:04"), "target", target)
		}
		m.rt.Log.Info("issue 同步试运行：补开清单列完", "count", len(cands))
		return
	}
	failed := 0
	for _, th := range cands {
		if ctx.Err() != nil {
			return
		}
		if _, ok, _ := m.st.thread(ctx, th.ID); ok {
			continue
		}
		if err := m.open(ctx, fi, th); err != nil {
			failed++
			m.rt.Log.Warn("issue 同步：补开旧帖失败", "thread", th.ID, "err", err)
		}
	}
	if failed == 0 {
		_ = m.st.set(ctx, "backfill_done", strconv.FormatInt(time.Now().Unix(), 10))
	}
	m.rt.Log.Info("issue 同步：补开旧帖完成", "count", len(cands), "failed", failed)
}

func idLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

func threadLink(guild, thread string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s", guild, thread)
}

func msgLink(guild, thread, msg string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", guild, thread, msg)
}

func displayName(u *discordgo.User) string {
	if u == nil {
		return "（未知）"
	}
	if u.GlobalName != "" && u.GlobalName != u.Username {
		return u.GlobalName + "（" + u.Username + "）"
	}
	return u.Username
}

func namesOf(msg *discordgo.Message) func(string) string {
	return func(id string) string {
		for _, u := range msg.Mentions {
			if u != nil && u.ID == id {
				if u.GlobalName != "" {
					return u.GlobalName
				}
				return u.Username
			}
		}
		return ""
	}
}

// starterHash 首楼的指纹：文字和附件 ID 变了就要更新 issue 正文。
func starterHash(msg *discordgo.Message, title string, tags []string) string {
	parts := []string{title, msg.Content, strings.Join(tags, ",")}
	for _, a := range msg.Attachments {
		parts = append(parts, a.ID)
	}
	return hashText(parts...)
}

// open 给一个帖子开 issue 并回帖。
func (m *Module) open(ctx context.Context, fi forumInfo, th *discordgo.Channel) error {
	starter, err := m.rt.S.ChannelMessage(th.ID, th.ID, discordgo.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("读首楼失败：%s", core.ExplainError(err))
	}
	tags := fi.names(th.AppliedTags)
	text := cleanText(starter.Content, namesOf(starter))
	key := classify(m.cfg, fi.namesAndIDs(th.AppliedTags), th.Name, starter.Content)
	t := m.cfg.Target(key)
	assets := m.uploadAssets(ctx, th.ID, starter)
	body := issueBody(displayName(starter.Author), threadLink(m.cfg.Guild, th.ID), text, tags, assets, m.cfg.FooterText())
	is, err := m.gh.createIssue(ctx, t.Repo, issueTitle(th.Name), body, []string{m.cfg.LabelName()})
	if err != nil {
		return err
	}
	authorID := ""
	if starter.Author != nil {
		authorID = starter.Author.ID
	}
	row := threadRow{ThreadID: th.ID, Title: th.Name, AuthorID: authorID, Target: key, Number: is.Number, NodeID: is.NodeID, Own: true,
		StarterHash: starterHash(starter, th.Name, tags), LastSeen: th.ID, LastScan: time.Now(), CreatedAt: time.Now()}
	if err := m.st.insertThread(ctx, row); err != nil {
		// issue 已经开了但没记下：下一轮会再开一个。记一条显眼的日志方便手动关掉重复的。
		m.rt.Log.Error("issue 同步：issue 开了但记库失败，可能会重复", "thread", th.ID, "issue", issueRef(t, is.Number), "err", err)
		return err
	}
	m.rt.Log.Info("issue 同步：已开 issue", "thread", th.ID, "issue", issueRef(t, is.Number))
	similar := m.similar(ctx, row)
	msg, err := m.rt.S.ChannelMessageSendComplex(th.ID, &discordgo.MessageSend{
		Content:         replyText(t, is.Number, similar, m.cfg),
		Components:      replyButtons(m.cfg, row, similar),
		Flags:           discordgo.MessageFlagsSuppressEmbeds,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx))
	if err != nil {
		m.rt.Log.Warn("issue 同步：在原帖回复失败", "thread", th.ID, "err", core.ExplainError(err))
	} else {
		_ = m.st.setReply(ctx, th.ID, msg.ID)
	}
	// 发帖到现在已经有补充的（补开旧帖时常见），接着扫一遍
	row.LastSeen = ""
	return m.scanThread(ctx, fi, th, row)
}

type similarIssue struct {
	Target string
	Number int
	Title  string
}

// similar 标题相近、还开着的同步 issue（最多 3 个）。
func (m *Module) similar(ctx context.Context, self threadRow) []similarIssue {
	rows, err := m.st.openOwn(ctx)
	if err != nil {
		return nil
	}
	type scored struct {
		similarIssue
		s float64
	}
	var out []scored
	for _, r := range rows {
		if r.ThreadID == self.ThreadID || (r.Target == self.Target && r.Number == self.Number) {
			continue
		}
		if s := similarity(self.Title, r.Title); s >= similarThreshold {
			out = append(out, scored{similarIssue{r.Target, r.Number, r.Title}, s})
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].s > out[b].s })
	var res []similarIssue
	for i := 0; i < len(out) && i < 3; i++ {
		res = append(res, out[i].similarIssue)
	}
	return res
}

func replyText(t *config.IssueTarget, n int, similar []similarIssue, cfg *config.IssueSync) string {
	var b strings.Builder
	fmt.Fprintf(&b, "已记到 GitHub issue：%s（%s）\n%s\n修好后会在这里说一声。", issueRef(t, n), t.Name, issueURL(t, n))
	if len(similar) > 0 {
		b.WriteString("\n\n可能和这些是同一件事：")
		for _, s := range similar {
			if st := cfg.Target(s.Target); st != nil {
				fmt.Fprintf(&b, "\n- %s %s", issueRef(st, s.Number), oneLine(s.Title, 60))
			}
		}
	}
	return b.String()
}

func replyButtons(cfg *config.IssueSync, row threadRow, similar []similarIssue) []discordgo.MessageComponent {
	var btns []discordgo.MessageComponent
	for _, t := range cfg.Targets {
		if t.Key == row.Target {
			continue
		}
		btns = append(btns, discordgo.Button{Label: "改到" + t.Name, Style: discordgo.SecondaryButton,
			CustomID: ComponentPrefix + "mv:" + row.ThreadID + ":" + t.Key})
	}
	for _, s := range similar {
		st := cfg.Target(s.Target)
		if st == nil || len(btns) >= 5 {
			continue
		}
		btns = append(btns, discordgo.Button{Label: "并到 " + issueRef(st, s.Number), Style: discordgo.SecondaryButton,
			CustomID: ComponentPrefix + "dup:" + row.ThreadID + ":" + s.Target + ":" + strconv.Itoa(s.Number)})
	}
	if len(btns) == 0 {
		return []discordgo.MessageComponent{}
	}
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: btns}}
}

// scanThread 同步补充、首楼改动。
func (m *Module) scanThread(ctx context.Context, fi forumInfo, th *discordgo.Channel, row threadRow) error {
	t := m.cfg.Target(row.Target)
	if t == nil {
		return fmt.Errorf("库里的仓库 %q 配置里没有了", row.Target)
	}
	msgs, err := m.rt.S.ChannelMessages(th.ID, 100, "", "", "", discordgo.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("读消息失败：%s", core.ExplainError(err))
	}
	sort.Slice(msgs, func(a, b int) bool { return idLess(msgs[a].ID, msgs[b].ID) })
	me := ""
	if m.rt.S.State != nil && m.rt.S.State.User != nil {
		me = m.rt.S.State.User.ID
	}
	pin := m.cfg.Pin()
	for _, msg := range msgs {
		if msg.ID == th.ID || msg.Author == nil || msg.Author.ID == me || msg.Author.Bot {
			continue
		}
		if msg.Type != discordgo.MessageTypeDefault && msg.Type != discordgo.MessageTypeReply {
			continue
		}
		pinned := false
		for _, r := range msg.Reactions {
			if r != nil && r.Emoji != nil && r.Emoji.Name == pin && r.Count > 0 {
				pinned = true
			}
		}
		if msg.Author.ID != row.AuthorID && !pinned {
			continue
		}
		done, err := m.st.msgSynced(ctx, msg.ID)
		if err != nil || done {
			continue
		}
		assets := m.uploadAssets(ctx, th.ID, msg)
		body := commentBody(displayName(msg.Author), msgLink(m.cfg.Guild, th.ID, msg.ID), cleanText(msg.Content, namesOf(msg)), msg.Author.ID != row.AuthorID, assets)
		if err := m.gh.comment(ctx, t.Repo, row.Number, body); err != nil {
			return fmt.Errorf("同步补充失败：%w", err)
		}
		_ = m.st.markMsg(ctx, msg.ID, th.ID)
	}
	hash := row.StarterHash
	if row.Own {
		if starter, err := m.rt.S.ChannelMessage(th.ID, th.ID, discordgo.WithContext(ctx)); err == nil {
			tags := fi.names(th.AppliedTags)
			if h := starterHash(starter, th.Name, tags); h != row.StarterHash {
				assets := m.uploadAssets(ctx, th.ID, starter)
				body := issueBody(displayName(starter.Author), threadLink(m.cfg.Guild, th.ID), cleanText(starter.Content, namesOf(starter)), tags, assets, m.cfg.FooterText())
				if err := m.gh.updateIssue(ctx, t.Repo, row.Number, map[string]any{"title": issueTitle(th.Name), "body": body}); err != nil {
					return fmt.Errorf("更新 issue 正文失败：%w", err)
				}
				hash = h
			}
		}
	}
	last := th.LastMessageID
	if last == "" && len(msgs) > 0 {
		last = msgs[len(msgs)-1].ID
	}
	return m.st.setScan(ctx, th.ID, last, hash, time.Now())
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// uploadAssets 把一条消息的附件存进图片仓库；没配仓库或失败的用 DC 链接。
func (m *Module) uploadAssets(ctx context.Context, threadID string, msg *discordgo.Message) []asset {
	var out []asset
	for i, a := range msg.Attachments {
		if a == nil {
			continue
		}
		ct := strings.ToLower(a.ContentType)
		as := asset{Name: a.Filename, URL: a.URL, Image: strings.HasPrefix(ct, "image/"), Video: strings.HasPrefix(ct, "video/"), Stale: true}
		if m.ah != nil && i < maxAssetsPerMsg && a.Size <= maxAssetBytes {
			if data, err := m.download(ctx, a.URL); err == nil {
				name := unsafeName.ReplaceAllString(a.Filename, "_")
				if len(name) > 80 {
					name = name[len(name)-80:]
				}
				path := fmt.Sprintf("%s/%s/%s-%s", time.Now().UTC().Format("2006-01"), threadID, a.ID, name)
				if u, err := m.ah.putFile(ctx, m.cfg.AssetsRepo, path, data, "DC 帖 "+threadID+" 的附件"); err == nil {
					as.URL, as.Stale = u, false
				} else {
					m.rt.Log.Warn("issue 同步：附件存进仓库失败，先放 DC 链接", "thread", threadID, "err", err)
				}
			} else {
				m.rt.Log.Warn("issue 同步：下载附件失败，先放 DC 链接", "thread", threadID, "err", err)
			}
		}
		out = append(out, as)
	}
	return out
}

func (m *Module) download(ctx context.Context, u string) ([]byte, error) {
	if !strings.HasPrefix(u, "https://cdn.discordapp.com/") && !strings.HasPrefix(u, "https://media.discordapp.net/") {
		return nil, fmt.Errorf("不是 Discord 附件地址")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.dl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("下载返回 %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxAssetBytes+1))
}

// ---------- 关掉的 issue ----------

func (m *Module) checkClosed(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	since := now.Add(-24 * time.Hour) // 第一次查往前看一天
	if v, _ := m.st.get(ctx, "closed_checked"); v != "" {
		n, _ := strconv.ParseInt(v, 10, 64)
		since = time.Unix(n, 0).Add(-10 * time.Minute) // 留余量，重复的靠 notified_at 去掉
	}
	ok := true
	for i := range m.cfg.Targets {
		t := &m.cfg.Targets[i]
		reopened, err := m.gh.issuesSince(ctx, t.Repo, m.cfg.LabelName(), "open", since)
		if err != nil {
			ok = false
			m.rt.Log.Warn("issue 同步：查重新打开的 issue 失败", "repo", t.Repo, "err", err)
		}
		for _, is := range reopened {
			_ = m.st.reopen(ctx, t.Key, is.Number)
		}
		list, err := m.gh.issuesSince(ctx, t.Repo, m.cfg.LabelName(), "closed", since)
		if err != nil {
			ok = false
			m.rt.Log.Warn("issue 同步：查关掉的 issue 失败", "repo", t.Repo, "err", err)
			continue
		}
		for _, is := range list {
			if err := m.notifyClosed(ctx, t, is); err != nil {
				ok = false
				m.rt.Log.Warn("issue 同步：发关闭通知失败", "issue", issueRef(t, is.Number), "err", err)
			}
		}
	}
	if ok {
		_ = m.st.set(ctx, "closed_checked", strconv.FormatInt(now.Unix(), 10))
	}
}

func (m *Module) notifyClosed(ctx context.Context, t *config.IssueTarget, is ghIssue) error {
	rows, err := m.st.threadsOf(ctx, t.Key, is.Number)
	if err != nil || len(rows) == 0 {
		return err
	}
	closedAt := is.ClosedAt.Unix()
	var pending []threadRow
	for _, r := range rows {
		if r.NotifiedAt != closedAt {
			pending = append(pending, r)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	text := ""
	fixed := false
	switch is.StateReason {
	case "not_planned":
		reason, _ := m.gh.lastHumanComment(ctx, t.Repo, is.Number)
		text = fmt.Sprintf("这条暂时不改（%s 已关闭）。", issueRef(t, is.Number))
		if r := oneLine(reason, 300); r != "" {
			text += "\n理由：" + r
		}
	case "duplicate":
		text = fmt.Sprintf("这条和另一个反馈是同一件事，%s 已关成重复，之后以那边为准。", issueRef(t, is.Number))
	default:
		prs, _ := m.gh.fixPRs(ctx, t.Repo, is.Number)
		text = fmt.Sprintf("已修复并上线（%s", issueRef(t, is.Number))
		if len(prs) > 0 {
			text += "，" + strings.Join(prs, "、")
		}
		text += "）。刷新页面就能看到，还有问题直接在这个帖子里说。"
		fixed = true
	}
	for _, r := range pending {
		if err := m.postInThread(ctx, r.ThreadID, text, fixed); err != nil {
			m.rt.Log.Warn("issue 同步：在原帖发关闭通知失败", "thread", r.ThreadID, "err", err)
		}
		// 发不出去（帖子被删、被锁）也记成已通知，免得每 5 分钟重试
		_ = m.st.setNotified(ctx, r.ThreadID, closedAt)
	}
	return nil
}

// postInThread 在帖子里发一条；帖子归档了先解开。fixed 时按配置加「已修复」标签。
func (m *Module) postInThread(ctx context.Context, threadID, text string, fixed bool) error {
	th, err := m.rt.S.Channel(threadID, discordgo.WithContext(ctx))
	if err != nil {
		return err
	}
	if th.ThreadMetadata != nil && th.ThreadMetadata.Locked {
		return fmt.Errorf("帖子锁了，不发")
	}
	edit := &discordgo.ChannelEdit{}
	changed := false
	if th.ThreadMetadata != nil && th.ThreadMetadata.Archived {
		f := false
		edit.Archived = &f
		changed = true
	}
	if fixed && m.cfg.FixedTag != "" {
		if fi, err := m.forum(ctx); err == nil {
			if id, ok := fi.tagID(m.cfg.FixedTag); ok && !contains(th.AppliedTags, id) && len(th.AppliedTags) < 5 {
				tags := append(append([]string{}, th.AppliedTags...), id)
				edit.AppliedTags = &tags
				changed = true
			}
		}
	}
	if changed {
		if _, err := m.rt.S.ChannelEdit(threadID, edit, discordgo.WithContext(ctx)); err != nil {
			m.rt.Log.Warn("issue 同步：解开归档/加标签失败", "thread", threadID, "err", core.ExplainError(err))
		}
	}
	_, err = m.rt.S.ChannelMessageSendComplex(threadID, &discordgo.MessageSend{
		Content: text, Flags: discordgo.MessageFlagsSuppressEmbeds, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx))
	return err
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ---------- 按钮 ----------

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionMessageComponent {
		return false
	}
	id := i.MessageComponentData().CustomID
	if !strings.HasPrefix(id, ComponentPrefix) {
		return false
	}
	if m.gh == nil || m.cfg == nil {
		rt.ReplyEphemeral(i, "issue 同步没有启用。")
		return true
	}
	if i.GuildID != m.cfg.Guild || !m.operator(i) {
		rt.ReplyEphemeral(i, "只有开发者和管理能改这个。")
		return true
	}
	rt.DeferEphemeral(i)
	parts := strings.Split(strings.TrimPrefix(id, ComponentPrefix), ":")
	var msg string
	var err error
	switch {
	case len(parts) == 3 && parts[0] == "mv":
		msg, err = m.move(ctx, parts[1], parts[2])
	case len(parts) == 4 && parts[0] == "dup":
		n, _ := strconv.Atoi(parts[3])
		msg, err = m.merge(ctx, parts[1], parts[2], n, userName(i))
	default:
		msg = "这个按钮已经不能用了。"
	}
	if err != nil {
		rt.Log.Warn("issue 同步：按钮操作失败", "id", id, "err", err)
		msg = "没办成：" + oneLine(err.Error(), 300)
	}
	rt.ReplyEphemeral(i, msg)
	return true
}

func userName(i *discordgo.InteractionCreate) string {
	if i.Member != nil && i.Member.User != nil {
		return displayName(i.Member.User)
	}
	return "（未知）"
}

func (m *Module) operator(i *discordgo.InteractionCreate) bool {
	if i.Member == nil || i.Member.User == nil {
		return false
	}
	uid := i.Member.User.ID
	if m.rt.Cfg.IsSuper(uid) || contains(m.cfg.Operators.Users, uid) {
		return true
	}
	for _, r := range i.Member.Roles {
		if contains(m.cfg.Operators.Roles, r) {
			return true
		}
	}
	return false
}

// move 把帖子的 issue 搬到另一个仓库（GitHub 自带搬移，旧链接会跳转）；搬不了就新开一个、关掉旧的。
func (m *Module) move(ctx context.Context, threadID, toKey string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok, err := m.st.thread(ctx, threadID)
	if err != nil || !ok {
		return "这个帖子没有对应的 issue。", err
	}
	from, to := m.cfg.Target(row.Target), m.cfg.Target(toKey)
	if from == nil || to == nil {
		return "仓库配置变了，这个按钮不能用了。", nil
	}
	if row.Target == toKey {
		return "已经在" + to.Name + "了。", nil
	}
	if !row.Own {
		return "这个帖子已经并到别的 issue 了，要搬请去搬那个 issue 对应的帖子。", nil
	}
	nodeID := row.NodeID
	if nodeID == "" {
		is, err := m.gh.getIssue(ctx, from.Repo, row.Number)
		if err != nil {
			return "", err
		}
		nodeID = is.NodeID
	}
	n, newNode, err := m.gh.transfer(ctx, from.Repo, nodeID, to.Repo)
	if err != nil {
		m.rt.Log.Warn("issue 同步：搬 issue 失败，改成新开+关旧", "err", err)
		old, gerr := m.gh.getIssue(ctx, from.Repo, row.Number)
		if gerr != nil {
			return "", gerr
		}
		is, cerr := m.gh.createIssue(ctx, to.Repo, old.Title, old.Body, []string{m.cfg.LabelName()})
		if cerr != nil {
			return "", cerr
		}
		_ = m.gh.comment(ctx, from.Repo, row.Number, syncMarker+"\n搬到 "+to.Repo+"#"+strconv.Itoa(is.Number)+"（从 DC 点的「改到"+to.Name+"」）。")
		_ = m.gh.updateIssue(ctx, from.Repo, row.Number, map[string]any{"state": "closed", "state_reason": "not_planned"})
		n, newNode = is.Number, is.NodeID
		// 帖子改指新 issue 后，关掉的旧 issue 找不到帖子，不会往 DC 发「暂时不改」
		if err := m.st.moveIssue(ctx, row.Target, row.Number, toKey, n, newNode); err != nil {
			return "", err
		}
	} else if err := m.st.moveIssue(ctx, row.Target, row.Number, toKey, n, newNode); err != nil {
		return "", err
	}
	row.Target, row.Number, row.NodeID = toKey, n, newNode
	m.refreshReply(ctx, row)
	return fmt.Sprintf("已改到%s：%s", to.Name, issueRef(to, n)), nil
}

// merge 帖子的 issue 关成重复，帖子改挂到 toKey#toNumber 上。
func (m *Module) merge(ctx context.Context, threadID, toKey string, toNumber int, who string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok, err := m.st.thread(ctx, threadID)
	if err != nil || !ok {
		return "这个帖子没有对应的 issue。", err
	}
	from, to := m.cfg.Target(row.Target), m.cfg.Target(toKey)
	if from == nil || to == nil || toNumber <= 0 {
		return "仓库配置变了，这个按钮不能用了。", nil
	}
	if row.Target == toKey && row.Number == toNumber {
		return "已经是这个 issue 了。", nil
	}
	target, err := m.gh.getIssue(ctx, to.Repo, toNumber)
	if err != nil {
		return "", err
	}
	if target.State != "open" {
		return issueRef(to, toNumber) + " 已经关了，没有并过去。", nil
	}
	link := threadLink(m.cfg.Guild, threadID)
	_ = m.gh.comment(ctx, to.Repo, toNumber, fmt.Sprintf("%s\n又一个 DC 帖子反馈了同一件事（%s 点的合并）：%s\n原来的 issue：%s#%d", syncMarker, strings.ReplaceAll(who, "@", "@\u200b"), link, from.Repo, row.Number))
	if row.Own {
		_ = m.gh.comment(ctx, from.Repo, row.Number, fmt.Sprintf("%s\n和 %s#%d 是同一件事，关成重复。", syncMarker, to.Repo, toNumber))
		if err := m.gh.updateIssue(ctx, from.Repo, row.Number, map[string]any{"state": "closed", "state_reason": "duplicate"}); err != nil {
			if err2 := m.gh.updateIssue(ctx, from.Repo, row.Number, map[string]any{"state": "closed", "state_reason": "not_planned"}); err2 != nil {
				return "", err2
			}
		}
	}
	if err := m.st.mergeInto(ctx, row.Target, row.Number, toKey, toNumber, target.NodeID); err != nil {
		return "", err
	}
	row.Target, row.Number, row.NodeID, row.Own = toKey, toNumber, target.NodeID, false
	m.refreshReply(ctx, row)
	return "已并到 " + issueRef(to, toNumber) + "，修好时这个帖子也会收到通知。", nil
}

// refreshReply 按钮操作后把帖子里那条回复改成新的 issue。
func (m *Module) refreshReply(ctx context.Context, row threadRow) {
	if row.ReplyID == "" {
		return
	}
	t := m.cfg.Target(row.Target)
	content := replyText(t, row.Number, nil, m.cfg)
	var comps []discordgo.MessageComponent
	if row.Own {
		comps = replyButtons(m.cfg, row, nil)
	} else {
		content = fmt.Sprintf("已并到 GitHub issue：%s（%s）\n%s\n修好后会在这里说一声。", issueRef(t, row.Number), t.Name, issueURL(t, row.Number))
		comps = []discordgo.MessageComponent{}
	}
	if _, err := m.rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{ID: row.ReplyID, Channel: row.ThreadID, Content: &content, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}, discordgo.WithContext(ctx)); err != nil {
		m.rt.Log.Warn("issue 同步：改回复失败", "thread", row.ThreadID, "err", core.ExplainError(err))
	}
}
