package config

import (
	"fmt"
	"strings"
)

// RoleSync 主服和分服的身份组同步监控（模块 rolesync）。
//
// 以主服（guilds 里 primary 的那个）为准，定时把两边成员列一遍，对照 pairs 里每一对身份组，
// 有对不上的发到 BOT监控室；管理用 /身份组同步 修复。不写 enabled＝不启用。
type RoleSync struct {
	Enabled bool `yaml:"enabled"`
	// Target 分服（ID 或 aliases 里的名字），必须写在 guilds 里。
	Target string `yaml:"target"`
	// Interval 多久对照一次。不写或 0＝只能用指令手动对照。最短 MinSweepInterval。
	Interval Duration `yaml:"interval"`
	// AutoLimit 自动修复时，一对身份组一次最多动几个人；超过就不动，只报告（防止一边的身份组出问题时批量误改）。不写＝50。
	AutoLimit int `yaml:"auto_limit"`
	// Pairs 要对照的身份组。装扮类的不用写。
	Pairs []RoleSyncPair `yaml:"pairs"`
}

// 一对身份组允许修复哪个方向。
const (
	RoleSyncBoth   = "both"   // 补发、摘除都行（默认）
	RoleSyncAdd    = "add"    // 只能补发
	RoleSyncRemove = "remove" // 只能摘除
	RoleSyncNone   = "none"   // 只报告，bot 不动（管理权限组用这个）
)

// MaxRoleSyncPairs 一次对照最多几对（扫描时每人只记一个 64 位的位图，留一位做标记）。
const MaxRoleSyncPairs = 63

// RoleSyncPair 一对对应的身份组。
type RoleSyncPair struct {
	Name string `yaml:"name"`
	// Main 主服的身份组；Target 分服里对应的身份组。
	Main   string `yaml:"main"`
	Target string `yaml:"target"`
	// Fix 允许 bot 修复哪个方向：both（默认）、add、remove、none。
	Fix string `yaml:"fix"`
	// Warn 这是警告组：退出主服的人、最近重进过主服的人不摘（警告可能还没到期，退服重进会把主服那边的弄丢）。
	Warn bool `yaml:"warn"`
}

// CanAdd 能不能在分服补发。
func (p RoleSyncPair) CanAdd() bool { return p.Fix == RoleSyncBoth || p.Fix == RoleSyncAdd }

// CanRemove 能不能在分服摘除。
func (p RoleSyncPair) CanRemove() bool { return p.Fix == RoleSyncBoth || p.Fix == RoleSyncRemove }

// AutoLimitOrDefault 自动修复一次最多动几个人。
func (r *RoleSync) AutoLimitOrDefault() int {
	if r.AutoLimit > 0 {
		return r.AutoLimit
	}
	return 50
}

func (c *Config) resolveRoleSync(errs *[]string) {
	r := &c.RoleSync
	if !r.Enabled {
		return
	}
	bad := func(format string, a ...any) { *errs = append(*errs, "role_sync"+fmt.Sprintf(format, a...)) }
	r.Target = c.id(r.Target, errs, "role_sync.target")
	if g := c.Guild(r.Target); g == nil {
		bad(".target：必须是 guilds 里写了的服务器")
	} else if g.Primary {
		bad(".target：不能是主服自己")
	}
	if r.Interval < 0 {
		bad(".interval 不能是负数")
	}
	if r.Interval > 0 && r.Interval.D() < MinSweepInterval {
		bad(".interval 最短 %s（列一遍全服成员要几百次请求）", HumanDuration(MinSweepInterval))
	}
	if r.AutoLimit < 0 {
		bad(".auto_limit 不能是负数")
	}
	if len(r.Pairs) == 0 {
		bad(".pairs：启用时至少写一对")
	}
	if len(r.Pairs) > MaxRoleSyncPairs {
		bad(".pairs 最多 %d 对", MaxRoleSyncPairs)
	}
	names, targets := map[string]bool{}, map[string]bool{}
	for i := range r.Pairs {
		p := &r.Pairs[i]
		where := fmt.Sprintf(".pairs[%d]", i)
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" {
			bad("%s：要写 name", where)
		} else if names[p.Name] {
			bad("%s：name「%s」写了两次", where, p.Name)
		}
		names[p.Name] = true
		p.Main = c.id(p.Main, errs, "role_sync"+where+".main")
		p.Target = c.id(p.Target, errs, "role_sync"+where+".target")
		if targets[p.Target] {
			bad("%s：同一个分服身份组写了两次（两对会互相打架）", where)
		}
		targets[p.Target] = true
		switch p.Fix {
		case "":
			p.Fix = RoleSyncBoth
		case RoleSyncBoth, RoleSyncAdd, RoleSyncRemove, RoleSyncNone:
		default:
			bad("%s.fix：只能写 both、add、remove、none", where)
		}
	}
}
