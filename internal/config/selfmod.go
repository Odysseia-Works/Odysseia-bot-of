package config

import "time"

// SelfMod 是「搬石公投」（TPB 的自助管理：成员投票删搬屎消息、禁言搬屎用户、禁言极端不适发言用户）的设置。
// 谁能发起、能在哪些频道用，写在能力表里（selfmod_delete / selfmod_mute 的 roles 和 scope）。
// 票数门槛、禁言时长、投票时长写死在代码里。整段不写＝不启用。
type SelfMod struct {
	// Guild 在哪个服务器启用（TPB 只有主服配了）。
	Guild string `yaml:"guild"`
	// ArchiveChannel 被删的消息归档到哪个频道。不写＝不归档。
	ArchiveChannel string `yaml:"archive_channel"`
	// ArchiveViewRole 「/搬石公投 归档查看权限」自助领取、退出的身份组（TPB 的归档查看身份组）。不写＝不能自助领取。
	ArchiveViewRole string `yaml:"archive_view_role"`
	// MessageMaxAge 只能对多久以内发的消息发起投票。0＝不限。
	MessageMaxAge Duration `yaml:"message_max_age"`
	// Cooldowns 每人发起成功一次后，要等多久才能再发起同类投票。0＝没有冷却。
	Cooldowns SelfModCooldowns `yaml:"cooldowns"`
	// Test 只给开发服一个人测试用：所有门槛改成 threshold 票、投票时长改成 vote_duration。主服不要写。
	Test *SelfModTest `yaml:"test"`
}

type SelfModCooldowns struct {
	Delete      Duration `yaml:"delete"`
	Mute        Duration `yaml:"mute"`
	SeriousMute Duration `yaml:"serious_mute"`
}

type SelfModTest struct {
	Threshold    int      `yaml:"threshold"`
	VoteDuration Duration `yaml:"vote_duration"`
}

// Enabled 搬石公投有没有配置。
func (s SelfMod) Enabled() bool { return s.Guild != "" }

func (c *Config) resolveSelfMod(errs *[]string) {
	s := &c.SelfMod
	if s.Guild != "" {
		s.Guild = c.id(s.Guild, errs, "self_moderation.guild")
	}
	if s.ArchiveChannel != "" {
		s.ArchiveChannel = c.id(s.ArchiveChannel, errs, "self_moderation.archive_channel")
	}
	if s.ArchiveViewRole != "" {
		s.ArchiveViewRole = c.id(s.ArchiveViewRole, errs, "self_moderation.archive_view_role")
	}
}

func (c *Config) validateSelfMod() []string {
	s := c.SelfMod
	var errs []string
	if !s.Enabled() {
		if s.ArchiveChannel != "" || s.ArchiveViewRole != "" || s.MessageMaxAge != 0 || s.Cooldowns != (SelfModCooldowns{}) || s.Test != nil {
			errs = append(errs, "self_moderation：写了设置但没写 guild（在哪个服务器启用）")
		}
		return errs
	}
	if c.Guild(s.Guild) == nil {
		errs = append(errs, "self_moderation.guild 不在 guilds 里")
	}
	if s.MessageMaxAge < 0 || s.Cooldowns.Delete < 0 || s.Cooldowns.Mute < 0 || s.Cooldowns.SeriousMute < 0 {
		errs = append(errs, "self_moderation：时长不能是负数")
	}
	if t := s.Test; t != nil {
		if t.Threshold < 1 {
			errs = append(errs, "self_moderation.test.threshold 至少是 1")
		}
		if t.VoteDuration < 0 || t.VoteDuration.D() > 24*time.Hour {
			errs = append(errs, "self_moderation.test.vote_duration 要在 0～24h 之间")
		}
	}
	return errs
}
