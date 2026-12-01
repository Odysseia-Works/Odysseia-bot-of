package roles

// 领取规则：每个可领取身份组一条，存在数据库 role_rules 里（管理可以在 /领取面板 设置 里改、加、停用）。
// 配置文件的 role_apply 只当初始值：启动时库里没有的组按配置导入；从配置导入、没人改过的组跟着配置变；
// 管理改过的组不再被配置覆盖，和配置不一样时在日志里提示。
//
// 运行时都从这里的内存副本读（ruleOf / ruleIDs），改了规则就重新载入。还没载入（单元测试、数据库出错）时
// 退回配置文件里的 role_apply。

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

type ruleSet struct {
	mu       sync.RWMutex
	loaded   bool
	m        map[string]config.RoleApply
	channels map[string]bool // 要统计活跃度的频道
}

var registry = &ruleSet{}

// rulesOf 现在生效的全部规则（副本）。
func rulesOf(rt *core.Runtime) map[string]config.RoleApply {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	src := registry.m
	if !registry.loaded {
		src = rt.Cfg.RoleApply
	}
	out := make(map[string]config.RoleApply, len(src))
	honor := rt.HonorRoles(context.Background())
	for k, v := range src {
		if slices.Contains(honor, k) {
			v.NoExit = true
		}
		out[k] = v
	}
	return out
}

// ruleOf 一个组现在生效的规则；没有（或停用了）返回 nil。
func ruleOf(rt *core.Runtime, roleID string) *config.RoleApply {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	var r *config.RoleApply
	if !registry.loaded {
		r = rt.Cfg.ApplyRule(roleID)
	} else if v, ok := registry.m[roleID]; ok {
		r = &v
	}
	// 荣誉组一律不能自己退出（不管规则里怎么写）
	if r != nil && rt.IsHonor(context.Background(), roleID) {
		r.NoExit = true
	}
	return r
}

// ruleIDs 全部有规则的组。
func ruleIDs(rt *core.Runtime) []string {
	m := rulesOf(rt)
	out := make([]string, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// monitored 这个频道要不要统计活跃度（每条消息都会问，只查内存）。
func monitored(rt *core.Runtime, channelID string) bool {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	if registry.loaded {
		return registry.channels[channelID]
	}
	return slices.Contains(rt.Cfg.ActivityChannels(), channelID)
}

func (s *ruleSet) set(m map[string]config.RoleApply) {
	ch := map[string]bool{}
	for _, r := range m {
		if r.Activity != nil {
			for _, c := range r.Activity.Channels {
				ch[c] = true
			}
		}
	}
	s.mu.Lock()
	s.m, s.channels, s.loaded = m, ch, true
	s.mu.Unlock()
}

// seedJSON 配置文件里的规则换成存库用的 JSON。
func seedJSON(rules map[string]config.RoleApply) map[string][]byte {
	out := map[string][]byte{}
	for id, r := range rules {
		b, _ := json.Marshal(r)
		out[id] = b
	}
	return out
}

// decodeRule 读库里的一条规则并补默认值。有问题返回问题列表（这条规则不生效）。
func decodeRule(roleID string, raw []byte) (config.RoleApply, []string) {
	var r config.RoleApply
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, []string{"读不出规则：" + err.Error()}
	}
	return r, config.NormalizeRule(roleID, &r, "规则")
}

// loadRules 用配置初始化数据库里的规则，再把启用中的规则读进内存。
func loadRules(ctx context.Context, rt *core.Runtime) error {
	rep, err := rt.Store.SeedRoleRules(ctx, seedJSON(rt.Cfg.RoleApply), time.Now())
	if err != nil {
		return fmt.Errorf("初始化领取规则失败：%w", err)
	}
	if len(rep.Added)+len(rep.Updated) > 0 {
		rt.Log.Info("领取规则按配置文件导入/更新", "added", rep.Added, "updated", rep.Updated)
	}
	if len(rep.Diverged) > 0 {
		names := make([]string, len(rep.Diverged))
		for i, id := range rep.Diverged {
			names[i] = rt.Cfg.Name(id)
		}
		rt.Log.Warn("这些组的领取规则管理在 Discord 里改过，和配置文件不一样，以数据库为准", "roles", names)
		if g := rt.Cfg.PrimaryGuild(); g != nil {
			rt.Audit(g.ID, "ℹ️ **领取规则和配置文件不一致**（以 /管理 领取面板 设置 里改过的为准，配置文件不覆盖）："+mentionAll(rep.Diverged))
		}
	}
	return reloadRules(ctx, rt)
}

// reloadRules 把数据库里启用中的规则读进内存。
func reloadRules(ctx context.Context, rt *core.Runtime) error {
	rows, err := rt.Store.RoleRules(ctx)
	if err != nil {
		return err
	}
	m := map[string]config.RoleApply{}
	for _, row := range rows {
		if row.Disabled {
			continue
		}
		r, probs := decodeRule(row.RoleID, row.Rule)
		if len(probs) > 0 {
			rt.Log.Warn("领取规则有问题，先不生效", "role", row.RoleID, "problems", probs)
			continue
		}
		m[row.RoleID] = r
	}
	registry.set(m)
	return nil
}

// CreatorEntryButton TPB 创作者审核入口上「🔍 提交审核」按钮的 custom_id（creator 模块发入口时也用它）。
const CreatorEntryButton = "open_review_form"

// CreatorRule 带作品条件的那个组（创作者）。有好几个时优先 creator_review.reward_role，再按 ID 排第一个。
func CreatorRule(rt *core.Runtime) (string, *config.RoleApply, bool) {
	m := rulesOf(rt)
	if r, ok := m[rt.Cfg.CreatorReview.RewardRole]; ok && r.Creator != nil {
		return rt.Cfg.CreatorReview.RewardRole, &r, true
	}
	for _, id := range ruleIDs(rt) {
		if r := m[id]; r.Creator != nil {
			return id, &r, true
		}
	}
	return "", nil, false
}

// RuleRoleIDs 全部有领取规则的身份组（别的模块用，比如批量操作要避开它们）。
func RuleRoleIDs(rt *core.Runtime) []string { return ruleIDs(rt) }

// categories 按分类分组，分类和组内都按显示名排。「其他」排最后。
func categories(ids []string, rule func(string) *config.RoleApply, label func(string) string) (order []string, by map[string][]string) {
	by = map[string][]string{}
	for _, id := range ids {
		c := rule(id).CategoryOf()
		by[c] = append(by[c], id)
	}
	for c, list := range by {
		slices.SortFunc(list, func(a, b string) int { return strings.Compare(label(a)+a, label(b)+b) })
		order = append(order, c)
	}
	slices.SortFunc(order, func(a, b string) int {
		if (a == "其他") != (b == "其他") {
			if a == "其他" {
				return 1
			}
			return -1
		}
		return strings.Compare(a, b)
	})
	return order, by
}
