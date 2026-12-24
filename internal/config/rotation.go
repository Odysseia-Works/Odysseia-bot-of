package config

import (
	"fmt"
	"time"
)

// RoleRotation 是分管身份组轮替（/分管轮替）和 /呼唤蛙人 的固定设置。
//
// 每个被轮替的身份组（人数上限、问询时间、通知/招募频道、冲突身份组）照旧在 Discord 里用 /分管轮替 创建、修改，
// 存在数据库里；这里只放默认值和频道限制。谁能用这些指令仍然只看能力表 grants
// （rotation_config / rotation_run / rotation_view / rotation_apply / frog_call）。
type RoleRotation struct {
	// FrogRole /呼唤蛙人 呼叫的身份组的初始值（之后以数据库为准：/分管轮替 设置蛙人、清除蛙人）。不写＝没设置。
	FrogRole string `yaml:"frog_role"`
	// FrogCooldown 每人两次成功呼唤之间的最短时间的初始值（之后以 /分管轮替 设置蛙人冷却 为准），不写＝60 秒。
	FrogCooldown Duration `yaml:"frog_cooldown"`
	// FrogBlockedChannels 这些频道（和它们下面的帖子）里不能用 /呼唤蛙人。
	FrogBlockedChannels []string `yaml:"frog_blocked_channels"`
	// Tick 后台检查到点问询、到期结算的间隔，不写＝30 秒，最少 5 秒。
	Tick Duration `yaml:"tick"`
	// ResyncEvery 隔多久把全服成员列一遍，重新核对被轮替身份组的现任名单（平时靠成员更新事件实时维护），不写＝24 小时。
	ResyncEvery Duration `yaml:"resync_every"`
}

const (
	DefaultFrogCooldown       = 60 * time.Second
	DefaultRotationTick       = 30 * time.Second
	DefaultRotationResync     = 24 * time.Hour
	minRotationTick           = 5 * time.Second
	maxFrogCooldown           = 24 * time.Hour
	minRotationResyncInterval = time.Hour
)

// FrogCooldownOrDefault 呼唤冷却的初始值。
func (r RoleRotation) FrogCooldownOrDefault() time.Duration {
	if r.FrogCooldown <= 0 {
		return DefaultFrogCooldown
	}
	return r.FrogCooldown.D()
}

// TickOrDefault 后台检查间隔。
func (r RoleRotation) TickOrDefault() time.Duration {
	if r.Tick <= 0 {
		return DefaultRotationTick
	}
	return r.Tick.D()
}

// ResyncOrDefault 全服核对现任名单的间隔。
func (r RoleRotation) ResyncOrDefault() time.Duration {
	if r.ResyncEvery <= 0 {
		return DefaultRotationResync
	}
	return r.ResyncEvery.D()
}

func (c *Config) resolveRoleRotation(errs *[]string) {
	r := &c.RoleRotation
	if r.FrogRole != "" {
		r.FrogRole = c.id(r.FrogRole, errs, "role_rotation.frog_role")
	}
	r.FrogBlockedChannels = c.ids(r.FrogBlockedChannels, errs, "role_rotation.frog_blocked_channels")
}

func (r RoleRotation) problems() []string {
	var errs []string
	if r.FrogCooldown < 0 || r.Tick < 0 || r.ResyncEvery < 0 {
		errs = append(errs, "role_rotation 里的时间不能是负数")
	}
	if r.FrogCooldown > 0 && (r.FrogCooldown.D() < time.Second || r.FrogCooldown.D() > maxFrogCooldown) {
		errs = append(errs, "role_rotation.frog_cooldown 要在 1 秒到 24 小时之间")
	}
	if r.Tick > 0 && r.Tick.D() < minRotationTick {
		errs = append(errs, fmt.Sprintf("role_rotation.tick 最少 %s", HumanDuration(minRotationTick)))
	}
	if r.ResyncEvery > 0 && r.ResyncEvery.D() < minRotationResyncInterval {
		errs = append(errs, "role_rotation.resync_every 最少 1 小时（每次要把全服成员列一遍）")
	}
	return errs
}
