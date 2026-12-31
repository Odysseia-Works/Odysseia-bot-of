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
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("⏸️ **bot 已暂停，没有检查这次加入**\n用户: <@%s>", uid))
		return
	}
	s := storeOf(rt)
	active, err := s.activeByOwner(ctx, ci.MainGuild, sub.Guild, uid)
	if err != nil {
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("❌ **入服处理异常**\n用户: <@%s>\n错误: %s", uid, err))
		return
	}
	// 查不到主服（接口出错）时不动手，只记异常；TPB 这时当作「不在主服」处理。
	mm, err := rt.Member(ctx, ci.MainGuild, uid)
	if err != nil {
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("❌ **入服处理异常**\n用户: <@%s>\n错误: 查主服成员失败：%s", uid, core.ExplainError(err)))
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
	failed := "" // 踢、封没成功时接在日志后面，不能只写「已踢出」
	kick := func(reason string) {
		if err := rt.S.GuildMemberDelete(sub.Guild, uid, discordgo.WithContext(ctx), core.AuditReason(reason)); err != nil {
			rt.Log.Warn("受控邀请踢出失败", "user", uid, "err", err)
			failed = "\n❌ 实际没踢成，人还在分服，请手动处理：" + core.ExplainError(err)
		}
		logOp("invite_kick")
	}
	switch out {
	case joinAllow:
		_, _ = s.setStatus(ctx, active.ID, stActive, stConsumed, now)
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("✅ **合法加入**\n用户: <@%s>\n邀请码: `%s`", uid, active.Code))
	case joinLeftMain:
		_, _ = s.revokeActive(ctx, ci.MainGuild, sub.Guild, uid)
		_ = s.addBlacklist(ctx, ci.MainGuild, uid, sub.Guild, "申请邀请码后退出主服", active.ID, createdBySystem, now)
		kick("受控邀请: 申请邀请码后退出主服")
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("🔴 **申请后退主服 - 已踢出并拉黑**\n用户: <@%s>\n邀请码: `%s`", uid, active.Code)+failed)
	case joinNoRecordInMain:
		kick("受控邀请: 无邀请记录的非法加入")
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("⚠️ **无邀请记录加入（在主服）- 已踢出**\n用户: <@%s>\n可能存在其他邀请渠道泄漏，请检查服务器邀请设置", uid)+failed)
	case joinStrangerBan:
		if err := rt.S.GuildBanCreate(sub.Guild, uid, 0, discordgo.WithContext(ctx), core.AuditReason("受控邀请: 完全陌生的非法加入")); err != nil {
			rt.Log.Warn("受控邀请封禁失败", "user", uid, "err", err)
			failed = "\n❌ 实际没封成，人还在分服，请手动处理：" + core.ExplainError(err)
		}
		logOp("invite_ban")
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("🔴 **陌生人非法加入 - 已封禁**\n用户: <@%s>\n不在主服且无邀请记录", uid)+failed)
	case joinStrangerKick:
		kick("受控邀请: 完全陌生的非法加入")
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("🔴 **陌生人非法加入 - 已踢出**\n用户: <@%s>\n不在主服且无邀请记录（封禁策略未开启）", uid)+failed)
	}
}
