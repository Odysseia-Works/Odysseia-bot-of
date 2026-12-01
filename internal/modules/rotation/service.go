package rotation

// 问询、结算、招募的流程：
//
//	到达每月配置时间 / 管理员立即发起
//	  -> 固化当时的非 Bot 成员快照
//	  -> 在全部通知频道发布共享问询（默认 48 小时），面板后面单独发一条 @here
//	  -> 截止后保留「继续担任」者，移除「离任」和未回答者（bot 自动执行：写日志、公示、私信本人）
//	  -> 按实时非 Bot 人数计算空位
//	  -> 有空位：在全部招募频道发布共享招募，面板后面单独发一条 @here
//	  -> 申请人二次确认（确认卡），确认那一刻复查资格和实时名额后授予身份组
//	  -> 招满后关闭所有频道的按钮
//
// 同一配置的结算、授予、发起都串行（lockConfig），单实例部署下不会超发。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

type service struct {
	once  sync.Once
	rt    *core.Runtime
	st    *rstore
	mem   *members
	locks sync.Map // 配置编号 → chan struct{}（容量 1 的锁，可以带超时等）
	now   func() time.Time

	// 等待中的人工结算（立即结算在后台跑，命令最多等这么久）
	waitSettle time.Duration
}

var svc = &service{now: time.Now, waitSettle: 90 * time.Second}

// ensure 第一次用到时初始化（模块的命令可能比 Start 先到）。
func (s *service) ensure(rt *core.Runtime) *service {
	s.once.Do(func() {
		s.rt = rt
		s.st = newStore(rt.Store.DB())
		s.mem = newMembers()
		ctx := context.Background()
		if sets, err := s.st.loadMembers(ctx); err != nil {
			rt.Log.Error("分管轮替：读现任名单失败", "err", err)
		} else {
			s.mem.load(sets)
		}
		s.refreshManaged(ctx)
	})
	return s
}

// lockConfig 拿到这个配置的锁；ctx 结束还没拿到返回错误。
func (s *service) lockConfig(ctx context.Context, id int64) (func(), error) {
	v, _ := s.locks.LoadOrStore(id, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, errors.New("同一配置的另一项操作还在进行，请稍后再试")
	}
}

func (s *service) audit(ctx context.Context, guildID string, r AuditRow) {
	if err := s.st.addAudit(context.WithoutCancel(ctx), guildID, r); err != nil {
		s.rt.Log.Warn("分管轮替：写审计记录失败", "err", err)
	}
}

// ---- Discord 小工具 ----

func (s *service) botID() string {
	if s.rt.S.State != nil && s.rt.S.State.User != nil {
		return s.rt.S.State.User.ID
	}
	return ""
}

// canManageRole bot 能不能增删这个组：有管理身份组权限、bot 的最高身份组比它高。只看网关缓存，查不到就不拦。
func (s *service) canManageRole(guildID, roleID string) bool {
	st := s.rt.S.State
	if st == nil || st.User == nil {
		return true
	}
	g, err := st.Guild(guildID)
	if err != nil || g == nil {
		return true
	}
	me, err := st.Member(guildID, st.User.ID)
	if err != nil || me == nil {
		return true
	}
	pos := map[string]*discordgo.Role{}
	for _, r := range g.Roles {
		pos[r.ID] = r
	}
	target := pos[roleID]
	if target == nil {
		return false
	}
	top, perms := 0, int64(0)
	for _, id := range me.Roles {
		if r := pos[id]; r != nil {
			perms |= r.Permissions
			top = max(top, r.Position)
		}
	}
	if r := pos[guildID]; r != nil {
		perms |= r.Permissions
	}
	if perms&(discordgo.PermissionManageRoles|discordgo.PermissionAdministrator) == 0 {
		return false
	}
	return top > target.Position
}

func (s *service) roleExists(ctx context.Context, guildID, roleID string) bool {
	if st := s.rt.S.State; st != nil {
		if r, err := st.Role(guildID, roleID); err == nil && r != nil {
			return true
		}
	}
	roles, err := s.rt.S.GuildRoles(guildID, discordgo.WithContext(ctx))
	if err != nil {
		return true // 查不到就当在，交给 Discord 判断
	}
	for _, r := range roles {
		if r.ID == roleID {
			return true
		}
	}
	return false
}

func (s *service) roleName(guildID, roleID string) string {
	if st := s.rt.S.State; st != nil {
		if r, err := st.Role(guildID, roleID); err == nil && r != nil {
			return r.Name
		}
	}
	return ""
}

func (s *service) guildName(guildID string) string {
	if st := s.rt.S.State; st != nil {
		if g, err := st.Guild(guildID); err == nil && g != nil {
			return g.Name
		}
	}
	return ""
}

func (s *service) conflictNames(c *Config) []string {
	out := make([]string, 0, len(c.ConflictRoles))
	for _, id := range c.ConflictRoles {
		n := s.roleName(c.GuildID, id)
		if n == "" {
			n = "已删除身份组 " + id
		}
		out = append(out, n)
	}
	return out
}

// mentionAllowed bot 在这个频道能不能 @here / 提及不可提及的身份组。查不到权限就不拦。
func (s *service) mentionAllowed(channelID string) bool {
	st := s.rt.S.State
	if st == nil || st.User == nil {
		return true
	}
	p, err := st.UserChannelPermissions(st.User.ID, channelID)
	if err != nil {
		return true
	}
	return p&(discordgo.PermissionMentionEveryone|discordgo.PermissionAdministrator) != 0
}

func (s *service) roleMentionable(guildID, roleID string) bool {
	if st := s.rt.S.State; st != nil {
		if r, err := st.Role(guildID, roleID); err == nil && r != nil {
			return r.Mentionable
		}
	}
	return false
}

// unarchive 已归档的子区先重新开启，否则每月到点时很可能因为自动归档发不出去。
func (s *service) unarchive(ctx context.Context, ch *discordgo.Channel) error {
	if ch.ThreadMetadata == nil || !ch.ThreadMetadata.Archived {
		return nil
	}
	f := false
	_, err := s.rt.S.ChannelEditComplex(ch.ID, &discordgo.ChannelEdit{Archived: &f}, discordgo.WithContext(ctx),
		core.AuditReason("分管身份组轮替消息需要发送或更新"))
	if err != nil {
		return fmt.Errorf("<#%s> 已归档且无法重新开启：%s", ch.ID, core.ExplainError(err))
	}
	return nil
}

func hereMessage() *discordgo.MessageSend {
	return &discordgo.MessageSend{Content: "@here", AllowedMentions: &discordgo.MessageAllowedMentions{
		Parse: []discordgo.AllowedMentionType{discordgo.AllowedMentionTypeEveryone}}}
}

// sendTo 发到普通频道、已有子区；目标是论坛或媒体频道时为本轮新建一个帖子。mentionHere＝紧接着单独发一条 @here。
// 返回实际所在的频道和消息 ID，warning 是面板发出去了但 @here 没发出去。
func (s *service) sendTo(ctx context.Context, guildID, destID string, msg *discordgo.MessageSend, title string, mentionRole string, mentionHere bool) (PanelMsg, string, error) {
	ch, err := s.rt.Channel(ctx, destID)
	if err != nil || ch == nil || ch.GuildID != guildID {
		return PanelMsg{}, "", fmt.Errorf("<#%s> 不存在或不可访问", destID)
	}
	needMention := mentionHere || (mentionRole != "" && !s.roleMentionable(guildID, mentionRole))
	if needMention && !s.mentionAllowed(destID) {
		return PanelMsg{}, "", fmt.Errorf("<#%s> 缺少提及 @here/身份组权限", destID)
	}
	out := PanelMsg{DestinationID: destID}
	if threadOnly(ch.Type) {
		var tags []string
		if ch.Flags&discordgo.ChannelFlagRequireTag != 0 {
			if len(ch.AvailableTags) == 0 {
				return PanelMsg{}, "", fmt.Errorf("<#%s> 要求帖子 TAG，但当前没有可用 TAG", destID)
			}
			tags = []string{ch.AvailableTags[0].ID}
		}
		th, err := s.rt.S.ForumThreadStartComplex(destID, &discordgo.ThreadStart{Name: truncateRunes(title, 100), AppliedTags: tags}, msg,
			discordgo.WithContext(ctx), core.AuditReason("分管身份组轮替自动发布"))
		if err != nil {
			return PanelMsg{}, "", fmt.Errorf("<#%s> 创建论坛帖子失败：%s", destID, core.ExplainError(err))
		}
		out.ChannelID, out.MessageID = th.ID, th.ID // 论坛帖子的首条消息和帖子同一个 ID
	} else {
		if err := s.unarchive(ctx, ch); err != nil {
			return PanelMsg{}, "", err
		}
		m, err := s.rt.S.ChannelMessageSendComplex(destID, msg, discordgo.WithContext(ctx))
		if err != nil {
			return PanelMsg{}, "", fmt.Errorf("<#%s> 发送失败：%s", destID, core.ExplainError(err))
		}
		out.ChannelID, out.MessageID = destID, m.ID
	}
	warning := ""
	if mentionHere {
		if _, err := s.rt.S.ChannelMessageSendComplex(out.ChannelID, hereMessage(), discordgo.WithContext(ctx)); err != nil {
			warning = fmt.Sprintf("<#%s> 面板已发布，但单独的 @here 发送失败：%s", out.ChannelID, core.ExplainError(err))
		}
	}
	return out, warning, nil
}

// editPanel 改一个已发出的面板（不会再次通知）。
func (s *service) editPanel(ctx context.Context, p PanelMsg, msg *discordgo.MessageSend) {
	if ch, err := s.rt.Channel(ctx, p.ChannelID); err == nil && ch != nil {
		if err := s.unarchive(ctx, ch); err != nil {
			s.rt.Log.Warn("分管轮替：更新面板前重新开启子区失败", "channel", p.ChannelID, "err", err)
		}
	}
	content := msg.Content
	edit := &discordgo.MessageEdit{ID: p.MessageID, Channel: p.ChannelID, Content: &content, Embeds: &msg.Embeds,
		Components: &msg.Components, AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}}
	if _, err := s.rt.S.ChannelMessageEditComplex(edit, discordgo.WithContext(ctx)); err != nil {
		s.rt.Log.Warn("分管轮替：无法更新面板", "channel", p.ChannelID, "message", p.MessageID, "err", err)
	}
}

// ---- 公示、私信 ----

// announce 按这个组的领取规则发公示（和身份组领取一样）：announce 不写发到任命公示频道（appoint），
// off 不公示，写了频道就发到那个频道（蛙人是「蛙人任免公示」）。不是中层的组标题叫「身份组领取/卸下」。
func (s *service) announce(guildID, roleID string, e *discordgo.MessageEmbed) {
	r := s.rt.Cfg.ApplyRule(roleID)
	if r != nil && r.CategoryOf() != "中层" {
		switch e.Title {
		case "任命公示":
			e.Title = "身份组领取"
		case "卸任公示":
			e.Title = "身份组卸下"
		}
	}
	target := ""
	if r != nil {
		target = r.Announce
	}
	switch target {
	case config.AnnounceOff:
	case "":
		s.rt.Announce(guildID, "appoint", e)
	default:
		s.rt.AnnounceTo(target, e)
	}
}

func noticeEmbed(title, desc, operator, note, actionID string, color int) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{Title: title, Description: desc, Color: color,
		Footer: &discordgo.MessageEmbedFooter{Text: "操作编号 " + actionID},
		Fields: []*discordgo.MessageEmbedField{{Name: "操作人", Value: operator, Inline: true}}}
	if note != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "说明", Value: note})
	}
	return e
}

// dmCopy 只有本人看得到的失败提示，再私信一份副本（附原频道链接），关了私信就算了。
func (s *service) dmCopy(guildID, channelID, userID, content string) {
	text := readableDM(content, func(id string) string { return s.roleName(guildID, id) },
		func(string) string { return "" },
		func(id string) string {
			if st := s.rt.S.State; st != nil {
				if c, err := st.Channel(id); err == nil && c != nil {
					return c.Name
				}
			}
			return ""
		})
	g := s.guildName(guildID)
	if g == "" {
		g = "Discord 服务器"
	}
	lines := []string{"**" + g + "｜分管轮替通知**", text}
	if guildID != "" && channelID != "" {
		lines = append(lines, fmt.Sprintf("原频道：https://discord.com/channels/%s/%s", guildID, channelID))
	}
	s.rt.DM(userID, strings.Join(lines, "\n"))
}

// ---- 问询 ----

func (s *service) needChannels(c *Config) error {
	if len(c.NotifyChannels) == 0 {
		return errors.New("尚未配置通知频道，无法发起问询。")
	}
	if len(c.RecruitChannels) == 0 {
		return errors.New("尚未配置招募频道，无法发起问询。")
	}
	return nil
}

// startInquiry 发起一轮问询。scheduledCycle 有值时保证每月最多创建一次。返回给人看的结果和场次。
func (s *service) startInquiry(ctx context.Context, configID int64, createdBy, scheduledCycle string) (string, *Round, error) {
	unlock, err := s.lockConfig(ctx, configID)
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	c, err := s.st.configByID(ctx, configID)
	if err != nil {
		return "", nil, errors.New("配置已不存在。")
	}
	if err := s.needChannels(c); err != nil {
		return "", nil, err
	}
	active, err := s.st.activeRound(ctx, c.ID)
	if err != nil {
		return "", nil, err
	}
	if active != nil && active.Status == statusInquiry {
		return "", active, fmt.Errorf("已有问询场次 #%d 正在进行。", active.ID)
	}
	if !s.canManageRole(c.GuildID, c.RoleID) {
		return "", nil, errors.New("机器人缺少“管理身份组”权限，或机器人身份组位置不高于目标身份组。")
	}
	if active != nil && active.Status == statusRecruiting {
		s.closeRecruitmentLocked(ctx, c, active, "新一轮月度问询开始")
	}
	now := s.now()
	cycle := scheduledCycle
	if cycle == "" {
		cycle = fmt.Sprintf("manual-%d", now.UnixMilli())
	}
	participants := s.mem.nonBots(c.GuildID, c.RoleID)
	deadline := now.Add(time.Duration(c.InquiryHours) * time.Hour)
	var r *Round
	if old, err := s.st.roundByCycle(ctx, c.ID, cycle); err != nil {
		return "", nil, err
	} else if old != nil {
		if old.Status != statusFailed {
			return "", old, fmt.Errorf("本周期已经创建过场次 #%d。", old.ID)
		}
		if r, err = s.st.reopenFailed(ctx, old.ID, deadline); err != nil {
			return "", nil, err
		}
		if ps, _ := s.st.participants(ctx, r.ID); len(ps) > 0 {
			participants = participants[:0]
			for _, p := range ps {
				participants = append(participants, p.UserID)
			}
		}
	} else {
		r, err = s.st.createRound(ctx, &Round{ConfigID: c.ID, GuildID: c.GuildID, RoleID: c.RoleID, CycleKey: cycle, Status: statusInquiry,
			OpenedAt: now, InquiryDeadline: deadline, CreatedBy: createdBy}, participants)
		if err != nil {
			return "", nil, err
		}
	}

	available, errs := s.sendInquiry(ctx, c, r, len(participants))
	if available == 0 {
		detail := strings.Join(errs, "；")
		if detail == "" {
			detail = "所有通知频道均不可用"
		}
		_ = s.st.setRoundStatus(ctx, r.ID, statusFailed, time.Time{}, time.Time{}, -1, detail)
		s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, Event: "inquiry_failed", Detail: detail})
		return "", r, fmt.Errorf("问询消息全部发送失败：%s", detail)
	}
	s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, ActorID: createdBy, Event: "inquiry_started",
		Detail: fmt.Sprintf("participants=%d; deadline=%d", len(participants), deadline.UnixMilli())})
	_ = s.rt.Store.Log(context.WithoutCancel(ctx), "", createdBy, "rotation_inquiry_started", map[string]any{
		"guild_id": c.GuildID, "role_id": c.RoleID, "round": r.ID, "participants": participants, "deadline": deadline.Unix()})
	warn := ""
	if len(errs) > 0 {
		warn = fmt.Sprintf("；%d 个频道发送失败", len(errs))
		s.rt.Audit(c.GuildID, fmt.Sprintf("⚠️ **分管轮替问询 #%d** · <@&%s> · 部分频道发送失败：%s", r.ID, c.RoleID, strings.Join(errs, "；")))
	}
	s.rt.Audit(c.GuildID, fmt.Sprintf("📋 **分管轮替问询** · <@&%s> · 场次 #%d · %d 人 · 截止 <t:%d:f>", c.RoleID, r.ID, len(participants), deadline.Unix()))
	return fmt.Sprintf("已发起问询 #%d，共 %d 名非 Bot 成员%s。", r.ID, len(participants), warn), r, nil
}

func (s *service) sendInquiry(ctx context.Context, c *Config, r *Round, participants int) (int, []string) {
	existing, _ := s.st.messages(ctx, r.ID, phaseInquiry)
	done := map[string]bool{}
	for _, m := range existing {
		done[m.DestinationID] = true
	}
	available := 0
	var errs []string
	name := s.roleName(c.GuildID, c.RoleID)
	for _, dest := range c.NotifyChannels {
		if done[dest] {
			available++
			continue
		}
		p, warn, err := s.sendTo(ctx, c.GuildID, dest, inquiryMessage(c, r, participants, nil),
			fmt.Sprintf("月度留任确认｜%s｜#%d", name, r.ID), c.RoleID, true)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		p.Phase = phaseInquiry
		if err := s.st.saveMessage(ctx, r.ID, p); err != nil {
			s.rt.Log.Warn("分管轮替：记面板位置失败", "err", err)
		}
		if warn != "" {
			errs = append(errs, warn)
		}
		available++
	}
	return available, errs
}

// respond 记下一个人的回答。返回场次（成功时）和给本人看的错误。
func (s *service) respond(ctx context.Context, guildID string, roundID int64, userID, resp string) (*Round, error) {
	r, err := s.st.round(ctx, roundID)
	if err != nil || r == nil || r.GuildID != guildID {
		return nil, errors.New("找不到这轮确认。")
	}
	if r.Status != statusInquiry || !s.now().Before(r.InquiryDeadline) {
		return nil, errors.New("这轮确认已经截止了。")
	}
	p, err := s.st.participant(ctx, r.ID, userID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errors.New("这轮确认开始时你还不在这个身份组里，不用回答。")
	}
	if p.Response != "" {
		label := "继续担任"
		if p.Response == respLeave {
			label = "不再担任"
		}
		return nil, fmt.Errorf("你已经选了「%s」，不能再改了。", label)
	}
	ok, err := s.st.recordResponse(ctx, r.ID, userID, resp, s.now())
	if err != nil || !ok {
		return nil, errors.New("没存上你的回答，稍后再试。")
	}
	ev := "response_keep"
	if resp == respLeave {
		ev = "response_leave"
	}
	s.audit(ctx, guildID, AuditRow{ConfigID: r.ConfigID, RoundID: r.ID, ActorID: userID, UserID: userID, Event: ev})
	_ = s.rt.Store.Log(context.WithoutCancel(ctx), "", userID, "rotation_"+ev, map[string]any{"round": r.ID, "role_id": r.RoleID})
	return r, nil
}

// settle 结算问询：未回答和选择离任者统一移除，然后按实时人数开启招募。
func (s *service) settle(ctx context.Context, roundID int64) (string, error) {
	r0, err := s.st.round(ctx, roundID)
	if err != nil || r0 == nil {
		return "", errors.New("该场次不存在。")
	}
	unlock, err := s.lockConfig(ctx, r0.ConfigID)
	if err != nil {
		return "", err
	}
	defer unlock()
	r, err := s.st.round(ctx, roundID)
	if err != nil || r == nil || r.Status != statusInquiry {
		return "", errors.New("该场次不在问询阶段。")
	}
	c, err := s.st.configByID(ctx, r.ConfigID)
	if err != nil {
		return "", errors.New("该场次的配置已不存在。")
	}
	ps, err := s.st.participants(ctx, r.ID)
	if err != nil {
		return "", err
	}
	var t settleTally
	for n, p := range ps {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if p.Response == respKeep {
			t.Kept++
			continue
		}
		if !p.RemovedAt.IsZero() {
			t.Removed++
			continue
		}
		if n > 0 {
			sleepCtx(ctx, removePace)
		}
		switch s.removeParticipant(ctx, c, r, p) {
		case removeOK:
			t.Removed++
		default:
			t.Failed++
		}
	}
	current, _ := s.mem.counts(c.GuildID, c.RoleID)
	left := vacancies(c.Capacity, current)
	if panels, _ := s.st.messages(ctx, r.ID, phaseInquiry); len(panels) > 0 {
		msg := inquiryMessage(c, r, len(ps), &t)
		for _, p := range panels {
			s.editPanel(ctx, p, msg)
		}
	}
	detail := fmt.Sprintf("kept=%d; removed=%d; failed=%d; vacancies=%d", t.Kept, t.Removed, t.Failed, left)
	head := fmt.Sprintf("问询已结算：保留 %d，卸任 %d，失败 %d", t.Kept, t.Removed, t.Failed)
	s.rt.Audit(c.GuildID, fmt.Sprintf("📋 **分管轮替结算** · <@&%s> · 场次 #%d · 保留 %d · 卸任 %d · 失败 %d · 空位 %d", c.RoleID, r.ID, t.Kept, t.Removed, t.Failed, left))
	_ = s.rt.Store.Log(context.WithoutCancel(ctx), "", "", "rotation_inquiry_settled", map[string]any{
		"guild_id": c.GuildID, "role_id": c.RoleID, "round": r.ID, "kept": t.Kept, "removed": t.Removed, "failed": t.Failed, "vacancies": left})
	if left == 0 {
		_ = s.st.setRoundStatus(ctx, r.ID, statusClosed, s.now(), time.Time{}, 0, "")
		s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, Event: "inquiry_settled", Detail: detail})
		return head + "；当前没有空缺。", nil
	}
	_ = s.st.setRoundStatus(ctx, r.ID, statusRecruiting, time.Time{}, s.now(), left, "")
	r.Status = statusRecruiting
	pub := s.ensureRecruitLocked(ctx, c, r)
	s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, Event: "inquiry_settled", Detail: detail})
	return fmt.Sprintf("%s；开放 %d 个名额。%s", head, left, pub), nil
}

const removePace = 300 * time.Millisecond

type removeResult int

const (
	removeOK removeResult = iota
	removeFailed
)

// removeParticipant bot 自动卸任一个人（照 roles/lifecycle 的 endGrant：先摘组再记，写日志、BOT监控室一行、公示、私信本人）。
func (s *service) removeParticipant(ctx context.Context, c *Config, r *Round, p Participant) removeResult {
	why, ev := "月度问询超时未回答", "role_removed_timeout"
	if p.Response == respLeave {
		why, ev = "月度问询选择不再担任", "role_removed_leave"
	}
	id := core.NewID()
	mem, err := s.rt.Member(ctx, c.GuildID, p.UserID)
	if err != nil {
		msg := "查成员失败：" + core.ExplainError(err)
		_ = s.st.markRemoval(ctx, r.ID, p.UserID, msg, s.now())
		s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, UserID: p.UserID, Event: "role_remove_failed", Detail: msg})
		s.rt.Audit(c.GuildID, fmt.Sprintf("⚠️ **分管轮替卸任失败** · <@%s> · <@&%s> · %s · 编号 `%s`", p.UserID, c.RoleID, msg, id))
		return removeFailed
	}
	if mem == nil || !slices.Contains(mem.Roles, c.RoleID) {
		// 人已经走了或身份组已经被手动摘了：当作已卸任，不再公示
		_ = s.st.markRemoval(ctx, r.ID, p.UserID, "", s.now())
		s.track(ctx, c.GuildID, c.RoleID, p.UserID, false, false)
		return removeOK
	}
	err = s.rt.S.GuildMemberRoleRemove(c.GuildID, p.UserID, c.RoleID, discordgo.WithContext(ctx),
		core.AuditReason(fmt.Sprintf("操作编号 %s 发起人 系统自动 理由：%s", id, why)))
	if err != nil && !core.IsNotFound(err) {
		msg := core.ExplainError(err)
		_ = s.st.markRemoval(ctx, r.ID, p.UserID, msg, s.now())
		s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, UserID: p.UserID, Event: "role_remove_failed", Detail: msg})
		_ = s.rt.Store.Log(context.WithoutCancel(ctx), id, "", "rotation_remove_failed", map[string]any{
			"guild_id": c.GuildID, "user_id": p.UserID, "role_id": c.RoleID, "round": r.ID, "reason": why, "error": msg})
		s.rt.Audit(c.GuildID, fmt.Sprintf("⚠️ **分管轮替卸任失败** · <@%s> · <@&%s> · %s · 编号 `%s`", p.UserID, c.RoleID, msg, id))
		return removeFailed
	}
	_ = s.st.markRemoval(ctx, r.ID, p.UserID, "", s.now())
	s.track(ctx, c.GuildID, c.RoleID, p.UserID, false, false)
	if _, err := s.rt.Store.EndGrant(context.WithoutCancel(ctx), c.GuildID, p.UserID, c.RoleID, "rotation_"+ev); err != nil {
		s.rt.Log.Warn("分管轮替：结束发放记录失败", "user", p.UserID, "err", err)
	}
	s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, UserID: p.UserID, Event: ev})
	_ = s.rt.Store.Log(context.WithoutCancel(ctx), id, "", "rotation_remove", map[string]any{
		"guild_id": c.GuildID, "user_id": p.UserID, "role_id": c.RoleID, "round": r.ID, "reason": why})
	s.rt.Audit(c.GuildID, fmt.Sprintf("🔄 **分管轮替卸任** · <@%s> · <@&%s> · %s · 场次 #%d · 编号 `%s`", p.UserID, c.RoleID, why, r.ID, id))
	s.announce(c.GuildID, c.RoleID, noticeEmbed("卸任公示", fmt.Sprintf("<@%s> 卸任 <@&%s>", p.UserID, c.RoleID), "系统自动", why, id, 0x808080))
	role := s.roleName(c.GuildID, c.RoleID)
	if role == "" {
		role = c.RoleID
	}
	where := ""
	if g := s.guildName(c.GuildID); g != "" {
		where = "在「" + g + "」"
	}
	s.rt.DM(p.UserID, fmt.Sprintf("你%s卸任了「%s」（%s）。谢谢你这段时间的付出！以后有空位还可以再来申请。操作编号 %s。", where, role, why, id))
	return removeOK
}

// ---- 招募 ----

// startRecruitNow 不经过留任问询，直接按当前实时人数发布空位招募。
func (s *service) startRecruitNow(ctx context.Context, configID int64, createdBy string) (string, error) {
	unlock, err := s.lockConfig(ctx, configID)
	if err != nil {
		return "", err
	}
	defer unlock()
	c, err := s.st.configByID(ctx, configID)
	if err != nil {
		return "", errors.New("配置已不存在。")
	}
	if len(c.RecruitChannels) == 0 {
		return "", errors.New("尚未配置招募频道，无法发布空位招募。")
	}
	active, err := s.st.activeRound(ctx, c.ID)
	if err != nil {
		return "", err
	}
	if active != nil {
		if active.Status == statusInquiry {
			return "", fmt.Errorf("问询场次 #%d 正在进行，请先结算问询。", active.ID)
		}
		return "", fmt.Errorf("招募场次 #%d 已经在进行。", active.ID)
	}
	if !s.canManageRole(c.GuildID, c.RoleID) {
		return "", errors.New("机器人缺少“管理身份组”权限，或机器人身份组位置不高于目标身份组。")
	}
	current, _ := s.mem.counts(c.GuildID, c.RoleID)
	left := vacancies(c.Capacity, current)
	if left == 0 {
		return "", fmt.Errorf("当前非 Bot 成员为 %d/%d，没有可招募空位。", current, c.Capacity)
	}
	now := s.now()
	r, err := s.st.createRound(ctx, &Round{ConfigID: c.ID, GuildID: c.GuildID, RoleID: c.RoleID, CycleKey: fmt.Sprintf("manual-recruit-%d", now.UnixMilli()),
		Status: statusRecruiting, OpenedAt: now, RecruitmentOpenedAt: now, VacanciesAtOpen: left, CreatedBy: createdBy}, nil)
	if err != nil {
		return "", err
	}
	pub := s.ensureRecruitLocked(ctx, c, r)
	n, _ := s.st.messages(ctx, r.ID, phaseRecruit)
	s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, ActorID: createdBy, Event: "recruitment_started_manual",
		Detail: fmt.Sprintf("current=%d; capacity=%d; vacancies=%d", current, c.Capacity, left)})
	if len(n) == 0 {
		return fmt.Sprintf("已创建 %d 个空位的招募场次，但所有招募频道均发布失败；后台会定时重试。%s", left, pub), nil
	}
	return fmt.Sprintf("已跳过问询并开放 %d 个实时空位。%s", left, pub), nil
}

// ensureRecruitLocked 补发缺的招募面板、刷新人数；名额已满就关闭。调用方要持有配置锁。
func (s *service) ensureRecruitLocked(ctx context.Context, c *Config, r *Round) string {
	current, _ := s.mem.counts(c.GuildID, c.RoleID)
	if current >= c.Capacity {
		s.closeRecruitmentLocked(ctx, c, r, "名额已满")
		return "名额已满，招募已关闭。"
	}
	existing, _ := s.st.messages(ctx, r.ID, phaseRecruit)
	done := map[string]bool{}
	for _, m := range existing {
		done[m.DestinationID] = true
	}
	sent := 0
	var fails []string
	name := s.roleName(c.GuildID, c.RoleID)
	for _, dest := range c.RecruitChannels {
		if done[dest] {
			continue
		}
		p, warn, err := s.sendTo(ctx, c.GuildID, dest, recruitMessage(c, r, current, "", s.conflictNames(c)),
			fmt.Sprintf("公开招募｜%s｜#%d", name, r.ID), "", true)
		if err != nil {
			fails = append(fails, err.Error())
			continue
		}
		p.Phase = phaseRecruit
		if err := s.st.saveMessage(ctx, r.ID, p); err != nil {
			s.rt.Log.Warn("分管轮替：记面板位置失败", "err", err)
		}
		if warn != "" {
			fails = append(fails, warn)
		}
		sent++
	}
	s.refreshRecruit(ctx, c, r, current, "")
	if len(fails) > 0 {
		s.rt.Audit(c.GuildID, fmt.Sprintf("⚠️ **分管轮替招募 #%d** · <@&%s> · 部分频道发布失败：%s", r.ID, c.RoleID, strings.Join(fails, "；")))
		return fmt.Sprintf("已发布 %d 个招募面板，%d 个频道失败。", sent, len(fails))
	}
	if sent == 0 {
		sent = len(existing)
	}
	return fmt.Sprintf("已发布/刷新 %d 个招募面板。", sent)
}

func (s *service) refreshRecruit(ctx context.Context, c *Config, r *Round, current int, closedReason string) {
	panels, _ := s.st.messages(ctx, r.ID, phaseRecruit)
	if len(panels) == 0 {
		return
	}
	msg := recruitMessage(c, r, current, closedReason, s.conflictNames(c))
	for _, p := range panels {
		s.editPanel(ctx, p, msg)
	}
}

func (s *service) closeRecruitmentLocked(ctx context.Context, c *Config, r *Round, reason string) {
	current, _ := s.mem.counts(c.GuildID, c.RoleID)
	_ = s.st.setRoundStatus(ctx, r.ID, statusClosed, s.now(), time.Time{}, -1, "")
	s.refreshRecruit(ctx, c, r, current, reason)
	s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, Event: "recruitment_closed", Detail: reason})
	s.rt.Audit(c.GuildID, fmt.Sprintf("📣 **分管轮替招募结束** · <@&%s> · 场次 #%d · %s · 现任 %d/%d", c.RoleID, r.ID, reason, current, c.Capacity))
}

// closeRecruitment 手动结束当前招募。
func (s *service) closeRecruitment(ctx context.Context, configID int64, reason string) (string, error) {
	unlock, err := s.lockConfig(ctx, configID)
	if err != nil {
		return "", err
	}
	defer unlock()
	c, err := s.st.configByID(ctx, configID)
	if err != nil {
		return "", errors.New("配置已不存在。")
	}
	r, err := s.st.activeRound(ctx, c.ID)
	if err != nil {
		return "", err
	}
	if r == nil || r.Status != statusRecruiting {
		return "", errors.New("当前没有进行中的招募。")
	}
	s.closeRecruitmentLocked(ctx, c, r, reason)
	return "招募已结束。", nil
}

// ensureRecruit 后台定时：补发缺的招募面板，实时人数满了就关闭。
func (s *service) ensureRecruit(ctx context.Context, roundID int64) {
	r0, err := s.st.round(ctx, roundID)
	if err != nil || r0 == nil {
		return
	}
	unlock, err := s.lockConfig(ctx, r0.ConfigID)
	if err != nil {
		return
	}
	defer unlock()
	r, _ := s.st.round(ctx, roundID)
	if r == nil || r.Status != statusRecruiting {
		return
	}
	c, err := s.st.configByID(ctx, r.ConfigID)
	if err != nil {
		return
	}
	s.ensureRecruitLocked(ctx, c, r)
}

// eligibility 读一个人现在的情况，判断能不能申请。返回成员（能申请时）和原因。
func (s *service) eligibility(ctx context.Context, c *Config, r *Round, userID string) (*discordgo.Member, string) {
	if !s.roleExists(ctx, c.GuildID, c.RoleID) {
		return nil, "要招募的身份组已经不在了。"
	}
	mem, err := s.rt.Member(ctx, c.GuildID, userID)
	if err != nil {
		return nil, "没能读到你在服务器里的成员信息。"
	}
	a := applicant{InGuild: mem != nil, BotCanAdd: s.canManageRole(c.GuildID, c.RoleID)}
	if mem != nil {
		a.Roles, a.JoinedAt = mem.Roles, mem.JoinedAt
		a.IsBot = mem.User != nil && mem.User.Bot
	}
	a.Applied, _ = s.st.hasApplication(ctx, r.ID, userID)
	a.Current, _ = s.mem.counts(c.GuildID, c.RoleID)
	if why := checkApplicant(c, a, s.now()); why != "" {
		return nil, why
	}
	// 任职规则（offices：不能兼任、前置组）是新 bot 的硬规则，招募发组也要遵守
	if why := s.rt.Policy.OfficeConflict(mem.Roles, c.RoleID); why != "" {
		return nil, why
	}
	return mem, ""
}

// preview 点「申请担任」时的资格初检。
func (s *service) preview(ctx context.Context, guildID string, roundID int64, userID string) (*Config, *Round, string) {
	r, err := s.st.round(ctx, roundID)
	if err != nil || r == nil || r.GuildID != guildID {
		return nil, nil, "找不到这轮招募。"
	}
	if r.Status != statusRecruiting {
		return nil, nil, "这轮招募已经结束了。"
	}
	c, err := s.st.configByID(ctx, r.ConfigID)
	if err != nil {
		return nil, nil, "这个身份组的轮替配置已经删掉了。"
	}
	if _, why := s.eligibility(ctx, c, r, userID); why != "" {
		return nil, nil, why
	}
	return c, r, ""
}

// confirmApply 点确认卡上的「确认」：锁内复查资格和实时名额，然后授予身份组。
func (s *service) confirmApply(ctx context.Context, a *core.Action, roundID int64, userID string) (string, error) {
	r0, err := s.st.round(ctx, roundID)
	if err != nil || r0 == nil || r0.GuildID != a.GuildID {
		return "", errors.New("该招募不存在。")
	}
	unlock, err := s.lockConfig(ctx, r0.ConfigID)
	if err != nil {
		return "", err
	}
	defer unlock()
	r, _ := s.st.round(ctx, roundID)
	if r == nil || r.Status != statusRecruiting {
		return "", errors.New("本轮招募已经结束。")
	}
	c, err := s.st.configByID(ctx, r.ConfigID)
	if err != nil {
		return "", errors.New("招募配置已不存在。")
	}
	mem, why := s.eligibility(ctx, c, r, userID)
	if why != "" {
		if why == msgFull {
			s.closeRecruitmentLocked(ctx, c, r, "名额已满")
		}
		return "", errors.New(why)
	}
	if err := s.rt.S.GuildMemberRoleAdd(c.GuildID, userID, c.RoleID, discordgo.WithContext(ctx),
		core.AuditReason(fmt.Sprintf("操作编号 %s 发起人 %s 理由：分管身份组公开招募 #%d", a.ID, userID, r.ID))); err != nil {
		msg := core.ExplainError(err)
		s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, ActorID: userID, UserID: userID, Event: "role_grant_failed", Detail: msg})
		return "", fmt.Errorf("授予身份组失败，请联系管理员：%s", msg)
	}
	_ = s.st.recordApplication(ctx, r.ID, userID, s.now())
	s.track(ctx, c.GuildID, c.RoleID, userID, mem.User != nil && mem.User.Bot, true)
	if s.rt.Cfg.ApplyRule(c.RoleID) != nil {
		// 这个组也在身份组领取里：记一条发放记录，名额、任期统计和领取面板一致
		if err := s.rt.Store.AddGrant(context.WithoutCancel(ctx), store.RoleGrant{GuildID: c.GuildID, UserID: userID, RoleID: c.RoleID,
			Source: "rotation", AppID: fmt.Sprintf("rotation-%d", r.ID)}); err != nil {
			s.rt.Log.Warn("分管轮替：记发放记录失败", "user", userID, "err", err)
		}
	}
	s.audit(ctx, c.GuildID, AuditRow{ConfigID: c.ID, RoundID: r.ID, ActorID: userID, UserID: userID, Event: "application_accepted"})
	current, _ := s.mem.counts(c.GuildID, c.RoleID)
	if current >= c.Capacity {
		s.closeRecruitmentLocked(ctx, c, r, "名额已满")
	} else {
		s.refreshRecruit(ctx, c, r, current, "")
	}

	result := "申请成功，已经在这个频道公布了。"
	if _, err := s.rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{
		Content:         fmt.Sprintf("🎉 欢迎 <@%s> 加入 <@&%s>！", userID, c.RoleID),
		AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{userID}},
	}, discordgo.WithContext(ctx)); err != nil {
		result = "申请成功，身份组已经给你了，但频道里的公告没发出去，请让管理员检查频道权限。"
		s.dmCopy(c.GuildID, a.ChannelID, userID, "✅ 申请成功，身份组已经给你了，但频道里的公告没发出去，请让管理员检查频道权限。")
	}
	s.announce(c.GuildID, c.RoleID, noticeEmbed("任命公示", fmt.Sprintf("<@%s> 通过公开招募担任 <@&%s>", userID, c.RoleID),
		"<@"+userID+">（本人申请）", fmt.Sprintf("分管身份组公开招募 #%d", r.ID), a.ID, 0x40A040))
	role := s.roleName(c.GuildID, c.RoleID)
	if role == "" {
		role = c.RoleID
	}
	where := ""
	if g := s.guildName(c.GuildID); g != "" {
		where = "在「" + g + "」"
	}
	s.rt.DM(userID, fmt.Sprintf("🎉 你%s通过公开招募成为「%s」啦。操作编号 %s。", where, role, a.ID))
	return fmt.Sprintf("%s现在 %d/%d 人。", result, current, c.Capacity), nil
}
