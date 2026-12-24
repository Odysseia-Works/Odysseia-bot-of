package config

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// IssueSync 是开发服 bug 反馈帖同步到 GitHub issue（模块 issuesync）：
// 论坛里有新帖就开一个 issue（标题、首楼原文、DC 原帖链接、附图），在原帖回一句；
// 帖主的后续补充、别人被点了 📌 的补充同步成 issue 评论；issue 关掉后在原帖说一声。
//
// 这个服务器不用写进 guilds：模块只认这里写的 guild 和 forum，别的模块（处罚、统计……）照旧碰不到它。
// GitHub 用 GitHub App 登录：App ID 从环境变量 GITHUB_APP_ID 读，私钥从 systemd 凭据 github_app_key
// （或环境变量 GITHUB_APP_KEY_FILE 指的文件）读，都不进配置。整段不写＝不开。
type IssueSync struct {
	// Guild 开发服的服务器 ID（或别名）。
	Guild string `yaml:"guild"`
	// Forum 要同步的论坛频道（bug反馈）。
	Forum string `yaml:"forum"`
	// Targets 可以开 issue 的仓库，第一个是默认仓库（分不出来时放这里）。
	Targets []IssueTarget `yaml:"targets"`
	// AssetsRepo 存图片、视频的私有仓库（owner/name）。不写＝图片只放 DC 链接（一天左右会失效）。
	AssetsRepo string `yaml:"assets_repo"`
	// Label 开 issue 时加的标签，也用它找「已经关掉的同步 issue」。默认 dc-bug。
	Label string `yaml:"label"`
	// PinEmoji 别人的补充被点了这个反应才同步。默认 📌。
	PinEmoji string `yaml:"pin_emoji"`
	// Operators 能点「改到前端/后端」「并到 #N」的人：用户或身份组（开发服里的）。
	Operators IssueOperators `yaml:"operators"`
	// ResolvedTags 论坛标签（名字或 ID）：帖子带着这些标签就当已经解决，补开旧帖时跳过。
	ResolvedTags []string `yaml:"resolved_tags"`
	// FixedTag issue 修好关掉后给帖子加的论坛标签（名字或 ID，要论坛里有）。不写＝不加。
	FixedTag string `yaml:"fixed_tag"`
	// Since 只同步这个时间以后发的帖子（RFC3339，例如 2025-01-01T00:00:00Z）。不写＝模块第一次启动的时间。
	Since string `yaml:"since"`
	// BackfillDays Since 之前、这么多天以内还没解决的旧帖也补开 issue。0＝不补。
	BackfillDays int `yaml:"backfill_days"`
	// BackfillDryRun 补开旧帖只在日志里列出会开哪些，不真开（先人工看一遍清单）。
	BackfillDryRun bool `yaml:"backfill_dry_run"`
	// Poll 多久扫一次论坛（新帖、补充）。默认 2m。
	Poll Duration `yaml:"poll"`
	// ClosePoll 多久查一次 GitHub 上刚关掉的 issue。默认 5m。
	ClosePoll Duration `yaml:"close_poll"`
	// Footer issue 正文末尾的说明（Markdown，例如写清修好后 PR 里怎么引用这个 issue）。
	// 不写＝默认的一句「由 Discord 论坛自动同步。」
	Footer string `yaml:"footer"`

	since time.Time
}

// IssueTarget 是一个可以开 issue 的仓库。
type IssueTarget struct {
	// Key 短名（按钮、数据库里用），例如 web、api。
	Key string `yaml:"key"`
	// Repo GitHub 仓库 owner/name。
	Repo string `yaml:"repo"`
	// Name 给人看的名字，例如 前端、后端。
	Name string `yaml:"name"`
	// Tags 帖子带着这些论坛标签就进这个仓库（标签优先于关键词）。写标签名或标签 ID 都行。
	Tags []string `yaml:"tags"`
	// Keywords 标题或首楼里有这些词就进这个仓库（不分大小写）。
	Keywords []string `yaml:"keywords"`
}

// IssueOperators 能点按钮的人。
type IssueOperators struct {
	Users []string `yaml:"users"`
	Roles []string `yaml:"roles"`
}

// FooterText issue 正文末尾的说明。
func (s IssueSync) FooterText() string {
	if t := strings.TrimSpace(s.Footer); t != "" {
		return t
	}
	return "由 Discord 论坛自动同步。"
}

// Enabled 有没有配置。
func (s IssueSync) Enabled() bool { return s.Guild != "" && s.Forum != "" && len(s.Targets) > 0 }

// SinceTime 只同步这个时间以后的帖子；零值＝没写。
func (s IssueSync) SinceTime() time.Time { return s.since }

// Target 按短名找仓库，没有返回 nil。
func (s *IssueSync) Target(key string) *IssueTarget {
	for i := range s.Targets {
		if s.Targets[i].Key == key {
			return &s.Targets[i]
		}
	}
	return nil
}

// TargetByRepo 按 owner/name 找仓库（不分大小写），没有返回 nil。
func (s *IssueSync) TargetByRepo(repo string) *IssueTarget {
	for i := range s.Targets {
		if strings.EqualFold(s.Targets[i].Repo, repo) {
			return &s.Targets[i]
		}
	}
	return nil
}

// PollEvery 扫论坛的间隔。
func (s IssueSync) PollEvery() time.Duration {
	if s.Poll.D() <= 0 {
		return 2 * time.Minute
	}
	return s.Poll.D()
}

// ClosePollEvery 查关掉的 issue 的间隔。
func (s IssueSync) ClosePollEvery() time.Duration {
	if s.ClosePoll.D() <= 0 {
		return 5 * time.Minute
	}
	return s.ClosePoll.D()
}

// LabelName 同步 issue 的标签。
func (s IssueSync) LabelName() string {
	if strings.TrimSpace(s.Label) == "" {
		return "dc-bug"
	}
	return strings.TrimSpace(s.Label)
}

// Pin 同步别人补充用的反应。
func (s IssueSync) Pin() string {
	if strings.TrimSpace(s.PinEmoji) == "" {
		return "📌"
	}
	return strings.TrimSpace(s.PinEmoji)
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
var targetKey = regexp.MustCompile(`^[a-z0-9_-]{1,16}$`)

func (c *Config) resolveIssueSync(errs *[]string) {
	s := &c.IssueSync
	if !s.Enabled() {
		return
	}
	s.Guild = c.id(s.Guild, errs, "issue_sync.guild")
	s.Forum = c.id(s.Forum, errs, "issue_sync.forum")
	s.Operators.Users = c.ids(s.Operators.Users, errs, "issue_sync.operators.users")
	s.Operators.Roles = c.ids(s.Operators.Roles, errs, "issue_sync.operators.roles")
	if strings.TrimSpace(s.Since) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(s.Since))
		if err != nil {
			*errs = append(*errs, fmt.Sprintf("issue_sync.since：%q 不是 RFC3339 时间（例如 2025-01-01T00:00:00Z）", s.Since))
		}
		s.since = t
	}
}

func (s IssueSync) problems() []string {
	if s.Guild == "" && s.Forum == "" && len(s.Targets) == 0 {
		return nil
	}
	var errs []string
	if s.Guild == "" || s.Forum == "" {
		errs = append(errs, "issue_sync：guild、forum 都要写")
	}
	if len(s.Targets) == 0 {
		errs = append(errs, "issue_sync.targets 至少写一个仓库")
	}
	seen := map[string]bool{}
	for i, t := range s.Targets {
		where := fmt.Sprintf("issue_sync.targets[%d]", i)
		if !targetKey.MatchString(t.Key) {
			errs = append(errs, where+".key 只能是 1～16 个小写字母、数字、-、_")
		}
		if seen[t.Key] {
			errs = append(errs, where+".key 重复了")
		}
		seen[t.Key] = true
		if !repoName.MatchString(t.Repo) {
			errs = append(errs, where+".repo 要写成 owner/name")
		}
		if strings.TrimSpace(t.Name) == "" {
			errs = append(errs, where+".name 要写（给人看的名字）")
		}
	}
	if s.AssetsRepo != "" && !repoName.MatchString(s.AssetsRepo) {
		errs = append(errs, "issue_sync.assets_repo 要写成 owner/name")
	}
	if s.BackfillDays < 0 || s.BackfillDays > 90 {
		errs = append(errs, "issue_sync.backfill_days 要在 0～90 之间")
	}
	if s.Poll.D() != 0 && s.Poll.D() < 30*time.Second {
		errs = append(errs, "issue_sync.poll 不能短于 30s")
	}
	if s.ClosePoll.D() != 0 && s.ClosePoll.D() < time.Minute {
		errs = append(errs, "issue_sync.close_poll 不能短于 1m")
	}
	return errs
}
