package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ---- 答题验证（/验证）----

// Verify 是答题验证的设置。成员在验证面板点「开始答题」，答对全部题目就发缓冲区（buffer_mode）
// 或已验证身份组；缓冲区期满自动升级为已验证。不写 verified_role＝不开。
// 「答题处罚」不在这里（由另外的 bot 处理）。
type Verify struct {
	// Guild 在哪个服务器用，不写＝主服务器（primary）。
	Guild string `yaml:"guild"`
	// VerifiedRole 已验证身份组；BufferRole 缓冲区；UpperBufferRole 高级缓冲区（Main 里不会再发，只参与升级和查询）。
	VerifiedRole    string `yaml:"verified_role"`
	BufferRole      string `yaml:"buffer_role"`
	UpperBufferRole string `yaml:"upper_buffer_role"`
	// BufferMode 答对后发缓冲区（true）还是直接发已验证（false）。不写＝true（和 Main 一样）。要 buffer_role。
	BufferMode *bool `yaml:"buffer_mode"`
	// QuestionsPerQuiz 每次抽几道题，默认 5。
	QuestionsPerQuiz int `yaml:"questions_per_quiz"`
	// MaxAttempts 连续答错几次后进入冷却，默认 3。AttemptReset 只算这段时间内的连续答错，默认 24h。
	MaxAttempts  int      `yaml:"max_attempts_per_period"`
	AttemptReset Duration `yaml:"attempt_reset"`
	// FailCooldown 第一次达到上限冷却多久、之后再错冷却多久，默认 [10m, 60m]。
	FailCooldown []Duration `yaml:"fail_cooldown"`
	// BufferUpgradeAfter 缓冲区多久后自动升级，默认 8 天；UpperBufferUpgradeAfter 高级缓冲区，默认 3 天。
	BufferUpgradeAfter      Duration `yaml:"buffer_upgrade_after"`
	UpperBufferUpgradeAfter Duration `yaml:"upper_buffer_upgrade_after"`
	// UpgradeInterval 自动升级多久查一次，默认 1h。
	UpgradeInterval Duration `yaml:"upgrade_interval"`
	// SessionTTL 一次答题多久不动就失效，默认 10 分钟。
	SessionTTL Duration `yaml:"session_ttl"`
	// Messages 答对后附加的提示，不写的用默认提示（defaultVerifyMessages）。
	Messages VerifyMessages `yaml:"messages"`
	// QuestionsFile 题库文件（YAML，也可以直接用 Main 的 questions.json），相对配置文件所在目录。
	// 和 Questions 二选一。
	QuestionsFile string `yaml:"questions_file"`
	// Questions 直接写在配置里的题库。
	Questions []Question `yaml:"questions"`
}

// VerifyMessages 对应 Main 的 verify_messages。
type VerifyMessages struct {
	BufferSuccessZh      string `yaml:"buffer_success_zh"`
	BufferSuccessEn      string `yaml:"buffer_success_en"`
	UpperBufferSuccessZh string `yaml:"upper_buffer_success_zh"`
	UpperBufferSuccessEn string `yaml:"upper_buffer_success_en"`
	VerifiedSuccessZh    string `yaml:"verified_success_zh"`
	VerifiedSuccessEn    string `yaml:"verified_success_en"`
}

// 题型（和 Main 的 questions.json 一样）。
const (
	QSingle   = "single_choice"
	QMultiple = "multiple_choice"
	QFill     = "fill_in_blank"
)

// Question 是一道题，格式和 Main 的 config/verify/questions.json 一样。
type Question struct {
	Type   string    `yaml:"type" json:"type"`
	Answer string    `yaml:"answer" json:"answer"`
	ZhCN   QuestionT `yaml:"zh_cn" json:"zh_cn"`
	EnUS   QuestionT `yaml:"en_us" json:"en_us"`
}

// QuestionT 是一种语言的题面和选项（选项写成「A. 内容」）。
type QuestionT struct {
	Question string   `yaml:"question" json:"question"`
	Choices  []string `yaml:"choices" json:"choices"`
}

// QType 题型，不写算单选（和 Main 一样）。
func (q Question) QType() string {
	if q.Type == "" {
		return QSingle
	}
	return q.Type
}

// Text 返回某种语言的题面，英文没写就用中文。
func (q Question) Text(lang string) QuestionT {
	if lang == LangEN && strings.TrimSpace(q.EnUS.Question) != "" {
		return q.EnUS
	}
	return q.ZhCN
}

// 语言（和 Main 的按钮 custom_id 一样）。
const (
	LangZH = "zh_cn"
	LangEN = "en_us"
)

// ChoiceID 取选项的标识：「A. 内容」→「A」（和 Main 一样按第一个「.」切）。
func ChoiceID(choice string) string {
	before, _, _ := strings.Cut(choice, ".")
	return strings.TrimSpace(before)
}

// 没在配置里写 messages 时用的默认提示。
var defaultVerifyMessages = VerifyMessages{
	BufferSuccessZh:      "\n✅ 已为你加上缓冲区身份组\n本服目前采用缓冲准入：缓冲期内可以浏览资源区，但暂时不能发言。\n缓冲期为 8 天，期满后会自动升级为可以正常发言的身份组。",
	BufferSuccessEn:      "\n✅ You have been given the buffer role\nThis server currently uses buffered access: during the buffer period you can browse the resource channels but cannot post yet.\nThe buffer period lasts 8 days; after that you will be upgraded to a role that can post normally.",
	UpperBufferSuccessZh: "\n✅ 已为你加上缓冲区身份组\n本服目前采用缓冲准入：缓冲期内可以浏览资源区，除答疑频道外暂时不能发言。\n缓冲期为 3 天，期满后会自动升级为可以正常发言的身份组。",
	UpperBufferSuccessEn: "\n✅ You have been given the buffer role\nThis server currently uses buffered access: during the buffer period you can browse the resource channels and post only in the support channel.\nThe buffer period lasts 3 days; after that you will be upgraded to a role that can post normally.",
	VerifiedSuccessZh:    "\n✅ 已为你加上已验证身份组",
	VerifiedSuccessEn:    "\n✅ Verified role added",
}

// Message 取答对后的提示。key 是 buffer_success / upper_buffer_success / verified_success。
func (v *Verify) Message(key, lang string) string {
	pick := func(m VerifyMessages) string {
		zh := lang != LangEN
		switch key {
		case "buffer_success":
			if zh {
				return m.BufferSuccessZh
			}
			return m.BufferSuccessEn
		case "upper_buffer_success":
			if zh {
				return m.UpperBufferSuccessZh
			}
			return m.UpperBufferSuccessEn
		case "verified_success":
			if zh {
				return m.VerifiedSuccessZh
			}
			return m.VerifiedSuccessEn
		}
		return ""
	}
	if s := pick(v.Messages); s != "" {
		return s
	}
	return pick(defaultVerifyMessages)
}

// Enabled 配了已验证身份组才算开。
func (v *Verify) Enabled() bool { return v.VerifiedRole != "" }

// Buffer 答对后是不是发缓冲区。
func (v *Verify) Buffer() bool {
	return v.BufferRole != "" && (v.BufferMode == nil || *v.BufferMode)
}

// VerifySettings 返回某个服务器的答题验证设置；没开或不是这个服务器返回 nil。
func (c *Config) VerifySettings(guildID string) *Verify {
	v := &c.Verify
	if !v.Enabled() || v.Guild != guildID {
		return nil
	}
	return v
}

func (c *Config) resolveVerify(errs *[]string) {
	v := &c.Verify
	if v.Guild != "" {
		v.Guild = c.id(v.Guild, errs, "verify.guild")
	}
	for _, p := range []*string{&v.VerifiedRole, &v.BufferRole, &v.UpperBufferRole} {
		if *p != "" {
			*p = c.id(*p, errs, "verify 的身份组")
		}
	}
}

func (c *Config) validateVerify() []string {
	v := &c.Verify
	if !v.Enabled() {
		if v.BufferRole != "" || v.UpperBufferRole != "" || len(v.Questions) > 0 || v.QuestionsFile != "" {
			return []string{"verify：写了设置但没写 verified_role（已验证身份组）"}
		}
		return nil
	}
	var errs []string
	if v.Guild == "" {
		if g := c.PrimaryGuild(); g != nil {
			v.Guild = g.ID
		}
	} else if c.Guild(v.Guild) == nil {
		errs = append(errs, "verify.guild：不在 guilds 里")
	}
	roles := map[string]string{}
	for name, id := range map[string]string{"verified_role": v.VerifiedRole, "buffer_role": v.BufferRole, "upper_buffer_role": v.UpperBufferRole} {
		if id == "" {
			continue
		}
		if prev, dup := roles[id]; dup {
			errs = append(errs, fmt.Sprintf("verify：%s 和 %s 不能是同一个身份组", prev, name))
		}
		roles[id] = name
		if g := c.Guild(v.Guild); g != nil && g.Roles["warned"] == id {
			errs = append(errs, "verify."+name+"：不能是被警告者身份组")
		}
	}
	if v.BufferMode != nil && *v.BufferMode && v.BufferRole == "" {
		errs = append(errs, "verify：buffer_mode 打开时要填 buffer_role（缓冲区身份组）")
	}
	if v.QuestionsPerQuiz == 0 {
		v.QuestionsPerQuiz = 5
	}
	if v.QuestionsPerQuiz < 1 || v.QuestionsPerQuiz > 25 {
		errs = append(errs, "verify.questions_per_quiz 要在 1～25 之间")
	}
	if v.MaxAttempts == 0 {
		v.MaxAttempts = 3
	}
	if v.MaxAttempts < 1 {
		errs = append(errs, "verify.max_attempts_per_period 至少是 1")
	}
	setDefault := func(d *Duration, def time.Duration, name string) {
		if *d < 0 {
			errs = append(errs, "verify."+name+" 不能是负数")
		}
		if *d == 0 {
			*d = Duration(def)
		}
	}
	setDefault(&v.AttemptReset, 24*time.Hour, "attempt_reset")
	setDefault(&v.BufferUpgradeAfter, 8*24*time.Hour, "buffer_upgrade_after")
	setDefault(&v.UpperBufferUpgradeAfter, 3*24*time.Hour, "upper_buffer_upgrade_after")
	setDefault(&v.UpgradeInterval, time.Hour, "upgrade_interval")
	setDefault(&v.SessionTTL, 10*time.Minute, "session_ttl")
	if v.UpgradeInterval > 0 && v.UpgradeInterval.D() < time.Minute {
		errs = append(errs, "verify.upgrade_interval 至少 1m")
	}
	if len(v.FailCooldown) == 0 {
		v.FailCooldown = []Duration{Duration(10 * time.Minute), Duration(time.Hour)}
	}
	if len(v.FailCooldown) > 2 {
		errs = append(errs, "verify.fail_cooldown 最多两个时长（第一次、之后）")
	}
	for _, d := range v.FailCooldown {
		if d <= 0 {
			errs = append(errs, "verify.fail_cooldown 的时长要大于 0")
		}
	}
	if v.QuestionsFile != "" && len(v.Questions) > 0 {
		errs = append(errs, "verify：questions_file 和 questions 只能写一个")
	}
	if v.QuestionsFile == "" {
		errs = append(errs, v.checkBank()...)
	}
	return errs
}

// checkBank 检查题库：每道题格式对、题数够抽。
func (v *Verify) checkBank() []string {
	var errs []string
	if len(v.Questions) < v.QuestionsPerQuiz {
		errs = append(errs, fmt.Sprintf("verify：题库只有 %d 道题，不够每次抽 %d 道", len(v.Questions), v.QuestionsPerQuiz))
	}
	for i, q := range v.Questions {
		for _, e := range q.Problems() {
			errs = append(errs, fmt.Sprintf("verify 题库第 %d 题：%s", i+1, e))
		}
	}
	return errs
}

// Problems 检查一道题。
func (q Question) Problems() []string {
	var errs []string
	if strings.TrimSpace(q.ZhCN.Question) == "" {
		errs = append(errs, "zh_cn.question（中文题面）不能空")
	}
	if n := len([]rune(q.ZhCN.Question)); n > 1000 || len([]rune(q.EnUS.Question)) > 1000 {
		errs = append(errs, "题面最多 1000 字")
	}
	ans := strings.TrimSpace(q.Answer)
	if ans == "" {
		errs = append(errs, "answer（正确答案）不能空")
	}
	switch q.QType() {
	case QFill:
		if len([]rune(ans)) > 100 {
			errs = append(errs, "填空题答案最多 100 字（输入框的上限）")
		}
		return errs
	case QSingle, QMultiple:
	default:
		return append(errs, fmt.Sprintf("type 只能是 %s / %s / %s", QSingle, QMultiple, QFill))
	}
	for lang, t := range map[string]QuestionT{LangZH: q.ZhCN, LangEN: q.EnUS} {
		if lang == LangEN && strings.TrimSpace(t.Question) == "" {
			continue // 没写英文就用中文
		}
		if len(t.Choices) < 2 || len(t.Choices) > 20 {
			errs = append(errs, lang+".choices 要有 2～20 个选项")
			continue
		}
		seen := map[string]bool{}
		for _, c := range t.Choices {
			id := ChoiceID(c)
			if id == "" || len([]rune(id)) > 20 {
				errs = append(errs, fmt.Sprintf("%s 选项 %q 要写成「A. 内容」", lang, c))
				continue
			}
			if q.QType() == QMultiple && len([]rune(id)) != 1 {
				errs = append(errs, fmt.Sprintf("%s 多选题的选项标识只能是一个字母（%q）", lang, c))
			}
			if seen[strings.ToUpper(id)] {
				errs = append(errs, fmt.Sprintf("%s 选项标识 %q 重复", lang, id))
			}
			seen[strings.ToUpper(id)] = true
		}
		if q.QType() == QSingle && !seen[strings.ToUpper(ans)] {
			errs = append(errs, fmt.Sprintf("%s 的选项里没有答案 %q", lang, ans))
		}
		if q.QType() == QMultiple {
			for _, r := range ans {
				if !seen[strings.ToUpper(string(r))] {
					errs = append(errs, fmt.Sprintf("%s 的选项里没有答案里的 %q", lang, string(r)))
				}
			}
		}
	}
	return errs
}

// loadVerifyQuestions 读 questions_file（相对 dir）。顶层可以是 {questions: [...]}，也可以直接是题目列表（Main 的 questions.json）。
func (c *Config) loadVerifyQuestions(dir string) error {
	v := &c.Verify
	if !v.Enabled() || v.QuestionsFile == "" {
		return nil
	}
	p := v.QuestionsFile
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return fmt.Errorf("verify.questions_file：读不了题库文件：%w", err)
	}
	qs, err := ParseQuestions(b)
	if err != nil {
		return fmt.Errorf("verify.questions_file（%s）：%w", v.QuestionsFile, err)
	}
	v.Questions = qs
	if errs := v.checkBank(); len(errs) > 0 {
		return fmt.Errorf("题库有 %d 处错误：\n  %s", len(errs), strings.Join(errs, "\n  "))
	}
	return nil
}

// ParseQuestions 解析题库文件内容。
func ParseQuestions(b []byte) ([]Question, error) {
	var node yaml.Node
	if err := yaml.Unmarshal(b, &node); err != nil {
		return nil, fmt.Errorf("格式错误：%w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if len(node.Content) > 0 && node.Content[0].Kind == yaml.SequenceNode {
		var qs []Question
		if err := dec.Decode(&qs); err != nil {
			return nil, fmt.Errorf("格式错误：%w", err)
		}
		return qs, nil
	}
	var f struct {
		Questions []Question `yaml:"questions"`
	}
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("格式错误：%w", err)
	}
	return f.Questions, nil
}
