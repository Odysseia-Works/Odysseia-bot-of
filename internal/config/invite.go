package config

import (
	"fmt"
	"time"
)

// ControlledInvite 是分服受控邀请：成员在主服的入口消息上点按钮，
// 领一个只能用一次、限时的分服邀请码；分服里有人加入时，按有没有申请记录、在不在主服决定放行、踢出还是封禁。
// TPB 里用 /分服受控邀请 绑定、设置邀请码频道、设置参数… 改的设置都写在这里。整段不写＝不开。
// 谁能领邀请码看 grants 里的 invite_request（TPB 的「资格身份组」）。
type ControlledInvite struct {
	// MainGuild 主服：放入口消息、成员必须在里面的服务器。要是 guilds 里的服务器。
	MainGuild string `yaml:"main_guild"`
	// Subs 分服。入口消息上每个分服一个按钮，最多 5 个。
	Subs []InviteSub `yaml:"subs"`
}

// InviteSub 是一个分服的设置。
type InviteSub struct {
	Guild string `yaml:"guild"`
	// InviteChannel 分服里用来建邀请码的文字频道（必填）。
	InviteChannel string `yaml:"invite_channel"`
	// LogChannel 受控邀请日志发到哪个频道（可以不写）。
	LogChannel string `yaml:"log_channel"`
	// InviteMaxAge 邀请码有效期，默认 15 分钟，最多 7 天（Discord 上限）。
	InviteMaxAge Duration `yaml:"invite_max_age"`
	// Cooldown 领过一次后多久才能再领，默认 3 小时。
	Cooldown Duration `yaml:"cooldown"`
	// BanUnknownJoin 不在主服、也没有申请记录的人加入分服时：true 封禁（默认），false 只踢出。
	BanUnknownJoin *bool `yaml:"ban_unknown_join"`
	// BlacklistOwnerOnMisuse 邀请码被别人用掉时拉黑申请人，默认 true。
	BlacklistOwnerOnMisuse *bool `yaml:"blacklist_owner_on_misuse"`
}

// 默认值和 TPB 一样。
const (
	DefaultInviteMaxAge   = 15 * time.Minute
	DefaultInviteCooldown = 3 * time.Hour
	maxInviteAge          = 7 * 24 * time.Hour
)

// Enabled 受控邀请有没有配置。
func (ci ControlledInvite) Enabled() bool { return ci.MainGuild != "" && len(ci.Subs) > 0 }

// Sub 按分服 ID 找设置，没有返回 nil。
func (ci *ControlledInvite) Sub(guildID string) *InviteSub {
	for i := range ci.Subs {
		if ci.Subs[i].Guild == guildID {
			return &ci.Subs[i]
		}
	}
	return nil
}

// BanUnknown 陌生人加入是否封禁（默认是）。
func (s InviteSub) BanUnknown() bool { return s.BanUnknownJoin == nil || *s.BanUnknownJoin }

// BlacklistOnMisuse 码被别人用了是否拉黑申请人（默认是）。
func (s InviteSub) BlacklistOnMisuse() bool {
	return s.BlacklistOwnerOnMisuse == nil || *s.BlacklistOwnerOnMisuse
}

func (c *Config) resolveControlledInvite(errs *[]string) {
	ci := &c.ControlledInvite
	if ci.MainGuild != "" {
		ci.MainGuild = c.id(ci.MainGuild, errs, "controlled_invite.main_guild")
	}
	for i := range ci.Subs {
		s := &ci.Subs[i]
		where := fmt.Sprintf("controlled_invite.subs[%d]", i)
		s.Guild = c.id(s.Guild, errs, where+".guild")
		if s.InviteChannel != "" {
			s.InviteChannel = c.id(s.InviteChannel, errs, where+".invite_channel")
		}
		if s.LogChannel != "" {
			s.LogChannel = c.id(s.LogChannel, errs, where+".log_channel")
		}
	}
}

func (c *Config) validateControlledInvite() []string {
	ci := &c.ControlledInvite
	if ci.MainGuild == "" && len(ci.Subs) == 0 {
		return nil
	}
	var errs []string
	if ci.MainGuild == "" {
		errs = append(errs, "controlled_invite：写了 subs 但没写 main_guild（主服）")
	} else if c.Guild(ci.MainGuild) == nil {
		errs = append(errs, "controlled_invite.main_guild 要是 guilds 里的服务器")
	}
	if len(ci.Subs) == 0 {
		errs = append(errs, "controlled_invite.subs：至少写一个分服")
	}
	if len(ci.Subs) > 5 {
		errs = append(errs, "controlled_invite.subs 最多 5 个（入口消息一行最多 5 个按钮）")
	}
	seen := map[string]bool{}
	for i := range ci.Subs {
		s := &ci.Subs[i]
		where := fmt.Sprintf("controlled_invite.subs[%d]", i)
		if s.Guild == ci.MainGuild {
			errs = append(errs, where+"：分服不能是主服")
		}
		if seen[s.Guild] {
			errs = append(errs, where+"：同一个分服写了两次")
		}
		seen[s.Guild] = true
		if s.InviteChannel == "" {
			errs = append(errs, where+"：要填 invite_channel（分服里建邀请码的频道）")
		}
		if s.InviteMaxAge < 0 || s.InviteMaxAge.D() > maxInviteAge {
			errs = append(errs, where+".invite_max_age 要大于 0、不超过 7 天")
		}
		if s.InviteMaxAge == 0 {
			s.InviteMaxAge = Duration(DefaultInviteMaxAge)
		}
		if s.Cooldown < 0 {
			errs = append(errs, where+".cooldown 不能是负数")
		}
		if s.Cooldown == 0 {
			s.Cooldown = Duration(DefaultInviteCooldown)
		}
	}
	return errs
}
