package config

import "fmt"

// ThreadClean 是子区自动清理的设置。
// 子区成员快满（Discord 上限 1000）时移出不活跃成员，给新人腾位置。不写＝不开。
type ThreadClean struct {
	// Enabled 打开本模块（/子区清理 的手动清理、中断、重建）。
	Enabled bool `yaml:"enabled"`
	// Auto 自动清理：监听子区发言，人数到 trigger 就自动清理。默认 false
	// （自动清理目前由 Odysseia-Main 负责，两边同时开会抢着清）。
	Auto bool `yaml:"auto"`
	// Trigger 子区成员数达到多少开始自动清理，默认 999。
	Trigger int `yaml:"trigger"`
	// Target 自动清理（和重建清理）清到多少人，默认 950。
	Target int `yaml:"target"`
	// LogChannel 「🤖 自动清理任务状态」面板所在的频道（ID 或 aliases 里的名字）。不写＝不显示面板。
	LogChannel string `yaml:"log_channel"`
	// DryRun 试运行：照常统计、记日志、发报告，但不真的移出任何人。
	DryRun bool `yaml:"dry_run"`
	// Admins 除帖主外还能在任何子区用 /子区清理 的身份组或用户（ID 或 aliases 里的名字）。
	// 另外，服务器管理员、超管，以及能力表里有不限于自己帖子的 thread_kick 的人也算管理员。
	Admins []string `yaml:"admins"`
}

// 默认值和 Odysseia-Main 一致。
const (
	DefaultThreadCleanTrigger = 999
	DefaultThreadCleanTarget  = 950
)

// TriggerOrDefault 返回自动清理的触发人数。
func (t ThreadClean) TriggerOrDefault() int {
	if t.Trigger <= 0 {
		return DefaultThreadCleanTrigger
	}
	return t.Trigger
}

// TargetOrDefault 返回自动清理清到的人数。
func (t ThreadClean) TargetOrDefault() int {
	if t.Target <= 0 {
		return DefaultThreadCleanTarget
	}
	return t.Target
}

func (c *Config) resolveThreadClean(errs *[]string) {
	t := &c.ThreadClean
	if t.LogChannel != "" {
		t.LogChannel = c.id(t.LogChannel, errs, "thread_clean.log_channel")
	}
	t.Admins = c.ids(t.Admins, errs, "thread_clean.admins")
}

func (t ThreadClean) problems() []string {
	var errs []string
	if t.Trigger < 0 || t.Target < 0 {
		errs = append(errs, "thread_clean.trigger 和 thread_clean.target 不能是负数")
	}
	if t.TriggerOrDefault() > 1000 {
		errs = append(errs, "thread_clean.trigger 不能超过 1000（Discord 子区成员上限）")
	}
	if t.TargetOrDefault() >= t.TriggerOrDefault() {
		errs = append(errs, fmt.Sprintf("thread_clean.target（%d）要小于 trigger（%d）", t.TargetOrDefault(), t.TriggerOrDefault()))
	}
	return errs
}
