package config

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Summary 是频道总结（/总结）的设置。
// 整段不写＝没配置，/总结 会提示还没配置。
//
// AI 接口是 OpenAI 兼容的 /chat/completions。密钥不写在这里：只从环境变量 SUMMARY_API_KEY 读
// （服务器上用 deploy/set-summary-key.sh 填）。这里也没有 api_key 字段，写了会报「不认识的字段」。
type Summary struct {
	// BaseURL 接口地址，到 /v1 为止，比如 https://api.openai.com/v1。
	BaseURL string `yaml:"base_url"`
	// Model 默认模型。成员没填模型、预设也没写模型时用它。
	Model string `yaml:"model"`
	// Models 允许成员在「模型」里填的模型（也是输入时的候选）。空＝不限，填什么都发给接口。
	Models []string `yaml:"models"`
	// MaxMessages 一次最多拉多少条消息，默认 3000。
	MaxMessages int `yaml:"max_messages"`
	// DefaultDays 没填开始时间时往回看几天，默认 30。MaxDays 时间范围最多几天，默认 30。
	DefaultDays int `yaml:"default_days"`
	MaxDays     int `yaml:"max_days"`
	// MaxPrivatePresets 每人私有预设上限，默认 5；MaxPublicPresets 全服公开预设上限，默认 5。
	MaxPrivatePresets int `yaml:"max_private_presets"`
	MaxPublicPresets  int `yaml:"max_public_presets"`
	// Timeout 等 AI 回复最多多久，默认 10m。
	Timeout Duration `yaml:"timeout"`
}

// Enabled 频道总结有没有配置。
func (s Summary) Enabled() bool { return strings.TrimSpace(s.BaseURL) != "" }

// 没写时的默认值。
func (s Summary) MaxMessagesOr() int { return orInt(s.MaxMessages, 3000) }
func (s Summary) DefaultDaysOr() int { return orInt(s.DefaultDays, 30) }
func (s Summary) MaxDaysOr() int     { return orInt(s.MaxDays, 30) }
func (s Summary) MaxPrivateOr() int  { return orInt(s.MaxPrivatePresets, 5) }
func (s Summary) MaxPublicOr() int   { return orInt(s.MaxPublicPresets, 5) }
func (s Summary) TimeoutOr() time.Duration {
	if s.Timeout <= 0 {
		return 10 * time.Minute
	}
	return s.Timeout.D()
}

// ModelAllowed 成员填的模型能不能用。空字符串（用默认模型）总是可以。
func (s Summary) ModelAllowed(m string) bool {
	return m == "" || len(s.Models) == 0 || slices.Contains(s.Models, m) || m == s.Model
}

func orInt(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// problems 检查频道总结设置。整段不写不检查。
func (s Summary) problems() []string {
	if s.BaseURL == "" && s.Model == "" && len(s.Models) == 0 {
		return nil
	}
	var errs []string
	u, err := url.Parse(strings.TrimSpace(s.BaseURL))
	if s.BaseURL == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		errs = append(errs, "summary.base_url：要填 http(s):// 开头的 AI 接口地址（到 /v1 为止）")
	} else if u.User != nil || u.RawQuery != "" {
		errs = append(errs, "summary.base_url：地址里不要带账号密码或 ? 参数（密钥放环境变量 SUMMARY_API_KEY）")
	}
	if strings.TrimSpace(s.Model) == "" {
		errs = append(errs, "summary.model：要填默认模型")
	}
	seen := map[string]bool{}
	for _, m := range s.Models {
		if strings.TrimSpace(m) == "" {
			errs = append(errs, "summary.models：不能有空的模型名")
		}
		if seen[m] {
			errs = append(errs, fmt.Sprintf("summary.models：%q 写了两次", m))
		}
		seen[m] = true
	}
	if len(s.Models) > 25 {
		errs = append(errs, "summary.models 最多 25 个（Discord 候选列表的上限）")
	}
	for _, v := range []struct {
		name string
		n    int
	}{{"max_messages", s.MaxMessages}, {"default_days", s.DefaultDays}, {"max_days", s.MaxDays},
		{"max_private_presets", s.MaxPrivatePresets}, {"max_public_presets", s.MaxPublicPresets}} {
		if v.n < 0 {
			errs = append(errs, "summary."+v.name+" 不能是负数")
		}
	}
	if s.MaxMessages > 10000 {
		errs = append(errs, "summary.max_messages 最多 10000")
	}
	if s.DefaultDaysOr() > s.MaxDaysOr() {
		errs = append(errs, "summary.default_days 不能大于 max_days")
	}
	if s.Timeout < 0 {
		errs = append(errs, "summary.timeout 不能是负数")
	}
	return errs
}
