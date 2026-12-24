package invitelog

import (
	"sort"
	"time"
)

// Discord 不会告诉 bot 新成员是用哪个邀请链接进来的，只能自己对账：
// 记住每个链接已经用了几次，有人进服时再读一遍，哪个链接的次数涨了就是哪个。
// 这个文件只管对账（纯内存、不碰 Discord 和数据库），方便单独测试。

// inviteInfo 是一个邀请链接当下的样子。
type inviteInfo struct {
	Code        string
	Uses        int
	MaxUses     int // 0＝不限次数
	InviterID   string
	InviterName string
	ExpiresAt   time.Time // 零值＝不过期
}

// snapshot 是某一刻读到的全部邀请链接和服务器专属链接（vanity）的使用次数。
type snapshot struct {
	Invites    map[string]inviteInfo
	VanityCode string // 没有专属链接或者没读到时为空
	VanityUses int
}

// 成员是怎么进来的。
const (
	srcInvite  = "invite"  // 普通邀请链接
	srcVanity  = "vanity"  // 服务器专属链接
	srcUnknown = "unknown" // 没对上
	srcBot     = "bot"     // 机器人，由管理员授权添加
)

// hit 是对账结果：一位新成员用的链接。
type hit struct {
	Source      string
	Code        string
	InviterID   string
	InviterName string
	VanityUses  int
	// Guess 同一时间有多人用不同的链接进服，谁用了哪个分不清，这一条是按顺序配的。
	Guess bool
}

func (h hit) key() string { return h.Source + ":" + h.Code }

// unit 是「某个链接多用了一次」，等着配给一位新成员。
type unit struct {
	hit  hit
	at   time.Time
	weak bool // 不是次数涨了，而是「限次数的链接用完消失了」推出来的，排在后面用
	mix  bool // 上一轮和别的链接混在一起没分清，剩下的这份也算猜的
}

const (
	// unitTTL 多出来的使用次数留多久：进服事件一般几秒内就到，过了这个时间还没人认领就作废，
	// 免得配给很久以后进来的人。
	unitTTL = 90 * time.Second
	// maxUnitsPerCode 一次对账里同一个链接最多算涨这么多次，防止读到异常数字时灌满。
	maxUnitsPerCode = 200
	// maxWeakPerCode 用完消失的链接最多推出这么多次。
	maxWeakPerCode = 5
)

// tracker 记着一个服务器上次读到的邀请链接，和还没配出去的使用次数。只在这个服务器的处理协程里用，不加锁。
type tracker struct {
	have bool
	snap snapshot
	pool []unit
}

// reset 丢掉记着的东西（断线重连后中间可能漏了进服事件，旧的对不上了），下次 observe 重新打底。
func (t *tracker) reset() {
	t.have = false
	t.snap = snapshot{}
	t.pool = nil
}

// add 记下一个刚建的邀请链接（收到「邀请创建」事件时）。只用一次的链接可能在下次读列表前就用完消失了，
// 不提前记下就对不上。
func (t *tracker) add(inv inviteInfo) {
	if !t.have || inv.Code == "" {
		return
	}
	if _, ok := t.snap.Invites[inv.Code]; !ok {
		t.snap.Invites[inv.Code] = inv
	}
}

// codesOf 这位邀请人现在有哪些链接。
func (t *tracker) codesOf(inviterID string) []string {
	if inviterID == "" {
		return nil
	}
	var out []string
	for code, inv := range t.snap.Invites {
		if inv.InviterID == inviterID {
			out = append(out, code)
		}
	}
	sort.Strings(out)
	return out
}

// observe 拿新读到的和上次的比，把涨出来的次数放进待配的池子。第一次（或 reset 之后）只打底，不算涨。
func (t *tracker) observe(cur snapshot, now time.Time) {
	if cur.Invites == nil {
		cur.Invites = map[string]inviteInfo{}
	}
	if !t.have {
		t.have, t.snap, t.pool = true, cur, nil
		return
	}
	prev := t.snap
	// 专属链接这次没读到（接口偶尔出错）：沿用上次的数，下次读到再算
	if cur.VanityCode == "" {
		cur.VanityCode, cur.VanityUses = prev.VanityCode, prev.VanityUses
	}
	codes := make([]string, 0, len(cur.Invites))
	for c := range cur.Invites {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	for _, c := range codes {
		inv := cur.Invites[c]
		d := inv.Uses - prev.Invites[c].Uses // 上次没有的链接当 0 次
		for i := 0; i < d && i < maxUnitsPerCode; i++ {
			t.pool = append(t.pool, unit{at: now, hit: hit{Source: srcInvite, Code: c, InviterID: inv.InviterID, InviterName: inv.InviterName}})
		}
	}
	if cur.VanityCode != "" && cur.VanityCode == prev.VanityCode {
		d := cur.VanityUses - prev.VanityUses
		for i := 0; i < d && i < maxUnitsPerCode; i++ {
			t.pool = append(t.pool, unit{at: now, hit: hit{Source: srcVanity, Code: cur.VanityCode, VanityUses: cur.VanityUses}})
		}
	}
	// 上次有、这次没了的限次数链接：很可能是刚好用完被 Discord 删掉了（也可能是被人撤销，所以排在后面）
	gone := make([]string, 0)
	for c := range prev.Invites {
		if _, ok := cur.Invites[c]; !ok {
			gone = append(gone, c)
		}
	}
	sort.Strings(gone)
	for _, c := range gone {
		inv := prev.Invites[c]
		if inv.MaxUses <= 0 || inv.Uses >= inv.MaxUses {
			continue
		}
		if !inv.ExpiresAt.IsZero() && !inv.ExpiresAt.After(now) {
			continue // 到期自己没的
		}
		for i := 0; i < inv.MaxUses-inv.Uses && i < maxWeakPerCode; i++ {
			t.pool = append(t.pool, unit{at: now, weak: true, hit: hit{Source: srcInvite, Code: c, InviterID: inv.InviterID, InviterName: inv.InviterName}})
		}
	}
	t.snap = cur
}

// claim 给 n 位新成员各配一个链接，配不上的是 unknown。
func (t *tracker) claim(n int, now time.Time) []hit {
	fresh := t.pool[:0]
	for _, u := range t.pool {
		if now.Sub(u.at) <= unitTTL {
			fresh = append(fresh, u)
		}
	}
	t.pool = fresh
	var strong, weak []int
	for i, u := range t.pool {
		if u.weak {
			weak = append(weak, i)
		} else {
			strong = append(strong, i)
		}
	}
	// 先用「次数涨了」的；不够才用「用完消失」推出来的
	cand := strong
	if len(strong) < n {
		cand = append(append([]int{}, strong...), weak...)
	}
	distinct := map[string]bool{}
	for _, i := range cand {
		distinct[t.pool[i].hit.key()] = true
	}
	mixed := len(distinct) > 1
	out := make([]hit, 0, n)
	used := map[int]bool{}
	for k := 0; k < n; k++ {
		if k >= len(cand) {
			out = append(out, hit{Source: srcUnknown})
			continue
		}
		u := t.pool[cand[k]]
		used[cand[k]] = true
		h := u.hit
		h.Guess = mixed || u.mix
		out = append(out, h)
	}
	rest := make([]unit, 0, len(t.pool))
	for i, u := range t.pool {
		if used[i] {
			continue
		}
		if mixed {
			u.mix = true
		}
		rest = append(rest, u)
	}
	t.pool = rest
	return out
}
