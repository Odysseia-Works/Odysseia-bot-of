package roles

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

func TestRoleKindAndPanelMark(t *testing.T) {
	ctx := context.Background()
	rt := testRuntime(t, nil)
	if err := rt.SetHonorRoles(ctx, []string{"1"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.SetHonorRoles(ctx, nil) })
	zone := &config.RoleApply{Category: zoneCategory}
	toggle := &config.RoleApply{Toggle: true}
	duty := &config.RoleApply{Category: "中层"}
	cases := []struct {
		id   string
		r    *config.RoleApply
		want string
	}{
		{"1", duty, kindHonorType}, // 在荣誉名单里就是荣誉，不看分类
		{"2", zone, kindZoneType},
		{"3", toggle, kindZoneType},
		{"4", duty, kindDutyType},
		{"5", nil, kindDutyType},
	}
	for _, c := range cases {
		if got := roleKind(rt, c.id, c.r); got != c.want {
			t.Errorf("%s：得到 %s，应是 %s", c.id, got, c.want)
		}
	}
	for _, k := range []string{kindHonorType, kindDutyType, kindZoneType} {
		if panelKind([]string{panelMark(k)}) != k {
			t.Errorf("panelKind(%s)", k)
		}
	}
	if got := expandPanelRoles(rt, "g", []string{panelMark(kindHonorType), "1", "4"}); !slices.Equal(got, []string{"1", "4"}) {
		t.Errorf("按类型发、指定了组：只放这几个组：%v", got)
	}
	if panelKind([]string{panelMark(kindHonorType), "1"}) != kindHonorType {
		t.Error("指定了组的按类型面板也要认出类型")
	}
	if panelKind([]string{allRolesMark}) != "" || panelKind([]string{"1", "2"}) != "" {
		t.Error("不是按类型发的面板不该有类型")
	}
	if got := expandPanelRoles(rt, "g", []string{"7", "8"}); !slices.Equal(got, []string{"7", "8"}) {
		t.Errorf("登记了具体组就原样返回：%v", got)
	}
}

func TestUnscanned(t *testing.T) {
	if got := unscanned([]string{"1", "2", "3"}, []string{"2"}); !slices.Equal(got, []string{"1", "3"}) {
		t.Errorf("%v", got)
	}
	if got := unscanned([]string{"1"}, []string{"1"}); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

func TestHonorTimeErr(t *testing.T) {
	r := &config.RoleApply{ExpireAfter: config.Duration(1)}
	if honorTimeErr(true, r) == "" || honorTimeErr(false, r) != "" {
		t.Error("荣誉组不能设到期，非荣誉组可以")
	}
	if honorTimeErr(true, &config.RoleApply{Term: &config.ApplyTerm{}}) == "" {
		t.Error("荣誉组不能设任期")
	}
	if honorTimeErr(true, &config.RoleApply{}) != "" {
		t.Error("没设期限的荣誉组应能保存")
	}
}

func TestKindButtons(t *testing.T) {
	ids := func(comps []discordgo.MessageComponent) []string {
		var out []string
		for _, c := range comps {
			for _, b := range c.(discordgo.ActionsRow).Components {
				out = append(out, b.(discordgo.Button).CustomID)
			}
		}
		return out
	}
	if got := ids(kindButtons(kindHonorType, "", nil, nil)); !slices.Equal(got, []string{applyOpen, honorRestore}) {
		t.Errorf("荣誉面板：%v", got)
	}
	if got := ids(kindButtons(kindDutyType, "", nil, nil)); !slices.Equal(got, []string{applyOpen, dutyQuit}) {
		t.Errorf("事务面板：%v", got)
	}
	zones := []string{"1", "2", "3", "4", "5", "6"}
	comps := kindButtons(kindZoneType, "", zones, func(id string) string { return "区" + id })
	if len(comps) != 2 || len(ids(comps)) != 6 || ids(comps)[0] != togglePrefix+"1" {
		t.Errorf("分区面板每行 5 个按钮：%v", ids(comps))
	}
}

func TestExitConfirm(t *testing.T) {
	direct := &config.RoleApply{Approval: config.ApplyDirect}
	vote := &config.RoleApply{Approval: config.ApplyVote}
	if strings.Contains(exitConfirmText("1", direct), "审核") || !strings.Contains(exitConfirmText("1", vote), "重新审核") {
		t.Error("要投票的组才提醒重新审核")
	}
	b := exitConfirmButtons("9")[0].(discordgo.ActionsRow).Components
	if b[0].(discordgo.Button).CustomID != applyExitDo+"9" || b[1].(discordgo.Button).CustomID != applyExitNo {
		t.Error("确认按钮")
	}
	if strings.HasPrefix(applyExitDo+"9", applyExit) {
		t.Error("确认退出的 ID 不能被「退出」的前缀吃掉")
	}
}

func TestWithActivity(t *testing.T) {
	count := func(comps []discordgo.MessageComponent) (rows, act int) {
		for _, r := range comps {
			for _, c := range r.(discordgo.ActionsRow).Components {
				if c.(discordgo.Button).CustomID == applyActivity {
					act++
				}
			}
		}
		return len(comps), act
	}
	if r, a := count(withActivity(kindButtons(kindDutyType, "", nil, nil))); r != 1 || a != 1 {
		t.Fatalf("事务面板：%d 行 %d 个活跃度按钮", r, a)
	}
	full := kindButtons(kindZoneType, "", []string{"1", "2", "3", "4", "5"}, func(id string) string { return id })
	if r, a := count(withActivity(full)); r != 2 || a != 1 {
		t.Fatalf("满一行的分区面板：%d 行 %d 个", r, a)
	}
	if r, a := count(full); r != 1 || a != 0 {
		t.Fatalf("原按钮被改了：%d 行 %d 个", r, a)
	}
	var five []discordgo.MessageComponent
	for n := 0; n < 5; n++ {
		five = append(five, full[0])
	}
	if r, a := count(withActivity(five)); r != 5 || a != 0 {
		t.Fatalf("5 行满了不该再加：%d 行 %d 个", r, a)
	}
}

func TestOnePanel(t *testing.T) {
	send := &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{
			{Title: "答疑荣誉", Description: "说明", Color: 0xF1C40F},
			{Title: statusTitle, Description: "• 旧状态", Footer: &discordgo.MessageEmbedFooter{Text: "最后刷新：旧"}},
		},
		Components: kindButtons(kindHonorType, "", nil, nil),
	}
	onePanel(send)
	if len(send.Embeds) != 0 || send.Flags&discordgo.MessageFlagsIsComponentsV2 == 0 || len(send.Components) != 1 {
		t.Fatalf("没合成一个容器：%+v", send)
	}
	// 模拟从 Discord 读回来：序列化再解析
	raw, err := json.Marshal(struct {
		Components []discordgo.MessageComponent `json:"components"`
	}{send.Components})
	if err != nil {
		t.Fatal(err)
	}
	var msg discordgo.Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatal(err)
	}
	if !hasStatusText(msg.Components) {
		t.Fatal("读回来找不到岗位状态")
	}
	comps := replaceStatusText(msg.Components, &discordgo.MessageEmbed{Description: "• 新状态", Footer: &discordgo.MessageEmbedFooter{Text: "最后刷新：新"}})
	out, _ := json.Marshal(comps)
	s := string(out)
	for _, want := range []string{"答疑荣誉", "新状态", "最后刷新：新", applyOpen, honorRestore, `"accent_color":15844367`} {
		if !strings.Contains(s, want) {
			t.Fatalf("刷新后少了 %q：%s", want, s)
		}
	}
	if strings.Contains(s, "旧状态") {
		t.Fatalf("旧状态没换掉：%s", s)
	}
	long := &discordgo.MessageEmbed{Description: strings.Repeat("长", 5000)}
	if n := len([]rune(statusText(long, 3000))); n > 3000 {
		t.Fatalf("超长没截断：%d", n)
	}
	zone := &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{{Title: "分区", Color: 1}}}
	onePanel(zone)
	if hasStatusText(zone.Components) {
		t.Fatal("分区面板不该有岗位状态")
	}
}
