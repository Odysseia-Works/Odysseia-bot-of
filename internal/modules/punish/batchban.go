package punish

// /管理 批量永封（批量永久封禁）：
//
//   - 面板：/管理 批量永封 打开一个和处罚面板同样风格的面板，点「填写名单并提交」在表单里贴用户 ID（空格、换行、逗号都行，
//     也认 <@提及>），填理由（公开）、额外说明、依据、删几天消息。一次最多 200 人。
//   - 统一流程：动作 ban_batch，确认方式看能力表（主服是本人确认）。名单里职务不比发起人低的、bot、自己、
//     发起人没有封禁权限的，在确认卡上列出来并剔除，其余照常封。
//   - 执行：先用 Discord 的批量封禁接口，失败（比如 bot 没有「管理服务器」权限）就一个个封。和单个封禁一样同步到其他服务器。
//     每人写一条 ban 处罚（各自的处罚编号），私信本人。
//   - 公示：处罚公示区只发一条汇总，汇总下面开子区，子区里每个被封的人一条和平时一样的封禁公示；封失败的也在子区里列出来。

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	KindBanBatch = "ban_batch"
	bbPrefix     = "bb:"
	bbOpen       = bbPrefix + "f"
	bbModal      = bbPrefix + "m"
	batchMax     = 200
)

func init() { core.Register(KindBanBatch, batchBanAction{}) }

var idPattern = regexp.MustCompile(`\d{17,20}`)

// ParseIDList 从一段文字里取出用户 ID（去重，保持顺序）。
func ParseIDList(s string) []string {
	var out []string
	for _, id := range idPattern.FindAllString(s, -1) {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// OpenBatchBan /管理 批量永封：回一个只有发起人看得到的面板。
func OpenBatchBan(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	if !rt.Policy.Can(core.SubjectOf(i.Member), KindBanBatch) {
		rt.ReplyEphemeral(i, "❌ 你没有批量永封的权限。")
		return
	}
	e := &discordgo.MessageEmbed{
		Title: "批量永封",
		Description: fmt.Sprintf("一次永久封禁多个人（最多 %d 个），比如清理一批刷屏号。\n\n"+
			"点「填写名单并提交」，在表单里贴用户 ID（空格、换行、逗号隔开都行，也可以直接贴 <@提及>），填理由。\n"+
			"提交后会出确认卡：职务不比你低的人、bot 会被剔除并列出来，其余的你确认后执行。\n\n"+
			"执行后在公示频道发一条汇总，汇总下面的子区里每个人一条封禁公示；每人各有处罚编号。\n\n"+
			"**封错了要放一个人**：`/查记录` → 点「输入用户 ID」→ 在「选一条记录处理」里选他的封禁 → 「解封」或「撤销」。", batchMax),
		Color: 0xE04040,
	}
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:  discordgo.MessageFlagsEphemeral,
			Embeds: []*discordgo.MessageEmbed{e},
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.Button{Label: "填写名单并提交", Style: discordgo.DangerButton, CustomID: bbOpen},
			}}},
		},
	})
}

// batchDeleteLabel 删消息那一格的标题：配置里要别的管理同意时先写明人数，不等到确认卡才知道。
// 格子里默认填了 0，占位说明看不到，所以写在标题上（Discord 限 45 字）。
func batchDeleteLabel(ap *config.Approval) string {
	if n, _ := ap.EscalateNeed("ban_batch_delete_messages"); n > 0 {
		return fmt.Sprintf("顺便删掉他们最近几天的消息（0-7，填 1 以上要 %d 位别的管理同意）", n)
	}
	return "顺便删掉他们最近几天的消息（0-7）"
}

// handleBatchComponent 面板按钮和表单。不是的返回 false。
func handleBatchComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	switch componentID(i) {
	case bbOpen:
		_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseModal,
			Data: &discordgo.InteractionResponseData{
				CustomID: bbModal, Title: "批量永封 · 填写名单",
				Components: []discordgo.MessageComponent{
					textRow("ids", fmt.Sprintf("用户 ID（最多 %d 个）", batchMax), discordgo.TextInputParagraph, "", "空格、换行、逗号隔开都行，也可以贴 <@提及>", true, 4000),
					textRow(fReason, "理由（公开）", discordgo.TextInputShort, "", "会写进公示和私信", true, 300),
					textRow(fDetail, "额外说明（可选，只给管理看）", discordgo.TextInputParagraph, "", "发生了什么、前因后果，会记进日志", false, 1000),
					textRow(fRef, "依据（工单号或消息链接，不公开）", discordgo.TextInputShort, "", "可选", false, 200),
					textRow(fDelete, batchDeleteLabel(&rt.Cfg.Approval), discordgo.TextInputShort, "0", "0 表示不删", false, 1),
				},
			},
		})
		return true
	case bbModal:
		f := modalValues(i.ModalSubmitData())
		ids := ParseIDList(f["ids"])
		switch {
		case len(ids) == 0:
			rt.ReplyEphemeral(i, "❌ 没找到用户 ID。用户 ID 是一串 17 到 20 位的数字。")
			return true
		case len(ids) > batchMax:
			rt.ReplyEphemeral(i, fmt.Sprintf("❌ 一次最多 %d 个，你填了 %d 个。分几次提交。", batchMax, len(ids)))
			return true
		}
		days := 0
		if s := strings.TrimSpace(f[fDelete]); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 || n > 7 {
				rt.ReplyEphemeral(i, "❌ 删除消息天数要填 0 到 7。")
				return true
			}
			days = n
		}
		a := &core.Action{Kind: KindBanBatch, Targets: ids, Reason: strings.TrimSpace(f[fReason]), Ref: f[fRef],
			Extra: map[string]string{"delete_days": strconv.Itoa(days)}}
		if d := f[fDetail]; d != "" {
			a.Extra["detail"] = d
		}
		rt.Propose(ctx, i, a)
		return true
	}
	return false
}

type batchBanAction struct{}

// skipped 名单里剔除的人：ID → 原因。存在 Extra 里，确认卡和结果都要用。
func skippedOf(a *core.Action) [][2]string {
	var out [][2]string
	_ = json.Unmarshal([]byte(a.Extra["skipped"]), &out)
	return out
}

// Request 逐个看能不能封：和单个封禁同样的检查（能力表 ban、职务高低、不能封 bot 和自己）。
// 不能封的从名单里剔除（写进 Extra），不让一个人卡住整批。原始名单留在 Extra["all"]，确认时重新算。
func (batchBanAction) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, err
	}
	if a.Extra == nil {
		a.Extra = map[string]string{}
	}
	all := ParseIDList(a.Extra["all"])
	if len(all) == 0 {
		all = a.Targets
		a.Extra["all"] = strings.Join(all, ",")
	}
	if len(all) == 0 || len(all) > batchMax {
		return policy.Request{}, fmt.Errorf("名单要有 1 到 %d 个人", batchMax)
	}
	var ok []string
	var skipped [][2]string
	for _, uid := range all {
		t, err := rt.Subject(ctx, a.GuildID, uid)
		if err != nil {
			skipped = append(skipped, [2]string{uid, "查不到这个人：" + core.ExplainError(err)})
			continue
		}
		d := rt.Policy.Check(policy.Request{Action: "ban", Actor: actor, Targets: []policy.Subject{t}, Channels: chain, Reason: a.Reason})
		if !d.Allowed {
			skipped = append(skipped, [2]string{uid, d.Reason})
			continue
		}
		ok = append(ok, uid)
	}
	b, _ := json.Marshal(skipped)
	a.Extra["skipped"] = string(b)
	a.Targets = ok
	if len(ok) == 0 {
		return policy.Request{}, fmt.Errorf("名单里没有能封的人：%s", skipLines(skipped, 5))
	}
	return policy.Request{Channels: chain, Reason: a.Reason, Ref: a.Ref}, nil
}

func skipLines(s [][2]string, n int) string {
	var lines []string
	for idx, x := range s {
		if idx == n {
			lines = append(lines, fmt.Sprintf("……等 %d 人", len(s)))
			break
		}
		lines = append(lines, fmt.Sprintf("<@%s>（%s）", x[0], x[1]))
	}
	return strings.Join(lines, "；")
}

func (batchBanAction) Describe(rt *core.Runtime, a *core.Action) []string {
	lines := []string{fmt.Sprintf("处罚：永久封禁 %d 人", len(a.Targets))}
	show := a.Targets
	if len(show) > 30 {
		show = show[:30]
	}
	l := "对象：" + mentions(show)
	if len(a.Targets) > len(show) {
		l += fmt.Sprintf(" ……等 %d 人", len(a.Targets))
	}
	lines = append(lines, l)
	if d := a.Extra["delete_days"]; d != "" && d != "0" {
		lines = append(lines, "同时删除最近 "+d+" 天的消息")
	}
	if a.Reason != "" {
		lines = append(lines, "理由："+a.Reason)
	}
	if a.Ref != "" {
		lines = append(lines, "依据："+a.Ref)
	}
	if d := a.Extra["detail"]; d != "" {
		lines = append(lines, "额外说明："+truncate(d, 300))
	}
	if s := skippedOf(a); len(s) > 0 {
		lines = append(lines, fmt.Sprintf("剔除 %d 人（不会封）：%s", len(s), skipLines(s, 10)))
	}
	if syncs(rt, "ban") && len(rt.OtherGuilds(a.GuildID)) > 0 {
		lines = append(lines, "会同步到其他服务器")
	}
	lines = append(lines, "执行后在公示频道发一条汇总，子区里每人一条公示。")
	return lines
}

type bulkBanResult struct {
	Banned []string `json:"banned_users"`
	Failed []string `json:"failed_users"`
}

// banMany 在一个服务器封一批人：先用批量接口，不行再一个个封。返回成功的和失败的（ID → 原因）。
func banMany(ctx context.Context, rt *core.Runtime, a *core.Action, gid string, ids []string) ([]string, map[string]string) {
	failed := map[string]string{}
	days, _ := strconv.Atoi(a.Extra["delete_days"])
	opt := auditReason(a)
	body := map[string]any{"user_ids": ids, "delete_message_seconds": days * 86400}
	if raw, err := rt.S.RequestWithBucketID("POST", discordgo.EndpointGuild(gid)+"/bulk-ban", body, discordgo.EndpointGuild(gid)+"/bulk-ban",
		discordgo.WithContext(ctx), opt); err == nil {
		var r bulkBanResult
		if json.Unmarshal(raw, &r) == nil {
			for _, id := range r.Failed {
				failed[id] = "Discord 拒绝了（可能已经封过，或 bot 动不了他）"
			}
			return r.Banned, failed
		}
	} else {
		rt.Log.Info("批量封禁接口不可用，改成逐个封", "guild", gid, "err", err)
	}
	var ok []string
	for _, id := range ids {
		if err := banCreate(rt, gid, id, days, discordgo.WithContext(ctx), opt); err != nil {
			failed[id] = core.ExplainError(err)
			continue
		}
		ok = append(ok, id)
	}
	return ok, failed
}

func (batchBanAction) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	// 200 人、两个服务器，逐个封可能超过一般操作的 2 分钟时限：单独给 10 分钟
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	ban := *a
	ban.Kind = "ban"
	gids := guildsFor(rt, &ban)
	okMain, failed := banMany(ctx, rt, a, gids[0], a.Targets)
	if len(okMain) == 0 && len(failed) > 0 {
		return "", fmt.Errorf("一个都没封上：%s", firstFail(failed))
	}
	// 同步到其他服务器：对方不在那边不算失败
	scope := map[string][]string{}
	for _, uid := range okMain {
		scope[uid] = []string{gids[0]}
	}
	var syncFail int
	for _, gid := range gids[1:] {
		ok, f := banMany(ctx, rt, a, gid, okMain)
		for _, uid := range ok {
			scope[uid] = append(scope[uid], gid)
		}
		syncFail += len(f)
	}

	batch := a.ID
	var cards []*discordgo.MessageEmbed
	var pids []int64
	var firstID, lastID int64
	for _, uid := range okMain {
		one := ban
		one.Targets = []string{uid}
		pid := record(ctx, rt, &one, uid, "ban", 0)
		if firstID == 0 {
			firstID = pid
		}
		lastID = pid
		cards = append(cards, PublicEmbed(Announcement{Kind: "ban", UserID: uid, ActorID: a.ActorID, ApproverID: a.Extra["approver"],
			Reason: a.Reason, Scope: guildNames(rt, scope[uid]), PunishmentID: pid}))
		pids = append(pids, pid)
		notifyTarget(rt, &one, uid, 0, pid, 0)
	}
	announceBatch(rt, a, gids, cards, pids, okMain, failed, firstID, lastID)

	res := fmt.Sprintf("已永久封禁 %d 人（批次 %s", len(okMain), batch)
	if firstID > 0 {
		res += fmt.Sprintf("，处罚编号 %d～%d", firstID, lastID)
	}
	res += "）"
	if n := len(skippedOf(a)); n > 0 {
		res += fmt.Sprintf("，剔除 %d 人", n)
	}
	if len(failed) > 0 {
		res += fmt.Sprintf("；%d 人没封上：%s", len(failed), firstFail(failed))
	}
	if syncFail > 0 {
		res += fmt.Sprintf("；同步到其他服务器时 %d 人次失败", syncFail)
	}
	return res, nil
}

func firstFail(f map[string]string) string {
	var lines []string
	for id, why := range f {
		lines = append(lines, fmt.Sprintf("<@%s> %s", id, why))
		if len(lines) == 5 {
			lines = append(lines, "……")
			break
		}
	}
	return strings.Join(lines, "；")
}

// announceBatch 每个相关服务器的处罚公示区：一条汇总，下面开子区，子区里每人一条公示（一条消息最多 10 张卡）。
// pids 和 cards 一一对应。发出去的汇总和公示卡都记下来，改理由时原地改（见 reason.go）。
func announceBatch(rt *core.Runtime, a *core.Action, gids []string, cards []*discordgo.MessageEmbed, pids []int64, banned []string, failed map[string]string, firstID, lastID int64) {
	ctx := context.Background()
	remember := func(kind string, m *discordgo.Message, ids []int64) {
		for _, pid := range ids {
			if pid > 0 {
				_ = rt.Store.AddPunishmentMessage(ctx, store.PunishmentMessage{PunishmentID: pid, Kind: kind, ChannelID: m.ChannelID, MessageID: m.ID})
			}
		}
	}
	now := time.Now().Format(time.RFC3339)
	desc := fmt.Sprintf("**人数：** %d 人\n**管理员：** <@%s>\n**原因：** %s", len(banned), a.ActorID, clampText(a.Reason, 1000))
	if firstID > 0 {
		desc += fmt.Sprintf("\n**处罚编号：** %d～%d", firstID, lastID)
	}
	if n := len(skippedOf(a)); n > 0 {
		desc += fmt.Sprintf("\n**剔除：** %d 人（职务不比管理员低等原因，没有封）", n)
	}
	if len(failed) > 0 {
		desc += fmt.Sprintf("\n**没封上：** %d 人，见子区", len(failed))
	}
	desc += "\n\n每个人的公示在下面的子区里。"
	for _, gid := range gids {
		g := rt.Cfg.Guild(gid)
		if g == nil || g.Channels["announce"] == "" {
			continue
		}
		ch := g.Channels["announce"]
		msg, err := rt.S.ChannelMessageSendComplex(ch, &discordgo.MessageSend{
			Embeds: []*discordgo.MessageEmbed{{Title: "⛔ 批量永久封禁", Description: desc, Color: noticeColors["ban"], Timestamp: now,
				Footer: &discordgo.MessageEmbedFooter{Text: "批次 " + a.ID}}},
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		})
		if err != nil {
			rt.Log.Warn("批量永封汇总公示发送失败", "guild", gid, "err", err)
			continue
		}
		remember(kindBatchHead, msg, pids)
		th, err := rt.S.MessageThreadStartComplex(ch, msg.ID, &discordgo.ThreadStart{
			Name: truncate(fmt.Sprintf("批量永封 %d 人 · %s", len(banned), a.Reason), 90), AutoArchiveDuration: 10080})
		if err != nil {
			rt.Log.Warn("批量永封公示开子区失败", "guild", gid, "err", err)
			continue
		}
		for start := 0; start < len(cards); start += 10 {
			batch := cards[start:min(start+10, len(cards))]
			for _, e := range batch {
				if e.Timestamp == "" {
					e.Timestamp = now
				}
			}
			m, err := rt.S.ChannelMessageSendComplex(th.ID, &discordgo.MessageSend{Embeds: batch, AllowedMentions: &discordgo.MessageAllowedMentions{}})
			if err != nil {
				rt.Log.Warn("批量永封子区公示发送失败", "guild", gid, "err", err)
				continue
			}
			if start < len(pids) {
				remember("announce", m, pids[start:min(start+10, len(pids))])
			}
		}
		if len(failed) > 0 {
			var b strings.Builder
			b.WriteString("**没封上的：**\n")
			for id, why := range failed {
				fmt.Fprintf(&b, "<@%s>（%s）：%s\n", id, id, why)
			}
			_, _ = rt.S.ChannelMessageSendComplex(th.ID, &discordgo.MessageSend{Content: truncate(b.String(), 1900), AllowedMentions: &discordgo.MessageAllowedMentions{}})
		}
	}
}
