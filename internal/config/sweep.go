package config

import (
	"fmt"
	"slices"
	"time"
)

// PrerequisiteSweep 前置组定时补扫（offices.prerequisite_sweep）。
//
// 成员更新、成员加入事件只能抓到「之后」丢了前置组的人；早就「有这个组、没有前置组」的老持有者不会触发事件，
// 要靠定时把全服成员列一遍补收。全服 42 万人，所以默认只统计（dry_run），看过数字再改成 false 真收。
type PrerequisiteSweep struct {
	// Interval 多久扫一次全服。不写或 0＝不扫。最短 MinSweepInterval。
	Interval Duration `yaml:"interval"`
	// DryRun true 只统计每个组有多少人要收回，写一条到日志频道，不动任何人。不写＝true（安全起见）。
	DryRun *bool `yaml:"dry_run"`
	// Roles 只扫这几个组（必须是 offices.prerequisites 里有的）。不写＝prerequisites 里全部。
	Roles []string `yaml:"roles"`
	// Quiet 补扫收回时不私信、不公示、不每人一条日志，最后只发一条汇总。不写＝true。
	// false＝和事件触发的收回一样：私信本人、按领取规则公示、每人一条日志（几万人时会刷屏，慎用）。
	Quiet *bool `yaml:"quiet"`
}

// MinSweepInterval 补扫最短间隔：主服列一遍成员要几百次请求，太频繁没有意义还占限速。
const MinSweepInterval = time.Hour

// Enabled 有没有开定时补扫。
func (s PrerequisiteSweep) Enabled() bool { return s.Interval > 0 }

// DryRunOn 是否只统计不收回，不写＝是。
func (s PrerequisiteSweep) DryRunOn() bool { return s.DryRun == nil || *s.DryRun }

// QuietOn 补扫收回时是否不私信、不公示，不写＝是。
func (s PrerequisiteSweep) QuietOn() bool { return s.Quiet == nil || *s.Quiet }

// SweepRoles 补扫要看的组（ID，排好序）：写了 roles 就只看这些，否则 prerequisites 里的全部。
func (o Offices) SweepRoles() []string {
	var out []string
	if len(o.PrerequisiteSweep.Roles) > 0 {
		out = slices.Clone(o.PrerequisiteSweep.Roles)
	} else {
		for id := range o.Prerequisites {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (c *Config) resolveSweep(errs *[]string) {
	s := &c.Offices.PrerequisiteSweep
	s.Roles = c.ids(s.Roles, errs, "offices.prerequisite_sweep.roles")
}

func (c *Config) validateSweep() []string {
	s := c.Offices.PrerequisiteSweep
	var errs []string
	if s.Interval < 0 {
		errs = append(errs, "offices.prerequisite_sweep.interval 不能是负数")
	}
	if s.Interval > 0 && s.Interval.D() < MinSweepInterval {
		errs = append(errs, fmt.Sprintf("offices.prerequisite_sweep.interval 最短 %s（列一遍全服成员要几百次请求）", HumanDuration(MinSweepInterval)))
	}
	if s.Enabled() && len(c.Offices.Prerequisites) == 0 {
		errs = append(errs, "offices.prerequisite_sweep：offices.prerequisites 是空的，没有可扫的组")
	}
	seen := map[string]bool{}
	for _, id := range s.Roles {
		if seen[id] {
			errs = append(errs, fmt.Sprintf("offices.prerequisite_sweep.roles：%s 写了两次", c.Name(id)))
		}
		seen[id] = true
		if _, ok := c.Offices.Prerequisites[id]; !ok {
			errs = append(errs, fmt.Sprintf("offices.prerequisite_sweep.roles：%s 不在 offices.prerequisites 里（没有前置组，无从补扫）", c.Name(id)))
		}
	}
	return errs
}
