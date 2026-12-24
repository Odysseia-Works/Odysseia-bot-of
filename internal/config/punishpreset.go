package config

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// PunishPreset 处罚面板最上面的「违规类型」：默认空白；选了以后，表单里留空的
// 处罚种类、禁言时长、警告期、理由按这里补上（填了的以填的为准）。之后加条目只改配置。
//
// 三种类型：
//   - normal（默认）：按 mute / warn。有 mute＝「禁言 + 警告期」，只有 warn＝「单纯警告期」。
//   - aff：按这个人以前的 aff 次数自动定处罚（档位见 aff:），还要能力表有 aff_punish。
//   - four_word：四字处罚（设置见 four_word:），还要能力表有 fourword_punish。
type PunishPreset struct {
	// Name 违规类型名称，面板下拉里显示的就是它，也是理由不填时的默认理由。不能重复，最长 100 字。
	Name string `yaml:"name"`
	// Type normal（默认）、aff、four_word。
	Type string `yaml:"type"`
	// Mute 禁言时长，不写＝不禁言（只警告）。最长 365 天（超过 Discord 28 天的由 bot 自动续超时）。
	Mute Duration `yaml:"mute"`
	// Warn 同时警告的时长，不写＝不警告。
	Warn Duration `yaml:"warn"`
	// Roles 谁在面板里看得到这一项（身份组）；不写＝所有能打开处罚面板的人。
	Roles []string `yaml:"roles"`
	// Description 下拉里的说明（可选，最长 100 字）；不写自动写成「禁言 2 天 + 警告 14 天」。
	Description string `yaml:"description"`
}

// 违规类型的类型。
const (
	PresetNormal   = "normal"
	PresetAff      = "aff"
	PresetFourWord = "four_word"
)

// Kind 违规类型的类型（没写＝normal）。
func (p PunishPreset) Kind() string {
	if t := strings.TrimSpace(p.Type); t != "" {
		return t
	}
	return PresetNormal
}

// Summary 处罚组合的说明，如「禁言 2 天 + 警告期 14 天」。
func (p PunishPreset) Summary() string {
	switch p.Kind() {
	case PresetAff:
		return "按他以前的 aff 次数自动定处罚"
	case PresetFourWord:
		return "换上处罚身份组，禁言并警告"
	}
	var parts []string
	if p.Mute > 0 {
		parts = append(parts, "禁言 "+HumanDuration(p.Mute.D()))
	}
	if p.Warn > 0 {
		parts = append(parts, "警告期 "+HumanDuration(p.Warn.D()))
	}
	return strings.Join(parts, " + ")
}

// VisibleTo 这些身份组的人能不能在面板里看到这一项。
func (p PunishPreset) VisibleTo(roleIDs []string) bool {
	if len(p.Roles) == 0 {
		return true
	}
	for _, r := range roleIDs {
		for _, want := range p.Roles {
			if r == want {
				return true
			}
		}
	}
	return false
}

// maxPunishPresets 面板下拉最多 25 项（Discord 上限）。
const maxPunishPresets = 25

func (c *Config) resolvePunishPresets(errs *[]string) {
	for i := range c.Punish.Presets {
		p := &c.Punish.Presets[i]
		p.Roles = c.ids(p.Roles, errs, fmt.Sprintf("punish.presets[%d].roles", i))
	}
}

func (c *Config) validatePunishPresets() []string {
	var errs []string
	ps := c.Punish.Presets
	if len(ps) > maxPunishPresets {
		errs = append(errs, fmt.Sprintf("punish.presets 最多 %d 条（Discord 下拉菜单的上限）", maxPunishPresets))
	}
	seen := map[string]bool{}
	for i, p := range ps {
		where := fmt.Sprintf("punish.presets[%d]", i)
		name := strings.TrimSpace(p.Name)
		switch {
		case name == "":
			errs = append(errs, where+"：要写 name（违规项名称）")
		case utf8.RuneCountInString(name) > 100:
			errs = append(errs, where+"：name 最长 100 字")
		case seen[name]:
			errs = append(errs, where+"：违规项「"+name+"」写了两次")
		}
		seen[name] = true
		if utf8.RuneCountInString(p.Description) > 100 {
			errs = append(errs, where+"：description 最长 100 字")
		}
		switch p.Kind() {
		case PresetNormal:
			if p.Mute <= 0 && p.Warn <= 0 {
				errs = append(errs, where+"：mute、warn 至少写一个")
			}
		case PresetAff, PresetFourWord:
			if p.Mute != 0 || p.Warn != 0 {
				errs = append(errs, where+"：type 是 "+p.Kind()+" 时处罚由 bot 自动定，不要写 mute、warn")
			}
		default:
			errs = append(errs, where+"：type 只能是 normal、aff、four_word")
		}
		if p.Mute.D() > MaxMute {
			errs = append(errs, where+"：mute 最长 365 天")
		}
		if p.Mute < 0 || p.Warn < 0 {
			errs = append(errs, where+"：时长不能是负数")
		}
	}
	return errs
}

// PunishPreset 按名称找违规类型。
func (c *Config) PunishPreset(name string) (PunishPreset, bool) {
	name = strings.TrimSpace(name)
	for _, p := range c.Punish.Presets {
		if strings.TrimSpace(p.Name) == name {
			return p, true
		}
	}
	return PunishPreset{}, false
}
