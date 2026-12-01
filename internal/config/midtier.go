package config

import (
	"fmt"
	"slices"
	"time"
)

// MidTier 是中层处罚（/中层，TPB 的 /中层，原 /风纪）的初始设置。
// 这里只当第一次启动时的初始值：bot 启动时数据库里还没有就写进去，之后以数据库为准，管理组在 /中层配置 里改。
// TPB 的设置用 odysseia-bot -import-tpb-punish 导入（会覆盖从这里写进去的初始值，不覆盖 /中层配置 改过的）。
type MidTier struct {
	// AllowedRoles 能用 /中层 的身份组（TPB 的 discipline_allowed_roles）。
	// 还要在 grants 里有 mid_timeout / mid_warn / mid_untimeout 才真的能用（能力表是上限，这个名单是开关）。
	AllowedRoles []string `yaml:"allowed_roles"`
	// MaxTimeout 中层禁言上限，不写 28 天（TPB 的默认值），最多 28 天（Discord 上限）。
	MaxTimeout Duration `yaml:"max_timeout"`
	// MaxWarn 中层警告上限，不写 28 天（TPB 的默认值）。
	MaxWarn Duration `yaml:"max_warn"`
}

// 中层上限的默认值和范围（和 TPB 一样：默认 28 天；禁言不超过 Discord 的 28 天）。
const (
	DefaultMidLimit  = 28 * 24 * time.Hour
	MaxMidTimeout    = 28 * 24 * time.Hour
	MaxMidWarn       = 365 * 24 * time.Hour
	MinMidLimit      = time.Minute
	midConfigAction  = "mid_config"
	midTierWhere     = "mid_tier"
	midAllowedRolesW = midTierWhere + ".allowed_roles"
)

// MidTimeout 禁言上限（没写用默认值）。
func (m MidTier) MidTimeout() time.Duration {
	if m.MaxTimeout <= 0 {
		return DefaultMidLimit
	}
	return m.MaxTimeout.D()
}

// MidWarn 警告上限（没写用默认值）。
func (m MidTier) MidWarn() time.Duration {
	if m.MaxWarn <= 0 {
		return DefaultMidLimit
	}
	return m.MaxWarn.D()
}

// MidLimitProblem 检查一组上限，返回问题（没问题返回空串）。/中层配置 也用它。
func MidLimitProblem(timeout, warn time.Duration) string {
	switch {
	case timeout < MinMidLimit || warn < MinMidLimit:
		return "上限至少 1 分钟"
	case timeout > MaxMidTimeout:
		return "禁言上限不能超过 28 天（Discord 限制）"
	case warn > MaxMidWarn:
		return "警告上限不能超过 365 天"
	}
	return ""
}

// AdminGrantRole 这个身份组是不是能力表里的管理类组（有 mid_config 或 ban 的条目）。
// 这种组不能设成中层可用组。
func (c *Config) AdminGrantRole(roleID string) bool {
	for _, g := range c.Grants {
		if !slices.Contains(g.Roles, roleID) {
			continue
		}
		for _, a := range []string{midConfigAction, "ban"} {
			if _, ok := g.Actions[a]; ok {
				return true
			}
		}
	}
	return false
}

// MidPunishActions 中层的三个处罚动作。
var MidPunishActions = []string{"mid_timeout", "mid_warn", "mid_untimeout"}

// MidPunishRole 这个身份组在能力表里有没有中层动作（mid_timeout 等）。中层可用组只有在这里也有才真的能用。
func (c *Config) MidPunishRole(roleID string) bool {
	for _, g := range c.Grants {
		if !slices.Contains(g.Roles, roleID) {
			continue
		}
		for _, a := range MidPunishActions {
			if _, ok := g.Actions[a]; ok {
				return true
			}
		}
	}
	return false
}

func (c *Config) resolveMidTier(errs *[]string) {
	c.MidTier.AllowedRoles = c.ids(c.MidTier.AllowedRoles, errs, midAllowedRolesW)
}

func (c *Config) validateMidTier() []string {
	var errs []string
	m := c.MidTier
	if why := MidLimitProblem(m.MidTimeout(), m.MidWarn()); why != "" {
		errs = append(errs, midTierWhere+"："+why)
	}
	seen := map[string]bool{}
	for _, id := range m.AllowedRoles {
		if seen[id] {
			errs = append(errs, fmt.Sprintf("%s：%s 写了两次", midAllowedRolesW, c.Name(id)))
		}
		seen[id] = true
		if c.AdminGrantRole(id) {
			errs = append(errs, fmt.Sprintf("%s：%s 是管理类组（能力表里有 mid_config 或 ban），不能设成中层可用组", midAllowedRolesW, c.Name(id)))
		}
		for _, g := range c.Guilds {
			if g.ID == id {
				errs = append(errs, midAllowedRolesW+"：不能是 @everyone（服务器 ID）")
			}
		}
	}
	return errs
}
