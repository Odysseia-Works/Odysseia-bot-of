package invite

import (
	"context"
	"fmt"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// joinOutcome 分服有人加入时怎么处理（TPB 的判定矩阵）。
type joinOutcome int

const (
	joinAllow          joinOutcome = iota // 有有效申请 + 在主服：放行，记录标成已使用
	joinLeftMain                          // 有有效申请 + 不在主服：踢出、撤销邀请码、拉黑
	joinNoRecordInMain                    // 没有申请 + 在主服：踢出（可能有别的邀请渠道泄漏）
	joinStrangerBan                       // 没有申请 + 不在主服：封禁
	joinStrangerKick                      // 同上，但处罚策略是只踢出
)

func decideJoin(hasActive, inMain, banUnknown bool) joinOutcome {
	switch {
	case hasActive && inMain:
		return joinAllow
	case hasActive:
		return joinLeftMain
	case inMain:
		return joinNoRecordInMain
	case banUnknown:
		return joinStrangerBan
	default:
		return joinStrangerKick
	}
}

// onMemberAdd 分服有人加入。
func onMemberAdd(ctx context.Context, rt *core.Runtime, ev *discordgo.GuildMemberAdd) {
	if ev.Member == nil || ev.User == nil || ev.User.Bot {
		return
	}
	ci := settings(rt)
	if ci == nil {
		return
	}
	sub := ci.Sub(ev.GuildID)
	if sub == nil || isOff(ctx, rt, sub.Guild) {
		return
	}
	uid := ev.User.ID
	if rt.Paused(ctx) {
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("⏸️ **bot 暂停中，这次进服没检查**\n成员：<@%s>", uid))
		return
	}
	s := storeOf(rt)
	active, err := s.activeByOwner(ctx, ci.MainGuild, sub.Guild, uid)
	if err != nil {
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("❌ **处理进服时出错（异常）**\n成员：<@%s>\n原因：%s", uid, err))
		return
	}
	// 查不到主服（接口出错）时不动手，只记异常；TPB 这时当作「不在主服」处理。
	mm, err := rt.Member(ctx, ci.MainGuild, uid)
	if err != nil {
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("❌ **处理进服时出错（异常）**\n成员：<@%s>\n原因：查不到主服成员：%s", uid, core.ExplainError(err)))
		return
	}
	applyJoin(ctx, rt, ci, sub, uid, active, decideJoin(active != nil, mm != nil, sub.BanUnknown()))
}

func applyJoin(ctx context.Context, rt *core.Runtime, ci *config.ControlledInvite, sub *config.InviteSub, uid string, active *request, out joinOutcome) {
	s := storeOf(rt)
	now := time.Now()
	logOp := func(event string) {
		_ = rt.Store.Log(ctx, "", createdBySystem, event, map[string]any{"guild": sub.Guild, "user": uid})
	}
	kick := func(reason string) {
		if err := rt.S.GuildMemberDelete(sub.Guild, uid, discordgo.WithContext(ctx), core.AuditReason(reason)); err != nil {
			rt.Log.Warn("受控邀请踢出失败", "user", uid, "err", err)
		}
		logOp("invite_kick")
	}
	switch out {
	case joinAllow:
		_, _ = s.setStatus(ctx, active.ID, stActive, stConsumed, now)
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("✅ **凭码正常进服**\n成员：<@%s>\n邀请码：`%s`", uid, active.Code))
	case joinLeftMain:
		_, _ = s.revokeActive(ctx, ci.MainGuild, sub.Guild, uid)
		_ = s.addBlacklist(ctx, ci.MainGuild, uid, sub.Guild, "领码后退了主服", active.ID, createdBySystem, now)
		kick("受控邀请：领码后退了主服")
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("🔴 **领码后退了主服 · 已踢出并拉黑**\n成员：<@%s>\n邀请码：`%s`", uid, active.Code))
	case joinNoRecordInMain:
		kick("受控邀请：没领过码就进来了")
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("⚠️ **没领码就进来了（是主服成员）· 已踢出**\n成员：<@%s>\n可能还有别的邀请链接流出去了，去看看分服的邀请设置", uid))
	case joinStrangerBan:
		if err := rt.S.GuildBanCreate(sub.Guild, uid, 0, discordgo.WithContext(ctx), core.AuditReason("受控邀请：陌生人没领码就进来了")); err != nil {
			rt.Log.Warn("受控邀请封禁失败", "user", uid, "err", err)
		}
		logOp("invite_ban")
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("🔴 **陌生人进服 · 已封禁**\n成员：<@%s>\n不是主服成员，也没领过码", uid))
	case joinStrangerKick:
		kick("受控邀请：陌生人没领码就进来了")
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("🔴 **陌生人进服 · 已踢出**\n成员：<@%s>\n不是主服成员，也没领过码（没开「陌生人封禁」，只踢不封）", uid))
	}
}
