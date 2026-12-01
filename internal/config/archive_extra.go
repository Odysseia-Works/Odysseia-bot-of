package config

// 自动归档（归档 bot）的补充配置：照主服现在跑的 The Archive BOT（archive-bot 2026-03 版，提交 350c684）。
//
// 那一版每个服务器一份设置，所以这里也允许按服务器覆盖（archive.guilds.<服务器 key>）：
// 没写的项用 archive 顶层的值。

// ArchivePinnedModeration 置顶帖发言管理：置顶帖里，帖主、管理员、Roles、Users 以外的人发言会被删掉。
type ArchivePinnedModeration struct {
	Enabled bool     `yaml:"enabled"`
	Roles   []string `yaml:"roles"`
	Users   []string `yaml:"users"`
}

// ArchiveGuild 是某个服务器的归档设置（覆盖顶层）。
type ArchiveGuild struct {
	// MaxActive 全服活跃帖上限。0＝用顶层。
	MaxActive int `yaml:"max_active"`
	// TriggerActive 触发线：超过它才挤，一次挤回 MaxActive。0＝用顶层。
	TriggerActive int `yaml:"trigger_active"`
	// ProtectNew 新帖保护期：Protected 频道里创建不满这么久的帖子不会被挤掉。0＝用顶层。
	ProtectNew Duration `yaml:"protect_new"`
	// Protected 新帖保护频道（论坛/文字频道）。写了就整个替换顶层的。
	Protected []string `yaml:"protected"`
	// Priority 优先归档频道：超上限时这些频道的帖子不看活跃度先挤，归档前也不发回顶消息。
	Priority []string `yaml:"priority"`
	// Exclude 黑名单：计入总数但不归档。写了就整个替换顶层的。
	Exclude []string `yaml:"exclude"`
	// ReportChannel 归档报告发到哪个频道或帖子。空＝用顶层。
	ReportChannel string `yaml:"report_channel"`
	// PinnedModeration 置顶帖发言管理。不写（enabled 为 false 且两个名单都空）＝用顶层。
	PinnedModeration *ArchivePinnedModeration `yaml:"pinned_moderation"`
}

// ArchiveSettings 是合并了顶层和服务器覆盖之后，某个服务器实际生效的设置。
type ArchiveSettings struct {
	InactiveAfter    Duration
	InactiveOff      bool
	MaxActive        int
	TriggerActive    int
	ProtectNew       Duration
	Protected        []string
	Priority         []string
	Exclude          []string
	ReportChannel    string
	PinnedModeration ArchivePinnedModeration
}

// ArchiveFor 返回某个服务器（按 key）实际生效的归档设置。
func (a Archive) ArchiveFor(guildKey string) ArchiveSettings {
	s := ArchiveSettings{
		InactiveAfter:    a.InactiveAfter,
		InactiveOff:      a.InactiveOff,
		MaxActive:        a.MaxActive,
		TriggerActive:    a.TriggerActive,
		ProtectNew:       a.ProtectNew,
		Protected:        a.Protected,
		Priority:         a.Priority,
		Exclude:          a.Exclude,
		ReportChannel:    a.ReportChannel,
		PinnedModeration: a.PinnedModeration,
	}
	g, ok := a.Guilds[guildKey]
	if !ok {
		return s
	}
	if g.MaxActive > 0 {
		s.MaxActive = g.MaxActive
	}
	if g.TriggerActive > 0 {
		s.TriggerActive = g.TriggerActive
	}
	if g.ProtectNew > 0 {
		s.ProtectNew = g.ProtectNew
	}
	if g.Protected != nil {
		s.Protected = g.Protected
	}
	if g.Priority != nil {
		s.Priority = g.Priority
	}
	if g.Exclude != nil {
		s.Exclude = g.Exclude
	}
	if g.ReportChannel != "" {
		s.ReportChannel = g.ReportChannel
	}
	if g.PinnedModeration != nil {
		s.PinnedModeration = *g.PinnedModeration
	}
	return s
}

// resolveArchiveExtra 把补充配置里的名字换成 ID，并检查服务器 key 写对没有。
func (c *Config) resolveArchiveExtra(errs *[]string) {
	a := &c.Archive
	checkTrigger := func(n int, where string) {
		if n >= 1000 {
			*errs = append(*errs, where+"：触发线要小于 1000（Discord 每个服务器最多 1000 个活跃帖）")
		}
	}
	checkTrigger(a.TriggerActive, "archive.trigger_active")
	a.Protected = c.ids(a.Protected, errs, "archive.protected")
	a.Priority = c.ids(a.Priority, errs, "archive.priority")
	a.TopLinkAuthors = c.ids(a.TopLinkAuthors, errs, "archive.top_link_authors")
	if a.StartupChannel != "" {
		a.StartupChannel = c.id(a.StartupChannel, errs, "archive.startup_channel")
	}
	a.PinnedModeration.Roles = c.ids(a.PinnedModeration.Roles, errs, "archive.pinned_moderation.roles")
	a.PinnedModeration.Users = c.ids(a.PinnedModeration.Users, errs, "archive.pinned_moderation.users")
	for key, g := range a.Guilds {
		where := "archive.guilds." + key
		checkTrigger(g.TriggerActive, where+".trigger_active")
		found := false
		for _, cg := range c.Guilds {
			if cg.Key == key {
				found = true
				break
			}
		}
		if !found {
			*errs = append(*errs, where+"：guilds 里没有这个 key 的服务器")
		}
		if g.Protected != nil {
			g.Protected = c.ids(g.Protected, errs, where+".protected")
		}
		if g.Priority != nil {
			g.Priority = c.ids(g.Priority, errs, where+".priority")
		}
		if g.Exclude != nil {
			g.Exclude = c.ids(g.Exclude, errs, where+".exclude")
		}
		if g.ReportChannel != "" {
			g.ReportChannel = c.id(g.ReportChannel, errs, where+".report_channel")
		}
		if g.PinnedModeration != nil {
			pm := *g.PinnedModeration
			pm.Roles = c.ids(pm.Roles, errs, where+".pinned_moderation.roles")
			pm.Users = c.ids(pm.Users, errs, where+".pinned_moderation.users")
			g.PinnedModeration = &pm
		}
		a.Guilds[key] = g
	}
}
