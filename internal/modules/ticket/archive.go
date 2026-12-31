package ticket

// 关闭工单：归档 → 可选删频道。只有管理员（能力表 ticket_close、ticket_delete）能做。
//
//	管理面板「关闭频道」或 /工单 强制归档 → 频道里出一张公开的确认卡 →「归档频道」→ 导出全部消息、
//	发到归档频道 → 卡片变成「归档完成」，带「删除频道」→「确认删除频道」→ 5 秒倒计时（可取消）→ 删频道。
//
// 每一步点按钮时都重新查权限；真正归档、删除经 rt.RunApproved 走能力表并记操作日志。
// 归档文件没有成功发到归档频道（库里没有归档记录，或者那条归档消息已经不在了），不会删频道。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	archiveTimeout   = 30 * time.Minute
	maxArchiveMsgs   = 200000
	defaultFetchMax  = 25 << 20
	deleteCountdown  = 5
	archiveNameFmt   = "complaint-%s-archive.%s"
	minUploadLimitMB = 10
)

func archiveCard(en bool, operatorID string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	return &discordgo.MessageEmbed{Title: tr(en, "archive.title"), Color: colorDanger,
			Description: tr(en, "archive.description", "operator", "<@"+operatorID+">")},
		[]discordgo.MessageComponent{btnRow(
			discordgo.Button{Label: tr(en, "archive.confirm"), Style: discordgo.DangerButton, CustomID: prefix + "ar:ok"},
			discordgo.Button{Label: tr(en, "archive.cancel"), Style: discordgo.SecondaryButton, CustomID: prefix + "ar:no"},
		)}
}

func archivedCard(en bool, url string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	return &discordgo.MessageEmbed{Title: tr(en, "archive.success_title"), Color: colorSuccess, Description: tr(en, "archive.success", "url", url)},
		[]discordgo.MessageComponent{btnRow(
			discordgo.Button{Label: tr(en, "archive.delete"), Style: discordgo.DangerButton, CustomID: prefix + "del:ask"},
			discordgo.Button{Label: tr(en, "archive.keep"), Style: discordgo.SecondaryButton, CustomID: prefix + "del:keep"},
		)}
}

// startArchiveCard 发起归档：在工单频道里发公开的确认卡。只有管理员能发起。
func (m *Module) startArchiveCard(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	t := m.ticketHere(ctx, rt, i)
	if t == nil {
		return
	}
	en := t.en()
	if !isAdmin(rt, i.Member) {
		rt.ReplyEphemeral(i, tr(en, "manage.admin_only"))
		return
	}
	e, comps := archiveCard(en, i.Member.User.ID)
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Embeds: embedsOf(e), Components: comps, AllowedMentions: noMentions()},
	}); err != nil {
		rt.Log.Warn("工单：发归档确认卡失败", "err", err)
	}
}

// editCard 改归档卡那条消息（归档可能比交互令牌的 15 分钟还久，所以直接改消息）。
func editCard(rt *core.Runtime, channelID, messageID string, e *discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	es := embedsOf(e)
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{ID: messageID, Channel: channelID, Embeds: &es, Components: &comps,
		AllowedMentions: noMentions()}); err != nil {
		rt.Log.Warn("工单：更新归档卡失败", "channel", channelID, "err", err)
	}
}

func (m *Module) onArchiveButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, op string) {
	t := m.ticketHere(ctx, rt, i)
	if t == nil {
		return
	}
	en := t.en()
	if !isAdmin(rt, i.Member) {
		rt.ReplyEphemeral(i, tr(en, "archive.admin_only"))
		return
	}
	if op != "ok" {
		updateEmbed(rt, i, okEmbed(en, tr(en, "archive.cancelled")), nil)
		return
	}
	if m.archiving(t.ChannelID) {
		rt.ReplyEphemeral(i, tr(en, "archive.busy"))
		return
	}
	updateEmbed(rt, i, &discordgo.MessageEmbed{Description: tr(en, "archive.in_progress"), Color: colorInfo}, nil)
	actor, cardID := i.Member.User.ID, i.Message.ID
	// 走能力表（用点按钮这个人现在的身份组再查一次）并记操作日志
	bg := context.WithoutCancel(ctx)
	ok, msg := rt.RunApproved(bg, &core.Action{Kind: kindClose, GuildID: i.GuildID, ChannelID: t.ChannelID, ActorID: actor}, actor)
	if !ok {
		e, comps := archiveCard(en, actor)
		e.Description = tr(en, "archive.failed", "error", cut(msg, 1500))
		editCard(rt, t.ChannelID, cardID, e, comps)
		return
	}
	done, err := m.st.get(bg, t.ChannelID)
	if err != nil || done == nil || done.ArchivedAt.IsZero() {
		e, comps := archiveCard(en, actor)
		e.Description = tr(en, "archive.failed", "error", "没有归档记录")
		editCard(rt, t.ChannelID, cardID, e, comps)
		return
	}
	e, comps := archivedCard(en, done.ArchiveURL)
	editCard(rt, t.ChannelID, cardID, e, comps)
}

func (m *Module) archiving(channelID string) bool {
	m.archMu.Lock()
	defer m.archMu.Unlock()
	return m.archBusy[channelID]
}

// archEnter 占一个归档名额：同一个频道同时只归档一次，总共同时最多 limit 个（多的排队等）。
func (m *Module) archEnter(ctx context.Context, channelID string, limit int) error {
	m.archMu.Lock()
	if m.archBusy[channelID] {
		m.archMu.Unlock()
		return errors.New(tr(false, "archive.busy"))
	}
	m.archBusy[channelID] = true
	m.archMu.Unlock()
	for {
		m.archMu.Lock()
		if m.archCount < limit {
			m.archCount++
			m.archMu.Unlock()
			return nil
		}
		m.archMu.Unlock()
		select {
		case <-ctx.Done():
			m.archMu.Lock()
			delete(m.archBusy, channelID)
			m.archMu.Unlock()
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (m *Module) archLeave(channelID string) {
	m.archMu.Lock()
	delete(m.archBusy, channelID)
	m.archCount--
	m.archMu.Unlock()
}

// fetchAll 从头到尾读出频道里的全部消息（旧 → 新）。
func fetchAll(ctx context.Context, rt *core.Runtime, channelID string) ([]*discordgo.Message, bool, error) {
	var all []*discordgo.Message
	after := "0"
	for {
		batch, err := rt.S.ChannelMessages(channelID, 100, "", after, "", discordgo.WithContext(ctx))
		if err != nil {
			return nil, false, err
		}
		if len(batch) == 0 {
			return all, false, nil
		}
		after = batch[0].ID // 一批里最新的在最前面
		for n := len(batch) - 1; n >= 0; n-- {
			all = append(all, batch[n])
		}
		if len(batch) < 100 {
			return all, false, nil
		}
		if len(all) >= maxArchiveMsgs {
			return all, true, nil
		}
	}
}

// fetchAsset 下载头像或图片附件。只从 Discord 自己的地址下，最多读 max 字节。
func (m *Module) fetchAsset(ctx context.Context) fetchFunc {
	return func(raw string, max int64) ([]byte, error) {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || !discordHost(u.Hostname()) {
			return nil, errors.New("不是 Discord 的地址")
		}
		if max <= 0 || max > defaultFetchMax {
			max = defaultFetchMax
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return nil, err
		}
		resp, err := m.http.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("下载失败：%s", resp.Status)
		}
		if resp.ContentLength > max {
			return nil, errTooBig
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > max {
			return nil, errTooBig
		}
		return data, nil
	}
}

func discordHost(h string) bool {
	h = strings.ToLower(h)
	for _, d := range []string{"discordapp.com", "discordapp.net", "discord.com"} {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// uploadLimit 归档文件最大能传多大（字节，留 5% 余量）：配置写了用配置的，没写按服务器加成等级。
func uploadLimit(cfg *config.Ticket, tier discordgo.PremiumTier) int64 {
	mb := int64(cfg.UploadLimitMB)
	if mb <= 0 {
		switch tier {
		case discordgo.PremiumTier2:
			mb = 50
		case discordgo.PremiumTier3:
			mb = 100
		default:
			mb = minUploadLimitMB
		}
	}
	return mb << 20 * 95 / 100
}

// archiveHeader 归档网页顶上的摘要。
func archiveHeader(cfg *config.Ticket, t *ticketRow, channelName string, now time.Time) []string {
	lines := []string{
		"投诉类型：" + typeName(cfg, t.TypeID, false),
		fmt.Sprintf("频道：%s（ID：%s）", channelName, t.ChannelID),
		"工单编号：" + ticketName(t.Number),
		"投诉人：" + t.ComplainantID,
		"归档时间：" + fmtTime(now) + " UTC（下面的时间都是 UTC）",
	}
	if form := formLines(cfg, t, "%s：%s", 0); len(form) > 0 {
		lines = append(append(lines, ""), form...)
	}
	return lines
}

// formLines 表单内容一项一行（按类型里的顺序，用字段的中文名；类型或字段已经不在配置里的用 key）。
func formLines(cfg *config.Ticket, t *ticketRow, format string, max int) []string {
	var out []string
	seen := map[string]bool{}
	add := func(label, v string) {
		if max > 0 {
			v = cut(v, max)
		}
		out = append(out, fmt.Sprintf(format, label, v))
	}
	if tp := cfg.Type(t.TypeID); tp != nil {
		for _, f := range tp.FormFields {
			if v := t.Form[f.Key]; v != "" {
				seen[f.Key] = true
				add(f.Label, v)
			}
		}
	}
	var rest []string
	for k, v := range t.Form {
		if !seen[k] && v != "" {
			rest = append(rest, k)
		}
	}
	slicesSort(rest)
	for _, k := range rest {
		add(k, t.Form[k])
	}
	return out
}

var jumpURL = regexp.MustCompile(`^https://discord\.com/channels/(\d+)/(\d+)/(\d+)$`)

func (m *Module) execArchive(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	// 归档可能要好几分钟，不受统一流程 2 分钟的限制
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), archiveTimeout)
	defer cancel()
	t, err := m.liveTicket(ctx, a.ChannelID)
	if err != nil {
		return "", err
	}
	cfg := m.cfg()
	target := cfg.ArchiveFor(cfg.Type(t.TypeID))
	if target == "" {
		return "", errors.New("还没有配置归档频道")
	}
	if miss := m.checkPerms(ctx, rt, a.GuildID, target, archivePerms); len(miss) > 0 {
		return "", errors.New(tr(false, "archive.perms", "channel", target, "permissions", strings.Join(miss, "、")))
	}
	if miss := m.checkPerms(ctx, rt, a.GuildID, a.ChannelID, discordgo.PermissionViewChannel|discordgo.PermissionReadMessageHistory); len(miss) > 0 {
		return "", fmt.Errorf("bot 在这个工单频道缺少权限：%s", strings.Join(miss, "、"))
	}
	if err := m.archEnter(ctx, a.ChannelID, cfg.ArchiveConcurrency()); err != nil {
		return "", err
	}
	defer m.archLeave(a.ChannelID)

	ch, err := rt.S.Channel(a.ChannelID, discordgo.WithContext(ctx))
	if err != nil {
		return "", err
	}
	now := time.Now() // 归档时间＝开始读消息的时间：删频道前拿它查后来又发的消息
	msgs, truncated, err := fetchAll(ctx, rt, a.ChannelID)
	if err != nil {
		return "", fmt.Errorf("读取频道消息失败：%s", core.ExplainError(err))
	}
	if len(msgs) == 0 {
		return "", errors.New("没有读到任何消息")
	}
	var warnings []string
	if truncated {
		warnings = append(warnings, fmt.Sprintf("消息超过 %d 条，只归档了最早的这些。", maxArchiveMsgs))
	}
	images, avatars, w := collectAssets(msgs, cfg.MediaBudget(), cfg.SingleImageMax(), m.fetchAsset(ctx))
	warnings = append(warnings, w...)

	tier := discordgo.PremiumTierNone
	catName := "（无分类）"
	if g, err := rt.S.State.Guild(a.GuildID); err == nil && g != nil {
		tier = g.PremiumTier
	}
	if ch.ParentID != "" {
		if cat, err := rt.Channel(ctx, ch.ParentID); err == nil && cat != nil {
			catName = cat.Name
		}
	}
	title := "投诉归档 - " + typeName(cfg, t.TypeID, false) + "（" + ticketName(t.Number) + "）"
	doc := &exportDoc{Title: title, HeaderLines: archiveHeader(cfg, t, ch.Name, now), Messages: msgs, Roles: roleNames(rt, a.GuildID)}
	file, err := buildArchive(doc, images, avatars, uploadLimit(cfg, tier), warnings)
	if err != nil {
		return "", err
	}
	if len(file.Data) == 0 {
		return "", errors.New("归档文件是空的")
	}

	fields := []*discordgo.MessageEmbedField{
		{Name: "投诉人", Value: "<@" + t.ComplainantID + ">", Inline: true},
		{Name: "频道名称", Value: cut(ch.Name, 100), Inline: true},
		{Name: "所属分类", Value: cut(catName, 100), Inline: true},
		{Name: "投诉类型", Value: cut(typeName(cfg, t.TypeID, false), 200), Inline: true},
		{Name: "工单编号", Value: ticketName(t.Number), Inline: true},
		{Name: "归档人", Value: "<@" + a.ActorID + ">", Inline: true},
	}
	var users []string
	for _, s := range file.Stats {
		users = append(users, fmt.Sprintf("%d 条 — @%s（%s）", s.Count, s.Name, s.Username))
	}
	if len(users) > 0 {
		fields = append(fields, &discordgo.MessageEmbedField{Name: "参与用户", Value: cut(strings.Join(users, "\n"), 1024)})
	}
	if form := formLines(cfg, t, "**%s**：%s", 200); len(form) > 0 {
		fields = append(fields, &discordgo.MessageEmbedField{Name: "表单内容", Value: cut(strings.Join(form, "\n"), 1024)})
	}
	if len(file.Warnings) > 0 {
		fields = append(fields, &discordgo.MessageEmbedField{Name: "注意", Value: cut(strings.Join(file.Warnings, "\n"), 1024)})
	}
	ctype := "text/html; charset=utf-8"
	if file.Mode == "zip" {
		ctype = "application/zip"
	}
	sent, err := rt.S.ChannelMessageSendComplex(target, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{Title: cut(cfg.Templates.Emoji()+" 投诉归档｜"+typeName(cfg, t.TypeID, false)+"（"+ticketName(t.Number)+"）", 256),
			Description: fmt.Sprintf("已从 <#%s> 导出为 %s，共 %d 条消息。", a.ChannelID, strings.ToUpper(file.Mode), len(msgs)), Color: 0x2B2D31, Fields: fields}},
		Files:           []*discordgo.File{{Name: fmt.Sprintf(archiveNameFmt, a.ChannelID, file.Mode), ContentType: ctype, Reader: bytes.NewReader(file.Data)}},
		AllowedMentions: noMentions(),
	}, discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("发送归档文件失败：%s", core.ExplainError(err))
	}
	if sent == nil || len(sent.Attachments) == 0 {
		return "", errors.New("归档消息发出去了，但里面没有附件；当作归档失败")
	}
	link := fmt.Sprintf("https://discord.com/channels/%s/%s/%s", a.GuildID, sent.ChannelID, sent.ID)
	if err := m.st.setArchived(ctx, a.ChannelID, link, now); err != nil {
		return "", fmt.Errorf("归档文件已发到 %s，但记录归档结果失败：%w", link, err)
	}
	return "已归档 " + ticketName(t.Number) + "：" + link, nil
}

// archiveStillThere 归档消息还在归档频道里，并且带着附件。
func archiveStillThere(ctx context.Context, rt *core.Runtime, link string) bool {
	mm := jumpURL.FindStringSubmatch(link)
	if mm == nil {
		return false
	}
	msg, err := rt.S.ChannelMessage(mm[2], mm[3], discordgo.WithContext(ctx))
	return err == nil && msg != nil && len(msg.Attachments) > 0
}

// newSince 频道里 at 之后真人发的消息数（最多数 100 条）。
func newSince(ctx context.Context, rt *core.Runtime, channelID string, at time.Time) (int, error) {
	after := strconv.FormatInt((at.UnixMilli()-1420070400000)<<22, 10) // 时间换算成消息 ID
	msgs, err := rt.S.ChannelMessages(channelID, 100, "", after, "", discordgo.WithContext(ctx))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, msg := range msgs {
		if msg.Author != nil && !msg.Author.Bot && (msg.Type == discordgo.MessageTypeDefault || msg.Type == discordgo.MessageTypeReply) {
			n++
		}
	}
	return n, nil
}

func (m *Module) execDelete(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	t, err := m.liveTicket(ctx, a.ChannelID)
	if err != nil {
		return "", err
	}
	if t.ArchivedAt.IsZero() || t.ArchiveURL == "" {
		return "", errors.New(tr(false, "delete.not_archived"))
	}
	if !archiveStillThere(ctx, rt, t.ArchiveURL) {
		return "", errors.New("归档频道里找不到这个工单的归档文件了（可能被删了）。请先重新归档，再删除频道")
	}
	// 归档不会关掉发言：之后又补发的消息不在归档里，删了就找不回来
	if n, err := newSince(ctx, rt, a.ChannelID, t.ArchivedAt); err != nil {
		return "", fmt.Errorf("查归档之后有没有新消息失败，先没有删：%s", core.ExplainError(err))
	} else if n > 0 {
		return "", fmt.Errorf("归档之后又有 %d 条新消息，不在归档文件里，所以没有删。请用 /工单 强制归档 重新归档，再删除频道", n)
	}
	if _, err := rt.S.ChannelDelete(a.ChannelID, discordgo.WithContext(ctx), core.AuditReason("工单已归档，删除频道（操作编号 "+a.ID+"）")); err != nil {
		return "", err
	}
	_ = m.st.setDeleted(context.WithoutCancel(ctx), a.ChannelID, time.Now())
	return ticketName(t.Number) + " 的频道已删除，归档在 " + t.ArchiveURL, nil
}

func (m *Module) onDeleteButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, op string) {
	t := m.ticketHere(ctx, rt, i)
	if t == nil {
		return
	}
	en := t.en()
	if !isAdmin(rt, i.Member) || !rt.Policy.Can(core.SubjectOf(i.Member), kindDelete) {
		rt.ReplyEphemeral(i, tr(en, "archive.admin_only"))
		return
	}
	switch op {
	case "keep": // 归档完成那一步点了取消：频道留着
		updateEmbed(rt, i, okEmbed(en, tr(en, "archive.kept")), nil)
	case "no": // 确认删除、倒计时那一步点了取消：停下倒计时，回到「删除频道 / 取消」
		if c, ok := m.deleting.LoadAndDelete(t.ChannelID); ok {
			close(c.(chan struct{}))
		}
		e, comps := archivedCard(en, t.ArchiveURL)
		updateEmbed(rt, i, e, comps)
	case "ask":
		if t.ArchivedAt.IsZero() {
			rt.ReplyEphemeral(i, tr(en, "delete.not_archived"))
			return
		}
		e, _ := archivedCard(en, t.ArchiveURL)
		updateEmbed(rt, i, e, []discordgo.MessageComponent{btnRow(
			discordgo.Button{Label: tr(en, "delete.confirm"), Style: discordgo.DangerButton, CustomID: prefix + "del:ok"},
			discordgo.Button{Label: tr(en, "archive.keep"), Style: discordgo.SecondaryButton, CustomID: prefix + "del:no"},
		)})
	case "ok":
		if t.ArchivedAt.IsZero() {
			rt.ReplyEphemeral(i, tr(en, "delete.not_archived"))
			return
		}
		stop := make(chan struct{})
		if _, running := m.deleting.LoadOrStore(t.ChannelID, stop); running {
			_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
			return
		}
		cancelRow := []discordgo.MessageComponent{btnRow(discordgo.Button{Label: tr(en, "archive.keep"), Style: discordgo.SecondaryButton, CustomID: prefix + "del:no"})}
		updateEmbed(rt, i, okEmbed(en, tr(en, "delete.countdown", "seconds", strconv.Itoa(deleteCountdown))), cancelRow)
		for left := deleteCountdown - 1; left >= 0; left-- {
			select {
			case <-stop:
				return // 取消了
			case <-ctx.Done():
				m.deleting.Delete(t.ChannelID)
				return
			case <-time.After(time.Second):
			}
			select {
			case <-stop:
				return // 刚好在这一秒里取消了：别再把倒计时写回去
			default:
			}
			if left > 0 {
				editOriginal(rt, i, okEmbed(en, tr(en, "delete.countdown", "seconds", strconv.Itoa(left))), cancelRow)
			}
		}
		// 倒计时走完：先把自己从表里拿掉；拿不到说明刚好被取消了
		if _, ok := m.deleting.LoadAndDelete(t.ChannelID); !ok {
			return
		}
		actor := i.Member.User.ID
		ok, msg := rt.RunApproved(context.WithoutCancel(ctx), &core.Action{Kind: kindDelete, GuildID: i.GuildID, ChannelID: t.ChannelID, ActorID: actor}, actor)
		if !ok {
			e, comps := archivedCard(en, t.ArchiveURL)
			e.Title, e.Color, e.Description = tr(en, "error_title"), colorDanger, tr(en, "delete.failed", "error", cut(msg, 1500))
			editOriginal(rt, i, e, comps)
		}
	}
}
