package config

import (
	"fmt"
	"time"
)

// Stats 是数据统计（/数据统计）的设置。只统计 guilds 里写了的服务器。
type Stats struct {
	// Enabled 开始记录发言数、成员加入/离开、新帖数（按天汇总，不存消息内容）。
	Enabled bool `yaml:"enabled"`
	// Retention 数据留多久，更早的按天删掉。不写＝400 天。
	Retention Duration `yaml:"retention"`
}

// DefaultStatsRetention 统计数据默认保留 400 天。
const DefaultStatsRetention = 400 * 24 * time.Hour

// RetentionOrDefault 返回保留期，没写用默认值。
func (s Stats) RetentionOrDefault() time.Duration {
	if s.Retention <= 0 {
		return DefaultStatsRetention
	}
	return s.Retention.D()
}

func (s Stats) problems() []string {
	var errs []string
	if s.Retention < 0 {
		errs = append(errs, "stats.retention 不能是负数")
	}
	if s.Retention > 0 && s.Retention.D() < 24*time.Hour {
		errs = append(errs, fmt.Sprintf("stats.retention 至少 1 天（现在是 %s）", HumanDuration(s.Retention.D())))
	}
	return errs
}
