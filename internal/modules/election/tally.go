package election

import (
	"math"
	"sort"
)

// 计票规则：
//
//	得票率_i = 该候选票数_i / 该类总票数（所有选择次数之和）
//	最终得分_i = (w民 × 大众得票率_i + w管 × 管理得票率_i) / (启用项的权重之和)
//	  · 只启用一种时该种占 100%
//	排名降序取前「空位数」名当选；并列按 tie_break 那一类的得票率高者优先。
//	两项都完全相同、而且这一组正好跨在录取线上时，规则已经分不出胜负：整组标成平票，
//	一律不自动当选，交给管理人工裁定（不按名单顺序偷偷定谁当选）。

// Result 一个候选人的计票结果。
type Result struct {
	UserID      string
	PublicVotes int
	AdminVotes  int
	PublicShare float64 // 0~1
	AdminShare  float64 // 0~1
	FinalScore  float64 // 0~1
	Rank        int     // 从 1 起
	Elected     bool
	// Tied 和别人完全平票、而且这组人跨在录取线上：待人工裁定（此时 Elected 恒为 false）。
	Tied bool
}

// 得票率是除出来的浮点数，用容差比较，避免 1e-17 级的误差被当成分出了高下。
const eps = 1e-9

func near(a, b float64) bool { return math.Abs(a-b) < eps }

// effectiveWeights 启用项的实际权重；启用项权重和为 0 时按启用项均分（避免除零）。
func effectiveWeights(r *Round) (wp, wa, total float64) {
	if r.EnablePublic {
		wp = r.WeightPublic
	}
	if r.EnableAdmin {
		wa = r.WeightAdmin
	}
	total = wp + wa
	if total <= 0 {
		wp, wa = 0, 0
		if r.EnablePublic {
			wp = 1
		}
		if r.EnableAdmin {
			wa = 1
		}
		total = wp + wa
		if total == 0 {
			total = 1
		}
	}
	return wp, wa, total
}

// ComputeResults 算一场的排名和当选者。candidates 是本场有效候选人（没被打回的自荐，按报名先后）。
func ComputeResults(r *Round, candidates []string, pub, adm Tally) []Result {
	wp, wa, total := effectiveWeights(r)
	out := make([]Result, 0, len(candidates))
	for _, id := range candidates {
		res := Result{UserID: id, PublicVotes: pub.Counts[id], AdminVotes: adm.Counts[id]}
		if pub.TotalVotes > 0 {
			res.PublicShare = float64(res.PublicVotes) / float64(pub.TotalVotes)
		}
		if adm.TotalVotes > 0 {
			res.AdminShare = float64(res.AdminVotes) / float64(adm.TotalVotes)
		}
		res.FinalScore = (wp*res.PublicShare + wa*res.AdminShare) / total
		out = append(out, res)
	}
	tieShare := func(x Result) float64 {
		if r.TieBreak == TieAdmin {
			return x.AdminShare
		}
		return x.PublicShare
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !near(a.FinalScore, b.FinalScore) {
			return a.FinalScore > b.FinalScore
		}
		if !near(tieShare(a), tieShare(b)) {
			return tieShare(a) > tieShare(b)
		}
		return false
	})
	for i := range out {
		out[i].Rank = i + 1
		out[i].Elected = i < r.VacancyCount
	}
	for start := 0; start < len(out); {
		end := start + 1
		for end < len(out) && near(out[end].FinalScore, out[start].FinalScore) && near(tieShare(out[end]), tieShare(out[start])) {
			end++
		}
		if start < r.VacancyCount && end > r.VacancyCount {
			for i := start; i < end; i++ {
				out[i].Tied = true
				out[i].Elected = false
			}
		}
		start = end
	}
	return out
}

// TieInfo 待裁定的候选人，以及他们争的剩余名额数。
func TieInfo(vacancy int, results []Result) (tied []Result, seats int) {
	elected := 0
	for _, x := range results {
		if x.Tied {
			tied = append(tied, x)
		}
		if x.Elected {
			elected++
		}
	}
	return tied, vacancy - elected
}

// Winners 当选者 ID。
func Winners(results []Result) []string {
	var out []string
	for _, x := range results {
		if x.Elected {
			out = append(out, x.UserID)
		}
	}
	return out
}

// noVotesAtAll 全场一票没有（这时说「大家平票」容易误解，换个说法）。
func noVotesAtAll(results []Result) bool {
	for _, x := range results {
		if x.PublicVotes > 0 || x.AdminVotes > 0 {
			return false
		}
	}
	return true
}

// ApplyTieRuling 人工裁定：平票组里被点名的当选、其余落选，清掉平票标记。
// picks 必须都在平票组里、人数不超过剩余名额（少选＝名额空缺，也是合法裁定）。返回错误文案。
func ApplyTieRuling(vacancy int, results []Result, picks []string) ([]Result, string) {
	tied, seats := TieInfo(vacancy, results)
	if len(tied) == 0 {
		return nil, "本场没有平票需要裁定，直接用 `/募选管理 公示` 即可。"
	}
	in := map[string]bool{}
	for _, x := range tied {
		in[x.UserID] = true
	}
	var chosen, outsiders []string
	seen := map[string]bool{}
	for _, p := range picks {
		if seen[p] {
			continue
		}
		seen[p] = true
		if in[p] {
			chosen = append(chosen, p)
		} else {
			outsiders = append(outsiders, p)
		}
	}
	if len(outsiders) > 0 {
		return nil, mentionJoin(outsiders) + " 不在平票名单里，无法指定。本场平票的是：" + mentionJoin(ids(tied)) + "。"
	}
	if len(chosen) > seats {
		return nil, "只剩 " + itoa(seats) + " 个名额，最多指定 " + itoa(seats) + " 人。"
	}
	picked := map[string]bool{}
	for _, c := range chosen {
		picked[c] = true
	}
	out := append([]Result(nil), results...)
	for i := range out {
		if out[i].Tied {
			out[i].Elected = picked[out[i].UserID]
			out[i].Tied = false
		}
	}
	return out, ""
}

func ids(rs []Result) []string {
	out := make([]string, len(rs))
	for i, x := range rs {
		out[i] = x.UserID
	}
	return out
}
