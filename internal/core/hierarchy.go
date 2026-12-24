package core

import (
	"fmt"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// 这些动作 Discord 会检查 bot 的身份组是否比对方高。
var hierarchyKinds = map[string]bool{
	"timeout": true, "untimeout": true, "warn": true, "ban": true, "ban_request": true, "kick": true,
	"qa_timeout": true, "qa_warn": true, "qa_ban": true,
	"role_add": true, "role_remove": true, "role_claim": true, "role_unclaim": true, "role_panel": true,
}

// botHierarchyProblem 提前检查 bot 自己的身份组够不够高，免得点了确认才报错。
// 只用网关缓存里的身份组和服务器信息；查不到就不拦，交给 Discord 判断。
func (rt *Runtime) botHierarchyProblem(guildID, kind string, req policy.Request) string {
	if !hierarchyKinds[kind] || rt.S.State == nil || rt.S.State.User == nil {
		return ""
	}
	g, err := rt.S.State.Guild(guildID)
	if err != nil || g == nil {
		return ""
	}
	pos := map[string]int{}
	name := map[string]string{}
	for _, r := range g.Roles {
		pos[r.ID] = r.Position
		name[r.ID] = r.Name
	}
	top := func(roles []string) (int, string) {
		best, id := 0, ""
		for _, r := range roles {
			if p, ok := pos[r]; ok && p > best {
				best, id = p, r
			}
		}
		return best, id
	}
	botMember, err := rt.S.State.Member(guildID, rt.S.State.User.ID)
	if err != nil || botMember == nil {
		m, err2 := rt.S.GuildMember(guildID, rt.S.State.User.ID)
		if err2 != nil {
			return ""
		}
		botMember = m
	}
	botTop, botTopID := top(botMember.Roles)
	for _, t := range req.Targets {
		if t.UserID == g.OwnerID {
			return "对方是服务器所有者，bot 动不了他"
		}
		if p, id := top(t.RoleIDs); id != "" && p >= botTop {
			return fmt.Sprintf("<@%s> 有「%s」，排得不比 bot 的「%s」低，bot 动不了他。要把 bot 的身份组拖到「%s」上面才行", t.UserID, name[id], name[botTopID], name[id])
		}
	}
	if req.RoleID != "" {
		if p, ok := pos[req.RoleID]; ok && p >= botTop {
			return fmt.Sprintf("「%s」排得不比 bot 的「%s」低，bot 发不了这个组。要把 bot 的身份组拖到它上面才行", name[req.RoleID], name[botTopID])
		}
	}
	return ""
}
