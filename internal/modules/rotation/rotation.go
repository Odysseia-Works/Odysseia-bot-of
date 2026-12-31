// Package rotation 是分管身份组轮替（/分管轮替）和 /呼唤蛙人。
//
// 每个被管理的身份组有独立配置（人数上限、最低入服天数、每月问询日期时间和时区、问询时长、
// 多个通知频道和招募频道、冲突身份组），存在数据库里，用 /分管轮替 的子指令维护。
// 每月到点在全部通知频道公开发留任问询面板并 @here（不是私信），截止后自动卸任选择离任和没回答的人，
// 按实时人数在全部招募频道公开招募空缺；申请人点「申请担任」后在确认卡上二次确认，
// 确认那一刻实时复查资格和名额才发组，招满后关闭所有频道的按钮。
//
// 和新 bot 规则对齐的地方：谁能用只看能力表（grants 里的 rotation_* 和 frog_call）；
// 写操作走 rt.Propose（确认卡、日志）；bot 自动卸任照 roles/lifecycle 写日志、BOT监控室、公示（按组的
// role_apply.announce，蛙人是「蛙人任免公示」）、私信本人；暂停时后台不做事。
package rotation

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	cmdRotation = "分管轮替"
	cmdFrog     = "呼唤蛙人"

	subCreate         = "创建"
	subDelete         = "删除"
	subView           = "查看"
	subRules          = "设置规则"
	subAddChannel     = "添加频道"
	subRemoveChannel  = "移除频道"
	subAddConflict    = "添加冲突"
	subRemoveConflict = "移除冲突"
	subSetFrog        = "设置蛙人"
	subClearFrog      = "清除蛙人"
	subFrogCooldown   = "设置蛙人冷却"
	subFrogView       = "查看蛙人设置"
	subInquireNow     = "立即问询"
	subRecruitNow     = "立即招募"
	subSettleNow      = "立即结算"
	subCloseRecruit   = "结束招募"
	subAudit          = "审计"

	optRole       = "身份组"
	optCapacity   = "人数上限"
	optTenure     = "最低入服天数"
	optDay        = "问询日"
	optClock      = "问询时间"
	optZone       = "时区"
	optHours      = "问询时长小时"
	optEnabled    = "是否启用"
	optKind       = "类型"
	optChannel    = "频道"
	optChannelID  = "频道或子区id"
	optConflict   = "冲突身份组"
	optCooldown   = "冷却秒数"
	maxCapacity   = 1000
	maxTenureDays = 3650
)

type Module struct{ core.Base }

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "rotation" }

func fptr(v float64) *float64 { return &v }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	role := func(desc string, req bool) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: optRole, Description: desc, Required: req}
	}
	managed := role("被管理的身份组", true)
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	intOpt := func(name, desc string, lo, hi float64, req bool) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: name, Description: desc,
			MinValue: fptr(lo), MaxValue: hi, Required: req}
	}
	channelTypes := []discordgo.ChannelType{discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews, discordgo.ChannelTypeGuildForum,
		discordgo.ChannelTypeGuildMedia, discordgo.ChannelTypeGuildPublicThread, discordgo.ChannelTypeGuildPrivateThread, discordgo.ChannelTypeGuildNewsThread}
	channelOpts := func() []*discordgo.ApplicationCommandOption {
		return []*discordgo.ApplicationCommandOption{
			managed,
			{Type: discordgo.ApplicationCommandOptionString, Name: optKind, Description: "频道用途", Required: true,
				Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "通知频道", Value: kindNotify}, {Name: "招募频道", Value: kindRecruit}}},
			{Type: discordgo.ApplicationCommandOptionChannel, Name: optChannel, Description: "普通频道或论坛（子区看不到时留空）", ChannelTypes: channelTypes},
			{Type: discordgo.ApplicationCommandOptionString, Name: optChannelID, Description: "选择器看不到时，粘贴频道/子区/论坛帖子 ID 或频道提及", MaxLength: 100},
		}
	}
	return []*discordgo.ApplicationCommand{
		{
			Name:        cmdRotation,
			Description: "配置分管身份组的月度留任问询与自动招募",
			Options: []*discordgo.ApplicationCommandOption{
				sub(subCreate, "为一个身份组创建轮替配置", role("需要轮替管理的身份组", true), intOpt(optCapacity, "非 Bot 成员人数上限", 1, maxCapacity, true)),
				sub(subDelete, "删除一个轮替配置（存在进行中场次时不可删除）", managed),
				sub(subView, "查看轮替配置与当前状态", role("留空查看全部配置", false)),
				sub(subRules, "修改人数、资格与月度执行规则", managed,
					intOpt(optCapacity, "非 Bot 成员人数上限", 1, maxCapacity, false),
					intOpt(optTenure, "0 表示不限制", 0, maxTenureDays, false),
					intOpt(optDay, "每月几号，范围 1-28", 1, 28, false),
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optClock, Description: "当地时间，格式 HH:mm，例如 09:00", MaxLength: 5},
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optZone, Description: "IANA 时区，例如 Asia/Shanghai", MaxLength: 64},
					intOpt(optHours, "默认 48 小时", 1, 168, false),
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: optEnabled, Description: "是否自动按月发起问询"}),
				sub(subAddChannel, "添加通知频道、招募频道或子区，可重复执行以配置多个", channelOpts()...),
				sub(subRemoveChannel, "从配置中移除通知频道、招募频道或子区", channelOpts()...),
				sub(subAddConflict, "添加申请时互斥的身份组", managed,
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: optConflict, Description: "持有它的人不能申请", Required: true}),
				sub(subRemoveConflict, "移除一个互斥身份组", managed,
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: optConflict, Description: "要移除的身份组", Required: true}),
				sub(subSetFrog, "设置 /呼唤蛙人 呼叫的身份组", role("蛙人身份组", true)),
				sub(subClearFrog, "关闭 /呼唤蛙人 功能"),
				sub(subFrogCooldown, "设置每位成员两次呼唤之间的最短时间", intOpt(optCooldown, "默认 60 秒", 1, 86400, true)),
				sub(subFrogView, "查看蛙人目标、可呼叫身份组和冷却时间"),
				sub(subInquireNow, "立即手动发起一轮问询，不改变下次月度时间", managed),
				sub(subRecruitNow, "跳过问询，按实时空位立即发布招募", managed),
				sub(subSettleNow, "提前结算当前问询", managed),
				sub(subCloseRecruit, "手动结束当前招募并关闭所有频道按钮", managed),
				sub(subAudit, "查看最近的轮替操作记录", role("留空查看所有配置", false)),
			},
		},
		{Name: cmdFrog, Description: "由蛙人身份组成员呼叫整个蛙人身份组"},
	}
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	s := svc.ensure(rt)
	removeUpdate := core.On(rt, "rotation:成员更新", func(_ *discordgo.Session, ev *discordgo.GuildMemberUpdate) {
		if rt.Cfg.Guild(ev.GuildID) != nil {
			s.onMemberUpdate(ctx, ev)
		}
	})
	removeRemove := core.On(rt, "rotation:成员离开", func(_ *discordgo.Session, ev *discordgo.GuildMemberRemove) {
		if rt.Cfg.Guild(ev.GuildID) != nil {
			s.onMemberRemove(ctx, ev)
		}
	})
	s.loop(ctx)
	removeUpdate()
	removeRemove()
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	name := i.ApplicationCommandData().Name
	if name != cmdRotation && name != cmdFrog {
		return false
	}
	if i.Member == nil || i.Member.User == nil || i.GuildID == "" {
		rt.ReplyEphemeral(i, "❌ 此命令只能在服务器中使用。")
		return true
	}
	s := svc.ensure(rt)
	if name == cmdFrog {
		s.handleFrog(ctx, i)
		return true
	}
	s.handleRotation(ctx, i)
	return true
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionMessageComponent {
		return false
	}
	id := i.MessageComponentData().CustomID
	if !strings.HasPrefix(id, idPrefix) {
		return false
	}
	svc.ensure(rt).handleButton(ctx, i, id)
	return true
}

// ---- /分管轮替 ----

func (s *service) handleRotation(ctx context.Context, i *discordgo.InteractionCreate) {
	rt := s.rt
	sub, o := core.Options(i)
	rt.Defer(i) // 下面要查数据库、Discord
	switch sub {
	case subView, subAudit, subFrogView:
		if !rt.CheckOnly(ctx, i, &core.Action{Kind: kindView, Extra: map[string]string{"sub": sub}}) {
			return
		}
		rt.ReplyEphemeral(i, s.viewText(ctx, i.GuildID, sub, o.ID(optRole)))
		return
	}

	a := &core.Action{Extra: map[string]string{"sub": sub}}
	roleID := o.ID(optRole)
	needsConfig := false
	switch sub {
	case subCreate:
		a.Kind, a.RoleID = kindConfig, roleID
		a.Extra[optCapacity] = strconv.FormatInt(o.Int(optCapacity), 10)
		if why := s.createProblem(ctx, i.GuildID, roleID); why != "" {
			rt.ReplyEphemeral(i, why)
			return
		}
	case subDelete, subRules, subAddChannel, subRemoveChannel, subAddConflict, subRemoveConflict:
		a.Kind, a.RoleID, needsConfig = kindConfig, roleID, true
	case subSetFrog:
		a.Kind, a.RoleID = kindConfig, roleID
		if roleID == i.GuildID {
			rt.ReplyEphemeral(i, "❌ 不能把 @everyone 设置为蛙人身份组。")
			return
		}
	case subClearFrog:
		a.Kind = kindConfig
	case subFrogCooldown:
		a.Kind = kindConfig
		a.Extra[optCooldown] = strconv.FormatInt(o.Int(optCooldown), 10)
	case subInquireNow, subRecruitNow, subSettleNow, subCloseRecruit:
		a.Kind, a.RoleID, needsConfig = kindRun, roleID, true
	default:
		rt.ReplyEphemeral(i, "这个子指令还没做好。")
		return
	}
	if needsConfig {
		c, err := s.st.configByRole(ctx, i.GuildID, roleID)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ 该身份组没有轮替配置。")
			return
		}
		a.Extra["config"] = strconv.FormatInt(c.ID, 10)
		if why := s.prepare(ctx, i, sub, o, c, a); why != "" {
			rt.ReplyEphemeral(i, why)
			return
		}
	}
	rt.Propose(ctx, i, a)
}

// createProblem 创建前的检查（执行时会再查一次）。
func (s *service) createProblem(ctx context.Context, guildID, roleID string) string {
	if roleID == "" || roleID == guildID {
		return "❌ 不能管理 @everyone 或由外部集成托管的身份组。"
	}
	if st := s.rt.S.State; st != nil {
		if r, err := st.Role(guildID, roleID); err == nil && r != nil && r.Managed {
			return "❌ 不能管理 @everyone 或由外部集成托管的身份组。"
		}
	}
	if _, err := s.st.configByRole(ctx, guildID, roleID); err == nil {
		return "⚠️ 这个身份组已经有轮替配置。"
	}
	if !s.canManageRole(guildID, roleID) {
		return "❌ 机器人当前无法增删这个身份组。请授予“管理身份组”权限，并把机器人身份组移动到目标身份组上方。"
	}
	return ""
}

// prepare 把参数整理进 Action，并做提交前的检查。返回空＝可以提交。
func (s *service) prepare(ctx context.Context, i *discordgo.InteractionCreate, sub string, o core.Opts, c *Config, a *core.Action) string {
	switch sub {
	case subDelete:
		if r, _ := s.st.activeRound(ctx, c.ID); r != nil {
			return fmt.Sprintf("❌ 场次 #%d 正处于“%s”，请先结算问询或结束招募。", r.ID, statusLabel(r.Status))
		}
	case subRules:
		for _, k := range []string{optCapacity, optTenure, optDay, optHours} {
			if o.Has(k) {
				a.Extra["set:"+k] = strconv.FormatInt(o.Int(k), 10)
			}
		}
		for _, k := range []string{optClock, optZone} {
			if o.Has(k) {
				a.Extra["set:"+k] = strings.TrimSpace(o.String(k))
			}
		}
		if o.Has(optEnabled) {
			a.Extra["set:"+optEnabled] = strconv.FormatBool(o.Bool(optEnabled))
		}
		if v, ok := a.Extra["set:"+optClock]; ok && !validClock(v) {
			return "❌ 问询时间格式应为 HH:mm，例如 09:00。"
		}
		if v, ok := a.Extra["set:"+optZone]; ok {
			if _, err := loadZone(v); err != nil {
				return "❌ 时区无效，请填写 IANA 时区，例如 Asia/Shanghai。"
			}
		}
	case subAddChannel, subRemoveChannel:
		picked, raw := o.ID(optChannel), o.String(optChannelID)
		if picked != "" && raw != "" {
			return "❌ “频道”和“频道或子区id”只需填写其中一个。"
		}
		id := picked
		if id == "" {
			id = parseChannelID(raw)
		}
		if id == "" {
			if raw != "" {
				return "❌ 无法识别该 ID。请粘贴纯频道/子区 ID，或 `<#频道ID>` 格式的频道提及。"
			}
			return "❌ 请选择频道，或填写“频道或子区id”。"
		}
		if sub == subAddChannel {
			ch, err := s.rt.Channel(ctx, id)
			if err != nil || ch == nil || ch.GuildID != i.GuildID {
				return "❌ 机器人无法访问这个频道/子区，或它不属于当前服务器。"
			}
			if !supportedDestination(ch.Type) {
				return "❌ 仅支持文字/公告频道、论坛/媒体频道，以及公开、私密或公告子区。"
			}
		}
		a.Extra["kind"], a.Extra["channel"] = o.String(optKind), id
	case subAddConflict, subRemoveConflict:
		conflict := o.ID(optConflict)
		if conflict == c.RoleID {
			return "❌ 目标身份组不能与自身冲突。"
		}
		a.Extra["conflict"] = conflict
	case subSettleNow:
		if r, _ := s.st.activeRound(ctx, c.ID); r == nil || r.Status != statusInquiry {
			return "⚠️ 当前没有进行中的问询。"
		}
	case subCloseRecruit:
		if r, _ := s.st.activeRound(ctx, c.ID); r == nil || r.Status != statusRecruiting {
			return "⚠️ 当前没有进行中的招募。"
		}
	}
	return ""
}

// execConfig 执行 rotation_config。
func (s *service) execConfig(ctx context.Context, a *core.Action) (string, error) {
	sub := extra(a, "sub")
	g := a.GuildID
	switch sub {
	case subCreate:
		if why := s.createProblem(ctx, g, a.RoleID); why != "" {
			return "", fmt.Errorf("%s", strings.TrimPrefix(strings.TrimPrefix(why, "❌ "), "⚠️ "))
		}
		capacity := extraInt(a, optCapacity)
		if capacity < 1 || capacity > maxCapacity {
			return "", fmt.Errorf("人数上限要在 1-%d 之间", maxCapacity)
		}
		next, _ := nextMonthlyRun(defaultDay, defaultTime, defaultTimezone, s.now())
		c, err := s.st.createConfig(ctx, &Config{GuildID: g, RoleID: a.RoleID, Capacity: capacity, ScheduleDay: defaultDay, ScheduleTime: defaultTime,
			Timezone: defaultTimezone, InquiryHours: defaultHours, Enabled: true, NextRunAt: next, CreatedBy: a.ActorID}, s.now())
		if err != nil {
			return "", err
		}
		s.refreshManaged(ctx)
		s.syncSoon(g)
		s.audit(ctx, g, AuditRow{ConfigID: c.ID, ActorID: a.ActorID, Event: "config_created", Detail: fmt.Sprintf("capacity=%d", capacity)})
		return fmt.Sprintf("已为 <@&%s> 创建轮替配置。默认每月 15 日 09:00（Asia/Shanghai）问询 48 小时。\n"+
			"下一步请分别添加至少一个通知频道和招募频道，并按需设置最低入服天数与冲突身份组。\n"+
			"（现任名单正在后台核对：要把全服成员列一遍，几分钟后人数才准。）", a.RoleID), nil
	case subSetFrog, subClearFrog:
		role := ""
		if sub == subSetFrog {
			role = a.RoleID
		}
		if err := s.st.setFrogRole(ctx, g, role, a.ActorID); err != nil {
			return "", err
		}
		ev := "frog_role_cleared"
		if role != "" {
			ev = "frog_role_set"
		}
		s.audit(ctx, g, AuditRow{ActorID: a.ActorID, Event: ev, Detail: role})
		if role == "" {
			return "已关闭呼唤蛙人功能。", nil
		}
		return fmt.Sprintf("已将 <@&%s> 设置为蛙人身份组；能力表里有 frog_call 的身份组现在可以使用 `/呼唤蛙人`，每人冷却 %d 秒。",
			role, int(s.frogCooldown(ctx, g)/time.Second)), nil
	case subFrogCooldown:
		sec := extraInt(a, optCooldown)
		if sec < 1 || sec > 86400 {
			return "", fmt.Errorf("冷却秒数要在 1-86400 之间")
		}
		if err := s.st.setFrogCooldown(ctx, g, time.Duration(sec)*time.Second, a.ActorID); err != nil {
			return "", err
		}
		s.audit(ctx, g, AuditRow{ActorID: a.ActorID, Event: "frog_cooldown_set", Detail: fmt.Sprintf("seconds=%d", sec)})
		return fmt.Sprintf("每位成员的蛙人呼唤冷却已设置为 %d 秒。", sec), nil
	}

	unlock, err := s.lockConfig(ctx, int64(extraInt(a, "config")))
	if err != nil {
		return "", err
	}
	defer unlock()
	c, err := s.st.configByRole(ctx, g, a.RoleID)
	if err != nil {
		return "", errNoConfig
	}
	switch sub {
	case subDelete:
		if r, _ := s.st.activeRound(ctx, c.ID); r != nil {
			return "", fmt.Errorf("场次 #%d 正处于“%s”，请先结算问询或结束招募。", r.ID, statusLabel(r.Status))
		}
		s.audit(ctx, g, AuditRow{ConfigID: c.ID, ActorID: a.ActorID, Event: "config_deleted", Detail: "role=" + c.RoleID})
		if err := s.st.deleteConfig(ctx, c.ID); err != nil {
			return "", err
		}
		_ = s.st.replaceMembers(ctx, g, c.RoleID, nil)
		s.refreshManaged(ctx)
		return fmt.Sprintf("已删除 <@&%s> 的轮替配置。", c.RoleID), nil
	case subRules:
		return s.execRules(ctx, a, c)
	case subAddChannel, subRemoveChannel:
		kind, ch := extra(a, "kind"), extra(a, "channel")
		adding := sub == subAddChannel
		list := &c.NotifyChannels
		if kind == kindRecruit {
			list = &c.RecruitChannels
		}
		var changed bool
		if adding {
			*list, changed = addUnique(*list, ch)
		} else {
			*list, changed = removeItem(*list, ch)
		}
		if !changed {
			return fmt.Sprintf("<#%s> 配置未变化：%s。", ch, channelKindLabel(kind)), nil
		}
		if err := s.st.saveConfig(ctx, c); err != nil {
			return "", err
		}
		ev := "channel_removed"
		verb := "移出"
		if adding {
			ev, verb = "channel_added", "添加到"
		}
		s.audit(ctx, g, AuditRow{ConfigID: c.ID, ActorID: a.ActorID, Event: ev, Detail: kind + ":" + ch})
		return fmt.Sprintf("<#%s> 已%s%s。", ch, verb, channelKindLabel(kind)), nil
	case subAddConflict, subRemoveConflict:
		role := extra(a, "conflict")
		adding := sub == subAddConflict
		var changed bool
		if adding {
			c.ConflictRoles, changed = addUnique(c.ConflictRoles, role)
		} else {
			c.ConflictRoles, changed = removeItem(c.ConflictRoles, role)
		}
		if !changed {
			return fmt.Sprintf("<@&%s> 配置未变化。", role), nil
		}
		if err := s.st.saveConfig(ctx, c); err != nil {
			return "", err
		}
		ev, verb := "conflict_removed", "移出"
		if adding {
			ev, verb = "conflict_added", "加入"
		}
		s.audit(ctx, g, AuditRow{ConfigID: c.ID, ActorID: a.ActorID, Event: ev, Detail: role})
		return fmt.Sprintf("<@&%s> 已%s冲突列表。", role, verb), nil
	}
	return "", fmt.Errorf("不认识的子指令 %s", sub)
}

func (s *service) execRules(ctx context.Context, a *core.Action, c *Config) (string, error) {
	get := func(k string) (string, bool) { v, ok := a.Extra["set:"+k]; return v, ok }
	geti := func(k string, cur int) int {
		if v, ok := get(k); ok {
			if n, err := strconv.Atoi(v); err == nil {
				return n
			}
		}
		return cur
	}
	old := *c
	c.Capacity = geti(optCapacity, c.Capacity)
	c.MinTenureDays = geti(optTenure, c.MinTenureDays)
	c.ScheduleDay = geti(optDay, c.ScheduleDay)
	c.InquiryHours = geti(optHours, c.InquiryHours)
	if v, ok := get(optClock); ok {
		c.ScheduleTime = v
	}
	if v, ok := get(optZone); ok {
		c.Timezone = v
	}
	if v, ok := get(optEnabled); ok {
		c.Enabled = v == "true"
	}
	if c.Capacity < 1 || c.Capacity > maxCapacity || c.MinTenureDays < 0 || c.MinTenureDays > maxTenureDays ||
		c.ScheduleDay < 1 || c.ScheduleDay > 28 || c.InquiryHours < 1 || c.InquiryHours > 168 {
		return "", fmt.Errorf("参数超出范围")
	}
	if !validClock(c.ScheduleTime) {
		return "", fmt.Errorf("问询时间格式应为 HH:mm，例如 09:00。")
	}
	if _, err := loadZone(c.Timezone); err != nil {
		return "", fmt.Errorf("时区无效，请填写 IANA 时区，例如 Asia/Shanghai。")
	}
	if c.ScheduleDay != old.ScheduleDay || c.ScheduleTime != old.ScheduleTime || c.Timezone != old.Timezone || (c.Enabled && !old.Enabled) {
		next, err := nextMonthlyRun(c.ScheduleDay, c.ScheduleTime, c.Timezone, s.now())
		if err != nil {
			return "", err
		}
		c.NextRunAt = next
	}
	if err := s.st.saveConfig(ctx, c); err != nil {
		return "", err
	}
	s.audit(ctx, a.GuildID, AuditRow{ConfigID: c.ID, ActorID: a.ActorID, Event: "config_updated", Detail: fmt.Sprintf(
		`{"capacity":%d,"minTenureDays":%d,"scheduleDay":%d,"scheduleTime":%q,"timezone":%q,"inquiryHours":%d,"enabled":%t}`,
		c.Capacity, c.MinTenureDays, c.ScheduleDay, c.ScheduleTime, c.Timezone, c.InquiryHours, c.Enabled)})
	state := "已停用"
	if c.Enabled {
		state = "已启用"
	}
	return fmt.Sprintf("已更新 <@&%s>：上限 %d 人，最低入服 %d 天，每月 %d 日 %s（%s）问询 %d 小时，自动执行%s。",
		c.RoleID, c.Capacity, c.MinTenureDays, c.ScheduleDay, c.ScheduleTime, c.Timezone, c.InquiryHours, state), nil
}

// syncSoon 新建配置后在后台核对一遍现任名单（另一次核对正在跑就等它跑完再来）。
func (s *service) syncSoon(guildID string) {
	s.rt.Go("rotation:核对现任名单", func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		for try := 0; try < 10; try++ {
			if s.resync(ctx, guildID) {
				return
			}
			if !sleepCtx(ctx, time.Minute) {
				return
			}
		}
	})
}

// ---- 查看、审计 ----

func (s *service) viewText(ctx context.Context, guildID, sub, roleID string) string {
	switch sub {
	case subFrogView:
		f := s.frog(ctx, guildID)
		target := "未配置"
		if f.RoleID != "" {
			target = "<@&" + f.RoleID + ">"
		}
		callers := joinMentions(s.frogCallerRoles(), "<@&", "无")
		return strings.Join([]string{
			"**蛙人呼叫设置**",
			"被呼叫身份组：" + target,
			"可呼叫身份组：" + callers,
			fmt.Sprintf("每人冷却：%d 秒", int(f.Cooldown/time.Second)),
			"禁用频道：" + joinMentions(s.rt.Cfg.RoleRotation.FrogBlockedChannels, "<#", "无"),
			"",
			"可呼叫身份组按配置文件能力表里的 frog_call 算（要改请改 config.yaml）。",
		}, "\n")
	case subAudit:
		var cfgID int64
		if roleID != "" {
			c, err := s.st.configByRole(ctx, guildID, roleID)
			if err != nil {
				return "❌ 该身份组没有轮替配置。"
			}
			cfgID = c.ID
		}
		rows, err := s.st.listAudit(ctx, guildID, cfgID, 20)
		if err != nil {
			return "出错了：" + err.Error()
		}
		if len(rows) == 0 {
			return "暂无审计记录。"
		}
		lines := []string{"**最近的分管轮替记录**"}
		for _, r := range rows {
			l := fmt.Sprintf("<t:%d:f>｜%s", r.CreatedAt.Unix(), auditLabel(r.Event))
			if r.RoundID > 0 {
				l += fmt.Sprintf("｜场次 #%d", r.RoundID)
			}
			if r.UserID != "" {
				l += "｜用户 <@" + r.UserID + ">"
			}
			if r.Detail != "" {
				l += "｜" + truncateRunes(r.Detail, 120)
			}
			lines = append(lines, l)
		}
		return truncateRunes(strings.Join(lines, "\n"), 1950)
	}
	var cfgs []*Config
	if roleID != "" {
		if c, err := s.st.configByRole(ctx, guildID, roleID); err == nil {
			cfgs = []*Config{c}
		}
	} else {
		cfgs, _ = s.st.listConfigs(ctx, guildID, false)
	}
	if len(cfgs) == 0 {
		return "当前服务器还没有分管轮替配置。"
	}
	var sections []string
	for _, c := range cfgs {
		nonBot, bots := s.mem.counts(guildID, c.RoleID)
		active, _ := s.st.activeRound(ctx, c.ID)
		cur := "无"
		if active != nil {
			cur = fmt.Sprintf("#%d %s", active.ID, statusLabel(active.Status))
		}
		on := "关闭"
		if c.Enabled {
			on = "开启"
		}
		sections = append(sections, strings.Join([]string{
			fmt.Sprintf("**<@&%s>**（配置 #%d）", c.RoleID, c.ID),
			fmt.Sprintf("人数：%d/%d（Bot %d，不计入）｜最低入服：%d 天", nonBot, c.Capacity, bots, c.MinTenureDays),
			fmt.Sprintf("问询：每月 %d 日 %s（%s），持续 %d 小时", c.ScheduleDay, c.ScheduleTime, c.Timezone, c.InquiryHours),
			fmt.Sprintf("自动执行：%s｜下次：<t:%d:f>", on, c.NextRunAt.Unix()),
			"通知频道：" + joinMentions(c.NotifyChannels, "<#", "未配置"),
			"招募频道：" + joinMentions(c.RecruitChannels, "<#", "未配置"),
			"冲突身份组：" + joinMentions(c.ConflictRoles, "<@&", "无"),
			"当前场次：" + cur,
		}, "\n"))
	}
	if t := s.lastSync(ctx, guildID); !t.IsZero() {
		sections = append(sections, fmt.Sprintf("现任名单上次全服核对：<t:%d:R>（平时按成员更新事件实时维护）", t.Unix()))
	} else {
		sections = append(sections, "⚠️ 现任名单还没有全服核对过，人数可能不准。")
	}
	return truncateRunes(strings.Join(sections, "\n\n"), 1950)
}

// ---- 面板按钮 ----

func (s *service) handleButton(ctx context.Context, i *discordgo.InteractionCreate, id string) {
	rt := s.rt
	if i.Member == nil || i.Member.User == nil || i.GuildID == "" {
		rt.ReplyEphemeral(i, "该功能只能在服务器中使用。")
		return
	}
	uid := i.Member.User.ID
	fail := func(text string) {
		rt.ReplyEphemeral(i, "⚠️ "+text)
		s.dmCopy(i.GuildID, i.ChannelID, uid, "⚠️ "+text)
	}
	for _, x := range []struct{ prefix, resp string }{{idKeep, respKeep}, {idLeave, respLeave}} {
		roundID := readRoundID(id, x.prefix)
		if roundID == 0 {
			continue
		}
		// 回答要先落库，失败提示又必须仅本人可见，所以先私密确认交互，成功后再单独在当前频道公开确认
		rt.Defer(i)
		r, err := s.respond(ctx, i.GuildID, roundID, uid, x.resp)
		if err != nil {
			fail(err.Error())
			return
		}
		text := fmt.Sprintf("✅ <@%s> 已确认继续担任 <@&%s>。", uid, r.RoleID)
		if x.resp == respLeave {
			text = fmt.Sprintf("👋 <@%s> 已确认不再担任 <@&%s>，将在本轮结束时卸任。", uid, r.RoleID)
		}
		if _, err := rt.S.ChannelMessageSendComplex(i.ChannelID, &discordgo.MessageSend{Content: text,
			AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{uid}}}); err != nil {
			rt.Log.Warn("分管轮替：留任回答已记录但公开通知发送失败", "round", roundID, "err", err)
			warn := "✅ 你的选择已记录，但公开确认发送失败，请联系管理员检查频道权限。"
			rt.ReplyEphemeral(i, warn)
			s.dmCopy(i.GuildID, i.ChannelID, uid, warn)
			return
		}
		rt.ReplyEphemeral(i, "✅ 你的选择已记录，并已在当前频道公开确认。")
		return
	}
	if roundID := readRoundID(id, idApply); roundID != 0 {
		// 资格检查要实时查成员和身份组，先回「处理中」
		rt.Defer(i)
		c, r, why := s.preview(ctx, i.GuildID, roundID, uid)
		if why != "" {
			fail(why)
			return
		}
		rt.Propose(ctx, i, &core.Action{Kind: kindApply, RoleID: c.RoleID,
			Extra: map[string]string{"round": strconv.FormatInt(r.ID, 10), "config": strconv.FormatInt(c.ID, 10), "detail": fmt.Sprintf("公开招募 #%d", r.ID)}})
		return
	}
	// custom_id 属于本模块但对不上，也明确结束交互，避免用户看到「应用无响应」
	fail("该按钮已失效，请使用最新发布的面板。")
}
