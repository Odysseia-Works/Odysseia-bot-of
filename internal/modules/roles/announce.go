package roles

import (
	"context"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// announceNotice 按这个组的领取规则发公示（每个组可以关掉公示、单独指定频道）：
//   - announce 不写：发到服务器配置的任命公示频道（appoint）；
//   - announce: off：不公示（私信、日志照常）；
//   - announce: 某频道：发到那个频道。
//
// 职务组（分类「中层」，或者没有领取规则、经 /职务 任命的）标题叫「任命/卸任公示」，其他组叫「身份组领取/卸下」。
func announceNotice(rt *core.Runtime, guildID string, n notice) {
	// 荣誉身份组领取、卸下都不公示，私信、日志照常
	if rt.IsHonor(context.Background(), n.RoleID) {
		return
	}
	r := rt.Cfg.ApplyRule(n.RoleID)
	n.Plain = r != nil && r.CategoryOf() != "中层"
	switch ch := announceTarget(r); ch {
	case config.AnnounceOff:
		return
	case "":
		rt.Announce(guildID, "appoint", n.embed())
	default:
		rt.AnnounceTo(ch, n.embed())
	}
}

func announceTarget(r *config.RoleApply) string {
	if r == nil {
		return ""
	}
	return r.Announce
}
