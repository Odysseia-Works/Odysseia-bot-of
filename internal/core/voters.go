package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// 计票资格：搬石公投、创作者认证这类按反应人数计票的地方，
// 只算持「已验证」身份组（服务器 roles.verified，没配就不看这一条）且入服满 vote_eligibility.join_days 天的成员，
// 排除目标本人或作者本人。成员查询走 10 分钟缓存（每轮计票要查几十上百人）。

// MemberCacheTTL 计票用的成员缓存时长。权限判断仍用 Member 实时查，不走这个缓存。
const MemberCacheTTL = 10 * time.Minute

const memberCacheMax = 20000

// CachedMember 和 Member 一样，但 10 分钟内查过就用缓存（只给计票这类不涉及权限的地方用）。
// 不在服务器里也缓存（nil）；查询出错不缓存。
func (rt *Runtime) CachedMember(ctx context.Context, guildID, userID string) (*discordgo.Member, error) {
	key := guildID + ":" + userID
	now := time.Now()
	rt.mu.Lock()
	if e, ok := rt.members[key]; ok && now.Sub(e.at) < MemberCacheTTL {
		rt.mu.Unlock()
		return e.m, nil
	}
	rt.mu.Unlock()
	m, err := rt.Member(ctx, guildID, userID)
	if err != nil {
		return nil, err
	}
	rt.mu.Lock()
	if rt.members == nil {
		rt.members = map[string]memberCacheEntry{}
	}
	if len(rt.members) >= memberCacheMax {
		for k, e := range rt.members {
			if now.Sub(e.at) >= MemberCacheTTL {
				delete(rt.members, k)
			}
		}
		if len(rt.members) >= memberCacheMax {
			rt.members = map[string]memberCacheEntry{}
		}
	}
	rt.members[key] = memberCacheEntry{m: m, at: now}
	rt.mu.Unlock()
	return m, nil
}

// VoterOK 一个成员有没有计票资格（纯函数）。verifiedRole 为空不看已验证；joinDays<=0 不看入服天数。
func VoterOK(m *discordgo.Member, verifiedRole string, joinDays int, now time.Time) bool {
	if m == nil || m.User == nil || m.User.Bot {
		return false
	}
	if verifiedRole != "" && !slices.Contains(m.Roles, verifiedRole) {
		return false
	}
	if joinDays > 0 {
		if m.JoinedAt.IsZero() || now.Sub(m.JoinedAt) < time.Duration(joinDays)*24*time.Hour {
			return false
		}
	}
	return true
}

// VoterRuleText 给成员看的计票规则，和 FilterVoters 一致；没有限制返回空。
func (rt *Runtime) VoterRuleText(guildID string) string {
	var parts []string
	if g := rt.Cfg.Guild(guildID); g != nil && g.Roles["verified"] != "" {
		parts = append(parts, "已验证")
	}
	if d := rt.Cfg.VoteJoinDays(); d > 0 {
		parts = append(parts, fmt.Sprintf("入服满%d天", d))
	}
	if len(parts) == 0 {
		return ""
	}
	return "只算" + strings.Join(parts, "、") + "的成员，本人不算。"
}

// FilterVoters 从 users 里去掉 exclude（目标本人、作者本人）和没有计票资格的人，返回剩下的人数。
// 查不到成员（出错）的人这一轮不算票，下一轮再查。
func (rt *Runtime) FilterVoters(ctx context.Context, guildID string, users map[string]bool, exclude ...string) int {
	for _, id := range exclude {
		delete(users, id)
	}
	verified := ""
	if g := rt.Cfg.Guild(guildID); g != nil {
		verified = g.Roles["verified"]
	}
	days := rt.Cfg.VoteJoinDays()
	now := time.Now()
	for id := range users {
		m, err := rt.CachedMember(ctx, guildID, id)
		if err != nil {
			rt.Log.Warn("计票：查成员失败，这一轮不算他的票", "guild", guildID, "user", id, "err", err)
			delete(users, id)
			continue
		}
		if !VoterOK(m, verified, days, now) {
			delete(users, id)
		}
	}
	return len(users)
}
