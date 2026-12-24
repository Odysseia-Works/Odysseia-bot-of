package config

import "fmt"

// InviteLog 是进服、退服播报（模块 invitelog）：有人进服时在频道里发一条，写明是谁邀请的、用的哪个邀请链接、
// 邀请人一共邀请了多少人、这位成员第几次加入；有人退服时发一条，写明这次待了多久。
// 整段不写＝不开。bot 要有「管理服务器」权限才能读邀请链接的使用次数。
type InviteLog struct {
	Guilds []InviteLogGuild `yaml:"guilds"`
}

// InviteLogGuild 是一个服务器的播报设置。
type InviteLogGuild struct {
	// Guild 哪个服务器，要是 guilds 里的服务器。
	Guild string `yaml:"guild"`
	// JoinChannel 进服播报发到哪个频道。不写＝不播报进服（记录照记）。
	JoinChannel string `yaml:"join_channel"`
	// LeaveChannel 退服播报发到哪个频道。不写＝不播报退服（记录照记）。
	LeaveChannel string `yaml:"leave_channel"`
	// Silent 只记录、不播报。从别的邀请统计 bot 换过来时先开着它并行跑几天，对一对数据再关掉。
	Silent bool `yaml:"silent"`
}

// Enabled 进退服播报有没有配置。
func (l InviteLog) Enabled() bool { return len(l.Guilds) > 0 }

// Guild 按服务器 ID 找设置，没有返回 nil。
func (l *InviteLog) Guild(guildID string) *InviteLogGuild {
	for i := range l.Guilds {
		if l.Guilds[i].Guild == guildID {
			return &l.Guilds[i]
		}
	}
	return nil
}

func (c *Config) resolveInviteLog(errs *[]string) {
	for i := range c.InviteLog.Guilds {
		g := &c.InviteLog.Guilds[i]
		where := fmt.Sprintf("invite_log.guilds[%d]", i)
		g.Guild = c.id(g.Guild, errs, where+".guild")
		if g.JoinChannel != "" {
			g.JoinChannel = c.id(g.JoinChannel, errs, where+".join_channel")
		}
		if g.LeaveChannel != "" {
			g.LeaveChannel = c.id(g.LeaveChannel, errs, where+".leave_channel")
		}
	}
}

func (c *Config) validateInviteLog() []string {
	var errs []string
	seen := map[string]bool{}
	for i := range c.InviteLog.Guilds {
		g := &c.InviteLog.Guilds[i]
		where := fmt.Sprintf("invite_log.guilds[%d]", i)
		if c.Guild(g.Guild) == nil {
			errs = append(errs, where+".guild 要是 guilds 里的服务器")
		}
		if seen[g.Guild] {
			errs = append(errs, where+"：同一个服务器写了两次")
		}
		seen[g.Guild] = true
		if !g.Silent && g.JoinChannel == "" && g.LeaveChannel == "" {
			errs = append(errs, where+"：join_channel、leave_channel 至少写一个；只想记录不播报就写 silent: true")
		}
	}
	return errs
}
