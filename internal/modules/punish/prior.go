package punish

// 处罚时对方已经在禁言/警告中的提醒：禁言和警告不会叠加，再罚一次不会把时长加起来。
//
// bot 的规则：禁言和警告都不叠加。
//   - 禁言：DC 只有一个结束时间；新禁言比原来的短就保留原来的，长就从现在起改成新的结束时间。
//   - 警告：每次一条记录、各自到期；警告身份组到最后一条到期才摘。
//
// 所以要「累加」必须自己把时长加起来填。确认卡和执行回执都把对方现在的处罚写出来，免得以为叠加了。

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// priorState 对方在这个服务器上现在的禁言/警告。零值表示没有。
type priorState struct {
	MuteUntil time.Time
	WarnUntil time.Time // 本 bot 记录里最晚到期的有效警告
	Forever   bool      // 有不到期的警告
	WarnRole  bool      // 有警告身份组但本 bot 没有有效记录（别的 bot 加的）
}

// lookupPrior 查对方现在的禁言（DC 实时）和警告（处罚记录+身份组）。查不到就当没有。
func lookupPrior(ctx context.Context, rt *core.Runtime, gid, uid string, now time.Time) priorState {
	var p priorState
	var m *discordgo.Member
	if rt.S != nil {
		if mm, err := rt.Member(ctx, gid, uid); err == nil {
			m = mm
		}
	}
	if m != nil && m.CommunicationDisabledUntil != nil && m.CommunicationDisabledUntil.After(now) {
		p.MuteUntil = *m.CommunicationDisabledUntil
	}
	if rt.Store != nil {
		from := []string{gid}
		if rt.Cfg != nil {
			from = warnGuilds(rt, gid) // 警告两边同步，另一个服务器发的也算
		}
		if list, err := rt.Store.ListPunishments(ctx, uid, 50); err == nil {
			for _, q := range list {
				if q.Kind != "warn" || !slices.Contains(from, q.GuildID) || store.IsHistorySource(q.Source) || !q.RevokedAt.IsZero() || !q.LiftedAt.IsZero() {
					continue
				}
				if q.ExpiresAt.IsZero() {
					p.Forever = true
				} else if q.ExpiresAt.After(now) && q.ExpiresAt.After(p.WarnUntil) {
					p.WarnUntil = q.ExpiresAt
				}
			}
		}
	}
	if p.WarnUntil.IsZero() && !p.Forever && m != nil && rt.Cfg != nil {
		if g := rt.Cfg.Guild(gid); g != nil && g.Roles["warned"] != "" && slices.Contains(m.Roles, g.Roles["warned"]) {
			p.WarnRole = true
		}
	}
	return p
}

// priorNote 一句话写明对方已在处罚中、这次不叠加。kind 是这次的处罚种类，hasWarn 是禁言是否附加警告；没有要提醒的返回空。
func priorNote(p priorState, kind string, hasWarn bool) string {
	if kind != "timeout" && kind != "warn" {
		return ""
	}
	var parts []string
	if kind == "timeout" && !p.MuteUntil.IsZero() {
		parts = append(parts, fmt.Sprintf("禁言到 <t:%d:f>", p.MuteUntil.Unix()))
	}
	if kind == "warn" || hasWarn {
		switch {
		case p.Forever:
			parts = append(parts, "有永久警告")
		case !p.WarnUntil.IsZero():
			parts = append(parts, fmt.Sprintf("警告到 <t:%d:f>", p.WarnUntil.Unix()))
		case p.WarnRole:
			parts = append(parts, "有警告身份组（不是本 bot 加的，到期时间不明）")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "⚠️ 对方已在处罚中：" + strings.Join(parts, "、") + "。禁言和警告都不叠加，按结束得晚的那个算；要累加请把时长加起来再罚。"
}
