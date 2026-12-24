package config

// 工单（模块 ticket）：成员在入口面板点按钮 → 选类型 → 填表单 → 二次确认 → bot 建私密频道「工单-编号」，
// 处理组在里面处理，最后导出成离线网页发到归档频道、删掉频道。平台上的举报也可以经「收件频道」转成工单。
// 字段名与 OdysseiaTicketBot 的配置字段（TOML）同名；填 ID 的地方也可以写 aliases 里的名字。
//
// 这一段可以在 Discord 里用 /工单 下载配置、上传配置 整段换掉（存在数据库里，优先于配置文件里写的）；
// enabled 和收件频道那两项只认配置文件。只在主服务器（primary）生效。

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Ticket 工单模块的全部设置。不写或 enabled: false＝不启用。
type Ticket struct {
	Enabled bool `yaml:"enabled"`
	// CategoryID 工单频道建在哪个分类下；ArchiveChannelID 归档文件发到哪个频道。
	// 工单编号也记在这个归档频道里（「[投诉计数]已发布N」消息，全服共用一个递增编号，类型单独设了归档频道也不分开计数）。
	CategoryID       string `yaml:"category_id,omitempty"`
	ArchiveChannelID string `yaml:"archive_channel_id,omitempty"`
	// ArchiveConcurrentLimit 同时最多归档几个频道，不写＝2。
	ArchiveConcurrentLimit int `yaml:"archive_concurrent_limit,omitempty"`
	// MediaBudgetMB 归档时离线保存的图片、头像总共最多多少 MB，不写＝32，0＝不限。超出的只留链接。
	MediaBudgetMB *int `yaml:"media_budget_mb,omitempty"`
	// SingleImageMaxMB 单张图片最大多少 MB，0＝不限。
	SingleImageMaxMB int `yaml:"single_image_max_mb,omitempty"`
	// UploadLimitMB 归档文件最大多少 MB，不写＝按服务器的加成等级（10 / 50 / 100）。超了改打 ZIP，再超只留图片链接。
	UploadLimitMB int `yaml:"upload_limit_mb,omitempty"`
	// OpenPerHour 每人每小时最多开几个工单，不写＝5，-1＝不限。
	OpenPerHour int `yaml:"open_per_hour,omitempty"`

	Templates  TicketTemplates   `yaml:"templates,omitempty"`
	RoleGroups []TicketRoleGroup `yaml:"role_groups,omitempty"`
	Types      []TicketType      `yaml:"types,omitempty"`

	// Office 建单后在「办公厅」发一条通知并开同名子区。默认关；类型可以用 office_notify: false 单独关掉。
	Office TicketOffice `yaml:"office,omitempty"`

	// IntakeChannelID、IntakeSenderID 平台举报转开单：只认 IntakeSenderID 这个 bot 账号在 IntakeChannelID 里发的消息。
	// 两项要一起写；不写＝不收。只认配置文件里写的，上传配置改不了。
	IntakeChannelID string `yaml:"intake_channel_id,omitempty"`
	IntakeSenderID  string `yaml:"intake_sender_id,omitempty"`
}

// TicketOffice 办公厅通知。
type TicketOffice struct {
	Enabled   bool   `yaml:"enabled,omitempty"`
	ChannelID string `yaml:"channel_id,omitempty"`
}

// TicketTemplates 文案模板。*_en 是英文入口用的，不写就用内置英文或退回中文。
type TicketTemplates struct {
	// ChannelHeader 工单频道第一条消息。可用 {complainant_mention} {type_label} {type_emoji} {timestamp}
	// {ticket_number} {form_section} {custom_section}。
	ChannelHeader   string `yaml:"channel_header,omitempty"`
	ChannelHeaderEn string `yaml:"channel_header_en,omitempty"`
	// FormFieldFormat 表单每一项怎么写，可用 {label} {value}。
	FormFieldFormat   string `yaml:"form_field_format,omitempty"`
	FormFieldFormatEn string `yaml:"form_field_format_en,omitempty"`
	FallbackEmoji     string `yaml:"fallback_emoji,omitempty"`
	UnknownTypeLabel  string `yaml:"unknown_type_label,omitempty"`
	UnknownTypeEn     string `yaml:"unknown_type_label_en,omitempty"`
	// DefaultResponsibilityNotice 二次确认上的责任、敏感信息提示。类型自己写了 responsibility_notice 就用类型的；
	// 两边都没写时显示醒目的「未配置」，提醒管理补上（不会自动填一段默认的话）。
	DefaultResponsibilityNotice   string `yaml:"default_responsibility_notice,omitempty"`
	DefaultResponsibilityNoticeEn string `yaml:"default_responsibility_notice_en,omitempty"`
}

// TicketRoleGroup 把几个身份组打包成一组，类型里按 id 引用。
type TicketRoleGroup struct {
	ID      string   `yaml:"id"`
	Label   string   `yaml:"label"`
	LabelEn string   `yaml:"label_en,omitempty"`
	RoleIDs []string `yaml:"role_ids,omitempty"`
}

// TicketField 表单里的一项。style：short（最多 200 字）或 paragraph（最多 1000 字）。required 不写＝必填。
type TicketField struct {
	Key           string `yaml:"key"`
	Label         string `yaml:"label"`
	LabelEn       string `yaml:"label_en,omitempty"`
	Placeholder   string `yaml:"placeholder,omitempty"`
	PlaceholderEn string `yaml:"placeholder_en,omitempty"`
	Style         string `yaml:"style,omitempty"`
	Required      *bool  `yaml:"required,omitempty"`
}

// TicketType 一种工单类型。
type TicketType struct {
	ID                  string `yaml:"id"`
	Label               string `yaml:"label"`
	LabelEn             string `yaml:"label_en,omitempty"`
	Emoji               string `yaml:"emoji,omitempty"`
	Description         string `yaml:"description,omitempty"`
	DescriptionEn       string `yaml:"description_en,omitempty"`
	DetailDescription   string `yaml:"detail_description,omitempty"`
	DetailDescriptionEn string `yaml:"detail_description_en,omitempty"`
	// TargetRoleGroups 处理组：工单建好后谁能进频道处理。
	TargetRoleGroups []string `yaml:"target_role_groups,omitempty"`
	// SubmitterRoleGroups 只有这些组的成员能在入口看到并提交这个类型；不写＝所有人。
	SubmitterRoleGroups []string `yaml:"submitter_role_groups,omitempty"`
	// PinRoleGroups 处理组里哪些组在工单里可以标注消息（必须也写在 target_role_groups 里）。
	PinRoleGroups []string      `yaml:"pin_role_groups,omitempty"`
	FormFields    []TicketField `yaml:"form_fields,omitempty"`
	// HeaderBlocks 接在头部消息后面的通知行，一行一条。可用 {@组id}（＠这个组的全部身份组）{type_label} {type_emoji} {ticket_number}。
	HeaderBlocks   []string `yaml:"header_blocks,omitempty"`
	HeaderBlocksEn []string `yaml:"header_blocks_en,omitempty"`
	// NotifyChannelID、NotifyMessage 建单后往这个频道发一条通知（两项要一起写）。NotifyMessage 可用
	// {complainant} {channel} {type_label} {type_emoji} {ticket_number} {@组id}。
	NotifyChannelID string `yaml:"notify_channel_id,omitempty"`
	NotifyMessage   string `yaml:"notify_message,omitempty"`
	// CategoryID、ArchiveChannelID 这个类型单独用的分类、归档频道；不写＝用上面全局的。
	CategoryID            string `yaml:"category_id,omitempty"`
	ArchiveChannelID      string `yaml:"archive_channel_id,omitempty"`
	ResponsibilityNotice  string `yaml:"responsibility_notice,omitempty"`
	ResponsibilityNoticeE string `yaml:"responsibility_notice_en,omitempty"`
	// OfficeNotify 这个类型建单后发不发办公厅通知；不写＝跟 office.enabled。弹劾这类不能让全体管理看到的写 false。
	OfficeNotify *bool `yaml:"office_notify,omitempty"`
	// Hidden 不在入口面板里列出（只给平台举报转开单、转接用）。
	Hidden bool `yaml:"hidden,omitempty"`
}

// 表单和类型的上限（Discord 的限制）。
const (
	TicketMaxFields     = 5
	TicketShortMax      = 200
	TicketParagraphMax  = 1000
	TicketStyleShort    = "short"
	TicketStyleLong     = "paragraph"
	ticketDefaultMedia  = 32
	ticketDefaultPerHr  = 5
	ticketDefaultArchCC = 2
)

// DefaultTicketHeader 没写 channel_header 时的头部模板。
const DefaultTicketHeader = "📌 {complainant_mention} 提交了一份投诉\n🎫 工单编号：工单-{ticket_number}\n📋 投诉类型：{type_emoji} {type_label}\n📅 时间：{timestamp}\n{form_section}\n{custom_section}"

// DefaultTicketHeaderEn 没写 channel_header_en 时的英文头部模板。
const DefaultTicketHeaderEn = "📌 {complainant_mention} submitted a complaint\n🎫 Ticket number: #{ticket_number}\n📋 Complaint type: {type_emoji} {type_label}\n📅 Time: {timestamp}\n{form_section}\n{custom_section}"

func pick(en bool, zh, enText string) string {
	if en && strings.TrimSpace(enText) != "" {
		return enText
	}
	return zh
}

// IsRequired 这一项是不是必填（不写＝必填）。
func (f TicketField) IsRequired() bool { return f.Required == nil || *f.Required }

// MaxLen 这一项最多多少字。
func (f TicketField) MaxLen() int {
	if f.Style == TicketStyleLong {
		return TicketParagraphMax
	}
	return TicketShortMax
}

func (f TicketField) LocLabel(en bool) string       { return pick(en, f.Label, f.LabelEn) }
func (f TicketField) LocPlaceholder(en bool) string { return pick(en, f.Placeholder, f.PlaceholderEn) }

func (g TicketRoleGroup) LocLabel(en bool) string { return pick(en, g.Label, g.LabelEn) }

func (t TicketType) LocLabel(en bool) string       { return pick(en, t.Label, t.LabelEn) }
func (t TicketType) LocDescription(en bool) string { return pick(en, t.Description, t.DescriptionEn) }
func (t TicketType) LocDetail(en bool) string {
	return strings.TrimSpace(pick(en, t.DetailDescription, t.DetailDescriptionEn))
}

// LocHeaderBlocks 英文工单用 header_blocks_en，没写就用中文的。
func (t TicketType) LocHeaderBlocks(en bool) []string {
	if en && len(t.HeaderBlocksEn) > 0 {
		return t.HeaderBlocksEn
	}
	return t.HeaderBlocks
}

// Name 带 emoji 的类型名。
func (t TicketType) Name(en bool) string {
	if t.Emoji != "" {
		return t.Emoji + " " + t.LocLabel(en)
	}
	return t.LocLabel(en)
}

func (tp TicketTemplates) Header(en bool) string {
	if en {
		if strings.TrimSpace(tp.ChannelHeaderEn) != "" {
			return tp.ChannelHeaderEn
		}
		return DefaultTicketHeaderEn
	}
	if strings.TrimSpace(tp.ChannelHeader) != "" {
		return tp.ChannelHeader
	}
	return DefaultTicketHeader
}

func (tp TicketTemplates) FieldFormat(en bool) string {
	if en {
		if strings.TrimSpace(tp.FormFieldFormatEn) != "" {
			return tp.FormFieldFormatEn
		}
		return "**{label}**: {value}"
	}
	if strings.TrimSpace(tp.FormFieldFormat) != "" {
		return tp.FormFieldFormat
	}
	return "**{label}**：{value}"
}

func (tp TicketTemplates) UnknownType(en bool) string {
	if en {
		if s := strings.TrimSpace(tp.UnknownTypeEn); s != "" {
			return s
		}
		return "Unknown"
	}
	if s := strings.TrimSpace(tp.UnknownTypeLabel); s != "" {
		return s
	}
	return "未知"
}

func (tp TicketTemplates) Emoji() string {
	if tp.FallbackEmoji != "" {
		return tp.FallbackEmoji
	}
	return "📋"
}

// Type 按 id 找类型。
func (t *Ticket) Type(id string) *TicketType {
	for i := range t.Types {
		if t.Types[i].ID == id {
			return &t.Types[i]
		}
	}
	return nil
}

// Group 按 id 找身份组分组。
func (t *Ticket) Group(id string) *TicketRoleGroup {
	for i := range t.RoleGroups {
		if t.RoleGroups[i].ID == id {
			return &t.RoleGroups[i]
		}
	}
	return nil
}

// RoleIDs 这几个分组里的全部身份组（去重，按出现顺序）。
func (t *Ticket) RoleIDs(groups []string) []string {
	var out []string
	for _, gid := range groups {
		if g := t.Group(gid); g != nil {
			for _, r := range g.RoleIDs {
				if !slices.Contains(out, r) {
					out = append(out, r)
				}
			}
		}
	}
	return out
}

// GroupLabels 这几个分组的名字。
func (t *Ticket) GroupLabels(groups []string, en bool) []string {
	var out []string
	for _, gid := range groups {
		if g := t.Group(gid); g != nil {
			out = append(out, g.LocLabel(en))
		}
	}
	return out
}

// CategoryFor 这个类型的工单建在哪个分类。
func (t *Ticket) CategoryFor(tp *TicketType) string {
	if tp != nil && tp.CategoryID != "" {
		return tp.CategoryID
	}
	return t.CategoryID
}

// ArchiveFor 这个类型的归档文件发到哪个频道。
func (t *Ticket) ArchiveFor(tp *TicketType) string {
	if tp != nil && tp.ArchiveChannelID != "" {
		return tp.ArchiveChannelID
	}
	return t.ArchiveChannelID
}

// Notice 二次确认的责任提示：类型的 > 全局默认 > 空（由界面显示「未配置」）。
func (t *Ticket) Notice(tp *TicketType, en bool) string {
	if en {
		if s := strings.TrimSpace(tp.ResponsibilityNoticeE); s != "" {
			return s
		}
		return strings.TrimSpace(t.Templates.DefaultResponsibilityNoticeEn)
	}
	if s := strings.TrimSpace(tp.ResponsibilityNotice); s != "" {
		return s
	}
	return strings.TrimSpace(t.Templates.DefaultResponsibilityNotice)
}

// OfficeOn 这个类型建单后发不发办公厅通知。
func (t *Ticket) OfficeOn(tp *TicketType) bool {
	if !t.Office.Enabled || t.Office.ChannelID == "" {
		return false
	}
	return tp == nil || tp.OfficeNotify == nil || *tp.OfficeNotify
}

func (t *Ticket) ArchiveConcurrency() int {
	if t.ArchiveConcurrentLimit <= 0 {
		return ticketDefaultArchCC
	}
	return t.ArchiveConcurrentLimit
}

// MediaBudget 离线媒体预算（字节），0＝不限。
func (t *Ticket) MediaBudget() int64 {
	if t.MediaBudgetMB == nil {
		return ticketDefaultMedia << 20
	}
	return int64(*t.MediaBudgetMB) << 20
}

// SingleImageMax 单张图片上限（字节），0＝不限。
func (t *Ticket) SingleImageMax() int64 { return int64(t.SingleImageMaxMB) << 20 }

// HourlyLimit 每人每小时最多开几个工单，0＝不限。
func (t *Ticket) HourlyLimit() int {
	switch {
	case t.OpenPerHour < 0:
		return 0
	case t.OpenPerHour == 0:
		return ticketDefaultPerHr
	}
	return t.OpenPerHour
}

// IntakeOn 有没有配平台收件。
func (t *Ticket) IntakeOn() bool { return t.IntakeChannelID != "" && t.IntakeSenderID != "" }

// YAML 把这段设置写成 YAML（ID 都是换好的数字）。下载配置、算哈希用。
func (t *Ticket) YAML() ([]byte, error) { return yaml.Marshal(t) }

// Hash 这段设置的 SHA-256（上传配置时用来确认没有盖掉别人刚改的版本）。
func (t *Ticket) Hash() string {
	b, _ := t.YAML()
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ParseTicketYAML 解析单独一份工单设置（/工单 上传配置）。aliases 是配置文件里的名字表。
// 开关和平台收件的两项只认配置文件：fixed 不为空时，这三项照 fixed 的来，再做校验。
func ParseTicketYAML(b []byte, aliases map[string]string, fixed *Ticket) (*Ticket, error) {
	var t Ticket
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("格式错误：%w", err)
	}
	if fixed != nil {
		t.Enabled, t.IntakeChannelID, t.IntakeSenderID = fixed.Enabled, fixed.IntakeChannelID, fixed.IntakeSenderID
	}
	var errs []string
	resolveTicket(&t, func(s, where string) string {
		s = strings.TrimSpace(s)
		if snowflake.MatchString(s) {
			return s
		}
		if v, ok := aliases[s]; ok && snowflake.MatchString(v) {
			return v
		}
		errs = append(errs, fmt.Sprintf("%s：%q 既不是 ID 也不在 aliases 里", where, s))
		return s
	})
	errs = append(errs, t.problems()...)
	if len(errs) > 0 {
		sort.Strings(errs)
		return nil, fmt.Errorf("工单配置有 %d 处错误：\n  %s", len(errs), strings.Join(errs, "\n  "))
	}
	return &t, nil
}

func (c *Config) resolveTicket(errs *[]string) {
	resolveTicket(&c.Ticket, func(s, where string) string { return c.id(s, errs, where) })
}

func resolveTicket(t *Ticket, id func(s, where string) string) {
	opt := func(p *string, where string) {
		if strings.TrimSpace(*p) == "" || strings.TrimSpace(*p) == "0" {
			*p = ""
			return
		}
		*p = id(*p, where)
	}
	opt(&t.CategoryID, "ticket.category_id")
	opt(&t.ArchiveChannelID, "ticket.archive_channel_id")
	opt(&t.Office.ChannelID, "ticket.office.channel_id")
	opt(&t.IntakeChannelID, "ticket.intake_channel_id")
	opt(&t.IntakeSenderID, "ticket.intake_sender_id")
	for i := range t.RoleGroups {
		g := &t.RoleGroups[i]
		for j := range g.RoleIDs {
			g.RoleIDs[j] = id(g.RoleIDs[j], "ticket.role_groups."+g.ID+".role_ids")
		}
	}
	for i := range t.Types {
		tp := &t.Types[i]
		where := "ticket.types." + tp.ID
		opt(&tp.NotifyChannelID, where+".notify_channel_id")
		opt(&tp.CategoryID, where+".category_id")
		opt(&tp.ArchiveChannelID, where+".archive_channel_id")
	}
}

var (
	ticketIDPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
	ticketMacroPattern = regexp.MustCompile(`\{([^{}]+)\}`)
)

// TicketHeaderMacros 头部模板能用的宏。
var TicketHeaderMacros = []string{"complainant_mention", "type_label", "type_emoji", "timestamp", "ticket_number", "form_section", "custom_section"}

// TicketBlockMacros header_blocks 能用的宏（另有 {@组id}）。
var TicketBlockMacros = []string{"type_label", "type_emoji", "ticket_number"}

// TicketNotifyMacros notify_message 能用的宏（另有 {@组id}）。
var TicketNotifyMacros = []string{"type_label", "type_emoji", "ticket_number", "complainant", "channel"}

// badMacros 找出文本里不认识的宏。groups 不是 nil 时允许 {@组id}。
func badMacros(text string, known []string, groups func(string) bool) []string {
	var bad []string
	for _, m := range ticketMacroPattern.FindAllStringSubmatch(text, -1) {
		k := m[1]
		if strings.HasPrefix(k, "@") && groups != nil {
			if !groups(k[1:]) {
				bad = append(bad, m[0]+"（没有这个身份组分组）")
			}
			continue
		}
		if !slices.Contains(known, k) {
			bad = append(bad, m[0])
		}
	}
	return bad
}

// problems 检查工单设置。没启用也检查写了的部分，只是不要求必填项。
func (t *Ticket) problems() []string {
	var errs []string
	add := func(format string, a ...any) { errs = append(errs, "ticket"+fmt.Sprintf(format, a...)) }
	if t.Enabled {
		if t.CategoryID == "" {
			add("：启用时要写 category_id（工单频道建在哪个分类下）")
		}
		if t.ArchiveChannelID == "" {
			add("：启用时要写 archive_channel_id（归档频道，工单编号也记在这里）")
		}
		if len(t.Types) == 0 {
			add("：启用时至少要有一个 types（工单类型）")
		}
	}
	if t.ArchiveConcurrentLimit < 0 || t.ArchiveConcurrentLimit > 10 {
		add(".archive_concurrent_limit 要在 1 到 10 之间")
	}
	if t.MediaBudgetMB != nil && (*t.MediaBudgetMB < 0 || *t.MediaBudgetMB > 500) {
		add(".media_budget_mb 要在 0 到 500 之间")
	}
	if t.SingleImageMaxMB < 0 || t.UploadLimitMB < 0 || t.UploadLimitMB > 500 {
		add("：single_image_max_mb、upload_limit_mb 不能是负数，upload_limit_mb 最大 500")
	}
	if t.Office.Enabled && t.Office.ChannelID == "" {
		add(".office：开了要写 channel_id")
	}
	if (t.IntakeChannelID == "") != (t.IntakeSenderID == "") {
		add("：intake_channel_id 和 intake_sender_id 要一起写")
	}
	for _, s := range []struct{ name, text string }{{"channel_header", t.Templates.ChannelHeader}, {"channel_header_en", t.Templates.ChannelHeaderEn}} {
		if bad := badMacros(s.text, TicketHeaderMacros, nil); len(bad) > 0 {
			add(".templates.%s 里有不认识的宏：%s", s.name, strings.Join(bad, " "))
		}
		if len([]rune(s.text)) > 1500 {
			add(".templates.%s 太长（最多 1500 字）", s.name)
		}
	}
	for _, s := range []struct{ name, text string }{{"form_field_format", t.Templates.FormFieldFormat}, {"form_field_format_en", t.Templates.FormFieldFormatEn}} {
		if bad := badMacros(s.text, []string{"label", "value"}, nil); len(bad) > 0 {
			add(".templates.%s 里有不认识的宏：%s", s.name, strings.Join(bad, " "))
		}
	}
	groups := map[string]bool{}
	for i, g := range t.RoleGroups {
		where := fmt.Sprintf(".role_groups[%d]", i)
		switch {
		case !ticketIDPattern.MatchString(g.ID):
			add("%s：id 只能用字母、数字、_、-，最多 40 个字符", where)
		case groups[g.ID]:
			add("%s：id %q 写了两次", where, g.ID)
		}
		groups[g.ID] = true
		if strings.TrimSpace(g.Label) == "" {
			add("%s（%s）：要写 label", where, g.ID)
		}
	}
	hasGroup := func(id string) bool { return groups[id] }
	types := map[string]bool{}
	for i, tp := range t.Types {
		where := fmt.Sprintf(".types[%d]", i)
		switch {
		case !ticketIDPattern.MatchString(tp.ID):
			add("%s：id 只能用字母、数字、_、-，最多 40 个字符", where)
		case types[tp.ID]:
			add("%s：id %q 写了两次", where, tp.ID)
		default:
			where = ".types." + tp.ID
		}
		types[tp.ID] = true
		if strings.TrimSpace(tp.Label) == "" {
			add("%s：要写 label", where)
		}
		for _, ref := range []struct {
			name string
			ids  []string
		}{{"target_role_groups", tp.TargetRoleGroups}, {"submitter_role_groups", tp.SubmitterRoleGroups}, {"pin_role_groups", tp.PinRoleGroups}} {
			for _, id := range ref.ids {
				if !groups[id] {
					add("%s.%s：没有 %q 这个身份组分组", where, ref.name, id)
				}
			}
		}
		for _, id := range tp.PinRoleGroups {
			if groups[id] && !slices.Contains(tp.TargetRoleGroups, id) {
				add("%s.pin_role_groups：%q 不在 target_role_groups 里（标注权只能给处理组）", where, id)
			}
		}
		if len(tp.FormFields) > TicketMaxFields {
			add("%s.form_fields：最多 %d 项", where, TicketMaxFields)
		}
		keys := map[string]bool{}
		for j, f := range tp.FormFields {
			fw := fmt.Sprintf("%s.form_fields[%d]", where, j)
			switch {
			case !ticketIDPattern.MatchString(f.Key):
				add("%s：key 只能用字母、数字、_、-，最多 40 个字符", fw)
			case keys[f.Key]:
				add("%s：key %q 写了两次", fw, f.Key)
			}
			keys[f.Key] = true
			if strings.TrimSpace(f.Label) == "" {
				add("%s：要写 label", fw)
			}
			if f.Style != "" && f.Style != TicketStyleShort && f.Style != TicketStyleLong {
				add("%s.style 只能是 short 或 paragraph", fw)
			}
		}
		for _, hb := range [][]string{tp.HeaderBlocks, tp.HeaderBlocksEn} {
			for _, line := range hb {
				if bad := badMacros(line, TicketBlockMacros, hasGroup); len(bad) > 0 {
					add("%s.header_blocks 里有不认识的宏：%s", where, strings.Join(bad, " "))
				}
			}
		}
		if (tp.NotifyChannelID == "") != (strings.TrimSpace(tp.NotifyMessage) == "") {
			add("%s：notify_channel_id 和 notify_message 要一起写", where)
		}
		if bad := badMacros(tp.NotifyMessage, TicketNotifyMacros, hasGroup); len(bad) > 0 {
			add("%s.notify_message 里有不认识的宏：%s", where, strings.Join(bad, " "))
		}
	}
	return errs
}
