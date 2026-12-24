package rolesync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	pagePace = time.Second
	// warnRejoin 最近多久内（重新）加入过主服的人，警告组不摘：退服重进会丢掉主服的警告组，
	// 分服那边的可能才是对的。警告最长 60 天。
	warnRejoin = 60 * 24 * time.Hour
	seenBit    = uint64(1) << config.MaxRoleSyncPairs // 位图最高位：这个人也在主服
)

// api 用到的 Discord 接口。测试里换成假的。
type api interface {
	Roles(ctx context.Context, guildID string) ([]string, error)
	Page(ctx context.Context, guildID, after string) ([]*discordgo.Member, error)
	Member(ctx context.Context, guildID, userID string) (*discordgo.Member, error)
	Add(ctx context.Context, guildID, userID, roleID, reason string) error
	Remove(ctx context.Context, guildID, userID, roleID, reason string) error
}

type liveAPI struct{ rt *core.Runtime }

func (l liveAPI) Roles(ctx context.Context, guildID string) ([]string, error) {
	rs, err := l.rt.S.GuildRoles(guildID, discordgo.WithContext(ctx))
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out, err
}
func (l liveAPI) Page(ctx context.Context, guildID, after string) ([]*discordgo.Member, error) {
	return l.rt.MembersPage(ctx, guildID, after)
}
func (l liveAPI) Member(ctx context.Context, guildID, userID string) (*discordgo.Member, error) {
	return l.rt.Member(ctx, guildID, userID)
}
func (l liveAPI) Add(ctx context.Context, guildID, userID, roleID, reason string) error {
	return l.rt.S.GuildMemberRoleAdd(guildID, userID, roleID, discordgo.WithContext(ctx), core.AuditReason(reason))
}
func (l liveAPI) Remove(ctx context.Context, guildID, userID, roleID, reason string) error {
	return l.rt.S.GuildMemberRoleRemove(guildID, userID, roleID, discordgo.WithContext(ctx), core.AuditReason(reason))
}

// pairDiff 一对身份组的对照结果。
type pairDiff struct {
	Pair    config.RoleSyncPair
	Missing string   // 哪边的身份组不存在了；非空时这一对没有对照
	Same    int      // 两边都有的人数
	Add     []string // 主服有、分服没有（人在分服）
	Remove  []string // 分服有、主服没有（人在主服）
	Left    []string // 分服有，人已经不在主服
	Rejoin  []string // 只有警告组：分服有、主服没有，但最近重进过主服，要人看
}

func (d *pairDiff) drift() int { return len(d.Add) + len(d.Remove) }

// list 某个方向要动的人。
func (d *pairDiff) list(dir string) []string {
	switch dir {
	case dirAdd:
		return d.Add
	case dirRemove:
		return d.Remove
	case dirLeft:
		return d.Left
	}
	return nil
}

type result struct {
	At           time.Time
	Took         time.Duration
	Main, Target int // 列到的成员数（不含 bot）
	Diffs        []pairDiff
}

// rolesMissing 检查一对身份组两边是不是都还在。身份组被删时每个人都「没有」，照着修就会全体误摘，所以必须先查。
func rolesMissing(p config.RoleSyncPair, mainRoles, targetRoles []string) string {
	switch {
	case !slices.Contains(mainRoles, p.Main):
		return "主服的身份组不存在"
	case !slices.Contains(targetRoles, p.Target):
		return "分服的身份组不存在"
	}
	return ""
}

// eachMember 分页列出全服成员（跳过 bot）。中途失败、暂停、关闭都返回错误：名单不全时对照结果是错的，宁可不出。
func eachMember(ctx context.Context, a api, guildID string, paused func() bool, pace time.Duration, fn func(id uint64, m *discordgo.Member)) (int, error) {
	after, n := "", 0
	for {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		if paused() {
			return n, errors.New("bot 被暂停")
		}
		page, err := a.Page(ctx, guildID, after)
		if err != nil {
			return n, fmt.Errorf("列成员失败：%s", core.ExplainError(err))
		}
		for _, m := range page {
			if m == nil || m.User == nil || m.User.Bot {
				continue
			}
			id, err := strconv.ParseUint(m.User.ID, 10, 64)
			if err != nil {
				continue
			}
			n++
			fn(id, m)
		}
		if len(page) < core.MemberPageSize || page[len(page)-1].User == nil {
			return n, nil
		}
		after = page[len(page)-1].User.ID
		if !core.Sleep(ctx, pace) {
			return n, ctx.Err()
		}
	}
}

func maskOf(roles []string, bit map[string]uint64) uint64 {
	var m uint64
	for _, r := range roles {
		m |= bit[r]
	}
	return m
}

// scan 对照两边。先列分服，每人只记一个位图；再一页页列主服比对，不用把主服几十万人都留在内存里。
func scan(ctx context.Context, a api, mainID, targetID string, pairs []config.RoleSyncPair, paused func() bool, pace time.Duration, now time.Time) (*result, error) {
	mainRoles, err := a.Roles(ctx, mainID)
	if err != nil {
		return nil, fmt.Errorf("查主服身份组失败：%s", core.ExplainError(err))
	}
	targetRoles, err := a.Roles(ctx, targetID)
	if err != nil {
		return nil, fmt.Errorf("查分服身份组失败：%s", core.ExplainError(err))
	}
	res := &result{At: now, Diffs: make([]pairDiff, len(pairs))}
	mainBit, targetBit := map[string]uint64{}, map[string]uint64{}
	for i, p := range pairs {
		res.Diffs[i] = pairDiff{Pair: p, Missing: rolesMissing(p, mainRoles, targetRoles)}
		if res.Diffs[i].Missing == "" {
			mainBit[p.Main] |= 1 << i // 主服一个组可以对应分服多个
			targetBit[p.Target] |= 1 << i
		}
	}

	have := map[uint64]uint64{}
	res.Target, err = eachMember(ctx, a, targetID, paused, pace, func(id uint64, m *discordgo.Member) {
		have[id] = maskOf(m.Roles, targetBit)
	})
	if err != nil {
		return nil, fmt.Errorf("分服：%w", err)
	}
	res.Main, err = eachMember(ctx, a, mainID, paused, pace, func(id uint64, m *discordgo.Member) {
		t, ok := have[id]
		if !ok {
			return
		}
		have[id] = t | seenBit
		w := maskOf(m.Roles, mainBit)
		if t|w == 0 {
			return
		}
		for i := range res.Diffs {
			d, bit := &res.Diffs[i], uint64(1)<<i
			switch {
			case t&bit != 0 && w&bit != 0:
				d.Same++
			case w&bit != 0:
				d.Add = append(d.Add, m.User.ID)
			case t&bit != 0 && d.Pair.Warn && now.Sub(m.JoinedAt) < warnRejoin:
				d.Rejoin = append(d.Rejoin, m.User.ID)
			case t&bit != 0:
				d.Remove = append(d.Remove, m.User.ID)
			}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("主服：%w", err)
	}
	for id, t := range have {
		if t&seenBit != 0 || t == 0 {
			continue
		}
		for i := range res.Diffs {
			if t&(1<<i) != 0 {
				res.Diffs[i].Left = append(res.Diffs[i].Left, strconv.FormatUint(id, 10))
			}
		}
	}
	for i := range res.Diffs {
		slices.Sort(res.Diffs[i].Left)
	}
	res.Took = time.Since(now)
	return res, nil
}

// recheckMax 差异不多时逐个实时再查，去掉扫描那十几分钟里正常变动的人；多于这个数时个别变动不影响判断。
const recheckMax = 100

// recheck 实时复核补发、摘除名单。查不到的人留着（修复前还会再查）。
func recheck(ctx context.Context, a api, mainID, targetID string, res *result, pace time.Duration) {
	for i := range res.Diffs {
		d := &res.Diffs[i]
		for _, dir := range []string{dirAdd, dirRemove} {
			list := d.list(dir)
			if len(list) == 0 || len(list) > recheckMax {
				continue
			}
			kept := list[:0:0]
			for _, uid := range list {
				if !core.Sleep(ctx, pace) {
					return
				}
				if why, err := need(ctx, a, mainID, targetID, d.Pair, dir, uid, time.Now()); err != nil || why == "" {
					kept = append(kept, uid)
				}
			}
			if dir == dirAdd {
				d.Add = kept
			} else {
				d.Remove = kept
			}
		}
	}
}

// need 实时查两边，这个人现在还要不要动。返回空串＝要动，否则是不用动的原因。
func need(ctx context.Context, a api, mainID, targetID string, p config.RoleSyncPair, dir, uid string, now time.Time) (string, error) {
	mm, err := a.Member(ctx, mainID, uid)
	if err != nil {
		return "", err
	}
	tm, err := a.Member(ctx, targetID, uid)
	if err != nil {
		return "", err
	}
	if tm == nil {
		return "已经不在分服", nil
	}
	inMain := mm != nil && slices.Contains(mm.Roles, p.Main)
	inTarget := slices.Contains(tm.Roles, p.Target)
	switch dir {
	case dirAdd:
		if !inMain {
			return "主服没有这个组", nil
		}
		if inTarget {
			return "分服已经有了", nil
		}
	case dirRemove, dirLeft:
		if !inTarget {
			return "分服已经没有了", nil
		}
		if inMain {
			return "主服有这个组", nil
		}
		if (mm == nil) != (dir == dirLeft) {
			if mm == nil {
				return "已经不在主服", nil
			}
			return "又回到主服了", nil
		}
		if p.Warn && (mm == nil || now.Sub(mm.JoinedAt) < warnRejoin) {
			return "不在主服或最近重进过主服，警告可能还有效", nil
		}
	default:
		return "", fmt.Errorf("不认识的方向 %q", dir)
	}
	return "", nil
}
