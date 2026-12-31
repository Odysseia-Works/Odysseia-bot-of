package invite

import (
	"context"
	"fmt"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 和 TPB 一样的节奏。
const (
	cleanupEvery = 45 * time.Second
	healthEvery  = 3 * time.Minute
	// 只巡检离过期还有 90 秒以上的码：码在这之前消失，一定是被用掉了（不是到期）
	healthBuffer = 90 * time.Second
	// 疑似泄漏的码，过期 5 分钟后再确认一次申请人进没进分服
	gracePeriod = 5 * time.Minute
)

// cleanupLoop 把过期的有效邀请码标成 expired（Discord 那边到期会自己失效）。
func cleanupLoop(ctx context.Context, rt *core.Runtime) {
	run := func() {
		n, err := storeOf(rt).expireDue(ctx, time.Now())
		if err != nil {
			rt.Log.Warn("清理过期受控邀请码失败", "err", err)
		} else if n > 0 {
			rt.Log.Info("已清理过期受控邀请码", "count", n)
		}
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Second):
		run()
	}
	t := time.NewTicker(cleanupEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// healthLoop 码健康巡检。bot 暂停时不巡检（会拉黑人）。
func healthLoop(ctx context.Context, rt *core.Runtime) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(5 * time.Second):
	}
	t := time.NewTicker(healthEvery)
	defer t.Stop()
	for {
		if !rt.Paused(ctx) {
			healthCheck(ctx, rt, time.Now())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// memberIn 这个人在不在服务器里；查不到（接口出错）返回 ok=false。
func memberIn(ctx context.Context, rt *core.Runtime, guildID, userID string) (in, ok bool) {
	m, err := rt.Member(ctx, guildID, userID)
	if err != nil {
		return false, false
	}
	return m != nil, true
}

// suspectDue 疑似泄漏的码是否到了二次确认的时间。
func suspectDue(expires, now time.Time) bool { return !now.Before(expires.Add(gracePeriod)) }

func healthCheck(ctx context.Context, rt *core.Runtime, now time.Time) {
	ci := settings(rt)
	if ci == nil {
		return
	}
	s := storeOf(rt)

	// 阶段一：码提前消失了 → 申请人在分服就是正常使用，不在就标成疑似泄漏
	active, err := s.activeNotExpiringSoon(ctx, now, healthBuffer)
	if err != nil {
		rt.Log.Warn("受控邀请巡检失败", "err", err)
		return
	}
	codes := map[string]map[string]bool{} // 分服 → 现存的邀请码（每个分服只查一次）
	for _, r := range active {
		sub := ci.Sub(r.SubGuild)
		if sub == nil || r.MainGuild != ci.MainGuild || isOff(ctx, rt, sub.Guild) {
			continue
		}
		set, seen := codes[sub.Guild]
		if !seen {
			list, err := rt.S.GuildInvites(sub.Guild)
			if err != nil {
				rt.Log.Warn("查分服邀请码失败", "guild", sub.Guild, "err", err)
				codes[sub.Guild] = nil
				continue
			}
			set = map[string]bool{}
			for _, inv := range list {
				set[inv.Code] = true
			}
			codes[sub.Guild] = set
		}
		if set == nil || set[r.Code] {
			continue
		}
		in, ok := memberIn(ctx, rt, sub.Guild, r.Owner)
		if !ok {
			continue
		}
		if in {
			_, _ = s.setStatus(ctx, r.ID, stActive, stConsumed, now)
			continue
		}
		if changed, _ := s.setStatus(ctx, r.ID, stActive, stSuspect, now); changed {
			sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("🟡 **码疑似泄漏**\n码主: <@%s>\n邀请码: `%s`\n码已消失但码主未在分服中，等待二次确认...", r.Owner, r.Code))
		}
	}

	// 阶段二：疑似泄漏的码过期 5 分钟后再看一次
	suspects, err := s.suspects(ctx)
	if err != nil {
		rt.Log.Warn("受控邀请巡检失败", "err", err)
		return
	}
	for _, r := range suspects {
		sub := ci.Sub(r.SubGuild)
		if sub == nil || r.MainGuild != ci.MainGuild || !suspectDue(r.ExpiresAt, now) {
			continue
		}
		in, ok := memberIn(ctx, rt, sub.Guild, r.Owner)
		if !ok {
			continue
		}
		if in {
			if changed, _ := s.setStatus(ctx, r.ID, stSuspect, stConsumed, now); changed {
				sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("✅ **码主已加入（二次确认通过）**\n码主: <@%s>\n邀请码: `%s`", r.Owner, r.Code))
			}
			continue
		}
		// 码不见了不等于被人用了：也可能是有人在分服删了这个邀请。这段时间真有人没领码就进来（bot 已踢或封），才算泄漏。
		used, err := strangerJoined(ctx, rt, sub.Guild, r.CreatedAt, r.ExpiresAt.Add(gracePeriod))
		if err != nil {
			rt.Log.Warn("查分服进服记录失败，下一轮再看", "request", r.ID, "err", err)
			continue
		}
		if !used {
			if changed, _ := s.setStatus(ctx, r.ID, stSuspect, stExpired, now); changed {
				sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("⚪ **邀请码提前没了，但没发现别人用它进来**\n领码人：<@%s>\n邀请码：`%s`\n可能是有人在分服删了这个邀请，不拉黑", r.Owner, r.Code))
			}
			continue
		}
		changed, _ := s.setStatus(ctx, r.ID, stSuspect, stMisused, now)
		if !changed {
			continue
		}
		confirmMisuse(ctx, rt, ci, sub, r, now)
	}
}

// strangerJoined 这段时间里有没有人没领码就进了分服（applyJoin 踢出或封禁时记的操作日志）。
func strangerJoined(ctx context.Context, rt *core.Runtime, guild string, from, to time.Time) (bool, error) {
	var n int
	err := rt.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM oplog WHERE event IN ('invite_ban','invite_kick')
		AND ts BETWEEN ? AND ? AND json_extract(detail,'$.guild')=?`, from.Unix(), to.Unix(), guild).Scan(&n)
	return n > 0, err
}

func confirmMisuse(ctx context.Context, rt *core.Runtime, ci *config.ControlledInvite, sub *config.InviteSub, r *request, now time.Time) {
	if !sub.BlacklistOnMisuse() {
		sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("🔴 **确认码泄漏**\n码主: <@%s>\n邀请码: `%s`\n码被使用但码主始终未出现在分服中（误用拉黑策略未开启）", r.Owner, r.Code))
		return
	}
	if err := storeOf(rt).addBlacklist(ctx, r.MainGuild, r.Owner, r.SubGuild, "邀请码被他人使用（系统自动检测）", r.ID, createdBySystem, now); err != nil {
		rt.Log.Warn("拉黑泄漏邀请码的申请人失败", "user", r.Owner, "err", err)
	}
	_ = rt.Store.Log(ctx, "", createdBySystem, "invite_blacklist", map[string]any{"user": r.Owner, "sub": r.SubGuild, "request": r.ID})
	sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("🔴 **确认码泄漏 - 码主已拉黑**\n码主: <@%s>\n邀请码: `%s`\n码被使用但码主始终未出现在分服中", r.Owner, r.Code))
}
