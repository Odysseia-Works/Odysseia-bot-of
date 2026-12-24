package cmdperm

import (
	"net/url"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/threads"
)

func TestBuild(t *testing.T) {
	const g = "100"
	cfg := &config.Config{
		SuperUsers: []string{"9"},
		Grants: []config.Grant{
			{Name: "管理", Roles: []string{"1", "999"}, Actions: map[string]config.Rule{"timeout": {}, "role_add": {}}},
			{Name: "风纪", Roles: []string{"2"}, Actions: map[string]config.Rule{"warn": {}}},
			{Name: "帖主", Roles: []string{g}, Actions: map[string]config.Rule{"thread_kick": {}}},
		},
	}
	cmds := []*discordgo.ApplicationCommand{
		{ID: "c1", Name: "处罚", Type: discordgo.UserApplicationCommand},
		{ID: "c2", Name: "回到顶部", Type: discordgo.ChatApplicationCommand},
		{ID: "c3", Name: "帖子", Type: discordgo.ChatApplicationCommand},
		{ID: "c4", Name: "冲水", Type: discordgo.ChatApplicationCommand},
		{ID: "c5", Name: "处罚这条消息的作者", Type: discordgo.MessageApplicationCommand},
	}
	plans := Build(cfg, g, map[string]bool{"1": true, "2": true}, cmds)
	byID := map[string]Plan{}
	for _, p := range plans {
		byID[p.CommandID] = p
	}
	// 处罚：@everyone 关、身份组 1 和 2 开（999 不在这个服务器，去掉）、超管 9 开
	p := byID["c1"]
	if p.Public || len(p.Perms) != 4 || p.Perms[0].ID != g || p.Perms[0].Permission {
		t.Fatalf("处罚设置不对：%+v", p)
	}
	if !byID["c2"].Public || !byID["c3"].Public {
		t.Fatal("回到顶部、给了所有人的帖子应该全员可见")
	}
	// 冲水没人有权限：只有超管能看到
	if p := byID["c4"]; p.Public || len(p.Perms) != 2 || p.Perms[1].ID != "9" {
		t.Fatalf("冲水设置不对：%+v", p)
	}
	if byID["c5"].Public {
		t.Fatal("右键处罚应该受限")
	}
	if Hash(plans) != Hash(Build(cfg, g, map[string]bool{"1": true, "2": true}, cmds)) {
		t.Fatal("同样的输入哈希应该一样")
	}
}

func TestParseCode(t *testing.T) {
	if got := ParseCode("http://localhost:53682/callback?code=abc123&guild_id=1"); got != "abc123" {
		t.Fatal(got)
	}
	if got := ParseCode(" abc123 "); got != "abc123" {
		t.Fatal(got)
	}
}

func TestAppIDFromToken(t *testing.T) {
	// "1000000000000000001" 的 base64，后面两段随便写
	if got := AppIDFromToken("MTAwMDAwMDAwMDAwMDAwMDAwMQ.xxx.yyy"); got != "1000000000000000001" {
		t.Fatal(got)
	}
}

// 帖子模块的每条指令都要在对照表里（不然会对所有人可见），表里的动作都要是认识的。
func TestThreadCommandsListed(t *testing.T) {
	for _, c := range threads.New().Commands() {
		if _, ok := commandActions[key(c.Type, c.Name)]; !ok {
			t.Errorf("指令 %q（类型 %d）不在对照表里", c.Name, c.Type)
		}
	}
	for k, acts := range commandActions {
		for _, a := range acts {
			if !config.KnownAction(a) {
				t.Errorf("%s 用了不认识的动作 %s", k, a)
			}
		}
	}
}

// 对照表里不能留已经没有的指令（比如合并掉的 /四字、/呼叫所有人、/投票-开启投票、右键「子区解除禁言」）。
func TestNoStaleEntries(t *testing.T) {
	cfg := &config.Config{}
	cfg.BackTop.Enabled = true
	cfg.Election.TestMode = true    // /募选测试 只在测试模式注册
	cfg.Ticket.Enabled = true       // /工单 只在启用工单时注册
	cfg.ProposalGate.Enabled = true // /提案许可 只在启用提案入口通行时注册
	cfg.WishBoard.Enabled = true    // /许愿区 只在启用许愿区时注册
	cfg.RoleSync.Enabled = true     // /身份组同步 只在启用身份组同步时注册
	have := map[string]bool{}
	for _, m := range modules.All(cfg) {
		for _, c := range m.Commands() {
			have[key(c.Type, c.Name)] = true
		}
	}
	for k := range commandActions {
		if !have[k] {
			t.Errorf("对照表里的 %s 已经不存在", k)
		}
	}
}

func TestAuthURLRedirect(t *testing.T) {
	o := &OAuth{ClientID: "1"}
	if !strings.Contains(o.AuthURL(""), url.QueryEscape(RedirectURI)) {
		t.Fatal("默认回跳地址不对")
	}
	o.Redirect = "http://localhost:3847/callback"
	if !strings.Contains(o.AuthURL(""), url.QueryEscape(o.Redirect)) {
		t.Fatal("自定义回跳地址没生效")
	}
}
