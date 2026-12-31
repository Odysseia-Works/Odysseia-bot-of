package roles

import (
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// onMemberUpdate 处理成员更新事件。主服 42 万人，这个事件非常多，
// 所以这里只做内存里的判断（前置组表一般只有几条），真要收回时才去调接口。
func (m *Module) onMemberUpdate(ctx context.Context, rt *core.Runtime, ev *discordgo.GuildMemberUpdate) {
	if ev == nil || ev.Member == nil || ev.User == nil {
		return
	}
	if rt.Cfg.Guild(ev.GuildID) != nil {
		recordHonorsAsync(ctx, rt, ev.GuildID, ev.User.ID, ev.Roles)
		m.onRolesLost(ctx, rt, ev.GuildID, ev.User.ID, ev.Roles)
	}
	if len(rt.Cfg.Offices.Prerequisites) == 0 || rt.Cfg.Guild(ev.GuildID) == nil {
		return
	}
	orphans := rt.Policy.Orphaned(ev.Roles)
	if len(orphans) == 0 {
		return
	}
	go m.revokeOrphans(ctx, rt, ev.GuildID, ev.User.ID, orphans)
}

// onMemberAdd 处理成员加入事件：Discord 的新手引导（Onboarding）可能让新人带着身份组进来，
// 这时不会有成员更新事件。判断和收回与 onMemberUpdate 完全一样。
func (m *Module) onMemberAdd(ctx context.Context, rt *core.Runtime, ev *discordgo.GuildMemberAdd) {
	if ev == nil || ev.Member == nil || ev.User == nil {
		return
	}
	if rt.Cfg.Guild(ev.GuildID) != nil {
		recordHonorsAsync(ctx, rt, ev.GuildID, ev.User.ID, ev.Roles)
	}
	if len(rt.Cfg.Offices.Prerequisites) == 0 || rt.Cfg.Guild(ev.GuildID) == nil {
		return
	}
	orphans := rt.Policy.Orphaned(ev.Roles)
	if len(orphans) == 0 {
		return
	}
	go m.revokeOrphans(ctx, rt, ev.GuildID, ev.User.ID, orphans)
}

// revokeOrphans 收回前置组失效的职务组。任何失败都只记日志，不能让 bot 崩掉。
func (m *Module) revokeOrphans(ctx context.Context, rt *core.Runtime, guildID, userID string, orphans []string) {
	defer func() {
		if r := recover(); r != nil {
			rt.Log.Error("自动收回身份组时崩溃", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	if rt.Paused(ctx) {
		rt.Log.Info("bot 已暂停，跳过自动收回", "guild", guildID, "user", userID, "roles", orphans)
		return
	}

	for _, roleID := range orphans {
		key := inflightKey(guildID, userID, roleID)
		if !m.busy.start(key) {
			continue // 另一个事件正在处理同一个组
		}
		m.revokeOne(ctx, rt, guildID, userID, roleID)
		m.busy.done(key)
	}
}

func (m *Module) revokeOne(ctx context.Context, rt *core.Runtime, guildID, userID, roleID string) {
	revokeOrphan(ctx, rt, guildID, userID, roleID, false, true)
}

// revokeResult 收回一个组的结果（补扫统计用）。
type revokeResult int

const (
	revokeSkipped revokeResult = iota // 再查一次发现不用收了（组已经没了、前置组回来了、人走了）
	revokeDone
	revokeFailed
)

// revokeOrphan 收回一个前置组失效的组。sweep＝定时补扫调用（数据库日志、Discord 审计日志里注明补扫，
// 查成员失败也记一条数据库日志方便查）。loud＝私信本人、按领取规则公示、往日志频道写一行：
// 事件触发的收回都是 loud；补扫 quiet 时不 loud，最后只发一条汇总。
func revokeOrphan(ctx context.Context, rt *core.Runtime, guildID, userID, roleID string, sweep, loud bool) revokeResult {
	// 事件可能乱序或过时（补扫列出来的名单也可能过时了）：动手前实时再查一次，确认这个组确实还在、前置组确实没了。
	mem, err := rt.Member(ctx, guildID, userID)
	if err != nil {
		rt.Log.Warn("自动收回：查成员失败", "guild", guildID, "user", userID, "err", err)
		if sweep {
			_ = rt.Store.Log(ctx, core.NewID(), "", "auto_role_revoke_failed", map[string]any{
				"guild_id": guildID, "user_id": userID, "role_id": roleID, "sweep": true, "error": "查成员失败：" + err.Error()})
		}
		return revokeFailed
	}
	if mem == nil || !slices.Contains(rt.Policy.Orphaned(mem.Roles), roleID) {
		return revokeSkipped
	}

	id := core.NewID()
	prereqs := rt.Cfg.Offices.Prerequisites[roleID]
	detail := map[string]any{"guild_id": guildID, "user_id": userID, "role_id": roleID, "prerequisites": prereqs}
	note := autoRevokeNote
	if sweep {
		detail["sweep"] = true
		note = autoRevokeNote + "（定时补扫）"
	}

	err = rt.S.GuildMemberRoleRemove(guildID, userID, roleID,
		discordgo.WithContext(ctx),
		discordgo.WithAuditLogReason(auditReason(id, "系统自动", note)))
	if err != nil {
		rt.Log.Warn("自动收回身份组失败", "guild", guildID, "user", userID, "role", roleID, "sweep", sweep, "err", err)
		detail["error"] = err.Error()
		_ = rt.Store.Log(ctx, id, "", "auto_role_revoke_failed", detail)
		if loud {
			rt.Audit(guildID, autoAuditLine(id, userID, roleID, prereqs, err))
		}
		return revokeFailed
	}

	_ = rt.Store.Log(ctx, id, "", "auto_role_revoke", detail)
	if !loud {
		return revokeDone
	}
	rt.Audit(guildID, autoAuditLine(id, userID, roleID, prereqs, nil))
	n := notice{
		Kind: noticeAuto, UserID: userID, RoleID: roleID, ActionID: id, Prereqs: prereqs,
		RoleName: roleName(rt, guildID, roleID), GuildName: guildName(rt, guildID),
	}
	announceNotice(rt, guildID, n)
	rt.DM(userID, n.dm())
	return revokeDone
}

// autoAuditLine 自动收回写到操作日志频道的一行。
func autoAuditLine(id, userID, roleID string, prereqs []string, err error) string {
	head := "🔄 **自动收回身份组**"
	if err != nil {
		head = "⚠️ **自动收回身份组失败**"
	}
	s := fmt.Sprintf("%s · 对象 <@%s> · 身份组 <@&%s> · 原因：%s", head, userID, roleID, autoRevokeNote)
	if len(prereqs) > 0 {
		s += "（前置组：" + mentionRoles(prereqs) + "）"
	}
	s += " · 编号 `" + id + "`"
	if err != nil {
		s += "\n错误：" + err.Error()
	}
	return s
}
