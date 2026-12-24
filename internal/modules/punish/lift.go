package punish

// 提前解除、解封（不在处罚面板里，单独入口）。
//   - 入口：处罚留痕区里禁言、封禁记录下面的「提前解除」「解封」按钮，/查记录 看一条记录时也有。
//   - 提前解除：只是提前放出来，记录照旧有效（和「撤销」不同：撤销＝罚错了，记录作废）。
//     能力表有 untimeout 的（管理组）照普通动作走；没有、但能用中层的走 mid_untimeout（答疑协管只限答疑区）。
//   - 解封：能力表 unban（管理组）。
//   - 点了先弹一个填理由的小表单，交了之后和以前面板里的「解除禁言」「解封」一样交给统一流程。
//
// custom_id：pr:l:<处罚编号> 按钮，pr:ml:<处罚编号> 表单。

import (
	"context"
	"fmt"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// liftKind 这条记录能「提前解除」（untimeout）还是「解封」（unban）；都不能返回空串。
func liftKind(kind string) string {
	switch kind {
	case "timeout":
		return "untimeout"
	case "ban", "ban_request":
		return "unban"
	}
	return ""
}

// liftLabel 按钮上的字。
func liftLabel(kind string) string {
	if liftKind(kind) == "unban" {
		return "解封"
	}
	return "提前解除"
}

// liftable 这条记录现在还能不能提前解除 / 解封：没撤销、没解除过、不是导入的历史记录，禁言还没到期。
func liftable(p *store.Punishment, now time.Time) bool {
	if liftKind(p.Kind) == "" || !p.RevokedAt.IsZero() || !p.LiftedAt.IsZero() || store.IsHistorySource(p.Source) {
		return false
	}
	return p.Kind != "timeout" || p.ExpiresAt.IsZero() || p.ExpiresAt.After(now)
}

// liftAction 发起人做提前解除用哪个动作：有普通 untimeout 用它，否则能用中层的用 mid_untimeout。
// 不能做返回空串。
func liftAction(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject, kind string) string {
	act := liftKind(kind)
	switch {
	case act == "":
		return ""
	case rt.Policy.Can(actor, act):
		return act
	case act == "untimeout" && rt.Policy.Can(actor, KindMidUntimeout) && midUsable(ctx, rt, guildID, actor):
		return KindMidUntimeout
	}
	return ""
}

func handleLift(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, op string, pid int64) {
	p, err := rt.Store.GetPunishment(ctx, pid)
	if err != nil || p == nil {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 没有编号 %d 的处罚记录。", pid))
		return
	}
	actor := core.SubjectOf(i.Member)
	label := liftLabel(p.Kind)
	act := liftAction(ctx, rt, i.GuildID, actor, p.Kind)
	switch {
	case act == "":
		rt.ReplyEphemeral(i, "❌ 你不能"+label+"，需要的话请找管理组。")
		return
	case !liftable(p, time.Now()):
		rt.ReplyEphemeral(i, fmt.Sprintf("这条记录（%d）已经撤销、解除或到期了，不用再%s。", pid, label))
		return
	}
	switch op {
	case "l":
		data := &discordgo.InteractionResponseData{CustomID: revokeID("ml", pid), Title: fmt.Sprintf("%s：处罚 %d", label, pid),
			Components: []discordgo.MessageComponent{textRow(fReason, label+"理由", discordgo.TextInputShort, "", "会写进公示（记录照旧有效，不是撤销）", true, 300)}}
		if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal, Data: data}); err != nil {
			rt.Log.Warn("弹出提前解除表单失败", "err", err)
		}
	case "ml":
		reason := modalValues(i.ModalSubmitData())[fReason]
		rt.DeferEphemeral(i) // 可能是从留痕区的公开消息弹出来的，确认卡另回一条
		rt.Propose(ctx, i, &core.Action{Kind: act, Targets: []string{p.UserID}, Reason: reason,
			Extra: map[string]string{"lift_of": fmt.Sprint(pid)}})
	}
}
