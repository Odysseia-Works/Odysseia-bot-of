package invite

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 过载保护：同时处理中的申请，全局最多 120 个，每个分服最多 30 个。
const (
	maxInflightGlobal = 120
	maxInflightSub    = 30
)

// limiter 限制同时处理中的申请数，并防止同一个人连点。
type limiter struct {
	mu     sync.Mutex
	total  int
	perSub map[string]int
	busy   map[string]bool
}

func newLimiter() *limiter { return &limiter{perSub: map[string]int{}, busy: map[string]bool{}} }

var lim = newLimiter()

// acquire 占一个名额。overload=true 表示人太多，busy=true 表示这个人上一次还没处理完。
func (l *limiter) acquire(sub, user string) (overload, busy bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= maxInflightGlobal || l.perSub[sub] >= maxInflightSub {
		return true, false
	}
	key := sub + ":" + user
	if l.busy[key] {
		return false, true
	}
	l.total++
	l.perSub[sub]++
	l.busy[key] = true
	return false, false
}

func (l *limiter) release(sub, user string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if l.perSub[sub]--; l.perSub[sub] <= 0 {
		delete(l.perSub, sub)
	}
	delete(l.busy, sub+":"+user)
}

// handleRequest 成员点了入口上的「申请邀请码」（custom_id ci_request:<分服ID>，为了识别旧数据保留）。
// 检查顺序：开关 → 黑名单 → 冷却 → 资格 → 已在分服 → 已有有效邀请码；
// 资格用能力表的 invite_request 判断（rt.CheckOnly，暂停开关也在这里挡）。
func handleRequest(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, subID string) {
	ci := settings(rt)
	if ci == nil || i.Member == nil || i.Member.User == nil || i.GuildID != ci.MainGuild || ci.Sub(subID) == nil {
		rt.ReplyEphemeral(i, msgNoConfig)
		return
	}
	sub := ci.Sub(subID)
	uid := i.Member.User.ID
	overload, busy := lim.acquire(subID, uid)
	if overload {
		rt.ReplyEphemeral(i, msgOverload)
		return
	}
	if busy {
		rt.ReplyEphemeral(i, msgBusy)
		return
	}
	defer lim.release(subID, uid)
	rt.Defer(i)
	say := func(text string) { rt.ReplyEphemeral(i, text) }

	s := storeOf(rt)
	now := time.Now()
	if isOff(ctx, rt, subID) {
		say(msgDisabled)
		return
	}
	if bl, err := s.blacklisted(ctx, ci.MainGuild, uid, subID, now); err != nil {
		say(msgCreateFailed(err.Error()))
		return
	} else if bl {
		say(msgBlacklisted)
		return
	}
	if next, err := s.cooldown(ctx, ci.MainGuild, subID, uid); err == nil && next.After(now) {
		say(msgCooldown(next))
		return
	}
	if !rt.Policy.Can(core.SubjectOf(i.Member), kindRequest) {
		if roles := eligibleRoles(rt.Cfg); len(roles) > 0 {
			say(msgNotEligible(roles))
			return
		}
	}
	if m, err := rt.Member(ctx, subID, uid); err == nil && m != nil {
		say(msgAlreadyInSub)
		return
	}
	if r, err := s.activeByOwner(ctx, ci.MainGuild, subID, uid); err == nil && r != nil {
		say(msgExisting(r))
		return
	}
	a := &core.Action{ID: core.NewID(), Kind: kindRequest, Extra: map[string]string{"sub": subID}}
	if !rt.CheckOnly(ctx, i, a) {
		return
	}

	maxAge := sub.InviteMaxAge.D()
	inv, err := rt.S.ChannelInviteCreate(sub.InviteChannel, discordgo.Invite{MaxAge: int(maxAge / time.Second), MaxUses: 1, Unique: true},
		discordgo.WithContext(ctx), core.AuditReason(fmt.Sprintf("受控邀请 - 申请人: %s (%s)", i.Member.User.String(), uid)))
	if err != nil {
		rt.Log.Warn("创建受控邀请码失败", "sub", subID, "err", err)
		say(msgCreateFailed(core.ExplainError(err)))
		return
	}
	now = time.Now()
	r := &request{MainGuild: ci.MainGuild, SubGuild: subID, Owner: uid, Code: inv.Code, URL: "https://discord.gg/" + inv.Code,
		CreatedAt: now, ExpiresAt: now.Add(maxAge)}
	if err := s.insertRequest(ctx, r); err != nil {
		// 并发冲突：回收刚建的码，给他看已有的那个
		_, _ = rt.S.InviteDelete(inv.Code, core.AuditReason("受控邀请: 并发冲突，回收重复邀请码"))
		if errors.Is(err, errActiveExists) {
			if old, _ := s.activeByOwner(ctx, ci.MainGuild, subID, uid); old != nil {
				say(msgExisting(old))
				return
			}
		}
		say(msgCreateFailed(err.Error()))
		return
	}
	if err := s.setCooldown(ctx, ci.MainGuild, subID, uid, now.Add(sub.Cooldown.D())); err != nil {
		rt.Log.Warn("记受控邀请冷却失败", "user", uid, "err", err)
	}
	_ = rt.Store.Log(ctx, a.ID, uid, "invite_created", map[string]any{"sub": subID, "code": inv.Code, "request": r.ID})
	subName := guildName(rt, subID)
	editEmbeds(rt, i, []*discordgo.MessageEmbed{createdEmbed(subName, r.URL, r.ExpiresAt)})
	sendLog(rt, ci.MainGuild, sub, fmt.Sprintf("📋 **邀请码申请**\n用户: <@%s>\n分服: %s\n邀请码: `%s`\n过期: %s", uid, subName, inv.Code, ts(r.ExpiresAt)))
}
