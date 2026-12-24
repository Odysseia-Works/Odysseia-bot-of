package election

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 流程编排：开启公示 / 开启投票 / 补发面板 / 结算 / 公示 / 裁定平票 / 打回恢复。
// 调度器（到点自动）和管理命令（手动）都调这里，所以每一步都重新读最新状态、按状态做幂等保护，
// 同一场次同一时间只有一个人在推进（roundLock）。

// RunResult 一步的结果。OK=false 时 Msg 是给管理看的原因。
type RunResult struct {
	OK  bool
	Msg string
}

func ok(format string, a ...any) RunResult {
	return RunResult{OK: true, Msg: fmt.Sprintf(format, a...)}
}
func bad(format string, a ...any) RunResult { return RunResult{Msg: fmt.Sprintf(format, a...)} }

type runner struct {
	rt   *core.Runtime
	st   *electionStore
	http *http.Client
}

var roundLocks sync.Map // 场次编号 → *sync.Mutex

func roundLock(id int64) *sync.Mutex {
	l, _ := roundLocks.LoadOrStore(id, &sync.Mutex{})
	return l.(*sync.Mutex)
}

var none = &discordgo.MessageAllowedMentions{}

// ---- 小工具 ----

// names 解析显示名（服务器昵称 > 全局名 > 用户名）。42 万成员不进内存：逐个实时查，最多查 limit 个，其余只显示 mention。
func (x *runner) names(ctx context.Context, guildID string, ids []string, limit int) map[string]string {
	out := map[string]string{}
	var todo []string
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] || id == "" {
			continue
		}
		seen[id] = true
		if x.rt.S.State != nil {
			if m, err := x.rt.S.State.Member(guildID, id); err == nil && m != nil {
				out[id] = memberName(m)
				continue
			}
		}
		todo = append(todo, id)
	}
	if len(todo) > limit {
		todo = todo[:limit]
	}
	var mu sync.Mutex
	sem := make(chan struct{}, 5)
	var wg sync.WaitGroup
	for _, id := range todo {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(id string) {
			defer wg.Done()
			defer func() { <-sem }()
			m, err := x.rt.Member(ctx, guildID, id)
			if err != nil || m == nil {
				return
			}
			mu.Lock()
			out[id] = memberName(m)
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return out
}

func memberName(m *discordgo.Member) string {
	if m.Nick != "" {
		return m.Nick
	}
	if m.User != nil {
		if m.User.GlobalName != "" {
			return m.User.GlobalName
		}
		return m.User.Username
	}
	return ""
}

func (x *runner) edit(ctx context.Context, channelID, messageID string, content *string, embeds []*discordgo.MessageEmbed, comps []discordgo.MessageComponent) error {
	if channelID == "" || messageID == "" {
		return nil
	}
	e := &discordgo.MessageEdit{Channel: channelID, ID: messageID, Content: content, AllowedMentions: none}
	if embeds != nil {
		e.Embeds = &embeds
	}
	if comps != nil {
		e.Components = &comps
	}
	_, err := x.rt.S.ChannelMessageEditComplex(e, discordgo.WithContext(ctx))
	return err
}

// editEntry 刷新入口面板（自荐人数、按钮状态）。失败不管。
func (x *runner) editEntry(ctx context.Context, r *Round, closedLabel string) {
	n, _ := x.st.countNominations(ctx, r.ID, true)
	e, comps := entryMessage(r, n, closedLabel)
	_ = x.edit(ctx, r.EntryChannelID, r.EntryMessageID, nil, []*discordgo.MessageEmbed{e}, comps)
}

// editNotify 改通知消息的文案（阶段结束时说一声），不 @ 人。
func (x *runner) editNotify(ctx context.Context, channelID, messageID, text string) {
	_ = x.edit(ctx, channelID, messageID, &text, nil, nil)
}

// disableVotePanels 撤掉投票面板的按钮（大众面板 + 各管理子区面板）。
func (x *runner) disableVotePanels(ctx context.Context, r *Round) {
	empty := []discordgo.MessageComponent{}
	_ = x.edit(ctx, r.PublicChannelID, r.PublicMessageID, nil, nil, empty)
	threads, _ := x.st.adminThreads(ctx, r.ID)
	for _, t := range threads {
		_ = x.edit(ctx, t.ThreadID, t.MessageID, nil, nil, empty)
	}
}

func (x *runner) send(ctx context.Context, channelID string, m *discordgo.MessageSend) (*discordgo.Message, error) {
	if m.AllowedMentions == nil {
		m.AllowedMentions = none
	}
	return x.rt.S.ChannelMessageSendComplex(channelID, m, discordgo.WithContext(ctx))
}

// announce 往结果公示频道发一段文字（流选、自动当选用）。
func (x *runner) announce(ctx context.Context, r *Round, text string) {
	s, _ := x.st.settings(ctx, r.GuildID)
	if s.ResultChannelID == "" {
		return
	}
	if _, err := x.send(ctx, s.ResultChannelID, &discordgo.MessageSend{Content: cut(text, 2000)}); err != nil {
		x.rt.Log.Warn("募选公告发送失败", "round", r.ID, "err", core.ExplainError(err))
	}
}

func (x *runner) dm(userID, text string) bool {
	ch, err := x.rt.S.UserChannelCreate(userID)
	if err != nil {
		return false
	}
	_, err = x.rt.S.ChannelMessageSendComplex(ch.ID, &discordgo.MessageSend{Content: text, AllowedMentions: none})
	return err == nil
}

// botPerms bot 在频道里的权限；查不到返回 -1（交给真正的发送去报错）。
func (x *runner) botPerms(channelID string) int64 {
	if x.rt.S.State == nil || x.rt.S.State.User == nil {
		return -1
	}
	p, err := x.rt.S.State.UserChannelPermissions(x.rt.S.State.User.ID, channelID)
	if err != nil {
		return -1
	}
	return p
}

type permNeed struct {
	bit  int64
	name string
}

var (
	permSend   = []permNeed{{discordgo.PermissionViewChannel, "查看频道"}, {discordgo.PermissionSendMessages, "发送消息"}, {discordgo.PermissionEmbedLinks, "嵌入链接"}}
	permThread = []permNeed{{discordgo.PermissionCreatePublicThreads, "创建公开子区"}, {discordgo.PermissionSendMessagesInThreads, "在子区发言"}}
)

func missing(p int64, needs []permNeed) []string {
	if p < 0 || p&discordgo.PermissionAdministrator != 0 {
		return nil
	}
	var out []string
	for _, n := range needs {
		if p&n.bit == 0 {
			out = append(out, n.name)
		}
	}
	return out
}

// ---- 开启公示 ----

// openPublicity 结束自荐、锁定名单、进入公示期。没有有效候选人就直接流选。
func (x *runner) openPublicity(ctx context.Context, id int64) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	if r.Status != StNominating {
		return bad("当前状态为「%s」，无法进入公示期。", label(r.Status))
	}
	active, _ := x.st.countNominations(ctx, r.ID, true)
	if active == 0 {
		all, _ := x.st.countNominations(ctx, r.ID, false)
		why := "无人报名"
		if all > 0 {
			why = "报名者均被打回"
		}
		if moved, err := x.st.transition(ctx, r.ID, StClosed, StNominating); err != nil || !moved {
			return bad("状态已经变了，请重新查看。")
		}
		_ = x.st.setWinners(ctx, r.ID, nil)
		x.editEntry(ctx, r, "🔒 已结束（"+why+"）")
		x.editNotify(ctx, r.EntryChannelID, r.NominateNotifyID, fmt.Sprintf("📢 **%s** 自荐已结束（%s）。", r.Title, why))
		x.announce(ctx, r, fmt.Sprintf("📢 募选 **#%d｜%s** 流选：自荐阶段%s。", r.ID, r.Title, why))
		return ok("%s，已流选关闭。", why)
	}
	if moved, err := x.st.transition(ctx, r.ID, StPublicity, StNominating); err != nil || !moved {
		return bad("状态已经变了，请重新查看。")
	}
	x.editEntry(ctx, r, "🔒 自荐已结束，公示中")
	x.editNotify(ctx, r.EntryChannelID, r.NominateNotifyID, fmt.Sprintf("📢 **%s** 自荐已结束，进入公示期，投票 %s 开始。", r.Title, ts(r.PublicityDeadline, "R")))
	x.postPublicity(ctx, r)
	return ok("已进入公示期（候选 %d 人），投票将于公示截止后开启。", active)
}

// postPublicity 把公示名单发到结果公示频道，记下消息（没配频道就跳过）。
func (x *runner) postPublicity(ctx context.Context, r *Round) {
	s, _ := x.st.settings(ctx, r.GuildID)
	if s.ResultChannelID == "" {
		x.rt.Log.Warn("募选进入公示期，但没配结果公示频道，名单没发", "round", r.ID)
		return
	}
	cands, _ := x.st.nominations(ctx, r.ID, false)
	names := x.names(ctx, r.GuildID, nomIDs(cands), 60)
	msg, err := x.send(ctx, s.ResultChannelID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{publicityEmbed(r, cands, names)}})
	if err != nil {
		x.rt.Log.Warn("发募选公示名单失败", "round", r.ID, "err", core.ExplainError(err))
		return
	}
	_ = x.st.setField(ctx, r.ID, "publicity_channel_id", msg.ChannelID)
	_ = x.st.setField(ctx, r.ID, "publicity_message_id", msg.ID)
}

// refreshPublicity 打回、恢复后刷新公示名单。
func (x *runner) refreshPublicity(ctx context.Context, id int64) {
	r, err := x.st.round(ctx, id)
	if err != nil || r.PublicityChannelID == "" || r.PublicityMessageID == "" {
		return
	}
	cands, _ := x.st.nominations(ctx, r.ID, false)
	names := x.names(ctx, r.GuildID, nomIDs(cands), 60)
	_ = x.edit(ctx, r.PublicityChannelID, r.PublicityMessageID, nil, []*discordgo.MessageEmbed{publicityEmbed(r, cands, names)}, nil)
}

func nomIDs(ns []Nomination) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = n.UserID
	}
	return out
}

// ---- 投票面板：发送 / 补发 ----

type panelReport struct {
	notes      []string
	publicOK   bool
	adminOK    int
	adminTotal int
}

func (p panelReport) summary(r *Round) string {
	var parts []string
	if r.EnablePublic {
		parts = append(parts, "大众面板"+onOff(p.publicOK, "已就绪", "未发出"))
	}
	if r.EnableAdmin {
		parts = append(parts, fmt.Sprintf("管理面板 %d/%d 个频道就绪", p.adminOK, p.adminTotal))
	}
	return strings.Join(parts, "，")
}

func (x *runner) messageExists(ctx context.Context, channelID, messageID string) bool {
	if channelID == "" || messageID == "" {
		return false
	}
	_, err := x.rt.S.ChannelMessage(channelID, messageID, discordgo.WithContext(ctx))
	return err == nil
}

// sendVotePanels 发投票面板（大众频道 + 每个管理频道）。幂等：已有的面板只刷新不重发，开投票失败后可以反复重跑来补发。
// 单个频道失败不影响别的频道；管理频道建不了子区就退回直接发在频道里。
func (x *runner) sendVotePanels(ctx context.Context, r *Round, cands []Nomination, names map[string]string) panelReport {
	s, _ := x.st.settings(ctx, r.GuildID)
	var rep panelReport
	if r.EnablePublic {
		switch ch := s.PublicVoteChannelID; {
		case ch == "":
			rep.notes = append(rep.notes, "未配置大众投票频道，跳过大众投票面板。")
		case x.messageExists(ctx, r.PublicChannelID, r.PublicMessageID):
			e, comps := votePanel(r, KindPublic, cands, names)
			_ = x.edit(ctx, r.PublicChannelID, r.PublicMessageID, nil, []*discordgo.MessageEmbed{e}, comps)
			rep.publicOK = true
		default:
			if lack := missing(x.botPerms(ch), permSend); len(lack) > 0 {
				rep.notes = append(rep.notes, fmt.Sprintf("大众投票面板发送失败（<#%s>：机器人缺少权限：%s）。", ch, strings.Join(lack, "、")))
				break
			}
			e, comps := votePanel(r, KindPublic, cands, names)
			msg, err := x.send(ctx, ch, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}, Components: comps})
			if err != nil {
				rep.notes = append(rep.notes, fmt.Sprintf("大众投票面板发送失败（<#%s>：%s）。", ch, core.ExplainError(err)))
				x.rt.Log.Warn("募选大众投票面板发送失败", "round", r.ID, "channel", ch, "err", err)
				break
			}
			_ = x.st.setField(ctx, r.ID, "public_channel_id", msg.ChannelID)
			_ = x.st.setField(ctx, r.ID, "public_message_id", msg.ID)
			rep.publicOK = true
			if len(s.VoteNotifyRoleIDs) > 0 {
				link := fmt.Sprintf("https://discord.com/channels/%s/%s/%s", r.GuildID, msg.ChannelID, msg.ID)
				var mentions []string
				for _, id := range s.VoteNotifyRoleIDs {
					mentions = append(mentions, "<@&"+id+">")
				}
				n, err := x.send(ctx, ch, &discordgo.MessageSend{
					Content:         fmt.Sprintf("%s\n🗳️ **%s** 大众投票开始！\n👉 前往投票：%s\n投票截止 %s", strings.Join(mentions, " "), r.Title, link, ts(r.VoteDeadline, "R")),
					AllowedMentions: &discordgo.MessageAllowedMentions{Roles: s.VoteNotifyRoleIDs},
				})
				if err == nil {
					_ = x.st.setField(ctx, r.ID, "vote_notify_message_id", n.ID)
				}
			}
		}
	}

	var adminChannels []string
	if r.EnableAdmin {
		adminChannels = s.AdminVoteChannelIDs
		if len(adminChannels) == 0 {
			rep.notes = append(rep.notes, "未配置管理内投频道，跳过管理投票。")
		}
	}
	rep.adminTotal = len(adminChannels)
	recorded := map[string]AdminThread{}
	if list, err := x.st.adminThreads(ctx, r.ID); err == nil {
		for _, t := range list {
			recorded[t.ChannelID] = t
		}
	}
	for _, chID := range adminChannels {
		e, comps := votePanel(r, KindAdmin, cands, names)
		if t, ok := recorded[chID]; ok && x.messageExists(ctx, t.ThreadID, t.MessageID) {
			_ = x.edit(ctx, t.ThreadID, t.MessageID, nil, []*discordgo.MessageEmbed{e}, comps)
			rep.adminOK++
			continue
		}
		ch, err := x.rt.Channel(ctx, chID)
		if err != nil {
			rep.notes = append(rep.notes, fmt.Sprintf("<#%s> 管理投票面板发送失败（%s）。", chID, core.ExplainError(err)))
			continue
		}
		target := chID
		perms := x.botPerms(chID)
		if ch.Type == discordgo.ChannelTypeGuildText || ch.Type == discordgo.ChannelTypeGuildNews {
			if lack := missing(perms, permThread); len(lack) > 0 {
				rep.notes = append(rep.notes, fmt.Sprintf("<#%s> 缺少%s权限，管理投票面板已改为直接发在频道里。", chID, strings.Join(lack, "、")))
			} else {
				typ := discordgo.ChannelTypeGuildPublicThread
				if ch.Type == discordgo.ChannelTypeGuildNews {
					typ = discordgo.ChannelTypeGuildNewsThread
				}
				th, err := x.rt.S.ThreadStartComplex(chID, &discordgo.ThreadStart{Name: fmt.Sprintf("募选#%d-管理投票", r.ID), AutoArchiveDuration: 10080, Type: typ},
					discordgo.WithContext(ctx))
				if err != nil {
					rep.notes = append(rep.notes, fmt.Sprintf("<#%s> 建子区失败（%s），管理投票面板已改为直接发在频道里。", chID, core.ExplainError(err)))
				} else {
					target = th.ID
				}
			}
		}
		if target == chID {
			if lack := missing(perms, permSend); len(lack) > 0 {
				rep.notes = append(rep.notes, fmt.Sprintf("<#%s> 管理投票面板发送失败（机器人缺少权限：%s）。", chID, strings.Join(lack, "、")))
				continue
			}
		}
		msg, err := x.send(ctx, target, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}, Components: comps})
		if err != nil {
			rep.notes = append(rep.notes, fmt.Sprintf("<#%s> 管理投票面板发送失败（%s）。", chID, core.ExplainError(err)))
			x.rt.Log.Warn("募选管理投票面板发送失败", "round", r.ID, "channel", chID, "err", err)
			continue
		}
		_ = x.st.saveAdminThread(ctx, r.ID, AdminThread{ChannelID: chID, ThreadID: target, MessageID: msg.ID})
		rep.adminOK++
	}
	return rep
}

// resendVotePanels 补发、刷新投票中场次的面板（开投票时面板没发出去、但状态已经是投票中时修复用），可以重复执行。
func (x *runner) resendVotePanels(ctx context.Context, id int64) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	if r.Status != StVoting {
		return bad("当前状态为「%s」，只有投票中的场次才需要补发投票面板。", label(r.Status))
	}
	cands, _ := x.st.nominations(ctx, r.ID, true)
	if len(cands) == 0 {
		return bad("本场没有有效候选人（可能已全部被打回），无法发出投票面板。")
	}
	names := x.names(ctx, r.GuildID, nomIDs(cands), maxOptions)
	rep := x.sendVotePanels(ctx, r, cands, names)
	x.editEntry(ctx, r, "🔒 自荐已结束，投票已开启")
	msg := fmt.Sprintf("投票面板已检查补发（候选 %d 人）：%s。", len(cands), rep.summary(r))
	if len(rep.notes) > 0 {
		msg += " 注意：" + strings.Join(rep.notes, " ")
	}
	if time.Now().After(r.VoteDeadline) {
		msg += " ⚠️ 本场投票截止时间已过，面板发出也无法投票，请先用 `/募选管理 顺延投票截止` 延长。"
	}
	good := (!r.EnablePublic || rep.publicOK) && (!r.EnableAdmin || rep.adminOK > 0)
	return RunResult{OK: good, Msg: msg}
}

// ---- 开启投票 ----

// openVoting 结束公示、锁定候选、发投票面板。force（测试用）可以从自荐期直接强开，并跳过「无候选流选」「人数不多于空位自动当选」。
func (x *runner) openVoting(ctx context.Context, id int64, force bool) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	// 已经是投票中：多半是上次开投票时面板没发成功，直接走补发
	if r.Status == StVoting {
		return x.resendVotePanels(ctx, id)
	}
	allowed := []string{StPublicity}
	if force {
		allowed = append(allowed, StNominating)
	}
	if !slices.Contains(allowed, r.Status) {
		return bad("当前状态为「%s」，无法开启投票。", label(r.Status))
	}
	cands, _ := x.st.nominations(ctx, r.ID, true)
	if len(cands) == 0 {
		if force {
			return bad("没有候选人，无法开启投票（先注入自荐）。")
		}
		if moved, _ := x.st.transition(ctx, r.ID, StClosed, r.Status); !moved {
			return bad("状态已经变了，请重新查看。")
		}
		_ = x.st.setWinners(ctx, r.ID, nil)
		x.editEntry(ctx, r, "🔒 已结束（无有效候选）")
		x.editNotify(ctx, r.EntryChannelID, r.NominateNotifyID, fmt.Sprintf("📢 **%s** 已结束（无有效候选人）。", r.Title))
		x.announce(ctx, r, fmt.Sprintf("📢 募选 **#%d｜%s** 流选：无有效候选人（可能均已被打回）。", r.ID, r.Title))
		return ok("无有效候选人，已流选关闭。")
	}
	x.editNotify(ctx, r.EntryChannelID, r.NominateNotifyID, fmt.Sprintf("📢 **%s** 公示已结束，进入投票阶段。", r.Title))
	names := x.names(ctx, r.GuildID, nomIDs(cands), maxOptions)

	// 候选人不多于空位：不用投票，全部自动当选（没有争议，不受二次确认约束）
	if !force && len(cands) <= r.VacancyCount {
		if moved, _ := x.st.transition(ctx, r.ID, StClosed, r.Status); !moved {
			return bad("状态已经变了，请重新查看。")
		}
		winners := nomIDs(cands)
		_ = x.st.setWinners(ctx, r.ID, winners)
		x.editEntry(ctx, r, "🔒 自荐已结束")
		lines := make([]string, len(winners))
		for i, w := range winners {
			lines[i] = "🏆 " + nameTag(names, w)
		}
		x.announce(ctx, r, fmt.Sprintf("📢 募选 **#%d｜%s** 结果：自荐人数（%d）不多于空位（%d），以下候选人自动当选：\n%s",
			r.ID, r.Title, len(winners), r.VacancyCount, strings.Join(lines, "\n")))
		return ok("候选人不多于空位，自动当选 %d 人。", len(winners))
	}

	prev := r.Status
	if moved, _ := x.st.transition(ctx, r.ID, StVoting, prev); !moved {
		return bad("状态已经变了，请重新查看。")
	}
	r.Status = StVoting
	rep := x.sendVotePanels(ctx, r, cands, names)
	x.editEntry(ctx, r, "🔒 自荐已结束，投票已开启")
	anyPanel := (r.EnablePublic && rep.publicOK) || (r.EnableAdmin && rep.adminOK > 0)
	if !anyPanel {
		// 一个面板都没发出去：退回开投票前的状态，避免「已经投票中但没人能投」的死局
		_, _ = x.st.transition(ctx, r.ID, prev, StVoting)
		r.Status = prev
		if prev == StNominating {
			x.editEntry(ctx, r, "")
			x.editNotify(ctx, r.EntryChannelID, r.NominateNotifyID, fmt.Sprintf("📢 **%s** 自荐进行中，截止 %s。", r.Title, ts(r.NominateDeadline, "R")))
		} else {
			x.editEntry(ctx, r, "🔒 自荐已结束，公示中")
			x.editNotify(ctx, r.EntryChannelID, r.NominateNotifyID, fmt.Sprintf("📢 **%s** 自荐已结束，投票即将开始。", r.Title))
		}
		why := strings.Join(rep.notes, " ")
		if why == "" {
			why = "未知"
		}
		x.rt.Log.Warn("募选开投票失败：没有任何面板发送成功，已回退", "round", r.ID, "notes", why)
		return bad("开启投票失败：一个投票面板都没能发出，已回退到公示期，修好后可重新执行。原因：%s", why)
	}
	msg := fmt.Sprintf("已开启投票（候选 %d 人）：%s。", len(cands), rep.summary(r))
	if len(rep.notes) > 0 {
		msg += " 注意：" + strings.Join(rep.notes, " ")
	}
	return ok("%s", msg)
}

// ---- 结算 / 公示 ----

func (x *runner) results(ctx context.Context, r *Round) ([]Result, error) {
	cands, err := x.st.nominations(ctx, r.ID, true)
	if err != nil {
		return nil, err
	}
	pub, err := x.st.tally(ctx, r.ID, KindPublic)
	if err != nil {
		return nil, err
	}
	adm, err := x.st.tally(ctx, r.ID, KindAdmin)
	if err != nil {
		return nil, err
	}
	return ComputeResults(r, nomIDs(cands), pub, adm), nil
}

// settle 统计并出结果。要二次确认、或者出现平票时进入待确认；否则直接公示。
func (x *runner) settle(ctx context.Context, id int64) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	if r.Status != StVoting {
		return bad("当前状态为「%s」，无法结算。", label(r.Status))
	}
	x.editNotify(ctx, r.PublicChannelID, r.VoteNotifyID, fmt.Sprintf("🗳️ **%s** 投票已结束，正在统计并公示结果。", r.Title))
	res, err := x.results(ctx, r)
	if err != nil {
		return bad("计票失败：%v", err)
	}
	tied, seats := TieInfo(r.VacancyCount, res)
	if r.RequireConfirm || len(tied) > 0 {
		if moved, _ := x.st.transition(ctx, r.ID, StPending, StVoting); !moved {
			return bad("状态已经变了，请重新查看。")
		}
		_ = x.st.setWinners(ctx, r.ID, Winners(res))
		x.postConfirmPrompt(ctx, r, res)
		switch {
		case len(tied) == 0:
			return ok("已生成结果，等待管理员确认后公示。")
		case noVotesAtAll(res):
			return ok("本场无人投票，%d 名候选人无法排名，已转人工裁定（/募选管理 裁定平票，或直接作废）。", len(tied))
		default:
			return ok("出现平票：%d 人得分完全相同、争夺剩余 %d 个名额，已转人工裁定（/募选管理 裁定平票）。", len(tied), seats)
		}
	}
	if moved, _ := x.st.transition(ctx, r.ID, StClosed, StVoting); !moved {
		return bad("状态已经变了，请重新查看。")
	}
	_ = x.st.setWinners(ctx, r.ID, Winners(res))
	x.disableVotePanels(ctx, r)
	x.publishResults(ctx, r, res)
	return ok("已结算并公示（当选 %d 人）。", len(Winners(res)))
}

// republish 测试用：不改状态，按现有票重新公示一次（新发一条结果 + 新的明细子区）。
func (x *runner) republish(ctx context.Context, id int64) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	res, err := x.results(ctx, r)
	if err != nil {
		return bad("计票失败：%v", err)
	}
	if len(res) == 0 {
		return bad("本场没有候选人/投票可公示。")
	}
	x.publishResults(ctx, r, res)
	return ok("已重新公示（候选 %d 人，状态未变）。", len(res))
}

// publishPending 公示一个待确认的结果。平票没裁定不能公示（否则等于让名单顺序决定谁当选）。
func (x *runner) publishPending(ctx context.Context, id int64) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	if r.Status != StPending {
		return bad("当前状态为「%s」，无待确认结果。", label(r.Status))
	}
	res, err := x.results(ctx, r)
	if err != nil {
		return bad("计票失败：%v", err)
	}
	if tied, seats := TieInfo(r.VacancyCount, res); len(tied) > 0 {
		return bad("本场存在平票（%d 人争 %d 个名额），请先用 `/募选管理 裁定平票` 指定当选者（裁定后会自动公示）。", len(tied), seats)
	}
	if moved, _ := x.st.transition(ctx, r.ID, StClosed, StPending); !moved {
		return bad("状态已经变了，请重新查看。")
	}
	_ = x.st.setWinners(ctx, r.ID, Winners(res))
	x.publishResults(ctx, r, res)
	x.disableVotePanels(ctx, r)
	return ok("已公示。")
}

// resolveTie 人工裁定平票，然后直接定稿公示。
func (x *runner) resolveTie(ctx context.Context, id int64, picks []string) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	if r.Status != StPending {
		return bad("当前状态为「%s」，没有待裁定的结果。", label(r.Status))
	}
	res, err := x.results(ctx, r)
	if err != nil {
		return bad("计票失败：%v", err)
	}
	_, seats := TieInfo(r.VacancyCount, res)
	final, why := ApplyTieRuling(r.VacancyCount, res, picks)
	if why != "" {
		return bad("%s", why)
	}
	if moved, _ := x.st.transition(ctx, r.ID, StClosed, StPending); !moved {
		return bad("状态已经变了，请重新查看。")
	}
	winners := Winners(final)
	_ = x.st.setWinners(ctx, r.ID, winners)
	x.publishResults(ctx, r, final)
	x.disableVotePanels(ctx, r)
	chosen := 0
	for _, p := range dedupe(picks) {
		for _, f := range final {
			if f.UserID == p && f.Elected {
				chosen++
			}
		}
	}
	msg := fmt.Sprintf("已按裁定公示（当选 %d 人", len(winners))
	if vacant := seats - chosen; vacant > 0 {
		msg += fmt.Sprintf("，%d 个名额空缺", vacant)
	}
	return ok("%s）。", msg)
}

// rejectPending 作废一个待确认的结果（不公示）。
func (x *runner) rejectPending(ctx context.Context, id int64) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	if r.Status != StPending {
		return bad("当前状态为「%s」，无待确认结果。", label(r.Status))
	}
	if moved, _ := x.st.transition(ctx, r.ID, StCancelled, StPending); !moved {
		return bad("状态已经变了，请重新查看。")
	}
	_ = x.st.setWinners(ctx, r.ID, nil)
	x.disableVotePanels(ctx, r)
	return ok("已作废，未公示。")
}

// cancel 取消一场进行中的募选：入口面板改成「已取消」并撤掉按钮，投票面板撤掉按钮。
func (x *runner) cancel(ctx context.Context, id int64) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("未找到募选 #%d。", id)
	}
	if r.Status == StClosed || r.Status == StCancelled {
		return bad("募选 #%d 已是「%s」，无需取消。", id, label(r.Status))
	}
	if moved, _ := x.st.transition(ctx, r.ID, StCancelled, StNominating, StPublicity, StVoting, StPending); !moved {
		return bad("状态已经变了，请重新查看。")
	}
	_ = x.edit(ctx, r.EntryChannelID, r.EntryMessageID, nil, []*discordgo.MessageEmbed{cancelledEntry(r)}, []discordgo.MessageComponent{})
	x.disableVotePanels(ctx, r)
	return ok("已取消募选 #%d。", id)
}

// publishResults 把结果发到结果公示频道，再从结果消息开子区公布实名得票明细。
func (x *runner) publishResults(ctx context.Context, r *Round, res []Result) {
	s, _ := x.st.settings(ctx, r.GuildID)
	if s.ResultChannelID == "" {
		x.rt.Log.Warn("募选结算完成，但没配结果公示频道，结果没发出", "round", r.ID)
		x.rt.Audit(r.GuildID, fmt.Sprintf("⚠️ 募选 #%d 结算完成，但没配结果公示频道，结果没发出（/募选管理 配置 → 频道）。", r.ID))
		return
	}
	names := x.names(ctx, r.GuildID, ids(res), 60)
	msg, err := x.send(ctx, s.ResultChannelID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{resultEmbed(r, res, names, false)}})
	if err != nil {
		x.rt.Log.Warn("发募选结果失败", "round", r.ID, "err", core.ExplainError(err))
		x.rt.Audit(r.GuildID, fmt.Sprintf("⚠️ 募选 #%d 结果发送失败：%s", r.ID, core.ExplainError(err)))
		return
	}
	_ = x.st.setField(ctx, r.ID, "result_channel_id", msg.ChannelID)
	_ = x.st.setField(ctx, r.ID, "result_message_id", msg.ID)
	x.publishVoteDetails(ctx, r, res, msg)
}

// publishVoteDetails 结果消息下开子区：每位候选人一条 embed，列出大众、管理投票者；超出展示上限的附完整名单 md 文件。@ 只显示、不提醒。
func (x *runner) publishVoteDetails(ctx context.Context, r *Round, res []Result, resultMsg *discordgo.Message) {
	th, err := x.rt.S.MessageThreadStartComplex(resultMsg.ChannelID, resultMsg.ID, &discordgo.ThreadStart{
		Name: fmt.Sprintf("募选#%d 得票明细", r.ID), AutoArchiveDuration: 10080,
	}, discordgo.WithContext(ctx))
	if err != nil {
		x.rt.Log.Warn("募选得票明细建子区失败", "round", r.ID, "err", core.ExplainError(err))
		return
	}
	pubV, _ := x.st.votersByCandidate(ctx, r.ID, KindPublic)
	admV, _ := x.st.votersByCandidate(ctx, r.ID, KindAdmin)
	all := ids(res)
	for _, m := range []map[string][]string{pubV, admV} {
		for _, vs := range m {
			all = append(all, vs...)
		}
	}
	names := x.names(ctx, r.GuildID, all, 300)
	_, _ = x.send(ctx, th.ID, &discordgo.MessageSend{Content: fmt.Sprintf("📊 **募选 #%d｜%s 得票明细**（实名公开）", r.ID, r.Title)})
	for _, c := range res {
		pv, av := pubV[c.UserID], admV[c.UserID]
		e, incomplete := detailEmbed(r, c, names, pv, av)
		m := &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}}
		if incomplete {
			m.Files = []*discordgo.File{{
				Name: fmt.Sprintf("vote_%d_rank%d.md", r.ID, c.Rank), ContentType: "text/markdown",
				Reader: bytes.NewReader([]byte(candidateMarkdown(r, c, names, pv, av))),
			}}
		}
		if _, err := x.send(ctx, th.ID, m); err != nil {
			x.rt.Log.Warn("发募选得票明细失败", "round", r.ID, "err", core.ExplainError(err))
		}
	}
}

// postConfirmPrompt 待确认时把结果预览和确认/作废按钮发到第一个管理内投频道，没有就私信发起人。
func (x *runner) postConfirmPrompt(ctx context.Context, r *Round, res []Result) {
	names := x.names(ctx, r.GuildID, ids(res), 60)
	e := resultEmbed(r, res, names, true)
	tied, _ := TieInfo(r.VacancyCount, res)
	note := "请管理员确认是否公示。"
	var btns []discordgo.MessageComponent
	if len(tied) > 0 {
		// 平票时不给「确认公示」：必须先点名裁定，否则公示出去等于随机决定
		note = fmt.Sprintf("本场平票，请用 `/募选管理 裁定平票 场次id:%d 当选名单:@候选人` 指定当选者（裁定后自动公示）；也可直接作废。", r.ID)
	} else {
		btns = append(btns, discordgo.Button{CustomID: confirmID(r.ID), Label: "✅ 确认公示", Style: discordgo.SuccessButton})
	}
	btns = append(btns, discordgo.Button{CustomID: rejectID(r.ID), Label: "❌ 作废", Style: discordgo.DangerButton})
	e.Description = cut(e.Description+"\n\n_"+note+"_", 4096)
	m := &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}, Components: []discordgo.MessageComponent{row(btns...)}}
	s, _ := x.st.settings(ctx, r.GuildID)
	if len(s.AdminVoteChannelIDs) > 0 {
		if _, err := x.send(ctx, s.AdminVoteChannelIDs[0], m); err == nil {
			return
		}
	}
	if ch, err := x.rt.S.UserChannelCreate(r.CreatedBy); err == nil {
		m.Content = fmt.Sprintf("募选 #%d 结果待你确认公示：", r.ID)
		if _, err := x.rt.S.ChannelMessageSendComplex(ch.ID, m); err == nil {
			return
		}
	}
	x.rt.Log.Warn("募选待确认，但确认入口送不到；可用 /募选管理 公示 手动公示", "round", r.ID)
	x.rt.Audit(r.GuildID, fmt.Sprintf("⚠️ 募选 #%d 待确认公示，但确认入口送不到（管理内投频道和发起人私信都失败）。可用 `/募选管理 公示` 手动公示。", r.ID))
}

// ---- 打回 / 恢复（投票开始前） ----

var rejectable = []string{StNominating, StPublicity}

func (x *runner) disqualify(ctx context.Context, id int64, userID, by, reason string) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	if !slices.Contains(rejectable, r.Status) {
		return bad("投票开始后无法打回候选人（当前状态「%s」）。", label(r.Status))
	}
	n, _ := x.st.nomination(ctx, r.ID, userID)
	if n == nil {
		return bad("该用户不是本场候选人。")
	}
	if n.Rejected {
		return bad("该候选人已被打回，无需重复操作。")
	}
	if changed, err := x.st.reject(ctx, r.ID, userID, by, reason); err != nil || !changed {
		return bad("该候选人已被打回，无需重复操作。")
	}
	x.refreshPublicity(ctx, r.ID)
	text := fmt.Sprintf("📢 关于募选 **#%d｜%s**：\n很遗憾，管理组审核后决定**暂不通过你本场的参选**。", r.ID, r.Title)
	if reason != "" {
		text += "\n理由：" + reason
	}
	text += "\n如有疑问可联系管理组；管理员也可在投票开始前恢复你的参选资格。"
	dmOK := x.dm(userID, text)
	left, _ := x.st.countNominations(ctx, r.ID, true)
	return ok("已打回该候选人，本场剩余有效候选 %d 人。%s", left, dmNote(dmOK))
}

func (x *runner) restore(ctx context.Context, id int64, userID string) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("募选不存在。")
	}
	if !slices.Contains(rejectable, r.Status) {
		return bad("投票开始后无法恢复候选人（当前状态「%s」）。", label(r.Status))
	}
	n, _ := x.st.nomination(ctx, r.ID, userID)
	if n == nil {
		return bad("该用户不是本场候选人。")
	}
	if !n.Rejected {
		return bad("该候选人未被打回，无需恢复。")
	}
	if changed, err := x.st.restore(ctx, r.ID, userID); err != nil || !changed {
		return bad("该候选人未被打回，无需恢复。")
	}
	x.refreshPublicity(ctx, r.ID)
	dmOK := x.dm(userID, fmt.Sprintf("📢 关于募选 **#%d｜%s**：\n好消息，管理组已**恢复你本场的参选资格**，你将进入接下来的投票环节。", r.ID, r.Title))
	left, _ := x.st.countNominations(ctx, r.ID, true)
	return ok("已恢复该候选人，本场有效候选 %d 人。%s", left, dmNote(dmOK))
}

func dmNote(ok bool) string {
	if ok {
		return "已私信通知本人。"
	}
	return "（私信未送达，可能对方关闭了私信。）"
}

// ---- 顺延投票截止 ----

func (x *runner) extend(ctx context.Context, id int64, d time.Duration) RunResult {
	r, err := x.st.round(ctx, id)
	if err != nil {
		return bad("未找到募选 #%d。", id)
	}
	if r.Status != StVoting && r.Status != StPublicity {
		return bad("募选 #%d 当前是「%s」，只有公示中/投票中的场次能顺延投票截止。", id, label(r.Status))
	}
	// 已经过期的从现在起算，免得顺延后还是过去的时间
	base := r.VoteDeadline
	if now := time.Now(); now.After(base) {
		base = now
	}
	nd := base.Add(d).Truncate(time.Second)
	if err := x.st.setVoteDeadline(ctx, r.ID, nd); err != nil {
		return bad("保存失败：%v", err)
	}
	msg := fmt.Sprintf("募选 #%d 投票截止已顺延至 %s（%s）。", id, ts(nd, "f"), ts(nd, "R"))
	if r.Status == StVoting {
		res := x.resendVotePanels(ctx, id)
		icon := "🔄"
		if !res.OK {
			icon = "⚠️"
		}
		msg += "\n" + icon + " " + res.Msg
	}
	return ok("%s", msg)
}

// ---- 候选池 ----

// syncViaAPI 用 API 同步候选池。configOverride 非 nil 时覆盖默认 config_id。名单为空时不覆盖（多半是参数填错）。
func (x *runner) syncViaAPI(ctx context.Context, guildID string, configOverride *string) (RunResult, *SyncResult) {
	s, _ := x.st.settings(ctx, guildID)
	cfg, why := resolveAPI(s, guildID, configOverride)
	if why != "" {
		return bad("%s", why), nil
	}
	entries, err := fetchApproved(ctx, x.http, cfg)
	if err != nil {
		return bad("API 拉取失败：%v", err), nil
	}
	if len(entries) == 0 {
		return bad("API 返回名单为空，未改动候选池（请核对 config_id / 岗位名 / guild id）。"), nil
	}
	res, err := x.st.syncPool(ctx, guildID, entries)
	if err != nil {
		return bad("保存候选池失败：%v", err), nil
	}
	return ok("在池 %d 人（新进 %d，离池 %d，保留 %d）", res.Total, res.Added, res.Removed, res.Kept), &res
}
