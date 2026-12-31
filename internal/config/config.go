// Package config 读取 bot 的配置文件。
//
// 权限、任职规则、频道这些都只写在配置文件里（放进 git，改动有记录），
// AI 和聊天内容都改不了它。token 等密钥只从环境变量读，不写进配置文件。
package config

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	// Instance 这个进程的名字（一台机器上跑多个账号时区分用，比如 manage、archive）。不写＝default。
	Instance string `yaml:"instance"`
	// Modules 这个进程负责哪些模块（写模块名，如 punish、roles、archive）。不写＝全部。
	// 同一个模块不能同时由两个进程负责：启动时会在锁目录里占位，被占了就拒绝启动。
	Modules []string `yaml:"modules"`
	// Aliases 把好记的名字映射到 Discord ID。下面所有填身份组、频道、用户的地方，
	// 既可以写 ID，也可以写这里的名字。
	Aliases map[string]string `yaml:"aliases"`

	Guilds []Guild `yaml:"guilds"`
	Sync   Sync    `yaml:"sync"`

	// Ranks 从高到低排列。动手的人必须比对象排位高；职务组只能发给比自己排位低的组。
	Ranks []Rank `yaml:"ranks"`

	// Grants 是能力表：哪些身份组（或用户）能做哪些动作，上限多少。
	Grants []Grant `yaml:"grants"`

	Offices Offices `yaml:"offices"`
	// RoleApply 申请面板里哪些身份组要走申请流程（填理由、投票审核）。没写的组照旧点了直接领取。
	// 键是身份组（名字或 ID）。
	RoleApply map[string]RoleApply `yaml:"role_apply"`
	Approval  Approval             `yaml:"approval"`
	// Reasons 旧的全局常用理由。处罚面板的理由是手填的，面板不列这些；
	// 留着只为旧配置还能读（能力表条目里的 reasons 限定仍然有效）。
	Reasons []string `yaml:"reasons"`

	Punish  Punish  `yaml:"punish"`
	Archive Archive `yaml:"archive"`
	BackTop BackTop `yaml:"back_to_top"`
	// FourWord 「四字」处罚（服务器标签违规）的固定设置。不写＝不启用。
	FourWord FourWord `yaml:"four_word"`
	// Aff 反商业化 aff 阶梯处罚（/管理 处罚、/中层 面板里的「aff 处罚」）。不写用默认档位。
	Aff Aff `yaml:"aff"`
	// AutoDelete 频道自动删消息：这些频道里除了 bot 和保留的身份组、成员，其他人发的消息直接删掉。不写＝不启用。
	AutoDelete []AutoDelete `yaml:"auto_delete"`

	// CreatorReview 创作者审核（帖子反应数够了自动发「创作者」身份组）。不写＝不开。
	CreatorReview CreatorReview `yaml:"creator_review"`

	// SuperUsers 可以用紧急开关（暂停全部写操作）。一般只有服务器所有者和站长。
	SuperUsers []string `yaml:"super_users"`
	// HonorRoles 荣誉身份组的初始名单。之后以数据库为准：admin 用 /管理 荣誉身份组 增删。
	// 荣誉组：成员不能自己退出；职务指令、批量身份组、领取规则设置只有能力表里有 honor_manage 的人（admin）能动它；
	// 正常申请、投票通过照常发。
	HonorRoles []string `yaml:"honor_roles"`
	// HonorSelfRestore 荣誉组里，被管理手动摘掉以后本人仍能自己找回的组。
	// 不写＝全部荣誉组被手动摘掉后都不能自己找回。要拦某个人用 /管理 身份组 禁止领取。
	HonorSelfRestore []string `yaml:"honor_self_restore"`

	// VoteEligibility 按反应计票（搬石公投、创作者认证）时谁的票算数。
	VoteEligibility VoteEligibility `yaml:"vote_eligibility"`

	// NotifyRoles 成员可以在「通知身份组」入口里自己勾选领取、退出的身份组（TPB 的通知身份组）。
	NotifyRoles []NotifyRole `yaml:"notify_roles"`

	// Stats 数据统计（/数据统计）：bot 自己记按天的发言数、成员进出。不写＝不记录。
	Stats Stats `yaml:"stats"`
	// ControlledInvite 分服受控邀请（TPB 的 /分服受控邀请）。不写＝不开。见 invite.go。
	ControlledInvite ControlledInvite `yaml:"controlled_invite"`
	// InviteLog 进服、退服播报（谁邀请的、用的哪个链接、第几次加入、待了多久）。不写＝不开。见 invitelog.go。
	InviteLog InviteLog `yaml:"invite_log"`
	// Summary 频道总结（TPB 的 /总结频道内容 等，现在是 /总结）。AI 密钥只从环境变量 SUMMARY_API_KEY 读。
	Summary Summary `yaml:"summary"`
	// SelfMod 搬石公投（TPB 的自助管理投票）。不写＝不启用。
	SelfMod SelfMod `yaml:"self_moderation"`
	// MidTier 中层处罚（/中层）的初始设置：可用身份组、禁言和警告上限。之后以数据库为准（/中层配置）。见 midtier.go。
	MidTier MidTier `yaml:"mid_tier"`
	// Contest 赛事（TPB 的赛事模块）：赛事设置在数据库里，这里只有书单同步。见 contest.go。
	Contest Contest `yaml:"contest"`
	// RoleRotation 分管身份组轮替（/分管轮替）和 /呼唤蛙人的默认值和频道限制。见 rotation.go。
	RoleRotation RoleRotation `yaml:"role_rotation"`
	// Election 募选（/募选管理、/募选测试）：设置在数据库里，这里只有测试模式和检查间隔。见 election.go。
	Election Election `yaml:"election"`
	// TitleGuard 标题规范（/标题规范）。不写＝不开。见 titleguard.go。
	TitleGuard TitleGuard `yaml:"title_guard"`
	// NoDelete 禁删频道（论坛或类别）：这些频道里的帖子，bot 一律不删帖、不删首楼，谁发起都不行（admin、帖主也不行），
	// 能力表怎么写都不管用。用来保护提案区这类要留档的地方。删普通楼层、冲水（本来就跳过首楼）照旧。
	NoDelete []string `yaml:"no_delete"`
	// Ticket 工单（模块 ticket：入口面板、私密工单频道、归档导出、平台举报转开单）。不写＝不启用。见 ticket.go。
	Ticket Ticket `yaml:"ticket"`
	// IssueSync 开发服 bug 反馈帖同步到 GitHub issue（模块 issuesync）。不写＝不开。见 issuesync.go。
	IssueSync IssueSync `yaml:"issue_sync"`
	// Inbox 收件箱模块的配置。不写＝不开。见 inbox.go。
	Inbox Inbox `yaml:"inbox"`
	// ProposalGate 提案入口通行（模块 proposalgate：凭工单里发的许可进提案提交频道）。不写＝不启用。见 proposalgate.go。
	ProposalGate ProposalGate `yaml:"proposal_gate"`
	// WishBoard 许愿区（模块 wishboard：bot 代发愿望帖、认领、结愿）。不写＝不启用。见 wishboard.go。
	WishBoard WishBoard `yaml:"wish_board"`
	// RoleSync 主服和分服的身份组同步监控、修复（模块 rolesync）。不写＝不启用。见 rolesync.go。
	RoleSync RoleSync `yaml:"role_sync"`
}

// NotifyRole 是一个可以自助领取的通知身份组。
type NotifyRole struct {
	Role        string `yaml:"role"`
	Description string `yaml:"description"`
}

type Guild struct {
	Key     string `yaml:"key"`
	ID      string `yaml:"id"`
	Primary bool   `yaml:"primary"`
	// Channels：announce 处罚公示，appoint 任命公示，log 操作日志（私密），approval 待批准。
	Channels map[string]string `yaml:"channels"`
	// Roles：warned 被警告者，verified 已验证 等，按逻辑名取。
	Roles map[string]string `yaml:"roles"`
}

type Sync struct {
	Ban     bool `yaml:"ban"`
	Timeout bool `yaml:"timeout"`
	Warn    bool `yaml:"warn"`
	Kick    bool `yaml:"kick"`
}

type Rank struct {
	Name  string   `yaml:"name"`
	Roles []string `yaml:"roles"`
	Users []string `yaml:"users"`
}

type Grant struct {
	Name    string          `yaml:"name"`
	Roles   []string        `yaml:"roles"`
	Users   []string        `yaml:"users"`
	Actions map[string]Rule `yaml:"actions"`
}

// Rule 是某个身份组对某个动作的限制。没填的项表示不限。
type Rule struct {
	// Max 时长上限（禁言、警告）。
	Max Duration `yaml:"max"`
	// Scope 只能在这些频道、类别或论坛里用（帖子按它的上级论坛算）。空＝全服。
	Scope []string `yaml:"scope"`
	// RequireRef 必须填工单号或消息链接。
	RequireRef bool `yaml:"require_ref"`
	// Reasons 理由只能从这些里选。空＝随便写。
	Reasons []string `yaml:"reasons"`
	// Approval：direct 直接执行，confirm 本人点确认（默认），second 还要第二个人批准。
	Approval string `yaml:"approval"`
	// Approvers 第二确认人可以是谁（覆盖 approval.approvers）。
	Approvers []string `yaml:"approvers"`
	// Approvals approval 为 second 时要几位不同的人批准（默认 1）。比如管理删帖要 3 位。
	Approvals int `yaml:"approvals"`
	// MaxTargets 一次最多几个对象（批量操作）。
	MaxTargets int `yaml:"max_targets"`
	// Roles 加减身份组时，只能动这些组。
	Roles []string `yaml:"roles"`
	// OwnThread 只能在自己开的帖子里用（帖主自助）。
	OwnThread bool `yaml:"own_thread"`
	// PerHour 每人每小时最多几次，超过就拒绝。0＝用 approval.per_hour 的默认值。
	PerHour int `yaml:"per_hour"`
}

type Offices struct {
	// Exclusive 每一组里的身份组互不兼任。
	Exclusive [][]string `yaml:"exclusive"`
	// Prerequisites 身份组 → 前置组（有其中任意一个即可）。前置组没了，bot 会自动收回
	// （成员更新、成员加入时查；早就缺前置组的老持有者靠下面的定时补扫）。
	Prerequisites map[string][]string `yaml:"prerequisites"`
	// PrerequisiteSweep 定时把全服成员列一遍，补收「有这个组、没有前置组」的人。不写＝不扫。见 sweep.go。
	PrerequisiteSweep PrerequisiteSweep `yaml:"prerequisite_sweep"`
}

// RoleApply 是一个身份组的申请规则。前置组仍按 offices.prerequisites，能不能申请仍按能力表的 role_claim。
type RoleApply struct {
	// NeedReason 申请时要填理由。
	NeedReason bool `yaml:"need_reason"`
	// Approval：direct 资格够就直接发（默认），vote 发到审核频道投票，够票才发。
	Approval string `yaml:"approval"`
	// ReviewChannel 投票面板发到哪个频道（approval: vote 时必填）。
	ReviewChannel string `yaml:"review_channel"`
	// Voters 谁能投票（身份组或用户）。approval: vote 时必填。
	Voters []string `yaml:"voters"`
	// ApproveVotes 支持票达到这个数就通过；RejectVotes 反对票达到这个数就拒绝。
	ApproveVotes int `yaml:"approve_votes"`
	RejectVotes  int `yaml:"reject_votes"`
	// Expire 申请多久没结果就过期，默认 7 天。
	Expire Duration `yaml:"expire"`

	// ---- 以下是身份组申请的附加条件，都可以不写 ----

	// Label 下拉菜单、私信里显示的名字，不写用身份组现在的名字。Description 下拉里的说明。
	Label       string `yaml:"label"`
	Description string `yaml:"description"`
	// Reason 申请理由：required 必填，optional 弹表单但可以不填，不写＝不问。need_reason: true 等于 required。
	Reason string `yaml:"reason"`
	// ReasonMinLen 理由最少几个字（按字符算，只在 reason: required 时生效）。0＝至少 2 个字。上限 500。
	ReasonMinLen int `yaml:"reason_min_len,omitempty"`
	// Prerequisite 申请时必须已经有其中任意一个身份组。只在申请时检查，之后丢了前置组不会自动收回
	// （要自动收回请写在 offices.prerequisites 里）。
	Prerequisite []string `yaml:"prerequisite"`
	// MaxMembers 名额上限。现任人数只算经 bot 申请流程发出去的（和 TPB 一样），再加上待审核的申请。0＝不限。
	MaxMembers int `yaml:"max_members"`
	// Cooldown 投票被拒后多久不能再申请。0＝没有冷却。
	Cooldown Duration `yaml:"cooldown"`
	// Bundle 配套身份组：申请通过时一并发放。
	Bundle []string `yaml:"bundle"`
	// Activity 活跃度条件。
	Activity *ApplyActivity `yaml:"activity"`
	// DMApproved / DMRejected 通过、被拒时私信本人的话。可以用 {roleLabel} {roleName} {applicantMention}
	// {cooldownDays} {cooldownNotice}。不写用默认的。
	DMApproved string `yaml:"dm_approved"`
	DMRejected string `yaml:"dm_rejected"`

	// ---- 统一「身份组领取」补的条件和时间限制，都可以不写（见 role_rules.go） ----

	// Category 面板、下拉里的分类（如 答疑、中层、创作者、其他）。不写＝其他。
	Category string `yaml:"category"`
	// JoinDays 入服满几天；AccountDays Discord 账号注册满几天（按用户 ID 算）。
	JoinDays    int `yaml:"join_days"`
	AccountDays int `yaml:"account_days"`
	// Forbid 有其中任意一个身份组就不能领。
	Forbid []string `yaml:"forbid"`
	// NoPunishDays 最近 N 天没有被禁言或警告（查本 bot 的处罚记录，含从 TPB 导入的；撤销的不算）。
	NoPunishDays int `yaml:"no_punish_days"`
	// Paused 暂停招募：面板上显示「暂停招募」，不能申请。
	Paused bool `yaml:"paused"`
	// ExpireAfter 发放后多久自动摘掉（私信本人、记日志）。0＝不限。
	ExpireAfter Duration `yaml:"expire_after"`
	// Term 任期轮换：每 ask_every 私信问留任 / 卸任，到 max 自动卸任。
	Term *ApplyTerm `yaml:"term"`
	// Creator 作品条件：申请时填作品链接，作品要达标（原 creator_review）。
	Creator *ApplyCreator `yaml:"creator"`
	// Announce 领取、卸下时的公示发到哪：不写＝任命公示频道（guild 的 appoint），off＝不公示，或者写频道。
	Announce string `yaml:"announce,omitempty"`
	// NoExit 领到以后成员不能自己退出（创作者这类）；管理照样可以收回，到期、任期也照常收回。
	NoExit bool `yaml:"no_exit,omitempty"`
	// Toggle 开关型：不是岗位（如深渊之钥），面板上不显示现任、上限、待审核，也没有「查看我的活跃度」，
	// 只有一个按钮，没有就领、有了再点就退出。条件（前置组、入服天数等）照常检查。
	Toggle bool `yaml:"toggle,omitempty"`
}

// AnnounceOff 领取规则里 announce: off 表示不公示。
const AnnounceOff = "off"

const (
	ApplyDirect = "direct"
	ApplyVote   = "vote"
)

// DefaultApplyExpire 申请默认的有效期。
const DefaultApplyExpire = Duration(7 * 24 * 3600 * 1e9)

type Approval struct {
	Approvers  []string       `yaml:"approvers"`
	ConfirmTTL Duration       `yaml:"confirm_ttl"`
	ApproveTTL Duration       `yaml:"approve_ttl"`
	PerHour    map[string]int `yaml:"per_hour"`
	// DailyTargets 每人 24 小时内某个动作累计最多动多少人（批量类，比如 ban_batch: 500）。超管不受限。
	// 本人确认即执行不变，只是给一个被盗或滥权账号能造成的破坏加天花板。
	DailyTargets map[string]int `yaml:"daily_targets"`
	// Escalate 删了恢复不了的特殊情形，额外要几位别的管理同意（不管能力表写的什么）：
	//   ban_delete_messages       单个封禁时选了顺便删消息
	//   ban_batch_delete_messages 批量永封时选了顺便删消息（不写就跟 ban_delete_messages 一样）
	//   kick_delete_messages      踢出时选了顺便删消息
	//   purge_all_guild           冲水会删到 31 天以前的消息（键名是早先只管全服时起的）
	// 不写或 0＝不加；不写会在启动时提醒，写 0 表示就是不要加人，不提醒。读人数用 EscalateNeed。
	Escalate map[string]int `yaml:"escalate"`
}

// EscalateKeys approval.escalate 能写的情形。
var EscalateKeys = map[string]string{
	"ban_delete_messages":       "封禁并删消息",
	"ban_batch_delete_messages": "批量永封并删消息",
	"kick_delete_messages":      "踢出并删消息",
	"purge_all_guild":           "冲水删到一个月以前",
}

// EscalateNeed 某种情形要几位别的管理同意；written 是配置里有没有写（写 0 也算写了）。
// 批量永封没单独写时沿用 ban_delete_messages：以前两者共用一个设置，旧配置的效果不变。
func (a *Approval) EscalateNeed(key string) (need int, written bool) {
	need, written = a.Escalate[key]
	if !written && key == "ban_batch_delete_messages" {
		need, written = a.Escalate["ban_delete_messages"]
	}
	return need, written
}

// EscalateActions 能力表里的哪些动作会落进 approval.escalate 的哪种情形（具体到某一次操作算不算，
// 由 core 的 escalateKey 按有没有选删消息、冲水是不是删到一个月以前来定）。两边要一致，core 的测试会对。
var EscalateActions = map[string]string{
	"ban":         "ban_delete_messages",
	"ban_batch":   "ban_batch_delete_messages",
	"ban_request": "ban_delete_messages",
	"kick":        "kick_delete_messages",
	"purge":       "purge_all_guild",
}

// EscalateGaps 找出「能力表给了会删消息的动作，approval.escalate 却没写对应情形」的地方，每种情形一句话。
// 这种写法不算错（不写＝不加人），但多半是漏写：删了恢复不了的操作会变成本人确认就执行。
// 所以只在启动和 -check 时提醒，不拦启动。明确写了 0 是有意不加人，不提醒。
func (c *Config) EscalateGaps() []string {
	by := map[string][]string{}
	for _, g := range c.Grants {
		for action := range g.Actions {
			key, ok := EscalateActions[action]
			if !ok {
				continue
			}
			if _, written := c.Approval.EscalateNeed(key); written {
				continue
			}
			if !slices.Contains(by[key], action) {
				by[key] = append(by[key], action)
			}
		}
	}
	var out []string
	for key, actions := range by {
		sort.Strings(actions)
		out = append(out, fmt.Sprintf("approval.escalate 没有写 %s（%s）：能力表里给了 %s，现在这种操作不会额外要别的管理同意。要加人就写 %s: 3 这样的人数，确定不加就写 %s: 0",
			key, EscalateKeys[key], strings.Join(actions, "、"), key, key))
	}
	sort.Strings(out)
	return out
}

// Punish 是处罚模块的开关。
type Punish struct {
	// ChannelNotice 禁言、警告、踢出、封禁执行后，在发起操作的频道发一条简短的公开提示
	// （不 @ 任何人）。不写＝开。
	ChannelNotice *bool `yaml:"channel_notice"`
	// Presets 处罚面板最上面的「违规类型」（见 punishpreset.go）。不写＝面板里没有这一格。
	Presets []PunishPreset `yaml:"presets"`
}

// ChannelNoticeOn 返回是否在发起频道发公开提示，默认开。
func (p Punish) ChannelNoticeOn() bool { return p.ChannelNotice == nil || *p.ChannelNotice }

type Archive struct {
	Enabled       bool     `yaml:"enabled"`
	Interval      Duration `yaml:"interval"`
	InactiveAfter Duration `yaml:"inactive_after"`
	MaxActive     int      `yaml:"max_active"`
	// TriggerActive 触发线（缓冲）：活跃帖（扣掉长期无活动的）超过这个数才开始挤，一次挤回 MaxActive。
	// 0 或不大于 MaxActive＝没有缓冲，一过 MaxActive 就挤。
	TriggerActive   int      `yaml:"trigger_active"`
	PinnedKeepAlive Duration `yaml:"pinned_keepalive"`
	Exclude         []string `yaml:"exclude"`
	ReportChannel   string   `yaml:"report_channel"`
	DryRun          bool     `yaml:"dry_run"`
	// 以下是可选规则，说明见 archive_extra.go。
	// InactiveOff 关掉「多少天没动静就归档」，只有超上限才挤。
	InactiveOff bool `yaml:"inactive_off"`
	// ProtectNew、Protected 新帖保护：保护频道里创建不满 ProtectNew 的帖子不归档。
	ProtectNew Duration `yaml:"protect_new"`
	Protected  []string `yaml:"protected"`
	// Priority 优先归档频道。
	Priority []string `yaml:"priority"`
	// TopLink 归档前在帖子里发「回到顶部」（优先归档频道除外）。
	TopLink bool `yaml:"top_link"`
	// TopLinkAuthors 这些账号（比如原 The Archive BOT）以前发的回顶消息也一并删掉，免得新旧两条叠在帖子里。
	TopLinkAuthors []string `yaml:"top_link_authors"`
	// KeepAliveMessage 置顶帖保活时发一条消息再删（原归档 bot 的做法）；false＝只做一次不改内容的编辑。
	KeepAliveMessage bool `yaml:"keepalive_message"`
	// StartupChannel 启动时发「已启动」的频道。空＝不发。
	StartupChannel   string                  `yaml:"startup_channel"`
	PinnedModeration ArchivePinnedModeration `yaml:"pinned_moderation"`
	// Guilds 按服务器 key 覆盖上面的设置。
	Guilds map[string]ArchiveGuild `yaml:"guilds"`
}

// FourWord 是四字处罚、四字恢复（/处罚 面板「种类」里的两项，原 TPB 的 /四字）的固定设置（只在主服务器用）。
// 处罚：摘掉 NormalRole、加上 PenaltyRole，禁言 Mute、同时警告 Warn，并在 PublicChannel @ 对方发 Message。
// 恢复：摘掉 PenaltyRole、加回 NormalRole。
type FourWord struct {
	PublicChannel string   `yaml:"public_channel"`
	NormalRole    string   `yaml:"normal_role"`
	PenaltyRole   string   `yaml:"penalty_role"`
	Message       string   `yaml:"message"`
	Mute          Duration `yaml:"mute"`
	Warn          Duration `yaml:"warn"`
}

// Enabled 四字有没有配置。
func (f FourWord) Enabled() bool { return f.NormalRole != "" && f.PenaltyRole != "" }

// AutoDelete 一个自动删消息的频道。
type AutoDelete struct {
	Channel   string   `yaml:"channel"`
	KeepRoles []string `yaml:"keep_roles"` // 这些身份组发的不删
	KeepUsers []string `yaml:"keep_users"` // 这些人发的不删
}

type BackTop struct {
	Enabled bool `yaml:"enabled"`
}

var snowflake = regexp.MustCompile(`^[0-9]{15,22}$`)

// Load 读配置并把名字换成 ID。任何一个名字对不上都直接报错，不让 bot 带着错配置启动。
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(b)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func Parse(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("配置文件格式错误：%w", err)
	}
	if err := c.resolve(); err != nil {
		return nil, err
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) id(s string, errs *[]string, where string) string {
	s = strings.TrimSpace(s)
	if snowflake.MatchString(s) {
		return s
	}
	if v, ok := c.Aliases[s]; ok && snowflake.MatchString(v) {
		return v
	}
	*errs = append(*errs, fmt.Sprintf("%s：%q 既不是 ID 也不在 aliases 里", where, s))
	return s
}

func (c *Config) ids(list []string, errs *[]string, where string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, c.id(s, errs, where))
	}
	return out
}

func (c *Config) resolve() error {
	var errs []string
	for k, v := range c.Aliases {
		if !snowflake.MatchString(v) {
			errs = append(errs, fmt.Sprintf("aliases.%s 的值 %q 不是 ID", k, v))
		}
	}
	for gi := range c.Guilds {
		g := &c.Guilds[gi]
		g.ID = c.id(g.ID, &errs, "guilds."+g.Key+".id")
		for k, v := range g.Channels {
			g.Channels[k] = c.id(v, &errs, "guilds."+g.Key+".channels."+k)
		}
		for k, v := range g.Roles {
			g.Roles[k] = c.id(v, &errs, "guilds."+g.Key+".roles."+k)
		}
	}
	for i := range c.Ranks {
		r := &c.Ranks[i]
		r.Roles = c.ids(r.Roles, &errs, "ranks."+r.Name+".roles")
		r.Users = c.ids(r.Users, &errs, "ranks."+r.Name+".users")
	}
	for i := range c.Grants {
		g := &c.Grants[i]
		g.Roles = c.ids(g.Roles, &errs, "grants."+g.Name+".roles")
		g.Users = c.ids(g.Users, &errs, "grants."+g.Name+".users")
		for k, r := range g.Actions {
			where := "grants." + g.Name + ".actions." + k
			r.Scope = c.ids(r.Scope, &errs, where+".scope")
			r.Approvers = c.ids(r.Approvers, &errs, where+".approvers")
			r.Roles = c.ids(r.Roles, &errs, where+".roles")
			g.Actions[k] = r
		}
	}
	for i, grp := range c.Offices.Exclusive {
		c.Offices.Exclusive[i] = c.ids(grp, &errs, "offices.exclusive")
	}
	pre := map[string][]string{}
	for k, v := range c.Offices.Prerequisites {
		pre[c.id(k, &errs, "offices.prerequisites")] = c.ids(v, &errs, "offices.prerequisites."+k)
	}
	c.Offices.Prerequisites = pre
	c.resolveSweep(&errs)
	apply := map[string]RoleApply{}
	for k, r := range c.RoleApply {
		where := "role_apply." + k
		id := c.id(k, &errs, where)
		if _, dup := apply[id]; dup {
			errs = append(errs, fmt.Sprintf("%s：同一个身份组写了两次", where))
		}
		if r.ReviewChannel != "" {
			r.ReviewChannel = c.id(r.ReviewChannel, &errs, where+".review_channel")
		}
		r.Voters = c.ids(r.Voters, &errs, where+".voters")
		if a := strings.TrimSpace(r.Announce); a != "" && a != AnnounceOff {
			r.Announce = c.id(a, &errs, where+".announce")
		}
		c.resolveApplyExtra(&r, &errs, where)
		apply[id] = r
	}
	c.RoleApply = apply
	c.Approval.Approvers = c.ids(c.Approval.Approvers, &errs, "approval.approvers")
	c.Archive.Exclude = c.ids(c.Archive.Exclude, &errs, "archive.exclude")
	if c.Archive.ReportChannel != "" {
		c.Archive.ReportChannel = c.id(c.Archive.ReportChannel, &errs, "archive.report_channel")
	}
	c.resolveArchiveExtra(&errs)
	c.SuperUsers = c.ids(c.SuperUsers, &errs, "super_users")
	c.HonorRoles = c.ids(c.HonorRoles, &errs, "honor_roles")
	c.HonorSelfRestore = c.ids(c.HonorSelfRestore, &errs, "honor_self_restore")
	c.NoDelete = c.ids(c.NoDelete, &errs, "no_delete")
	seenAD := map[string]bool{}
	for i := range c.AutoDelete {
		a := &c.AutoDelete[i]
		where := fmt.Sprintf("auto_delete[%d]", i)
		a.Channel = c.id(a.Channel, &errs, where+".channel")
		if seenAD[a.Channel] {
			errs = append(errs, where+"：同一个频道写了两次")
		}
		seenAD[a.Channel] = true
		a.KeepRoles = c.ids(a.KeepRoles, &errs, where+".keep_roles")
		a.KeepUsers = c.ids(a.KeepUsers, &errs, where+".keep_users")
	}
	if c.FourWord.PublicChannel != "" {
		c.FourWord.PublicChannel = c.id(c.FourWord.PublicChannel, &errs, "four_word.public_channel")
	}
	if c.FourWord.NormalRole != "" {
		c.FourWord.NormalRole = c.id(c.FourWord.NormalRole, &errs, "four_word.normal_role")
	}
	if c.FourWord.PenaltyRole != "" {
		c.FourWord.PenaltyRole = c.id(c.FourWord.PenaltyRole, &errs, "four_word.penalty_role")
	}
	c.resolveCreatorReview(&errs)
	c.resolveControlledInvite(&errs)
	c.resolveInviteLog(&errs)
	c.resolveIssueSync(&errs)
	c.resolveSelfMod(&errs)
	c.resolveMidTier(&errs)
	c.resolvePunishPresets(&errs)
	c.resolveRoleRotation(&errs)
	c.resolveTitleGuard(&errs)
	c.resolveTicket(&errs)
	c.resolveInbox(&errs)
	c.resolveProposalGate(&errs)
	c.resolveWishBoard(&errs)
	c.resolveRoleSync(&errs)
	seenNotify := map[string]bool{}
	for i := range c.NotifyRoles {
		r := &c.NotifyRoles[i]
		where := fmt.Sprintf("notify_roles[%d]", i)
		r.Role = c.id(r.Role, &errs, where+".role")
		if seenNotify[r.Role] {
			errs = append(errs, where+"：同一个身份组写了两次")
		}
		seenNotify[r.Role] = true
		// 成员能自己领的组不能是职务组（ranks 里的组），否则谁都能给自己升职
		for _, rk := range c.Ranks {
			for _, id := range rk.Roles {
				if id == r.Role {
					errs = append(errs, where+"：职务组（ranks 里的组）不能当通知身份组")
				}
			}
		}
		if strings.TrimSpace(r.Description) == "" {
			errs = append(errs, where+"：要写 description（面板上显示的说明）")
		}
	}
	if len(c.NotifyRoles) > 25 {
		errs = append(errs, "notify_roles 最多 25 个（Discord 下拉菜单的上限）")
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("配置文件有 %d 处错误：\n  %s", len(errs), strings.Join(errs, "\n  "))
	}
	return nil
}

func (c *Config) validate() error {
	var errs []string
	primary := 0
	for _, g := range c.Guilds {
		if g.Primary {
			primary++
		}
	}
	if len(c.Guilds) == 0 || primary != 1 {
		errs = append(errs, "guilds 里必须有且只有一个 primary: true 的服务器")
	}
	for _, g := range c.Grants {
		for k, r := range g.Actions {
			if !KnownAction(k) {
				errs = append(errs, fmt.Sprintf("grants.%s.actions：不认识的动作 %q", g.Name, k))
			}
			switch r.Approval {
			case "", "direct", "confirm", "second":
			default:
				errs = append(errs, fmt.Sprintf("grants.%s.actions.%s.approval 只能是 direct/confirm/second", g.Name, k))
			}
		}
	}
	for id, r := range c.RoleApply {
		where := "role_apply." + c.Name(id)
		c.fillCreatorDefaults(&r)
		errs = append(errs, NormalizeRule(id, &r, where)...)
		c.RoleApply[id] = r
	}
	errs = append(errs, c.validateSweep()...)
	errs = append(errs, c.FourWord.problems(c)...)
	errs = append(errs, c.Aff.problems()...)
	errs = append(errs, c.validateCreatorReview()...)
	errs = append(errs, c.Stats.problems()...)
	errs = append(errs, c.validateControlledInvite()...)
	errs = append(errs, c.validateInviteLog()...)
	errs = append(errs, c.Summary.problems()...)
	errs = append(errs, c.validateSelfMod()...)
	errs = append(errs, c.validateMidTier()...)
	errs = append(errs, c.validatePunishPresets()...)
	errs = append(errs, c.Contest.problems()...)
	errs = append(errs, c.RoleRotation.problems()...)
	errs = append(errs, c.Election.problems()...)
	errs = append(errs, c.TitleGuard.problems()...)
	errs = append(errs, c.Ticket.problems()...)
	errs = append(errs, c.IssueSync.problems()...)
	errs = append(errs, c.Inbox.problems()...)
	errs = append(errs, c.Approval.problems()...)
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("配置文件有 %d 处错误：\n  %s", len(errs), strings.Join(errs, "\n  "))
	}
	if c.Approval.ConfirmTTL == 0 {
		c.Approval.ConfirmTTL = Duration(10 * 60 * 1e9)
	}
	if c.Approval.ApproveTTL == 0 {
		c.Approval.ApproveTTL = Duration(24 * 3600 * 1e9)
	}
	return nil
}

// Guild 按 ID 找服务器设置。
func (c *Config) Guild(id string) *Guild {
	for i := range c.Guilds {
		if c.Guilds[i].ID == id {
			return &c.Guilds[i]
		}
	}
	return nil
}

func (c *Config) PrimaryGuild() *Guild {
	for i := range c.Guilds {
		if c.Guilds[i].Primary {
			return &c.Guilds[i]
		}
	}
	return nil
}

// Name 反查 ID 的别名，没有就返回 ID 本身。用于日志和确认卡。
func (c *Config) Name(id string) string {
	for k, v := range c.Aliases {
		if v == id {
			return k
		}
	}
	return id
}

// ApplyRule 返回身份组的申请规则；没配的组返回 nil（照旧直接领取）。
func (c *Config) ApplyRule(roleID string) *RoleApply {
	if r, ok := c.RoleApply[roleID]; ok {
		return &r
	}
	return nil
}

func (c *Config) IsSuper(userID string) bool {
	for _, u := range c.SuperUsers {
		if u == userID {
			return true
		}
	}
	return false
}

// problems 检查四字设置。整段不写就不检查（不启用）。
func (f FourWord) problems(c *Config) []string {
	if f == (FourWord{}) {
		return nil
	}
	var errs []string
	if f.NormalRole == "" || f.PenaltyRole == "" {
		errs = append(errs, "four_word：normal_role（正常身份组）和 penalty_role（处罚身份组）都要填")
	} else if f.NormalRole == f.PenaltyRole {
		errs = append(errs, "four_word：正常身份组和处罚身份组不能相同")
	}
	if f.PublicChannel == "" {
		errs = append(errs, "four_word：要填 public_channel（公示频道）")
	}
	if n := len([]rune(strings.TrimSpace(f.Message))); n == 0 || n > 1900 {
		errs = append(errs, "four_word：要填 message（固定话术，1～1900 字）")
	}
	if f.Mute <= 0 || f.Mute.D() > MaxMute {
		errs = append(errs, "four_word.mute：禁言时长要大于 0、不超过 365 天")
	}
	if f.Warn <= 0 {
		errs = append(errs, "four_word.warn：警告时长要大于 0")
	}
	for _, g := range c.Guilds {
		if w := g.Roles["warned"]; w != "" && (w == f.NormalRole || w == f.PenaltyRole) {
			errs = append(errs, "four_word：正常身份组、处罚身份组不能和被警告者身份组相同")
		}
	}
	return errs
}

// Aff 反商业化 aff 阶梯处罚：发推广、返利链接的人，
// 按他以前的有效 aff 次数（所有服务器合计、不算撤销的）自动定处罚。档位、默认理由、私信说明都在这里。
type Aff struct {
	// Tiers 第 1 档是第 1 次，第 2 档是第 2 次……次数超过档数时用最后一档。
	Tiers         []AffTier `yaml:"tiers"`
	DefaultReason string    `yaml:"default_reason"`
	// DMNote 私信里接在处罚通知后面的说明（社区允许分享合规渠道，但不能带邀请码、返利后缀）。
	DMNote string `yaml:"dm_note"`
	// NextTip 还有更重的档时的提示，{next} 换成下一档的处罚；RepeatTip 已经是最重一档时的提示。
	NextTip   string `yaml:"next_tip"`
	RepeatTip string `yaml:"repeat_tip"`
}

// AffTier 一档：禁言多久（可以不写＝不禁言），同时警告多久（可以不写＝不警告），两个不能都不写。
type AffTier struct {
	Mute Duration `yaml:"mute"`
	Warn Duration `yaml:"warn"`
}

// DefaultAffTiers PR #53 的默认档位：第 1 次警告 3 天；第 2 次起禁言 3 天并警告 30 天。
var DefaultAffTiers = []AffTier{
	{Warn: Duration(3 * 24 * time.Hour)},
	{Mute: Duration(3 * 24 * time.Hour), Warn: Duration(30 * 24 * time.Hour)},
}

// TierList 配置的档位，没写用默认。
func (a Aff) TierList() []AffTier {
	if len(a.Tiers) == 0 {
		return DefaultAffTiers
	}
	return a.Tiers
}

// Tier 以前已经有 prior 次有效记录时，这一次用哪一档。
func (a Aff) Tier(prior int) AffTier {
	t := a.TierList()
	return t[min(max(prior, 0), len(t)-1)]
}

// Reason 没写理由时用的默认理由。
func (a Aff) Reason() string {
	if strings.TrimSpace(a.DefaultReason) != "" {
		return a.DefaultReason
	}
	return "违规发布带推广/返利性质（aff）的内容"
}

// Summary 这一档写成一句话，比如「警告 3 天」「禁言 3 天，同时警告 30 天」。
func (t AffTier) Summary() string {
	switch {
	case t.Mute > 0 && t.Warn > 0:
		return "禁言 " + HumanDuration(t.Mute.D()) + "，同时警告 " + HumanDuration(t.Warn.D())
	case t.Mute > 0:
		return "禁言 " + HumanDuration(t.Mute.D())
	}
	return "警告 " + HumanDuration(t.Warn.D())
}

func (a Aff) problems() []string {
	var errs []string
	for i, t := range a.Tiers {
		if t.Mute <= 0 && t.Warn <= 0 {
			errs = append(errs, fmt.Sprintf("aff.tiers 第 %d 档：禁言和警告不能都不写", i+1))
		}
		if t.Mute.D() > MaxMute {
			errs = append(errs, fmt.Sprintf("aff.tiers 第 %d 档：禁言最长 365 天", i+1))
		}
	}
	return errs
}

// problems 检查 approval.per_hour、approval.daily_targets：写错动作名会被悄悄忽略，所以要报错。
func (a Approval) problems() []string {
	var errs []string
	for _, m := range []struct {
		name string
		v    map[string]int
	}{{"per_hour", a.PerHour}, {"daily_targets", a.DailyTargets}} {
		for k, n := range m.v {
			if !KnownAction(k) {
				errs = append(errs, fmt.Sprintf("approval.%s：不认识的动作 %q", m.name, k))
			}
			if n < 0 {
				errs = append(errs, fmt.Sprintf("approval.%s.%s 不能是负数", m.name, k))
			}
		}
	}
	for k, n := range a.Escalate {
		if _, ok := EscalateKeys[k]; !ok {
			errs = append(errs, fmt.Sprintf("approval.escalate：不认识的情形 %q", k))
		}
		if n < 0 {
			errs = append(errs, fmt.Sprintf("approval.escalate.%s 不能是负数", k))
		}
	}
	return errs
}

// VoteEligibility 计票资格：只算持已验证组（服务器 roles.verified）、入服满 JoinDays 天的成员。
type VoteEligibility struct {
	// JoinDays 入服满几天。不写＝7；写 0＝不看入服天数。
	JoinDays *int `yaml:"join_days"`
}

// DefaultVoteJoinDays 计票资格默认的入服天数。
const DefaultVoteJoinDays = 7

// VoteJoinDays 计票资格要求的入服天数。
func (c *Config) VoteJoinDays() int {
	if c == nil || c.VoteEligibility.JoinDays == nil {
		return DefaultVoteJoinDays
	}
	return *c.VoteEligibility.JoinDays
}
