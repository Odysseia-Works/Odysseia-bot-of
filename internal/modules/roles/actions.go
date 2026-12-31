package roles

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/worksource"
)

const (
	kindAdd     = "role_add"
	kindRemove  = "role_remove"
	kindClaim   = "role_claim"
	kindUnclaim = "role_unclaim"
)

func init() {
	core.Register(kindAdd, roleHandler{kind: kindAdd})
	core.Register(kindRemove, roleHandler{kind: kindRemove})
	core.Register(kindClaim, roleHandler{kind: kindClaim})
	core.Register(kindUnclaim, roleHandler{kind: kindUnclaim})
}

// roleHandler 实现加组、减组、自助领取三个动作，它们只差在加还是减、公示怎么写。
type roleHandler struct{ kind string }

func (h roleHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	if len(a.Targets) != 1 || a.Targets[0] == "" || a.RoleID == "" {
		return policy.Request{}, errors.New("要指定一个成员和一个身份组")
	}
	// 自助领取的对象只能是发起人自己
	if (h.kind == kindClaim || h.kind == kindUnclaim) && a.Targets[0] != actor.UserID {
		return policy.Request{}, errors.New("只能给自己领取或退出")
	}
	// 有领取规则的组只能从申请流程领取（条件、理由、投票不能绕过）
	rule := ruleOf(rt, a.RoleID)
	if h.kind == kindUnclaim && ((rule != nil && rule.NoExit) || rt.IsHonor(ctx, a.RoleID)) {
		return policy.Request{}, fmt.Errorf("<@&%s> 领取后不能自己退出，需要的话请联系管理", a.RoleID)
	}
	// 荣誉组：职务指令加、摘只有 admin 能做
	if h.kind == kindAdd || h.kind == kindRemove {
		if why := rt.HonorDenied(ctx, actor, a.RoleID); why != "" {
			return policy.Request{}, errors.New(why)
		}
	}
	if h.kind == kindClaim {
		if why := applyGuard(rule, a); why != "" {
			return policy.Request{}, errors.New(why)
		}
		if why := claimBanned(ctx, rt, a.GuildID, a.Targets[0], a.RoleID); why != "" {
			return policy.Request{}, errors.New(why)
		}
	}
	// 实时查对象现在的身份组，不信任 Action 里带来的任何东西
	t, err := rt.Subject(ctx, a.GuildID, a.Targets[0])
	if err != nil {
		return policy.Request{}, fmt.Errorf("查成员失败：%w", err)
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{
		Targets:  []policy.Subject{t},
		RoleID:   a.RoleID,
		Channels: chain,
		Reason:   a.Reason,
		// 有领取规则的组，自助领取、退出不再看能力表 roles 白名单（管理在 Discord 里加的组也能领）
		RuleManaged: rule != nil,
	}, nil
}

func (h roleHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	target := ""
	if len(a.Targets) > 0 {
		target = a.Targets[0]
	}
	var lines []string
	switch h.kind {
	case kindAdd:
		lines = []string{fmt.Sprintf("任命：给 <@%s> 加上 <@&%s>", target, a.RoleID)}
		if rule := ruleOf(rt, a.RoleID); rule != nil && len(rule.Bundle) > 0 {
			lines = append(lines, "配套身份组："+mentionAll(rule.Bundle))
		}
	case kindRemove:
		lines = []string{fmt.Sprintf("卸任：摘掉 <@%s> 的 <@&%s>", target, a.RoleID)}
		lines = append(lines, "如果有职务组以它为前置组，会被自动连带收回。")
		if rule := ruleOf(rt, a.RoleID); rule != nil && len(rule.Bundle) > 0 {
			lines = append(lines, "配套身份组一并摘掉："+mentionAll(rule.Bundle)+"（本人别的岗位还要用的保留）")
		}
	case kindClaim:
		lines = []string{fmt.Sprintf("领取：给自己加上 <@&%s>", a.RoleID)}
		if rule := ruleOf(rt, a.RoleID); rule != nil && len(rule.Bundle) > 0 {
			lines = append(lines, "配套身份组："+mentionAll(rule.Bundle))
		}
	case kindUnclaim:
		lines = []string{fmt.Sprintf("退出：摘掉自己的 <@&%s>", a.RoleID)}
	}
	if a.Reason != "" {
		lines = append(lines, "理由："+a.Reason)
	}
	lines = append(lines, "执行后会在任命公示频道公示，并私信本人。")
	return lines
}

func (h roleHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	uid := a.Targets[0]
	mem, err := rt.Member(ctx, a.GuildID, uid)
	if err != nil {
		return "", fmt.Errorf("查成员失败：%w", err)
	}
	if mem == nil {
		return "", errors.New("这个人已经不在服务器里了")
	}
	has := slices.Contains(mem.Roles, a.RoleID)
	opts := []discordgo.RequestOption{
		discordgo.WithContext(ctx),
		discordgo.WithAuditLogReason(auditReason(a.ID, a.ActorID, a.Reason)),
	}

	n := notice{
		UserID: uid, RoleID: a.RoleID, ActorID: a.ActorID, Reason: a.Reason, ActionID: a.ID,
		RoleName: roleName(rt, a.GuildID, a.RoleID), GuildName: guildName(rt, a.GuildID),
	}
	if a.Extra != nil {
		n.ApproverID = a.Extra["approver"]
	}

	var result string
	dm := "" // 不为空就用它代替默认的私信
	switch h.kind {
	case kindAdd, kindClaim:
		if has {
			return fmt.Sprintf("<@%s> 已经有 <@&%s>，没有改动", uid, a.RoleID), nil
		}
		// 凭作品领的：动手前再实时确认一次作品还在、还是本人的
		if src, ok := worksource.Get(a.Extra["work_source"]); ok && h.kind == kindClaim {
			if why := src.Verify(ctx, rt, uid, workFromExtra(a.Extra)); why != "" {
				return "", errors.New(why)
			}
		}
		if err := rt.S.GuildMemberRoleAdd(a.GuildID, uid, a.RoleID, opts...); err != nil {
			return "", fmt.Errorf("加身份组失败：%w", err)
		}
		n.Kind = noticeAppoint
		result = fmt.Sprintf("已给 <@%s> 加上 <@&%s>", uid, a.RoleID)
		if rule := ruleOf(rt, a.RoleID); h.kind == kindAdd && rule != nil {
			// 一个岗位发多个组的（比如 提案执行监理 配套 提案议事督导、秘书组）：任命时一并发配套组，和申请通过时一样
			given, failed := addBundle(rt, a, mem.Roles, rule.Bundle, opts)
			if len(given) > 0 {
				result += "（含配套身份组 " + mentionAll(given) + "）"
			}
			if len(failed) > 0 {
				result += "；⚠️ 配套身份组 " + mentionAll(failed) + " 没发成功，请管理员手动补上"
			}
			// 任命的组要是有到期或任期，也记一条发放记录，好按时收回、问留任
			if rule.ExpireAfter > 0 || rule.Term != nil {
				if err := rt.Store.AddGrant(ctx, store.RoleGrant{GuildID: a.GuildID, UserID: uid, RoleID: a.RoleID, Bundle: given, Source: "appoint"}); err != nil {
					rt.Log.Warn("记发放记录失败", "user", uid, "role", a.RoleID, "err", err)
				}
			}
		}
		if h.kind == kindClaim {
			n.Kind = noticeClaim
			n.ActorID = ""
			result = fmt.Sprintf("已领取 <@&%s>", a.RoleID)
			if a.Extra["voted"] != "" {
				n.Kind = noticeApplied
				n.ApproverID = ""
				result = fmt.Sprintf("已给 <@%s> 发放 <@&%s>", uid, a.RoleID)
			}
			// 走申请流程的组：一并发配套身份组，记下发放记录（名额按它算），通过投票的用配置里的私信
			if rule := ruleOf(rt, a.RoleID); rule != nil {
				given, failed := addBundle(rt, a, mem.Roles, rule.Bundle, opts)
				if len(given) > 0 {
					result += "（含配套身份组 " + mentionAll(given) + "）"
				}
				if len(failed) > 0 {
					result += "；⚠️ 配套身份组 " + mentionAll(failed) + " 没发成功，请管理员手动补上"
				}
				appID := a.Extra["apply"]
				if appID == "direct" {
					appID = ""
				}
				if err := rt.Store.AddGrant(ctx, store.RoleGrant{GuildID: a.GuildID, UserID: uid, RoleID: a.RoleID, Bundle: given, AppID: appID}); err != nil {
					rt.Log.Warn("记发放记录失败", "user", uid, "role", a.RoleID, "err", err)
					result += "；⚠️ 发放记录没写进去，名额统计可能少算这一位"
				}
				if a.Extra["voted"] != "" {
					dm = dmApprovedText(rule, applyLabel(rt, a.GuildID, a.RoleID, rule), n.RoleName, uid)
				}
				if a.Extra["work_thread"] != "" {
					recordCreatorApproval(ctx, rt, a)
				}
				// 凭作品领的：日志里带上作品链接和反应数，事后能直接查是哪个帖子（链接包尖括号，不展开预览）
				if link := a.Extra["work_link"]; link != "" {
					result += fmt.Sprintf(" · 作品 <%s>（反应 %s/%s）", link, a.Extra["reactions"], a.Extra["required"])
				}
			}
		}
	case kindRemove, kindUnclaim:
		if !has {
			return fmt.Sprintf("<@%s> 没有 <@&%s>，没有改动", uid, a.RoleID), nil
		}
		cascade := cascadeAfterRemove(rt.Policy.Orphaned, mem.Roles, a.RoleID)
		if err := rt.S.GuildMemberRoleRemove(a.GuildID, uid, a.RoleID, opts...); err != nil {
			return "", fmt.Errorf("减身份组失败：%w", err)
		}
		n.Kind = noticeDismiss
		result = fmt.Sprintf("已摘掉 <@%s> 的 <@&%s>", uid, a.RoleID)
		if h.kind == kindUnclaim {
			n.Kind = noticeUnclaim
			n.ActorID = ""
			result = fmt.Sprintf("已退出 <@&%s>", a.RoleID)
		}
		// 卸的是一个岗位的主身份组：配套组一并摘（本人别的岗位还要用的留着）
		rules := rulesOf(rt)
		grants, _ := rt.Store.UserGrants(ctx, a.GuildID, uid)
		var gone, stuck []string
		for _, b := range bundleOnRemove(rules, a.RoleID, mem.Roles, grants) {
			if err := rt.S.GuildMemberRoleRemove(a.GuildID, uid, b, opts...); err != nil {
				rt.Log.Warn("摘配套身份组失败", "user", uid, "role", b, "err", err)
				stuck = append(stuck, b)
				continue
			}
			gone = append(gone, b)
		}
		if len(gone) > 0 {
			result += "（含配套身份组 " + mentionAll(gone) + "）"
		}
		if len(stuck) > 0 {
			result += "；⚠️ 配套身份组 " + mentionAll(stuck) + " 没摘掉，请管理员手动处理"
		}
		// 卸的只是配套组、岗位本身还在：提醒一下，免得以为整个岗位卸掉了
		if owners := bundleOwners(rules, a.RoleID, without(mem.Roles, a.RoleID)); len(owners) > 0 && h.kind == kindRemove {
			result += "；ℹ️ 只摘了这个配套组，<@" + uid + "> 还有岗位 " + mentionAll(owners) + "，要整个卸任请对 " + mentionAll(owners) + " 再用一次「职务 减」（会连同配套组一起摘）"
		}
		if len(cascade) > 0 {
			result += "；依赖它的 " + mentionAll(cascade) + " 会被自动连带收回"
		}
		// 是经申请流程发出去的就结束发放记录，把名额放出来
		why := "removed_by:" + a.ActorID
		if h.kind == kindUnclaim {
			why = "user_exit"
		}
		if _, err := rt.Store.EndGrant(ctx, a.GuildID, uid, a.RoleID, why); err != nil {
			rt.Log.Warn("结束发放记录失败", "user", uid, "role", a.RoleID, "err", err)
		}
	default:
		return "", errors.New("不认识的动作 " + h.kind)
	}

	announceNotice(rt, a.GuildID, n)
	if dm == "" {
		dm = n.dm()
	}
	rt.DM(uid, dm)
	return result, nil
}

// bundleOnRemove 摘掉岗位主身份组 removed 时，哪些配套组也一并摘：规则里列的、本人现在有的，
// 而且不是本人别的岗位（还留着的主身份组）的配套组，也不是别的现任发放记录要用的（比如秘书组同时是几个中层组的配套）。
func bundleOnRemove(rules map[string]config.RoleApply, removed string, has []string, grants []store.RoleGrant) []string {
	r, ok := rules[removed]
	if !ok {
		return nil
	}
	var out []string
	for _, b := range r.Bundle {
		if b == removed || !slices.Contains(has, b) || slices.Contains(out, b) {
			continue
		}
		kept := false
		for main, o := range rules {
			if main != removed && slices.Contains(has, main) && (main == b || slices.Contains(o.Bundle, b)) {
				kept = true
				break
			}
		}
		for _, g := range grants {
			if !kept && g.RoleID != removed && (g.RoleID == b || slices.Contains(g.Bundle, b)) {
				kept = true
			}
		}
		if !kept {
			out = append(out, b)
		}
	}
	return out
}

// bundleOwners roleID 是本人现在哪些岗位（has 里的主身份组）的配套组。
func bundleOwners(rules map[string]config.RoleApply, roleID string, has []string) []string {
	var out []string
	for main, r := range rules {
		if main != roleID && slices.Contains(has, main) && slices.Contains(r.Bundle, roleID) {
			out = append(out, main)
		}
	}
	slices.Sort(out)
	return out
}

// addBundle 发配套身份组。已经有的跳过；发不成的不影响主身份组，返回给调用方写进结果里。
func addBundle(rt *core.Runtime, a *core.Action, has, bundle []string, opts []discordgo.RequestOption) (given, failed []string) {
	for _, rid := range bundle {
		if rid == a.RoleID || slices.Contains(has, rid) || slices.Contains(given, rid) {
			continue
		}
		if err := rt.S.GuildMemberRoleAdd(a.GuildID, a.Targets[0], rid, opts...); err != nil {
			rt.Log.Warn("发配套身份组失败", "user", a.Targets[0], "role", rid, "err", err)
			failed = append(failed, rid)
			continue
		}
		given = append(given, rid)
	}
	return given, failed
}

func mentionAll(ids []string) string {
	s := ""
	for i, id := range ids {
		if i > 0 {
			s += " "
		}
		s += "<@&" + id + ">"
	}
	return s
}

// roleName 从网关缓存取身份组名（缓存里有服务器的身份组），取不到就返回空。
func roleName(rt *core.Runtime, guildID, roleID string) string {
	if rt.S == nil || rt.S.State == nil {
		return ""
	}
	if r, err := rt.S.State.Role(guildID, roleID); err == nil && r != nil {
		return r.Name
	}
	return ""
}

func guildName(rt *core.Runtime, guildID string) string {
	if rt.S == nil || rt.S.State == nil {
		return ""
	}
	if g, err := rt.S.State.Guild(guildID); err == nil && g != nil {
		return g.Name
	}
	return ""
}

// workFromExtra 从操作里取回作品信息。
func workFromExtra(e map[string]string) worksource.Work {
	return worksource.Work{Link: e["work_link"], Title: e["work_title"], Place: e["work_place"],
		SourceGuildID: e["work_guild"], ForumID: e["work_forum"], ThreadID: e["work_thread"],
		Reactions: atoi(e["reactions"]), Required: atoi(e["required"]), CreatedAt: time.Unix(int64(atoi(e["created"])), 0)}
}

// recordCreatorApproval 凭作品领到组以后记一条创作者审核通过记录（和原来的创作者审核一样）。
// 身份组已经发了，记录写不进去只记日志。
func recordCreatorApproval(ctx context.Context, rt *core.Runtime, a *core.Action) {
	w := workFromExtra(a.Extra)
	tag := ""
	if m, err := rt.Member(ctx, a.GuildID, a.Targets[0]); err == nil && m != nil && m.User != nil {
		tag = m.User.String()
	}
	if err := rt.Store.AddCreatorApproval(ctx, store.CreatorApproval{
		GuildID: a.GuildID, UserID: a.Targets[0], UserTag: tag, RoleID: a.RoleID,
		SourceGuildID: w.SourceGuildID, ForumChannelID: w.ForumID, ThreadID: w.ThreadID, ThreadName: w.Title,
		PostLink: w.Link, UniqueReactions: w.Reactions, RequiredReactions: w.Required, ThreadCreatedAt: w.CreatedAt, ActionID: a.ID,
	}); err != nil {
		rt.Log.Warn("写创作者审核通过记录失败", "user", a.Targets[0], "err", err)
	}
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}
