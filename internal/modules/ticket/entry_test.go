package ticket

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func TestCleanForm(t *testing.T) {
	tp := testCfg().Type("attack")
	got := cleanForm(tp, map[string]string{"target": "  " + strings.Repeat("字", 300) + "  ", "detail": "\n", "extra": "不要"})
	if len([]rune(got["target"])) != config.TicketShortMax || got["detail"] != "" || got["extra"] != "" {
		t.Errorf("%v", got)
	}
	if _, ok := got["detail"]; ok {
		t.Error("空的不留")
	}
	if miss := missingRequired(tp, got, false); len(miss) != 1 || miss[0] != "详细描述" {
		t.Errorf("必填没填：%v", miss)
	}
}

func TestTypeSelectView(t *testing.T) {
	cfg := testCfg()
	for i := 0; i < 30; i++ {
		cfg.Types = append(cfg.Types, config.TicketType{ID: "t" + strconv.Itoa(i), Label: "类型" + strconv.Itoa(i)})
	}
	types := visibleTypes(cfg, nil)
	if len(types) != 31 {
		t.Fatalf("%d", len(types))
	}
	e, comps := typeSelectView(cfg, false, types, 0, "")
	menu := comps[0].(discordgo.ActionsRow).Components[0].(discordgo.SelectMenu)
	if len(menu.Options) != pageSize || len(comps) != 3 || !strings.Contains(e.Description, "处理组：管理组、风纪委员") {
		t.Errorf("第一页 25 个、带翻页：%d 项，%d 行", len(menu.Options), len(comps))
	}
	ok := comps[1].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if !ok.Disabled {
		t.Error("没选的时候「确认」不能点")
	}
	// 选了：显示详细说明和谁看得到，确认按钮带上类型
	_, comps = typeSelectView(cfg, false, types, 9, "t29")
	ok = comps[1].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if ok.Disabled || ok.CustomID != prefix+"tok:zh:t29" {
		t.Errorf("选了以后：%+v", ok)
	}
	// 自定义 ID 不能重复（Discord 会拒）
	seen := map[string]bool{}
	for _, row := range comps {
		for _, c := range row.(discordgo.ActionsRow).Components {
			id := ""
			switch x := c.(type) {
			case discordgo.Button:
				id = x.CustomID
			case discordgo.SelectMenu:
				id = x.CustomID
			}
			if seen[id] {
				t.Errorf("custom_id 重复：%s", id)
			}
			seen[id] = true
		}
	}
	if items, page, pages := pageOf([]int{1, 2, 3}, 5); page != 0 || pages != 1 || len(items) != 3 {
		t.Error("越界页收回来")
	}
}

func TestEmojiOf(t *testing.T) {
	if e := emojiOf("⚔️"); e == nil || e.Name != "⚔️" {
		t.Error("普通 emoji")
	}
	if e := emojiOf("<a:wave:100000000000000123>"); e == nil || e.ID != "100000000000000123" || !e.Animated {
		t.Error("自定义 emoji")
	}
	for _, bad := range []string{"", "abc", "🙂🙂🙂🙂🙂🙂🙂🙂🙂"} {
		if emojiOf(bad) != nil {
			t.Errorf("%q 不当 emoji", bad)
		}
	}
}

func TestParseSummonIDs(t *testing.T) {
	ids, bad := parseSummonIDs("100000000000000301, <@100000000000000302>，<@!100000000000000301> 坏的、12")
	if !slices.Equal(ids, []string{"100000000000000301", "100000000000000302"}) || !slices.Equal(bad, []string{"坏的", "12"}) {
		t.Errorf("%v %v", ids, bad)
	}
}

func TestHashMatches(t *testing.T) {
	h := strings.Repeat("ab", 32)
	if !hashMatches("ABABABABABAB", h) || !hashMatches(h, h) || hashMatches("ababab", h) || hashMatches("zzzzzzzzzzzz", h) || hashMatches(h+"a", h) {
		t.Error("哈希至少 12 位、只能是十六进制、要是前缀")
	}
}

// 权限矩阵走真的能力表：「管理员」＝能力表里有 ticket_close；处理组要有对应能力、并且是这个工单当前类型的处理组。
func TestRequestMatrix(t *testing.T) {
	m := testModule(t)
	m.file.Ticket.Enabled = true
	s, _ := discordgo.New("Bot test")
	if err := s.State.GuildAdd(&discordgo.Guild{ID: idGuild, Channels: []*discordgo.Channel{
		{ID: idTicketCh, GuildID: idGuild, Type: discordgo.ChannelTypeGuildText},
		{ID: idTicketCh2, GuildID: idGuild, Type: discordgo.ChannelTypeGuildText},
	}}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Grants: []config.Grant{
		{Name: "工单管理员", Roles: []string{idRoleMgmt}, Actions: map[string]config.Rule{
			kindPanel: {}, kindConfig: {}, kindSummonRole: {}, kindSummonUser: {}, kindTransfer: {}, kindClose: {}, kindDelete: {}}},
		{Name: "工单处理组", Roles: []string{idRoleDisc, idRoleOther}, Actions: map[string]config.Rule{kindSummonUser: {}, kindTransfer: {}}},
	}}
	rt := &core.Runtime{S: s, Cfg: cfg, Policy: policy.New(cfg), Store: nil}
	ctx := context.Background()
	_ = m.st.insert(ctx, &ticketRow{ChannelID: idTicketCh, GuildID: idGuild, Number: 1, ComplainantID: idComplainant, TypeID: "attack"})

	admin := policy.Subject{UserID: "u1", RoleIDs: []string{idRoleMgmt}}
	disc := policy.Subject{UserID: "u2", RoleIDs: []string{idRoleDisc}}   // attack 的处理组
	other := policy.Subject{UserID: "u3", RoleIDs: []string{idRoleOther}} // 有能力，但不是 attack 的处理组
	member := policy.Subject{UserID: idComplainant}                       // 投诉人
	allowed := func(kind string, who policy.Subject, extra map[string]string, ch string) bool {
		a := &core.Action{Kind: kind, GuildID: idGuild, ChannelID: ch, Extra: extra}
		req, err := handler{}.Request(ctx, nil2rt(rt, m), a, who)
		if err != nil {
			return false
		}
		req.Action, req.Actor = kind, who
		return rt.Policy.Check(req).Allowed
	}
	for _, c := range []struct {
		kind  string
		extra map[string]string
		who   policy.Subject
		want  bool
	}{
		{kindSummonUser, nil, admin, true}, {kindSummonUser, nil, disc, true}, {kindSummonUser, nil, other, false}, {kindSummonUser, nil, member, false},
		{kindTransfer, nil, admin, true}, {kindTransfer, nil, disc, true}, {kindTransfer, nil, other, false},
		{kindSummonUser, map[string]string{"via": "cmd"}, disc, false}, {kindSummonUser, map[string]string{"via": "cmd"}, admin, true},
		{kindSummonRole, nil, admin, true}, {kindSummonRole, nil, disc, false},
		{kindClose, nil, admin, true}, {kindClose, nil, disc, false}, {kindClose, nil, member, false},
		{kindDelete, nil, admin, true}, {kindDelete, nil, disc, false},
		{kindPanel, map[string]string{"op": "manage"}, admin, true}, {kindPanel, map[string]string{"op": "manage"}, disc, false},
		{kindPanel, map[string]string{"op": "entry"}, admin, true}, {kindPanel, map[string]string{"op": "entry"}, disc, false},
		{kindConfig, map[string]string{"op": "hash"}, admin, true}, {kindConfig, map[string]string{"op": "hash"}, disc, false},
	} {
		if got := allowed(c.kind, c.who, c.extra, idTicketCh); got != c.want {
			t.Errorf("%s %v 由 %s 做：%v，应为 %v", c.kind, c.extra, c.who.UserID, got, c.want)
		}
	}
	// 不是工单频道：工单里的操作谁都不能做
	if allowed(kindSummonUser, admin, nil, idTicketCh2) || allowed(kindClose, admin, nil, idTicketCh2) {
		t.Error("不是工单频道不能做")
	}
}

// nil2rt 测试里没有 Store：Request 只用到模块自己的表（已经建好），setup 不会再碰 Store。
func nil2rt(rt *core.Runtime, m *Module) *core.Runtime {
	m.ready = true
	return rt
}
