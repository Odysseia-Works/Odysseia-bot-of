package ticket

import (
	"slices"
	"strings"
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

const (
	idGuild       = "100000000000000001"
	idBot         = "100000000000000002"
	idComplainant = "100000000000000003"
	idRoleMgmt    = "100000000000000011"
	idRoleDisc    = "100000000000000012"
	idRoleOther   = "100000000000000013"
	idUserCfg     = "100000000000000021"
)

func testCfg() *config.Ticket {
	return &config.Ticket{
		Enabled: true, CategoryID: "100000000000000091", ArchiveChannelID: "100000000000000092",
		RoleGroups: []config.TicketRoleGroup{
			{ID: "management", Label: "管理组", LabelEn: "Management", RoleIDs: []string{idRoleMgmt}},
			{ID: "discipline", Label: "风纪委员", RoleIDs: []string{idRoleDisc}},
			{ID: "proposal", Label: "提案委员", RoleIDs: []string{idRoleOther}},
		},
		Types: []config.TicketType{
			{ID: "attack", Label: "人身攻击投诉", LabelEn: "Personal Attack", Emoji: "⚔️",
				TargetRoleGroups: []string{"management", "discipline"}, PinRoleGroups: []string{"discipline"},
				HeaderBlocks:    []string{"📢 通知 {@management} 处理 {type_label} #{ticket_number}", "<@" + idUserCfg + "> {nope}"},
				NotifyChannelID: "100000000000000093", NotifyMessage: "{type_emoji} {complainant} 请去 {channel}，{@discipline}",
				FormFields: []config.TicketField{
					{Key: "target", Label: "被投诉人", LabelEn: "Accused", Style: config.TicketStyleShort},
					{Key: "detail", Label: "详细描述", Style: config.TicketStyleLong},
				}},
			{ID: "proposal", Label: "提案沟通", SubmitterRoleGroups: []string{"proposal"}, TargetRoleGroups: []string{"proposal", "management"}},
			{ID: "platform", Label: "平台内容举报", Hidden: true, TargetRoleGroups: []string{"management"},
				FormFields: []config.TicketField{{Key: "target", Label: "被举报的内容"}, {Key: "reason", Label: "举报理由", Style: config.TicketStyleLong}}},
		},
	}
}

func TestRenderHeader(t *testing.T) {
	cfg := testCfg()
	tp := cfg.Type("attack")
	form := map[string]string{"target": "坏人 {type_label} @everyone <@&" + idRoleOther + "> <@100000000000000044>", "detail": "经过"}
	text, am := renderHeader(headerInput{Cfg: cfg, Type: tp, Complainant: idComplainant, Form: form, Number: 42, Unix: 1700000000})
	for _, want := range []string{
		"📌 <@" + idComplainant + "> 提交了一份投诉", "工单-42", "⚔️ 人身攻击投诉", "<t:1700000000:f>",
		"**被投诉人**：坏人 {type_label} @everyone", // 表单里的宏不展开
		"**详细描述**：经过",
		"📢 通知 <@&" + idRoleMgmt + "> 处理 人身攻击投诉 #42",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("头部消息缺 %q：\n%s", want, text)
		}
	}
	if strings.Contains(text, "{nope}") {
		t.Error("header_blocks 里不认识的宏应换成空")
	}
	// 提及：只放行配置文字里的身份组、用户和投诉人；表单里的 @everyone、<@&…>、<@…> 不放行
	if len(am.Parse) != 0 {
		t.Errorf("不能按类型放行提及：%v", am.Parse)
	}
	if !slices.Equal(am.Roles, []string{idRoleMgmt}) {
		t.Errorf("身份组只放行配置里写的：%v", am.Roles)
	}
	if !slices.Contains(am.Users, idComplainant) || !slices.Contains(am.Users, idUserCfg) || slices.Contains(am.Users, "100000000000000044") {
		t.Errorf("用户只放行投诉人和配置里写的：%v", am.Users)
	}
	// 英文
	en, _ := renderHeader(headerInput{Cfg: cfg, Type: tp, Complainant: idComplainant, Form: form, Number: 7, Unix: 1, En: true})
	if !strings.Contains(en, "Ticket number: #7") || !strings.Contains(en, "Personal Attack") || !strings.Contains(en, "**Accused**: 坏人") {
		t.Errorf("英文头部：\n%s", en)
	}
}

func TestRenderNotify(t *testing.T) {
	cfg := testCfg()
	text, am := renderNotify(cfg, cfg.Type("attack"), 3, idComplainant, "100000000000000077", false)
	want := "⚔️ <@" + idComplainant + "> 请去 <#100000000000000077>，<@&" + idRoleDisc + ">"
	if text != want {
		t.Errorf("通知：%q，应为 %q", text, want)
	}
	if !slices.Equal(am.Roles, []string{idRoleDisc}) || !slices.Equal(am.Users, []string{idComplainant}) || len(am.Parse) != 0 {
		t.Errorf("通知的提及：%+v", am)
	}
}

func TestExpandOnce(t *testing.T) {
	got := expand("{a}{b}{c}", func(k string) (string, bool) {
		switch k {
		case "a":
			return "{b}", true
		case "b":
			return "B", true
		}
		return "", false
	})
	if got != "{b}B{c}" {
		t.Errorf("宏只展开一遍、不认识的留着：%q", got)
	}
	if v, ok := groupMention(testCfg(), "@nope"); !ok || v != "" {
		t.Error("没有的组展开成空")
	}
}

func TestSplitMessage(t *testing.T) {
	if got := splitMessage("短", 2000); len(got) != 1 || got[0] != "短" {
		t.Errorf("短消息不拆：%v", got)
	}
	long := strings.Repeat("一行字\n", 1000) // 4000 字
	parts := splitMessage(long, 2000)
	if len(parts) < 2 {
		t.Fatalf("应拆成几条：%d", len(parts))
	}
	for _, p := range parts {
		if u16([]rune(p)) > 2000 {
			t.Errorf("一条超长：%d", u16([]rune(p)))
		}
	}
	if strings.Join(parts, "\n") != strings.TrimRight(long, "\n") {
		t.Error("拆开再拼回去应和原来一样")
	}
	// 一行就超长的硬切；表情按 UTF-16 算两个
	emoji := strings.Repeat("😀", 1500)
	for _, p := range splitMessage(emoji, 2000) {
		if u16([]rune(p)) > 2000 {
			t.Errorf("表情一条超长：%d", u16([]rune(p)))
		}
	}
}

func TestNamesAndCut(t *testing.T) {
	if ticketName(12) != "工单-12" {
		t.Error(ticketName(12))
	}
	if n, ok := parseTicketName("工单-12"); !ok || n != 12 {
		t.Error("读不出编号")
	}
	if _, ok := parseTicketName("ticket-12"); ok {
		t.Error("不是工单频道")
	}
	if cut("一二三四", 3) != "一二…" || cut("一二", 3) != "一二" {
		t.Error("cut 不对")
	}
}

func TestTr(t *testing.T) {
	if tr(false, "rate_limited", "n", "5") != "你在一小时内已经提交了 5 个工单，请稍后再试。" {
		t.Error(tr(false, "rate_limited", "n", "5"))
	}
	if !strings.HasPrefix(tr(true, "entry.title"), "📋 Complaint") || tr(false, "没有这个键") != "没有这个键" {
		t.Error("英文或缺键不对")
	}
	// 中英两套都要有
	for k, v := range texts {
		if v[0] == "" || v[1] == "" {
			t.Errorf("文案 %s 缺一种语言", k)
		}
	}
}
