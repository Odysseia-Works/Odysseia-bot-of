package roles

// 现任记录和 Discord 上的实际身份组对账。
//
// 用本 bot 摘组时会当场结束发放记录；但组也可能是别的 bot 摘的、管理在 Discord 里手动摘的（比如中层升了管理）、
// 或者人退了服。记录没跟着结束的话，任期问询还会去问一个早就卸任的人，名额也一直占着。两处补上：
//
//	成员更新 / 离开事件  丢了组的，等 staleGrace 再实时查一次，确实没有就结束记录
//	每小时对账          有名额上限、到期或任期的组逐条查，补上 bot 不在线、暂停时漏掉的
//
// 只改自己的记录，不动身份组、不私信、不公示（组早就没了，摘的人自己会公示）。

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// staleGrace 看到丢组以后等多久再核实：让本 bot 自己的卸任、撤职流程先记下真正的原因，也放过「摘了马上又加回」。
var staleGrace = time.Minute

// trackedRoles 要对账的组：有名额上限的，加上有到期或任期的（荣誉组没有期限，不算）。
func trackedRoles(rules map[string]config.RoleApply, honor func(string) bool) []string {
	var out []string
	for id, r := range rules {
		if r.MaxMembers > 0 || ((r.ExpireAfter > 0 || r.Term != nil) && !honor(id)) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// missingGrants 这些现任记录里，roles 里已经没有对应身份组的（只看 tracked 里的组）。
func missingGrants(grants []store.RoleGrant, tracked, roles []string) []store.RoleGrant {
	var out []store.RoleGrant
	for _, g := range grants {
		if slices.Contains(tracked, g.RoleID) && !slices.Contains(roles, g.RoleID) {
			out = append(out, g)
		}
	}
	return out
}

func trackedNow(ctx context.Context, rt *core.Runtime) []string {
	return trackedRoles(rulesOf(rt), func(id string) bool { return rt.IsHonor(ctx, id) })
}

// endStaleGrant 实时查一次，人不在服务器或者没有这个组就结束记录。查不到成员（接口出错）时不动，下次再说。
func endStaleGrant(ctx context.Context, rt *core.Runtime, g store.RoleGrant) bool {
	mem, err := rt.Member(ctx, g.GuildID, g.UserID)
	if err != nil || stillHolds(mem, g.RoleID) {
		return false
	}
	ok, err := rt.Store.EndGrantByID(ctx, g.ID, "sync_missing_role", time.Now())
	if err != nil {
		rt.Log.Warn("结束发放记录失败", "grant", g.ID, "err", err)
		return false
	}
	if ok {
		_ = rt.Store.Log(ctx, "", "", "grant_sync_missing_role", map[string]any{"grant": g.ID, "guild_id": g.GuildID, "user_id": g.UserID, "role_id": g.RoleID})
	}
	return ok
}

// onRolesLost 成员更新、离开事件里调（离开时 roles 传 nil）。不在事件线程里等。
func (m *Module) onRolesLost(ctx context.Context, rt *core.Runtime, guildID, userID string, roles []string) {
	g := rt.Cfg.PrimaryGuild()
	if g == nil || g.ID != guildID {
		return
	}
	rt.Go("roles:现任记录对账", func() {
		tracked := trackedNow(ctx, rt)
		if len(tracked) == 0 {
			return
		}
		grants, err := rt.Store.UserGrants(ctx, guildID, userID)
		if err != nil || len(missingGrants(grants, tracked, roles)) == 0 {
			return
		}
		key := inflightKey(guildID, userID, "stale")
		if !m.busy.start(key) {
			return // 已经有一次在等着核实
		}
		defer m.busy.done(key)
		select {
		case <-ctx.Done():
			return
		case <-time.After(staleGrace):
		}
		if rt.Paused(ctx) {
			return // 恢复后由每小时对账补上
		}
		// 等的这段时间记录可能已经结束、也可能又丢了别的组：重新列一遍，逐条实时核实
		grants, err = rt.Store.UserGrants(ctx, guildID, userID)
		if err != nil {
			return
		}
		var ended []store.RoleGrant
		for _, gr := range missingGrants(grants, tracked, nil) {
			if endStaleGrant(ctx, rt, gr) {
				ended = append(ended, gr)
			}
		}
		reportStale(rt, guildID, ended)
	})
}

// reconcileGrants 每小时对账：现任记录里的人如果已经不在服务器、或者身份组已经被别的途径摘掉，就结束这条记录。
func reconcileGrants(ctx context.Context, rt *core.Runtime) {
	g := rt.Cfg.PrimaryGuild()
	if g == nil {
		return
	}
	grants, err := rt.Store.GrantsOfRoles(ctx, g.ID, trackedNow(ctx, rt))
	if err != nil {
		rt.Log.Warn("查发放记录失败", "err", err)
		return
	}
	var ended []store.RoleGrant
	for _, gr := range grants {
		if ctx.Err() != nil || rt.Paused(ctx) {
			break
		}
		if endStaleGrant(ctx, rt, gr) {
			ended = append(ended, gr)
		}
	}
	reportStale(rt, g.ID, ended)
}

// reportStale 结束了记录就往日志频道写一条，并刷新面板上的现任人数。
func reportStale(rt *core.Runtime, guildID string, ended []store.RoleGrant) {
	if len(ended) == 0 {
		return
	}
	rt.Audit(guildID, staleText(ended))
	pokePanels()
}

func staleText(ended []store.RoleGrant) string {
	const show = 25 // 再多就超过一条消息的长度了
	var b strings.Builder
	fmt.Fprintf(&b, "🗓️ **现任记录已结束** · %d条 · 本人已经没有对应的身份组，以后不再问留任", len(ended))
	for n, g := range ended {
		if n == show {
			fmt.Fprintf(&b, "\n……另外%d条见数据库日志", len(ended)-show)
			break
		}
		fmt.Fprintf(&b, "\n<@%s> · <@&%s>", g.UserID, g.RoleID)
	}
	return b.String()
}
