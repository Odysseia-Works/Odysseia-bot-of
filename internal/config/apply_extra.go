package config

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// ApplyActivity 是申请身份组的活跃度条件：只统计 Channel 这一个频道里的消息
// （它下面的帖子、子区不算）。各项 0＝不要求。
type ApplyActivity struct {
	// Channel 统计哪个频道（旧写法，只能写一个）。
	Channel string `yaml:"channel"`
	// Channels 统计哪些频道，几个频道的数字加在一起算。和 channel 可以都写，合并去重。
	Channels []string `yaml:"channels"`
	// Messages 累计发言数。
	Messages int `yaml:"messages"`
	// Mentioned 累计被别人 @（含被回复时带的 @）的次数。
	Mentioned int `yaml:"mentioned"`
	// Mentioning 累计主动提及数：回复了别人，或消息里 @ 了人或身份组的消息条数。
	Mentioning int `yaml:"mentioning"`
	// DailyMessages / ActiveDays：一天（UTC 日，北京时间早 8 点换日）发言达到 DailyMessages 条算一个活跃日，
	// 要有 ActiveDays 个活跃日。两个都不写＝不要求。
	DailyMessages int `yaml:"daily_messages"`
	ActiveDays    int `yaml:"active_days"`
}

// 申请理由的三种模式。
const (
	ReasonOff      = ""
	ReasonOptional = "optional"
	ReasonRequired = "required"
)

// ReasonMode 返回申请理由的模式（need_reason: true 等于 required）。
func (r *RoleApply) ReasonMode() string {
	if r == nil {
		return ReasonOff
	}
	if r.Reason == ReasonRequired || r.Reason == ReasonOptional {
		return r.Reason
	}
	if r.NeedReason {
		return ReasonRequired
	}
	return ReasonOff
}

// ReasonMaxLen 申请理由最多几个字（表单上限）。
const ReasonMaxLen = 500

// ReasonMin 必填时理由最少几个字：没设就是 2，超过上限按上限算。不是必填时是 0。
func (r *RoleApply) ReasonMin() int {
	if r.ReasonMode() != ReasonRequired {
		return 0
	}
	switch n := r.ReasonMinLen; {
	case n < 2:
		return 2
	case n > ReasonMaxLen:
		return ReasonMaxLen
	default:
		return n
	}
}

// ReasonTooShort 理由不够字数时返回要求的最少字数，够了返回 0。
func (r *RoleApply) ReasonTooShort(reason string) int {
	n := r.ReasonMin()
	if n > 0 && utf8.RuneCountInString(strings.TrimSpace(reason)) < n {
		return n
	}
	return 0
}

// ReasonText 申请理由的要求，给面板和编辑卡看：必填（至少 N 字）/ 可选 / 不问。
func (r *RoleApply) ReasonText() string {
	switch r.ReasonMode() {
	case ReasonRequired:
		if r.ReasonMinLen > 2 {
			return fmt.Sprintf("必填（至少 %d 字）", r.ReasonMin())
		}
		return "必填"
	case ReasonOptional:
		return "可选"
	}
	return "不问"
}

func (c *Config) resolveApplyExtra(r *RoleApply, errs *[]string, where string) {
	r.Prerequisite = c.ids(r.Prerequisite, errs, where+".prerequisite")
	r.Bundle = c.ids(r.Bundle, errs, where+".bundle")
	r.Forbid = c.ids(r.Forbid, errs, where+".forbid")
	if r.Activity != nil {
		var list []string
		if strings.TrimSpace(r.Activity.Channel) != "" {
			list = append(list, c.id(r.Activity.Channel, errs, where+".activity.channel"))
		}
		for _, ch := range c.ids(r.Activity.Channels, errs, where+".activity.channels") {
			if !slices.Contains(list, ch) {
				list = append(list, ch)
			}
		}
		r.Activity.Channels = list
		if len(list) == 0 {
			*errs = append(*errs, where+".activity：要填 channels（统计哪些频道）")
		} else {
			r.Activity.Channel = list[0]
		}
	}
	if r.Creator != nil {
		for i := range r.Creator.Sources {
			w := fmt.Sprintf("%s.creator.sources[%d]", where, i)
			r.Creator.Sources[i].Guild = c.id(r.Creator.Sources[i].Guild, errs, w+".guild")
			r.Creator.Sources[i].Forums = c.ids(r.Creator.Sources[i].Forums, errs, w+".forums")
		}
	}
}

// ApplyTerm 是任期轮换：每 AskEvery 私信本人「留任 / 卸任」，不回复照旧留任；到 Max 自动卸任。
type ApplyTerm struct {
	AskEvery Duration `yaml:"ask_every"`
	Max      Duration `yaml:"max"`
}

// ApplyCreator 是作品条件（原 creator_review）：申请时填作品链接，来源要在白名单里、
// 发布满 MinPostAge、首楼有 Reactions 个不重复的人点过反应。
type ApplyCreator struct {
	// Source 作品来源，现在只有 discord_forum（Discord 论坛帖子，默认）。以后可以加别的平台。
	Source string `yaml:"source"`
	// Reactions 首楼要有多少个不重复的人点过反应（bot 不算）。
	Reactions int `yaml:"reactions"`
	// MinPostAge 作品要发布满多久，不写用 creator_review.min_post_age（再没有就 72h）。
	MinPostAge Duration `yaml:"min_post_age"`
	// Sources 允许的服务器和论坛，不写用 creator_review.sources。
	Sources []CreatorSource `yaml:"sources"`
}

// WorkSourceForum 是 Discord 论坛帖子这种作品来源。
const WorkSourceForum = "discord_forum"

// ForumAllowed 这个服务器的这个论坛在不在白名单里。
func (a *ApplyCreator) ForumAllowed(guildID, forumID string) bool {
	return CreatorReview{Sources: a.Sources}.ForumAllowed(guildID, forumID)
}

// GuildAllowed 这个服务器在不在白名单里。
func (a *ApplyCreator) GuildAllowed(guildID string) bool {
	return CreatorReview{Sources: a.Sources}.GuildAllowed(guildID)
}

// fillCreatorDefaults 作品条件没写的项用 creator_review 的。
func (c *Config) fillCreatorDefaults(r *RoleApply) {
	if r.Creator == nil {
		return
	}
	if r.Creator.Reactions == 0 {
		r.Creator.Reactions = c.CreatorReview.RequiredReactions
	}
	if r.Creator.MinPostAge == 0 {
		r.Creator.MinPostAge = c.CreatorReview.MinPostAge
	}
	if len(r.Creator.Sources) == 0 {
		r.Creator.Sources = append([]CreatorSource(nil), c.CreatorReview.Sources...)
	}
}

// NormalizeRule 检查一条领取规则并补上默认值（配置文件和数据库里的规则都用它）。返回问题列表。
func NormalizeRule(roleID string, r *RoleApply, where string) []string {
	var errs []string
	switch r.Approval {
	case "":
		r.Approval = ApplyDirect
	case ApplyDirect, ApplyVote:
	default:
		errs = append(errs, where+".approval 只能是 direct/vote")
	}
	if r.Approval == ApplyVote {
		if r.ReviewChannel == "" {
			errs = append(errs, where+"：approval: vote 要填 review_channel（审核频道）")
		}
		if len(r.Voters) == 0 {
			errs = append(errs, where+"：approval: vote 要填 voters（谁能投票）")
		}
		if r.ApproveVotes < 1 || r.RejectVotes < 1 {
			errs = append(errs, where+"：approval: vote 的 approve_votes 和 reject_votes 都至少是 1")
		}
	}
	if r.Expire < 0 {
		errs = append(errs, where+".expire 不能是负数")
	}
	if r.Expire == 0 {
		r.Expire = DefaultApplyExpire
	}
	errs = append(errs, validateApplyExtra(r, where)...)
	if r.JoinDays < 0 || r.AccountDays < 0 || r.NoPunishDays < 0 {
		errs = append(errs, where+"：join_days、account_days、no_punish_days 不能是负数")
	}
	if r.ExpireAfter < 0 {
		errs = append(errs, where+".expire_after 不能是负数")
	}
	if t := r.Term; t != nil {
		if t.AskEvery < 0 || t.Max < 0 || (t.AskEvery == 0 && t.Max == 0) {
			errs = append(errs, where+".term：ask_every、max 至少写一个，不能是负数")
		}
		if t.AskEvery > 0 && t.Max > 0 && t.AskEvery >= t.Max {
			errs = append(errs, where+".term：ask_every 要比 max 短")
		}
	}
	if r.ExpireAfter > 0 && r.Term != nil {
		errs = append(errs, where+"：expire_after 和 term 只能写一个")
	}
	if slices.Contains(r.Forbid, roleID) || slices.Contains(r.Prerequisite, roleID) {
		errs = append(errs, where+"：forbid / prerequisite 里不能写它自己")
	}
	for _, f := range r.Forbid {
		if slices.Contains(r.Prerequisite, f) {
			errs = append(errs, where+"：同一个身份组不能既是前置组又是排斥组")
			break
		}
	}
	if c := r.Creator; c != nil {
		switch c.Source {
		case "":
			c.Source = WorkSourceForum
		case WorkSourceForum:
		default:
			errs = append(errs, where+".creator.source 现在只能是 discord_forum")
		}
		if c.Reactions < 1 {
			errs = append(errs, where+".creator.reactions 至少是 1")
		}
		if c.MinPostAge < 0 {
			errs = append(errs, where+".creator.min_post_age 不能是负数")
		}
		if c.MinPostAge == 0 {
			c.MinPostAge = DefaultCreatorPostAge
		}
		if len(c.Sources) == 0 {
			errs = append(errs, where+".creator：要写 sources（或在 creator_review 里写），不然没有作品能通过")
		}
	}
	if n := len([]rune(r.Category)); n > 20 {
		errs = append(errs, where+".category 最多 20 个字")
	}
	return errs
}

// CategoryOf 规则的分类，不写＝其他。
func (r *RoleApply) CategoryOf() string {
	if r == nil || strings.TrimSpace(r.Category) == "" {
		return "其他"
	}
	return strings.TrimSpace(r.Category)
}

func validateApplyExtra(r *RoleApply, where string) []string {
	var errs []string
	switch r.Reason {
	case "", "off", "disabled":
		r.Reason = ""
	case ReasonOptional, ReasonRequired:
	default:
		errs = append(errs, where+".reason 只能是 required/optional（不写＝不问理由）")
	}
	if r.NeedReason && r.Reason == ReasonOptional {
		errs = append(errs, where+"：need_reason: true 和 reason: optional 矛盾，留一个")
	}
	if r.MaxMembers < 0 {
		errs = append(errs, where+".max_members 不能是负数")
	}
	if r.Cooldown < 0 {
		errs = append(errs, where+".cooldown 不能是负数")
	}
	if a := r.Activity; a != nil {
		if a.Messages < 0 || a.Mentioned < 0 || a.Mentioning < 0 || a.DailyMessages < 0 || a.ActiveDays < 0 {
			errs = append(errs, where+".activity 里的数字不能是负数")
		}
		if (a.DailyMessages > 0) != (a.ActiveDays > 0) {
			errs = append(errs, where+".activity：daily_messages 和 active_days 要一起写")
		}
	}
	return errs
}

// ActivityChannels 返回所有要统计活跃度的频道（去重）。
func (c *Config) ActivityChannels() []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range c.RoleApply {
		if r.Activity == nil {
			continue
		}
		for _, ch := range r.Activity.Channels {
			if !seen[ch] {
				seen[ch] = true
				out = append(out, ch)
			}
		}
	}
	return out
}

// ---- 创作者审核 ----

// CreatorReview 是创作者审核的设置：成员提交自己发的论坛帖子链接，
// 首楼的不重复反应人数够了，就自动发奖励身份组。只在主服务器（primary）里用。
type CreatorReview struct {
	// RewardRole 通过后发的身份组（「创作者」）。不写＝不开这个功能。
	RewardRole string `yaml:"reward_role"`
	// RequiredReactions 首楼要有多少个不重复的人点过反应（bot 不算）。
	RequiredReactions int `yaml:"required_reactions"`
	// MinPostAge 帖子要发布满多久才能提交，默认 72h。
	MinPostAge Duration `yaml:"min_post_age"`
	// Sources 哪些服务器的哪些论坛里的帖子可以拿来审核。
	Sources []CreatorSource `yaml:"sources"`
}

type CreatorSource struct {
	Guild  string   `yaml:"guild"`
	Forums []string `yaml:"forums"`
}

// DefaultCreatorPostAge 帖子默认要发布满 72 小时。
const DefaultCreatorPostAge = Duration(72 * 3600 * 1e9)

// Enabled 配了奖励身份组才算开。
func (cr CreatorReview) Enabled() bool { return cr.RewardRole != "" }

// GuildAllowed 这个服务器的帖子能不能拿来审核。
func (cr CreatorReview) GuildAllowed(guildID string) bool {
	for _, s := range cr.Sources {
		if s.Guild == guildID {
			return true
		}
	}
	return false
}

// ForumAllowed 这个服务器的这个论坛能不能拿来审核。
func (cr CreatorReview) ForumAllowed(guildID, forumID string) bool {
	for _, s := range cr.Sources {
		if s.Guild != guildID {
			continue
		}
		for _, f := range s.Forums {
			if f == forumID {
				return true
			}
		}
	}
	return false
}

func (c *Config) resolveCreatorReview(errs *[]string) {
	cr := &c.CreatorReview
	if cr.RewardRole != "" {
		cr.RewardRole = c.id(cr.RewardRole, errs, "creator_review.reward_role")
	}
	for i := range cr.Sources {
		where := fmt.Sprintf("creator_review.sources[%d]", i)
		cr.Sources[i].Guild = c.id(cr.Sources[i].Guild, errs, where+".guild")
		cr.Sources[i].Forums = c.ids(cr.Sources[i].Forums, errs, where+".forums")
	}
}

func (c *Config) validateCreatorReview() []string {
	cr := &c.CreatorReview
	var errs []string
	if !cr.Enabled() {
		if cr.RequiredReactions != 0 || len(cr.Sources) > 0 {
			errs = append(errs, "creator_review：写了条件但没写 reward_role（奖励身份组）")
		}
		return errs
	}
	if cr.RequiredReactions < 1 {
		errs = append(errs, "creator_review.required_reactions 至少是 1")
	}
	if cr.MinPostAge < 0 {
		errs = append(errs, "creator_review.min_post_age 不能是负数")
	}
	if cr.MinPostAge == 0 {
		cr.MinPostAge = DefaultCreatorPostAge
	}
	if len(cr.Sources) == 0 {
		errs = append(errs, "creator_review.sources：至少写一个允许审核的服务器和论坛")
	}
	seen := map[string]bool{}
	for _, s := range cr.Sources {
		if seen[s.Guild] {
			errs = append(errs, fmt.Sprintf("creator_review.sources：服务器 %s 写了两次", s.Guild))
		}
		seen[s.Guild] = true
	}
	return errs
}
