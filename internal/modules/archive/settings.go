package archive

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 原归档 bot 可以用指令改规则（/set-archive-rules）和存频道组合（/set-channel-group），改了写回它的 .env。
// 这里改的值存在 bot 自己的键值表里（重启不丢），盖在配置文件的值上面；配置文件本身不动。

// Overrides 是用指令改过的规则。字段为 nil 表示没改过，用配置文件的。
type Overrides struct {
	MaxActive *int `json:"max_active,omitempty"`
	// TriggerActive 触发线，0＝不要缓冲。
	TriggerActive *int `json:"trigger_active,omitempty"`
	ProtectDays   *int `json:"protect_days,omitempty"`
}

func rulesKey(guildID string) string  { return "archive.rules." + guildID }
func groupsKey(guildID string) string { return "archive.groups." + guildID }

func loadOverrides(ctx context.Context, rt *core.Runtime, guildID string) Overrides {
	var o Overrides
	if v, err := rt.Store.Get(ctx, rulesKey(guildID)); err == nil && v != "" {
		_ = json.Unmarshal([]byte(v), &o)
	}
	return o
}

func saveOverrides(ctx context.Context, rt *core.Runtime, guildID string, o Overrides) error {
	b, _ := json.Marshal(o)
	return rt.Store.Set(ctx, rulesKey(guildID), string(b))
}

// Groups 频道组合：组合名 → 频道 ID。
type Groups map[string][]string

func loadGroups(ctx context.Context, rt *core.Runtime, guildID string) Groups {
	g := Groups{}
	if v, err := rt.Store.Get(ctx, groupsKey(guildID)); err == nil && v != "" {
		_ = json.Unmarshal([]byte(v), &g)
	}
	return g
}

func saveGroups(ctx context.Context, rt *core.Runtime, guildID string, g Groups) error {
	b, _ := json.Marshal(g)
	return rt.Store.Set(ctx, groupsKey(guildID), string(b))
}

// Names 按名字排好的组合名。
func (g Groups) Names() []string {
	out := make([]string, 0, len(g))
	for k := range g {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// effective 某个服务器这一轮实际生效的设置：配置文件（顶层 + 按服务器覆盖）再盖上指令改过的值。
func effective(ctx context.Context, rt *core.Runtime, g *config.Guild) config.ArchiveSettings {
	s := rt.Cfg.Archive.ArchiveFor(g.Key)
	return applyOverrides(s, loadOverrides(ctx, rt, g.ID))
}

// applyOverrides 纯逻辑，方便测试。
func applyOverrides(s config.ArchiveSettings, o Overrides) config.ArchiveSettings {
	if o.MaxActive != nil {
		s.MaxActive = *o.MaxActive
	}
	if o.TriggerActive != nil {
		s.TriggerActive = *o.TriggerActive
	}
	if o.ProtectDays != nil {
		s.ProtectNew = config.Duration(time.Duration(*o.ProtectDays) * 24 * time.Hour)
	}
	return s
}

// maxActiveOf 0 或负数表示「不限」（原 bot：max_active_threads<=0 不启用全服上限）。
// 配置文件里没写（0）时用默认 900；指令设成 0 时关掉上限。这里用 -1 表示关掉。
func capOf(s config.ArchiveSettings) (limit int, on bool) {
	switch {
	case s.MaxActive < 0:
		return 0, false
	case s.MaxActive == 0:
		return DefaultMaxActive, true
	default:
		return s.MaxActive, true
	}
}

// triggerOf 实际生效的触发线（上限关着时没意义，返回 0）。
func triggerOf(s config.ArchiveSettings) int {
	l, on := capOf(s)
	if !on {
		return 0
	}
	return Params{MaxActive: l, TriggerActive: s.TriggerActive}.Trigger()
}
