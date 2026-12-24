package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// 禁言时长的两个上限：
//   - MaxMute 处罚禁言最长 365 天（处罚记录里存完整的到期时间）；
//   - DiscordTimeoutMax Discord 单次超时最长 28 天。超过 28 天的禁言，bot 先超时到 28 天，
//     到期前（剩不到 1 天时）自动再超时，直到处罚结束（见 internal/modules/punish/renew.go）。
const (
	MaxMute           = 365 * 24 * time.Hour
	DiscordTimeoutMax = 28 * 24 * time.Hour
)

// Duration 支持 "30m" "3h" "1d" "7天" "2小时" "10分钟" "1w" 这类写法。
type Duration time.Duration

func (d Duration) D() time.Duration { return time.Duration(d) }

func (d *Duration) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return err
	}
	v, err := ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

var unitTable = map[string]time.Duration{
	"s": time.Second, "秒": time.Second,
	"m": time.Minute, "min": time.Minute, "分": time.Minute, "分钟": time.Minute,
	"h": time.Hour, "小时": time.Hour, "时": time.Hour,
	"d": 24 * time.Hour, "天": 24 * time.Hour, "日": 24 * time.Hour,
	"w": 7 * 24 * time.Hour, "周": 7 * 24 * time.Hour,
}

// ParseDuration 解析由「数字+单位」组成的时长，可以连写，如 "1d12h"。
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("时长为空")
	}
	var total time.Duration
	rs := []rune(s)
	i := 0
	for i < len(rs) {
		j := i
		for j < len(rs) && (unicode.IsDigit(rs[j]) || rs[j] == '.') {
			j++
		}
		if j == i {
			return 0, fmt.Errorf("时长格式不对：%q", s)
		}
		n, err := strconv.ParseFloat(string(rs[i:j]), 64)
		if err != nil {
			return 0, fmt.Errorf("时长格式不对：%q", s)
		}
		k := j
		for k < len(rs) && !unicode.IsDigit(rs[k]) && rs[k] != ' ' {
			k++
		}
		unit := string(rs[j:k])
		if unit == "" {
			unit = "m"
		}
		u, ok := unitTable[unit]
		if !ok {
			return 0, fmt.Errorf("不认识的时间单位：%q", unit)
		}
		total += time.Duration(n * float64(u))
		for k < len(rs) && rs[k] == ' ' {
			k++
		}
		i = k
	}
	if total <= 0 {
		return 0, fmt.Errorf("时长必须大于 0")
	}
	return total, nil
}

// HumanDuration 把时长写成中文，如「1 天 2 小时」。
func HumanDuration(d time.Duration) string {
	if d <= 0 {
		return "0"
	}
	var parts []string
	days := d / (24 * time.Hour)
	d -= days * 24 * time.Hour
	hours := d / time.Hour
	d -= hours * time.Hour
	mins := d / time.Minute
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%d 天", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%d 小时", hours))
	}
	if mins > 0 {
		parts = append(parts, fmt.Sprintf("%d 分钟", mins))
	}
	if len(parts) == 0 {
		return "不到 1 分钟"
	}
	return strings.Join(parts, " ")
}

// ParsePunishDuration 处罚时长：和 ParseDuration 一样，但数字不带单位时（如「1」「14」「1.5」）按天算。
func ParsePunishDuration(s string) (time.Duration, error) {
	t := strings.TrimSpace(s)
	if t != "" && strings.Trim(t, "0123456789.") == "" {
		t += "d"
	}
	return ParseDuration(t)
}
