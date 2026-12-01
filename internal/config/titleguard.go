package config

import (
	"net/url"
	"strings"
)

// TitleGuard 是标题规范（/标题规范）的设置。
//
// 判定规则（词典、互斥关系、分词词库、TAG 映射）和运行参数（总开关、宽限时长、自动整改、队列速率……）
// 和旧 bot 一样存在数据库里，用 /标题规范 改；这里只放进程级的东西。
// 谁能用 /标题规范 的哪一块，只看能力表（grants）里的 titleguard_* 动作。
type TitleGuard struct {
	// Enabled 打开本模块。不写＝不开。
	Enabled bool `yaml:"enabled"`
	// Guild 管哪个服务器（ID 或 aliases 里的名字）。不写＝primary 服务器。
	Guild string `yaml:"guild"`
	// DryRun 试运行：照常检查、建案、记日志，但不发整改通知、不改标题和 TAG，
	// 只把「本来要做什么」发到 report_channel。不写＝true（默认试运行）。
	// 确认判定没问题后再写 false 正式开工。
	DryRun *bool `yaml:"dry_run"`
	// ReportChannel 试运行报告发到哪个频道（ID 或 aliases 里的名字）。不写＝只记日志。
	ReportChannel string `yaml:"report_channel"`
	// SeedDict 词典是空的时候，启动时导入内置的默认词表（取自旧 bot 的 tools/seed-dict.json）。
	SeedDict bool `yaml:"seed_dict"`
	// LLM 模型判定（标题正文的语义定性、申诉复核）。默认关。
	LLM TitleGuardLLM `yaml:"llm"`
}

// TitleGuardLLM 是模型接口的设置。OpenAI 兼容接口（Chat Completions 或 Responses）。
// 密钥不写在这里：先读 systemd 凭据目录里的 key_credential 文件，没有再读环境变量 key_env，读完从环境里去掉。
type TitleGuardLLM struct {
	Enabled bool `yaml:"enabled"`
	// BaseURL 接口地址，如 https://api.example.com/v1（不带结尾的 /chat/completions）
	BaseURL string `yaml:"base_url"`
	Model   string `yaml:"model"`
	// Protocol chat（默认）或 responses
	Protocol string `yaml:"protocol"`
	// Timeout 闲置超时：连续这么久没收到任何数据才算卡住（不是总时长）。默认 4m。
	Timeout Duration `yaml:"timeout"`
	// ToolMode 怎么要结构化结果：cascade（默认，forced → auto → json 依次降级）、forced、auto、json
	ToolMode string `yaml:"tool_mode"`
	// Stream 走不走流式，默认走（闲置超时要靠它）。个别网关不支持流式工具调用时写 false。
	Stream *bool `yaml:"stream"`
	// KeyCredential systemd 凭据名（LoadCredential=名字:文件），默认 titleguard_llm_key
	KeyCredential string `yaml:"key_credential"`
	// KeyEnv 环境变量名，默认 TITLEGUARD_LLM_API_KEY（和旧 bot 同名）
	KeyEnv string `yaml:"key_env"`
}

// IsDryRun 不写 dry_run 时按试运行处理。
func (t TitleGuard) IsDryRun() bool { return t.DryRun == nil || *t.DryRun }

// StreamOn 不写时走流式。
func (l TitleGuardLLM) StreamOn() bool { return l.Stream == nil || *l.Stream }

// CredentialName 凭据名，带默认值。
func (l TitleGuardLLM) CredentialName() string {
	if s := strings.TrimSpace(l.KeyCredential); s != "" {
		return s
	}
	return "titleguard_llm_key"
}

// EnvName 环境变量名，带默认值。
func (l TitleGuardLLM) EnvName() string {
	if s := strings.TrimSpace(l.KeyEnv); s != "" {
		return s
	}
	return "TITLEGUARD_LLM_API_KEY"
}

func (c *Config) resolveTitleGuard(errs *[]string) {
	t := &c.TitleGuard
	if t.Guild != "" {
		t.Guild = c.id(t.Guild, errs, "title_guard.guild")
	}
	if t.ReportChannel != "" {
		t.ReportChannel = c.id(t.ReportChannel, errs, "title_guard.report_channel")
	}
}

func (t TitleGuard) problems() []string {
	var errs []string
	l := t.LLM
	switch l.Protocol {
	case "", "chat", "responses":
	default:
		errs = append(errs, "title_guard.llm.protocol 只能是 chat 或 responses")
	}
	switch l.ToolMode {
	case "", "cascade", "forced", "auto", "json":
	default:
		errs = append(errs, "title_guard.llm.tool_mode 只能是 cascade/forced/auto/json")
	}
	if l.Timeout < 0 {
		errs = append(errs, "title_guard.llm.timeout 不能是负数")
	}
	if l.Enabled {
		if strings.TrimSpace(l.Model) == "" {
			errs = append(errs, "title_guard.llm.enabled 打开时要写 model")
		}
		u, err := url.Parse(strings.TrimSpace(l.BaseURL))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			errs = append(errs, "title_guard.llm.base_url 要写成 https://… 的接口地址")
		}
	}
	return errs
}
