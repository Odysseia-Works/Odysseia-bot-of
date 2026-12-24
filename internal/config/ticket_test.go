package config

import (
	"strings"
	"testing"
)

const ticketYAML = `
category_id: 分类
archive_channel_id: "100000000000000002"
role_groups:
  - {id: management, label: 管理组, role_ids: [管理组]}
  - {id: discipline, label: 风纪委员, label_en: Moderation, role_ids: ["100000000000000004", 管理组]}
types:
  - id: personal_attack
    label: 人身攻击投诉
    label_en: Personal Attack
    emoji: ⚔️
    target_role_groups: [management, discipline]
    pin_role_groups: [discipline]
    header_blocks: ["📢 {@management} {type_label} {ticket_number}"]
    notify_channel_id: "100000000000000005"
    notify_message: "{type_emoji} {complainant} {channel} {@discipline}"
    form_fields:
      - {key: target, label: 被投诉人, style: short}
      - {key: detail, label: 详细描述, style: paragraph, required: false}
`

var ticketAliases = map[string]string{"分类": "100000000000000001", "管理组": "100000000000000003"}

func TestParseTicketYAML(t *testing.T) {
	tk, err := ParseTicketYAML([]byte(ticketYAML), ticketAliases, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tk.CategoryID != "100000000000000001" || tk.ArchiveChannelID != "100000000000000002" {
		t.Errorf("频道没换成 ID：%q %q", tk.CategoryID, tk.ArchiveChannelID)
	}
	if got := tk.RoleIDs([]string{"management", "discipline"}); strings.Join(got, ",") != "100000000000000003,100000000000000004" {
		t.Errorf("RoleIDs 应去重并按顺序：%v", got)
	}
	tp := tk.Type("personal_attack")
	if tp == nil || tp.Name(false) != "⚔️ 人身攻击投诉" || tp.Name(true) != "⚔️ Personal Attack" {
		t.Fatalf("类型：%+v", tp)
	}
	if !tp.FormFields[0].IsRequired() || tp.FormFields[1].IsRequired() || tp.FormFields[0].MaxLen() != 200 || tp.FormFields[1].MaxLen() != 1000 {
		t.Error("必填、长度上限不对")
	}
	if g := tk.GroupLabels([]string{"discipline"}, true); len(g) != 1 || g[0] != "Moderation" {
		t.Errorf("英文组名：%v", g)
	}
	if tk.CategoryFor(tp) != tk.CategoryID || tk.ArchiveFor(tp) != tk.ArchiveChannelID {
		t.Error("类型没单独写分类、归档频道时应用全局的")
	}
	// 哈希：同样的内容一样，改了就变
	again, _ := ParseTicketYAML([]byte(ticketYAML), ticketAliases, nil)
	if tk.Hash() != again.Hash() || len(tk.Hash()) != 64 {
		t.Error("同一份配置哈希应该一样")
	}
	again.Types[0].Label = "改了"
	if tk.Hash() == again.Hash() {
		t.Error("改了配置哈希应该变")
	}
}

// 上传的配置改不了开关和收件：照配置文件的来。
func TestParseTicketYAMLFixed(t *testing.T) {
	fixed := &Ticket{Enabled: true, IntakeChannelID: "100000000000000010", IntakeSenderID: "100000000000000011"}
	src := ticketYAML + "enabled: false\nintake_channel_id: \"100000000000000099\"\nintake_sender_id: \"100000000000000098\"\n"
	tk, err := ParseTicketYAML([]byte(src), ticketAliases, fixed)
	if err != nil {
		t.Fatal(err)
	}
	if !tk.Enabled || tk.IntakeChannelID != fixed.IntakeChannelID || tk.IntakeSenderID != fixed.IntakeSenderID || !tk.IntakeOn() {
		t.Errorf("开关和收件应照配置文件：%v %s %s", tk.Enabled, tk.IntakeChannelID, tk.IntakeSenderID)
	}
}

func TestParseTicketYAMLErrors(t *testing.T) {
	cases := []struct {
		name, yaml, want string
	}{
		{"不认识的字段", "foo: 1\n", "格式错误"},
		{"名字查不到", "category_id: 没有这个\n", "既不是 ID 也不在 aliases 里"},
		{"启用缺必填", "enabled: true\n", "启用时要写 category_id"},
		{"组不存在", "types: [{id: a, label: A, target_role_groups: [nope]}]\n", `没有 "nope" 这个身份组分组`},
		{"标注组不在处理组里", "role_groups: [{id: g, label: G}]\ntypes: [{id: a, label: A, pin_role_groups: [g]}]\n", "标注权只能给处理组"},
		{"类型重复", "types: [{id: a, label: A}, {id: a, label: B}]\n", `id "a" 写了两次`},
		{"类型 id 不合规", "types: [{id: 'a b', label: A}]\n", "id 只能用字母"},
		{"表单太多", "types: [{id: a, label: A, form_fields: [{key: a, label: a}, {key: b, label: b}, {key: c, label: c}, {key: d, label: d}, {key: e, label: e}, {key: f, label: f}]}]\n", "最多 5 项"},
		{"表单样式", "types: [{id: a, label: A, form_fields: [{key: a, label: a, style: long}]}]\n", "只能是 short 或 paragraph"},
		{"字段 key 重复", "types: [{id: a, label: A, form_fields: [{key: a, label: a}, {key: a, label: b}]}]\n", `key "a" 写了两次`},
		{"头部宏", "templates: {channel_header: '{nope}'}\n", "不认识的宏：{nope}"},
		{"表单格式宏", "templates: {form_field_format: '{label}{x}'}\n", "不认识的宏：{x}"},
		{"通知行宏", "types: [{id: a, label: A, header_blocks: ['{@nope} {complainant}']}]\n", "没有这个身份组分组"},
		{"通知要一起写", "types: [{id: a, label: A, notify_message: hi}]\n", "notify_channel_id 和 notify_message 要一起写"},
		{"收件要一起写", "intake_channel_id: \"100000000000000001\"\n", "intake_channel_id 和 intake_sender_id 要一起写"},
		{"办公厅", "office: {enabled: true}\n", "开了要写 channel_id"},
		{"归档并发", "archive_concurrent_limit: 11\n", "1 到 10"},
		{"媒体预算", "media_budget_mb: -1\n", "0 到 500"},
	}
	for _, c := range cases {
		_, err := ParseTicketYAML([]byte(c.yaml), ticketAliases, nil)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：错误应含 %q，得到 %v", c.name, c.want, err)
		}
	}
}

func TestTicketDefaults(t *testing.T) {
	var tk Ticket
	if tk.HourlyLimit() != 5 || tk.MediaBudget() != 32<<20 || tk.ArchiveConcurrency() != 2 || tk.SingleImageMax() != 0 {
		t.Error("默认值不对")
	}
	tk.OpenPerHour, tk.MediaBudgetMB = -1, new(int)
	if tk.HourlyLimit() != 0 || tk.MediaBudget() != 0 {
		t.Error("-1 和 0 应是不限")
	}
	if tk.Templates.Header(false) != DefaultTicketHeader || tk.Templates.Header(true) != DefaultTicketHeaderEn {
		t.Error("没写头部模板时用默认的")
	}
	if tk.Templates.FieldFormat(true) != "**{label}**: {value}" || tk.Templates.UnknownType(false) != "未知" || tk.Templates.Emoji() != "📋" {
		t.Error("模板默认值不对")
	}
	tp := &TicketType{ResponsibilityNotice: " 类型的 "}
	tk.Templates.DefaultResponsibilityNotice = "全局的"
	if tk.Notice(tp, false) != "类型的" || tk.Notice(tp, true) != "" {
		t.Errorf("责任提示：类型的优先，英文都没写时空（界面显示「未配置」）：%q %q", tk.Notice(tp, false), tk.Notice(tp, true))
	}
	tp.ResponsibilityNotice = ""
	if tk.Notice(tp, false) != "全局的" {
		t.Error("类型没写时用全局默认")
	}
	// 办公厅：总开关 + 类型可以单独关
	off := false
	tk.Office = TicketOffice{Enabled: true, ChannelID: "100000000000000001"}
	if !tk.OfficeOn(tp) || tk.OfficeOn(&TicketType{OfficeNotify: &off}) {
		t.Error("office_notify: false 应关掉这个类型的办公厅通知")
	}
	// 英文字段回退中文
	f := TicketField{Label: "标签", Placeholder: "提示"}
	if f.LocLabel(true) != "标签" || f.LocPlaceholder(true) != "提示" {
		t.Error("英文没写时用中文")
	}
	if (TicketType{HeaderBlocks: []string{"中"}}).LocHeaderBlocks(true)[0] != "中" {
		t.Error("header_blocks_en 没写时用中文的")
	}
}

// 示例配置里的工单段能读出来（默认关）。
func TestTicketExampleConfig(t *testing.T) {
	c, err := Load("../../config/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tk := c.Ticket
	if tk.Enabled || len(tk.Types) != 3 || tk.Type("platform_report") == nil || !tk.Type("platform_report").Hidden {
		t.Errorf("示例工单配置：enabled=%v types=%d", tk.Enabled, len(tk.Types))
	}
	if !strings.Contains(tk.CategoryID, "000000") || tk.RoleIDs([]string{"management"})[0] != c.Aliases["管理组"] {
		t.Error("示例里的名字应换成占位 ID")
	}
}
