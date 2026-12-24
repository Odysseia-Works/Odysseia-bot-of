package punish

// 改处罚时长（填错时间以后改）：
//   - 入口：处罚留痕区里禁言、警告记录下面的「改时长」按钮（在「改理由」旁边），/查记录 看一条记录时也有，
//     还有 /管理 改时长 编号、/中层 改时长 编号。都弹同一个小表单（新时长、为什么改），原时长预填。
//   - 只有禁言、警告有时长；封禁是永久的、踢出没有时长，不显示这个按钮。
//     已撤销、已解除（提前解除 / 警告已到期摘掉）、已经到期的不能改：要再罚请重新处罚。
//   - 谁能改：和改理由同一套规则（editProblem）。另外：
//     · 缩短随时可以；
//     · 加长不能超过自己现在发这种处罚的上限（能力表的上限、中层上限），自己发不了这种处罚的只能缩短；
//     · 禁言不管谁都不超过 365 天（和处罚面板一样，更长的请用封禁）；超过 Discord 28 天的由 bot 到期前自动续超时。
//   - 新时长从原来处罚的时间算起（填错 7 天、本来想填 1 天，就改成 1 天，到期时间＝处罚时间＋1 天）。
//     算出来已经过了的：当成「马上到期」——禁言马上解除、警告马上摘身份组，记录照旧有效（不是撤销），
//     查记录里显示「已到期」。
//   - 禁言：在各服务器（照禁言同步设置）重新设 DC 禁言的结束时间（最多 now+28 天，更长的到期前由 renew.go 续）。这是明确的人工修改，可以缩短
//     （「再禁言不会顶掉更长的禁言」管的是再禁言，不管这里）；但这个人还有别的没到期的禁言记录、
//     或者 DC 上的禁言本来就比这条长（别处来的）时，不会缩到比那个短。
//   - 警告：改到期时间，到期由 expireWarnings 照新时间摘身份组。
//   - 改了直接生效，不用再批准：公示和留痕区的那几条消息原地把「时长」（附加警告是「警告时长」）换成新时长，
//     私信本人新的结束时间，修改记录（原时长、新时长、为什么改、谁改的）发到 日志频道。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// durationKind 这种处罚有没有时长（禁言、警告）。
func durationKind(kind string) bool { return kind == "timeout" || kind == "warn" }

// recordDuration 一条处罚原来的时长（到期时间−处罚时间，取整到分钟）。
func recordDuration(p *store.Punishment) time.Duration {
	return p.ExpiresAt.Sub(p.CreatedAt).Round(time.Minute)
}

// durationEditable 这条记录现在还能不能改时长：禁言、警告，有到期时间，没撤销、没解除、没到期，不是导入的历史记录。
func durationEditable(p *store.Punishment, now time.Time) bool {
	return durationProblem(p, now) == ""
}

// durationProblem 这条记录本身能不能改时长（不看是谁改），不能返回原因。
func durationProblem(p *store.Punishment, now time.Time) string {
	switch {
	case p == nil:
		return "找不到这条处罚。"
	case !durationKind(p.Kind) || p.ExpiresAt.IsZero():
		return "这条处罚没有时长，只有禁言和警告能改时长。"
	case store.IsHistorySource(p.Source):
		return "从别的 bot 导入的历史记录不能改时长。"
	case !p.RevokedAt.IsZero():
		return "这条处罚已经撤销了，不能改时长。"
	case !p.LiftedAt.IsZero():
		return "这条处罚已经解除了（或警告已到期摘掉），不能改时长；要再罚请重新处罚。"
	case !p.ExpiresAt.After(now):
		return "这条处罚已经到期了，不能改时长；要再罚请重新处罚。"
	}
	return ""
}

// durationCap 发起人加长时长的上限（0＝不限）。canIssue 是发起人现在能不能发这种处罚，
// lim 是他发这种处罚的上限（能力表 / 中层，0＝不限）。发不了这种处罚的只能缩短（上限＝原时长）。
// 禁言不管谁都不超过 365 天。
func durationCap(kind string, super, canIssue bool, lim, orig time.Duration) time.Duration {
	c := time.Duration(0)
	switch {
	case super:
	case canIssue:
		c = lim
	default:
		c = orig
	}
	if kind == "timeout" && (c == 0 || c > maxMute) {
		c = maxMute
	}
	return c
}

// checkNewDuration 新时长合不合规矩，不合返回原因。缩短随时可以；加长看 ceil（durationCap 算的上限）。
func checkNewDuration(kind string, d, orig, ceil time.Duration, canIssue bool) string {
	switch {
	case d <= 0:
		return "新时长要大于 0。想取消处罚请用「撤销」，想马上放出来请用「提前解除」。"
	case d == orig:
		return "新时长和原来一样，没有改。"
	case d < orig:
		return ""
	case kind == "timeout" && d > maxMute:
		return muteTooLong
	case !canIssue && ceil == orig:
		return "你现在不能发" + verb(kind) + "，只能把时长改短。要加长请找管理组。"
	case ceil > 0 && d > ceil:
		return "时长超出上限：你最长 " + config.HumanDuration(ceil) + "。"
	}
	return ""
}

// timeoutTarget 改时长后 DC 禁言该设到什么时候。newExp 新的到期时间，oldExp 原来的；
// current 这个服务器上现在的 DC 禁言结束时间（没禁言是零值）；others 这个人别的没到期的禁言记录的到期时间。
// 不会缩到比别的禁言记录短，DC 上本来就比原到期时间长（别处来的禁言）也保留。
// 返回零值＝解除禁言；kept 为 true 表示因为别的禁言没按新时间设。
func timeoutTarget(newExp, oldExp, current time.Time, others []time.Time, now time.Time) (until time.Time, kept bool) {
	until = newExp
	keep := func(t time.Time) {
		if t.After(until) {
			until, kept = t, true
		}
	}
	for _, t := range others {
		keep(t)
	}
	if current.After(oldExp.Add(2 * time.Minute)) { // 原来的禁言被更长的顶着（比如 DC 上手动禁的）
		keep(current)
	}
	if !until.After(now) {
		return time.Time{}, kept
	}
	return until, kept
}

// durationFieldName 公示 / 留痕卡片里要换的那一栏：禁言的「时长」；警告单独发的是「时长」，
// 禁言附加的警告（和禁言同一张卡片）是「警告时长」。
func durationFieldName(fields []*discordgo.MessageEmbedField, kind string) string {
	if kind == "warn" && slices.ContainsFunc(fields, func(f *discordgo.MessageEmbedField) bool { return f.Name == "警告时长" }) {
		return "警告时长"
	}
	return "时长"
}

// durationLimit 发起人现在发这种处罚的情况：能不能发、上限（处罚面板同一套算法：能力表、中层上限）。
func durationLimit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject, kind string) (canIssue bool, lim time.Duration) {
	v := unifiedView(ctx, rt, i, actor)
	if !slices.Contains(v.kinds, kind) {
		return false, 0
	}
	return true, v.maxDur[kind]
}

// OpenDurationEdit 弹出改时长的表单（/管理 改时长、/中层 改时长、按钮用；必须是交互的第一个回应）。
func OpenDurationEdit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, pid int64) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	p, err := rt.Store.GetPunishment(ctx, pid)
	if err != nil {
		p = nil
	}
	why := durationProblem(p, time.Now())
	if why == "" {
		why = editProblem(ctx, rt, i.GuildID, core.SubjectOf(i.Member), p, "时长")
	}
	if why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return
	}
	orig := recordDuration(p)
	data := &discordgo.InteractionResponseData{
		CustomID: reasonID("dm", pid), Title: fmt.Sprintf("改时长：%s %d", verb(p.Kind), pid),
		Components: []discordgo.MessageComponent{
			core.ModalLabel{Label: "新时长", Description: "从原来处罚的时间算起，如 30m、12h、1d、7天（只写数字按天算）；改短后已经过了的马上到期",
				Component: core.ModalText{CustomID: fDuration, Style: discordgo.TextInputShort, Value: shortDur(orig), Required: true, MaxLength: 20}},
			core.ModalLabel{Label: "为什么改（只进留档）", Description: "可不填；只发到 bot 监控频道",
				Component: core.ModalText{CustomID: fWhy, Style: discordgo.TextInputShort, Placeholder: "比如：本来想填 1 天，填成了 7 天", MaxLength: 300}},
		},
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: data}); err != nil {
		rt.Log.Warn("弹出改时长表单失败", "err", err)
	}
}

// editDuration 改时长：查权限和上限 → 改记录 → 在 DC 上生效 → 原地改公示和留痕 → 私信本人 → 日志频道留档。
func editDuration(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, actor policy.Subject, pid int64, input, why string, now time.Time) (string, error) {
	why = strings.TrimSpace(why)
	d, err := parseFormDuration(strings.TrimSpace(input))
	if err != nil {
		return "", err
	}
	d = d.Round(time.Minute)
	p, err := rt.Store.GetPunishment(ctx, pid)
	if err != nil {
		p = nil
	}
	if problem := durationProblem(p, now); problem != "" {
		return "", errors.New(problem)
	}
	if problem := editProblem(ctx, rt, i.GuildID, actor, p, "时长"); problem != "" {
		return "", errors.New(problem)
	}
	orig := recordDuration(p)
	canIssue, lim := false, time.Duration(0)
	super := rt.Cfg.IsSuper(actor.UserID)
	if d > orig && !super {
		canIssue, lim = durationLimit(ctx, rt, i, actor, p.Kind)
	}
	if problem := checkNewDuration(p.Kind, d, orig, durationCap(p.Kind, super, canIssue || super, lim, orig), canIssue || super); problem != "" {
		return "", errors.New(problem)
	}

	oldExp, newExp := p.ExpiresAt, p.CreatedAt.Add(d)
	if err := rt.Store.EditPunishmentExpiry(ctx, p.ID, oldExp, newExp, why, actor.UserID); err != nil {
		if errors.Is(err, store.ErrStale) {
			return "", errors.New("这条处罚刚被别人改过、撤销或解除了，请重新打开看看。")
		}
		return "", fmt.Errorf("改记录失败：%w", err)
	}
	ended := !newExp.After(now)

	// 在 DC 上生效
	var notes []string
	switch p.Kind {
	case "timeout":
		notes = applyTimeoutEdit(ctx, rt, p, oldExp, newExp, now, actor.UserID)
	case "warn":
		if ended {
			for _, gid := range warnGuilds(rt, p.GuildID) {
				if err := removeWarnRole(ctx, rt, gid, p); err != nil && !core.IsNotFound(err) {
					notes = append(notes, guildName(rt, gid)+"："+core.ExplainError(err))
				}
			}
			_ = rt.Store.MarkLifted(ctx, p.ID)
		}
	}

	// 原地改公示和留痕
	msgs, _ := rt.Store.PunishmentMessages(ctx, p.ID)
	var edited int
	for _, m := range msgs {
		if replaceDurationField(rt, m.ChannelID, m.MessageID, p.Kind, config.HumanDuration(d)) {
			edited++
		}
	}
	_ = rt.Store.Log(ctx, p.ActionID, actor.UserID, "duration_edited", map[string]any{"punishment": p.ID,
		"old_expires": oldExp.Unix(), "new_expires": newExp.Unix(), "why": why})

	// 私信本人
	guild := guildDisplayName(rt, p.GuildID)
	rt.DM(p.UserID, durationDM(guild, p, d, newExp, ended))

	// 日志频道留档
	by := fmt.Sprintf("<@%s>", actor.UserID)
	if p.Source == midSource && p.ActorID == actor.UserID {
		by += "（中层）"
	}
	lines := []string{
		fmt.Sprintf("⏱️ **处罚时长修改** · 编号 %d", p.ID),
		fmt.Sprintf("对象 <@%s>（%s %s），原处罚人 %s", p.UserID, verb(p.Kind), p.CreatedAt.In(jst).Format("2006-01-02 15:04"), mentionOr(p.ActorID)),
		fmt.Sprintf("原时长：%s（到 <t:%d:f>）", config.HumanDuration(orig), oldExp.Unix()),
		fmt.Sprintf("新时长：%s（到 <t:%d:f>）", config.HumanDuration(d), newExp.Unix()),
	}
	if ended {
		lines = append(lines, "新时长已经过了：马上到期（"+endedText(p.Kind)+"）")
	}
	if why != "" {
		lines = append(lines, "为什么改："+truncate(why, 500))
	}
	lines = append(lines, "修改人："+by)
	if len(notes) > 0 {
		lines = append(lines, "没生效的服务器："+strings.Join(notes, "；"))
	}
	rt.AuditIn(p.GuildID, core.MonitorKey, strings.Join(lines, "\n"))

	res := fmt.Sprintf("处罚 %d 的时长已从 %s 改成 %s", p.ID, config.HumanDuration(orig), config.HumanDuration(d))
	if ended {
		res += "，从处罚时间算已经过了，已经" + endedText(p.Kind)
	} else {
		res += fmt.Sprintf("，<t:%d:f> 到期", newExp.Unix())
	}
	switch {
	case edited > 0:
		res += fmt.Sprintf("。公示和留痕频道的 %d 条消息已经换成新时长", edited)
	case len(msgs) == 0:
		res += "。这条处罚是改版前发的，bot 没记下公示消息，公示里还是原时长；修改记录已发到 bot 监控频道"
	}
	if len(notes) > 0 {
		res += "；部分服务器没生效：" + strings.Join(notes, "；")
	}
	return res, nil
}

func endedText(kind string) string {
	if kind == "timeout" {
		return "解除禁言"
	}
	return "摘掉警告身份组"
}

// warnGuilds 警告要处理的服务器：处罚所在的服务器，警告同步时加上其他服务器（和 expireWarnings 一样）。
func warnGuilds(rt *core.Runtime, gid string) []string {
	out := []string{gid}
	if rt.Cfg.Sync.Warn {
		for _, g := range rt.OtherGuilds(gid) {
			out = append(out, g.ID)
		}
	}
	return out
}

// applyTimeoutEdit 在各服务器（照禁言同步设置）把 DC 禁言设成新的结束时间，返回失败说明。
func applyTimeoutEdit(ctx context.Context, rt *core.Runtime, p *store.Punishment, oldExp, newExp, now time.Time, actorID string) []string {
	var others []time.Time
	if list, err := rt.Store.ListPunishments(ctx, p.UserID, 50); err == nil {
		for _, q := range list {
			if q.ID != p.ID && q.Kind == "timeout" && q.RevokedAt.IsZero() && q.LiftedAt.IsZero() &&
				!store.IsHistorySource(q.Source) && q.ExpiresAt.After(now) {
				others = append(others, q.ExpiresAt)
			}
		}
	}
	a := &core.Action{Kind: "timeout", GuildID: p.GuildID, ActorID: actorID, Targets: []string{p.UserID}}
	opt := core.AuditReason(fmt.Sprintf("改处罚 %d 的时长", p.ID))
	c := discordgo.WithContext(ctx)
	var notes []string
	for _, gid := range guildsFor(rt, a) {
		m, err := rt.Member(ctx, gid, p.UserID)
		if err != nil || m == nil {
			if err != nil && !core.IsNotFound(err) {
				notes = append(notes, guildName(rt, gid)+"："+core.ExplainError(err))
			}
			continue // 不在这个服务器里
		}
		var current time.Time
		if m.CommunicationDisabledUntil != nil {
			current = *m.CommunicationDisabledUntil
		}
		until, _ := timeoutTarget(newExp, oldExp, current, others, now)
		var t *time.Time
		if !until.IsZero() {
			until = dcTimeoutUntil(until, now) // Discord 单次最多 28 天，更长的到期前由 renew.go 续
			t = &until
		} else if !current.After(now) {
			continue // 本来就没禁言，不用解除
		}
		if err := rt.S.GuildMemberTimeout(gid, p.UserID, t, c, opt); err != nil && !core.IsNotFound(err) {
			notes = append(notes, guildName(rt, gid)+"："+core.ExplainError(err))
		}
	}
	return notes
}

// durationDM 改时长后私信本人的话。
func durationDM(guild string, p *store.Punishment, d time.Duration, newExp time.Time, ended bool) string {
	what := "禁言"
	if p.Kind == "warn" {
		what = "警告"
	}
	msg := fmt.Sprintf("**⏱️ 处罚时长已修改**\n你在 **%s** 的%s（处罚编号 %d）时长改为 %s", guild, what, p.ID, config.HumanDuration(d))
	if ended {
		msg += "，已经到期结束。"
	} else {
		msg += fmt.Sprintf("，<t:%d:f> 到期。", newExp.Unix())
	}
	return msg
}

// replaceDurationField 把一条公示或留痕消息里的时长换成新的，按钮照旧。成功返回 true。
func replaceDurationField(rt *core.Runtime, channelID, messageID, kind, value string) bool {
	m, err := rt.S.ChannelMessage(channelID, messageID)
	if err != nil || m == nil || len(m.Embeds) == 0 {
		return false
	}
	embeds := m.Embeds
	keepAttachedImages(m)
	changed := false
	for _, e := range embeds {
		name := durationFieldName(e.Fields, kind)
		for _, f := range e.Fields {
			if f.Name == name {
				f.Value = value
				changed = true
			}
		}
	}
	if !changed {
		return false
	}
	_, err = rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{ID: messageID, Channel: channelID, Embeds: &embeds,
		AllowedMentions: &discordgo.MessageAllowedMentions{}})
	if err != nil {
		rt.Log.Warn("改公示里的时长失败", "channel", channelID, "message", messageID, "err", err)
		return false
	}
	return true
}
