package ticket

import (
	"slices"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 权限矩阵：管理员全部能做；处理组只能在自己的工单里召唤用户、转接；别人什么都不能做。
func TestOpAllowedMatrix(t *testing.T) {
	type who struct {
		name           string
		admin, handler bool
	}
	people := []who{{"管理员", true, false}, {"管理员兼处理组", true, true}, {"处理组", false, true}, {"别人", false, false}}
	want := map[string]map[string]bool{
		opSummonUser: {"管理员": true, "管理员兼处理组": true, "处理组": true},
		opTransfer:   {"管理员": true, "管理员兼处理组": true, "处理组": true},
		opSummonRole: {"管理员": true, "管理员兼处理组": true},
		opClose:      {"管理员": true, "管理员兼处理组": true},
		opDelete:     {"管理员": true, "管理员兼处理组": true},
		opRepanel:    {"管理员": true, "管理员兼处理组": true},
	}
	for op, row := range want {
		for _, p := range people {
			if got := opAllowed(op, p.admin, p.handler); got != row[p.name] {
				t.Errorf("%s 做 %s：%v，应为 %v", p.name, op, got, row[p.name])
			}
		}
	}
	// 动作对应的操作：按 ID 召唤的命令只给管理员
	for kind, op := range map[string]string{kindSummonRole: opSummonRole, kindSummonUser: opSummonUser, kindTransfer: opTransfer,
		kindClose: opClose, kindDelete: opDelete, kindPanel: opRepanel} {
		if got := opOf(&core.Action{Kind: kind}); got != op {
			t.Errorf("%s → %s，应为 %s", kind, got, op)
		}
	}
	if opOf(&core.Action{Kind: kindSummonUser, Extra: map[string]string{"via": "cmd"}}) != opRepanel {
		t.Error("/工单 召唤 只给管理员")
	}
}

func TestHandlerOf(t *testing.T) {
	m := New(nil)
	cfg := testCfg()
	m.cur.Store(cfg)
	tk := &ticketRow{TypeID: "attack"}
	if !m.handlerOf(tk, []string{idRoleDisc}) || m.handlerOf(tk, []string{idRoleOther}) {
		t.Error("处理组按工单当前类型的 target_role_groups 算")
	}
	tk.TypeID = "proposal" // 转接以后换成新类型的处理组
	if !m.handlerOf(tk, []string{idRoleOther}) || m.handlerOf(tk, []string{idRoleDisc}) {
		t.Error("转接后处理组跟着换")
	}
	tk.TypeID = "deleted"
	if m.handlerOf(tk, []string{idRoleMgmt}) {
		t.Error("类型被删掉了就没有处理组（只有管理员能管）")
	}
}

func TestCanSubmit(t *testing.T) {
	if !canSubmit(nil, nil) || !canSubmit(nil, []string{"x"}) {
		t.Error("没限制＝所有人")
	}
	if canSubmit([]string{"a"}, nil) || canSubmit([]string{"a"}, []string{"b"}) || !canSubmit([]string{"a", "b"}, []string{"b"}) {
		t.Error("限制了要有其中一个身份组")
	}
	cfg := testCfg()
	names := func(roles []string) []string {
		var out []string
		for _, tp := range visibleTypes(cfg, roles) {
			out = append(out, tp.ID)
		}
		return out
	}
	if got := names(nil); !slices.Equal(got, []string{"attack"}) {
		t.Errorf("普通成员只看到不限制、不隐藏的：%v", got)
	}
	if got := names([]string{idRoleOther}); !slices.Equal(got, []string{"attack", "proposal"}) {
		t.Errorf("提案委员多看到提案沟通：%v", got)
	}
	if tp, why := submittable(cfg, "proposal", nil, false); tp != nil || why == "" {
		t.Error("绕过界面直接提交限制类型要拦下")
	}
	if tp, _ := submittable(cfg, "platform", []string{idRoleMgmt}, false); tp != nil {
		t.Error("隐藏类型不能从入口提交")
	}
	if tp, _ := submittable(cfg, "nope", nil, false); tp != nil {
		t.Error("没有这个类型")
	}
}

func TestEffectivePerms(t *testing.T) {
	roles := []*discordgo.Role{
		{ID: idGuild, Permissions: discordgo.PermissionViewChannel | discordgo.PermissionSendMessages},
		{ID: idRoleMgmt, Permissions: discordgo.PermissionManageChannels},
		{ID: idRoleOther, Permissions: discordgo.PermissionAdministrator},
	}
	ows := []*discordgo.PermissionOverwrite{
		{ID: idGuild, Type: discordgo.PermissionOverwriteTypeRole, Deny: discordgo.PermissionViewChannel},
		{ID: idRoleMgmt, Type: discordgo.PermissionOverwriteTypeRole, Allow: discordgo.PermissionViewChannel | discordgo.PermissionAttachFiles},
		{ID: idBot, Type: discordgo.PermissionOverwriteTypeMember, Deny: discordgo.PermissionAttachFiles},
	}
	p := effectivePerms(idGuild, "owner", idBot, roles, []string{idRoleMgmt}, ows)
	if p&discordgo.PermissionViewChannel == 0 || p&discordgo.PermissionAttachFiles != 0 || p&discordgo.PermissionManageChannels == 0 {
		t.Errorf("身份组覆盖放开查看、成员覆盖收回附件：%b", p)
	}
	if p := effectivePerms(idGuild, "owner", idBot, roles, nil, ows); p&discordgo.PermissionViewChannel != 0 {
		t.Error("@everyone 的覆盖拒绝了查看")
	}
	if p := effectivePerms(idGuild, "owner", idBot, roles, []string{idRoleOther}, ows); p&permPin == 0 || p&discordgo.PermissionAttachFiles == 0 {
		t.Error("有管理员权限的什么都能做")
	}
	if p := effectivePerms(idGuild, idBot, idBot, roles, nil, ows); p&discordgo.PermissionManageRoles == 0 {
		t.Error("服主什么都能做")
	}
	if miss := missingNames(discordgo.PermissionViewChannel, counterPerms); !slices.Equal(miss, []string{"发送消息", "读取消息历史"}) {
		t.Errorf("缺的权限：%v", miss)
	}
}

func TestTicketOverwrites(t *testing.T) {
	all := botPerms | everyoneDeny
	ows := ticketOverwrites(idGuild, idBot, idComplainant, []string{idRoleMgmt, idRoleDisc, idGuild}, []string{idRoleDisc}, all)
	by := map[string]*discordgo.PermissionOverwrite{}
	for _, o := range ows {
		by[o.ID] = o
	}
	if len(ows) != 5 {
		t.Fatalf("@everyone、bot、投诉人、两个处理组（@everyone 不算处理组）：%d", len(ows))
	}
	if by[idGuild].Deny&discordgo.PermissionViewChannel == 0 || by[idGuild].Allow != 0 {
		t.Error("@everyone 看不到")
	}
	if by[idComplainant].Allow != memberPerms || by[idComplainant].Type != discordgo.PermissionOverwriteTypeMember {
		t.Error("投诉人能看能发能传文件")
	}
	if by[idRoleMgmt].Allow&permPin != 0 || by[idRoleDisc].Allow&permPin == 0 {
		t.Error("只有 pin_role_groups 里的组能标注")
	}
	if by[idBot].Allow&discordgo.PermissionManageChannels == 0 {
		t.Error("bot 要能管理频道")
	}
	// bot 自己没有标注权：覆盖里不写（不然整个请求会被拒）
	ows = ticketOverwrites(idGuild, idBot, idComplainant, []string{idRoleDisc}, []string{idRoleDisc}, all&^permPin)
	for _, o := range ows {
		if (o.Allow|o.Deny)&permPin != 0 {
			t.Errorf("bot 没有的权限不能写进覆盖：%s", o.ID)
		}
	}
}

func TestTransferChanges(t *testing.T) {
	ch := transferChanges([]string{"a", "b", "c"}, []string{"b", "c", "d"}, []string{"b"}, []string{"c"}, botPerms)
	got := map[string]roleChange{}
	for _, c := range ch {
		got[c.RoleID] = c
	}
	if !got["a"].Remove {
		t.Error("旧组有新组没有的去掉")
	}
	if c, ok := got["d"]; !ok || c.Remove || c.Allow != memberPerms {
		t.Error("新组加上（没有标注权）")
	}
	if c := got["b"]; c.Remove || c.Allow&permPin != 0 {
		t.Error("两边都有、新类型没标注权的收回标注权")
	}
	if c := got["c"]; c.Allow&permPin == 0 {
		t.Error("两边都有、新类型有标注权的加上")
	}
	if len(ch) != 4 {
		t.Errorf("没变化的不动：%d", len(ch))
	}
}
