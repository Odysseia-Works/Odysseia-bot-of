package archive

import (
	"sort"
	"strconv"
	"time"
)

// 这个文件只放纯逻辑：给定帖子列表和当前时间，算出要归档哪些、要保活哪些。
// 不碰 Discord、不碰数据库，方便单元测试。

// 默认值（配置里没填时使用），和 The Archive BOT 现在的设置一致。
const (
	DefaultInterval      = 15 * time.Minute
	DefaultInactiveAfter = 7 * 24 * time.Hour
	DefaultMaxActive     = 900
	DefaultKeepAlive     = 48 * time.Hour
)

// Thread 是规划时需要的帖子信息（已经从 Discord 的数据里整理好）。
type Thread struct {
	ID         string
	Name       string
	ParentID   string // 上级论坛或文字频道
	CategoryID string // 上级频道所在的类别，没有就空
	Pinned     bool   // 论坛帖带 pinned 标记
	Locked     bool
	LastActive time.Time // 最后活动时间，见 LastActivity
	// NoPerm bot 在上级频道里没有管理子区/读历史权限：不归档，但计入全服总数（和原 bot 一样占名额）。
	NoPerm bool
	// Fallback 帖子里没有消息，最后活动按建帖时间算。
	Fallback bool
}

// Reason 是归档原因。
type Reason int

const (
	// ReasonInactive 超过 InactiveAfter 没有动静。
	ReasonInactive Reason = iota + 1
	// ReasonOverCap 全服活跃帖超过 MaxActive，按最久没动静的挤掉。
	ReasonOverCap
)

func (r Reason) String() string {
	switch r {
	case ReasonInactive:
		return "长期无活动"
	case ReasonOverCap:
		return "全服活跃帖超上限"
	}
	return "未知"
}

// Params 是一次规划的参数。
type Params struct {
	Now           time.Time
	InactiveAfter time.Duration
	MaxActive     int
	// TriggerActive 触发线：扣掉长期无活动的之后，活跃帖超过它才开始按上限挤，一次挤回 MaxActive。
	// 不大于 MaxActive 时等于没有缓冲（一过 MaxActive 就挤）。
	TriggerActive int
	KeepAlive     time.Duration
	// Exclude 里的频道 ID、类别 ID（也可以直接是帖子 ID）下的帖子不归档。
	Exclude map[string]bool
	// LastBump 每个置顶帖上次被保活的时间（没有记录就不在 map 里）。
	LastBump map[string]time.Time

	// 以下照主服现在跑的 archive-bot 3 月版（350c684）。
	// InactiveOff 关掉「多少天没动静就归档」，只按上限挤。
	InactiveOff bool
	// Protected 新帖保护频道（按上级频道判断），ProtectNew 保护期：创建不满保护期的帖子不归档（仍计入总数）。
	Protected  map[string]bool
	ProtectNew time.Duration
	// Priority 优先归档频道（按上级频道判断）：超上限时这些帖子不看活跃度最先挤。
	Priority map[string]bool
}

// Planned 是一个要归档的帖子和原因。
type Planned struct {
	Thread
	Reason Reason
	// Priority 帖子在优先归档频道里（这种帖子归档前不发回顶消息）。
	Priority bool
}

// Plan 是一次规划的结果。
type Plan struct {
	// Archive 要归档的帖子，按最后活动时间从老到新排。
	Archive []Planned
	// KeepAlive 要保活的置顶帖。
	KeepAlive []Thread

	Total     int // 全服活跃帖总数（包括置顶、锁定、排除的）
	Pinned    int // 置顶帖数
	Locked    int // 锁定的非置顶帖数（不参与归档，但计入总数）
	Excluded  int // 在排除频道/类别里的非置顶、非锁定帖数（不参与归档，但计入总数）
	Protected int // 在新帖保护期内的帖子数（不参与归档，但计入总数）
	NoPerm    int // 没有权限的帖子数（不参与归档，但计入总数）

	// Candidates 参与归档规划的帖子（排序后），报告算「清理后可归档活跃帖分布」用。
	Candidates []Thread

	Inactive int // 因长期无活动要归档的数量
	OverCap  int // 因超上限要归档的数量
}

// withDefaults 把没填的参数换成默认值。
func (p Params) withDefaults() Params {
	if p.InactiveAfter <= 0 {
		p.InactiveAfter = DefaultInactiveAfter
	}
	if p.MaxActive <= 0 {
		p.MaxActive = DefaultMaxActive
	}
	if p.KeepAlive <= 0 {
		p.KeepAlive = DefaultKeepAlive
	}
	return p
}

// Trigger 实际生效的触发线：没设或不大于 MaxActive 时就是 MaxActive。
func (p Params) Trigger() int {
	if p.TriggerActive > p.MaxActive {
		return p.TriggerActive
	}
	return p.MaxActive
}

// Excluded 判断帖子是否落在排除名单里：帖子本身、上级论坛/频道、类别任一命中就算。
func Excluded(t Thread, exclude map[string]bool) bool {
	if len(exclude) == 0 {
		return false
	}
	for _, id := range []string{t.ID, t.ParentID, t.CategoryID} {
		if id != "" && exclude[id] {
			return true
		}
	}
	return false
}

// Compute 算出这一轮要归档哪些、要保活哪些。规则照 The Archive BOT（archive-bot 的 process_guild_threads）：
//
//  1. 置顶帖不归档。距离「最后活动」和「上次保活」中较晚的那个超过 KeepAlive 就保活一次。
//     置顶帖不管在不在排除名单里都保活（archive-bot 的保活也不看黑名单），排除名单只管「不归档」。
//  2. 锁定的帖子、排除名单里的帖子不归档，但都计入全服活跃总数。
//  3. 其余帖子中，最后活动早于 Now-InactiveAfter 的归档。
//  4. 总数减去第 3 步要归档的数量后如果还超过触发线（TriggerActive，没设就是 MaxActive），
//     从剩下的候选里按最后活动从老到新继续挑，直到降到 MaxActive（候选不够就挑完为止）。
//     触发线高于 MaxActive 就是缓冲：没过触发线不挤，过了一次挤回 MaxActive，免得每轮一过线就挤掉当天还活跃的帖子。
func Compute(threads []Thread, p Params) Plan {
	p = p.withDefaults()
	plan := Plan{Total: len(threads)}

	var candidates []Thread
	for _, t := range threads {
		switch {
		case t.Pinned:
			plan.Pinned++
			if needKeepAlive(t, p) {
				plan.KeepAlive = append(plan.KeepAlive, t)
			}
		case t.Locked:
			plan.Locked++
		case Excluded(t, p.Exclude):
			plan.Excluded++
		case t.NoPerm:
			plan.NoPerm++
		case isProtected(t, p):
			plan.Protected++
		default:
			candidates = append(candidates, t)
		}
	}

	// 优先归档频道的帖子排最前（archive-bot 3 月版：「已忽略活跃度优先处理」），
	// 其余从老到新排，时间相同按 ID 排，保证结果稳定。
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if pa, pb := p.Priority[a.ParentID], p.Priority[b.ParentID]; pa != pb {
			return pa
		}
		if !a.LastActive.Equal(b.LastActive) {
			return a.LastActive.Before(b.LastActive)
		}
		return idLess(a.ID, b.ID)
	})

	plan.Candidates = candidates
	cutoff := p.Now.Add(-p.InactiveAfter)
	picked := make([]bool, len(candidates))
	inactive := func(t Thread) bool { return !p.InactiveOff && t.LastActive.Before(cutoff) }
	for i, t := range candidates {
		if inactive(t) {
			picked[i] = true
			plan.Inactive++
		}
	}

	need := 0
	if remain := plan.Total - plan.Inactive; remain > p.Trigger() {
		need = remain - p.MaxActive
	}
	for i := range candidates {
		if need <= 0 {
			break
		}
		if picked[i] {
			continue
		}
		picked[i] = true
		plan.OverCap++
		need--
	}

	for i, t := range candidates {
		if !picked[i] {
			continue
		}
		r := ReasonOverCap
		if inactive(t) {
			r = ReasonInactive
		}
		plan.Archive = append(plan.Archive, Planned{Thread: t, Reason: r, Priority: p.Priority[t.ParentID]})
	}

	// 保活列表也排一下，方便看日志。
	sort.SliceStable(plan.KeepAlive, func(i, j int) bool { return idLess(plan.KeepAlive[i].ID, plan.KeepAlive[j].ID) })
	return plan
}

// isProtected 帖子在新帖保护频道里，且创建（帖子 ID 的雪花时间）还不满保护期。
func isProtected(t Thread, p Params) bool {
	if p.ProtectNew <= 0 || !p.Protected[t.ParentID] {
		return false
	}
	created, ok := SnowflakeTime(t.ID)
	if !ok {
		return false
	}
	return p.Now.Sub(created) < p.ProtectNew
}

// needKeepAlive 置顶帖从「最后活动」或「上次保活」（取较晚者）起已过 KeepAlive 就需要保活。
// 有人在帖子里说过话本身就重置了 Discord 的自动归档计时，所以这种情况下不用再顶。
func needKeepAlive(t Thread, p Params) bool {
	last := t.LastActive
	if b, ok := p.LastBump[t.ID]; ok && b.After(last) {
		last = b
	}
	return !p.Now.Before(last.Add(p.KeepAlive))
}

// Remaining 是归档成功 archived 个以后全服还剩多少活跃帖。
func (p Plan) Remaining(archived int) int { return p.Total - archived }

// ---- 时间 ----

// discordEpoch 是 Discord 雪花 ID 的纪元（2015-01-01 UTC，毫秒）。
const discordEpoch = 1420070400000

// SnowflakeTime 从雪花 ID 取出创建时间。不是合法 ID 返回零值和 false。
func SnowflakeTime(id string) (time.Time, bool) {
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil || n == 0 {
		return time.Time{}, false
	}
	ms := int64(n>>22) + discordEpoch
	return time.UnixMilli(ms).UTC(), true
}

// LastActivity 算帖子的最后活动时间：优先用 last_message_id 的雪花时间；
// 没有就用帖子创建时间（帖子 ID 的雪花时间）。两者取较晚的，防止 last_message_id 指向的是早于帖子的消息
// （比如文字频道里从一条旧消息开出来的帖子）。
func LastActivity(threadID, lastMessageID string) time.Time {
	created, _ := SnowflakeTime(threadID)
	if lastMessageID == "" {
		return created
	}
	last, ok := SnowflakeTime(lastMessageID)
	if !ok || last.Before(created) {
		return created
	}
	return last
}

// idLess 按雪花 ID 数值比较（长度不同时短的小）。
func idLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// ---- 最后活跃时间分布（报告用） ----

// DistBuckets 分布的分档（上界，含边界，和原 bot 的 <=1 / <=3 / <=7 天一样）。最后一档是「更早」。
var DistBuckets = []struct {
	Label string
	Upper time.Duration
}{
	{"<24h", 24*time.Hour + 1},
	{"1~3天", 3*24*time.Hour + 1},
	{"3~7天", 7*24*time.Hour + 1},
	{">7天", 0},
}

// Distribution 每档的帖子数（不含置顶帖）。
type Distribution []int

// Distribute 按最后活跃时间分档统计非置顶帖子。
func Distribute(threads []Thread, now time.Time) Distribution {
	d := make(Distribution, len(DistBuckets))
	for _, t := range threads {
		if t.Pinned {
			continue
		}
		age := now.Sub(t.LastActive)
		k := len(DistBuckets) - 1
		for i, b := range DistBuckets {
			if b.Upper > 0 && age < b.Upper {
				k = i
				break
			}
		}
		d[k]++
	}
	return d
}

// Total 分布里的帖子总数。
func (d Distribution) Total() int {
	n := 0
	for _, v := range d {
		n += v
	}
	return n
}
