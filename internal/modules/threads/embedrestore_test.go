package threads

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

func TestParseEmbedLink(t *testing.T) {
	cases := []struct{ in, g, c, m string }{
		{" https://discord.com/channels/1/22/333 ", "1", "22", "333"},
		{"https://ptb.discordapp.com/channels/1/2/3", "1", "2", "3"},
		{"https://discord.com/channels/200000000000000001/200000000000000099", "200000000000000001", "200000000000000099", "200000000000000099"},
	}
	for _, c := range cases {
		g, ch, m, ok := parseEmbedLink(c.in)
		if !ok || g != c.g || ch != c.c || m != c.m {
			t.Errorf("%q → %s %s %s %v", c.in, g, ch, m, ok)
		}
	}
	for _, bad := range []string{"", "1/2/3", "https://example.com/channels/1/2/3x", "https://discord.com/channels/@me/2/3"} {
		if _, _, _, ok := parseEmbedLink(bad); ok {
			t.Errorf("%q 不该认出来", bad)
		}
	}
}

func TestEmbedRestoreOwnerFirstPostOnly(t *testing.T) {
	cfg := &config.Config{Grants: []config.Grant{
		{Name: "管理", Roles: []string{"admin"}, Actions: map[string]config.Rule{kindEmbedRestore: {}}},
		{Name: "帖主", Roles: []string{"member"}, Actions: map[string]config.Rule{kindEmbedRestore: {OwnThread: true}}},
	}}
	rt := &core.Runtime{Cfg: cfg}
	owner := policy.Subject{UserID: "u", RoleIDs: []string{"member"}}
	a := &core.Action{Kind: kindEmbedRestore, ChannelID: "t", Messages: []string{"m"}}
	if _, err := (embedRestoreHandler{}).Request(context.Background(), rt, a, owner); err == nil || err.Error() != msgEmbedOwnFirstOnly {
		t.Fatalf("帖主恢复非首楼应拒绝，得到 %v", err)
	}
}

// 假的 Discord：GET 返回带 SUPPRESS_EMBEDS 的消息，PATCH 只收 flags，之后 GET 返回去掉标记的消息。
func TestEmbedRestoreExecute(t *testing.T) {
	flags := int(discordgo.MessageFlagsSuppressEmbeds | discordgo.MessageFlagsHasThread)
	var patched map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/channels/t/messages/t" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPatch {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &patched)
			flags = int(patched["flags"].(float64))
		}
		w.Header().Set("Content-Type", "application/json")
		embeds := "[]"
		if flags&int(discordgo.MessageFlagsSuppressEmbeds) == 0 {
			embeds = `[{"type":"image"}]`
		}
		_, _ = io.WriteString(w, `{"id":"t","channel_id":"t","flags":`+itoa(flags)+`,"embeds":`+embeds+`}`)
	}))
	defer srv.Close()
	old := discordgo.EndpointChannels
	discordgo.EndpointChannels = srv.URL + "/channels/"
	defer func() { discordgo.EndpointChannels = old }()

	s, _ := discordgo.New("Bot x")
	rt := &core.Runtime{S: s}
	a := &core.Action{ID: "op1", Kind: kindEmbedRestore, GuildID: "g", ChannelID: "t", Messages: []string{"t"}}
	res, err := (embedRestoreHandler{}).Execute(context.Background(), rt, a)
	if err != nil || !strings.Contains(res, "已恢复嵌入") || !strings.Contains(res, "1 个嵌入") {
		t.Fatalf("res=%q err=%v", res, err)
	}
	if len(patched) != 1 || int(patched["flags"].(float64)) != int(discordgo.MessageFlagsHasThread) {
		t.Fatalf("PATCH 体不对：%v", patched)
	}
	// 再来一次：已经是显示的，不再改
	patched = nil
	res, err = (embedRestoreHandler{}).Execute(context.Background(), rt, a)
	if err != nil || patched != nil || !strings.Contains(res, "没有改动") {
		t.Fatalf("第二次 res=%q err=%v patched=%v", res, err, patched)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// 读消息之前先验权：没这个能力、频道在别的服务器、自己看不到频道、帖主动别人的帖子，
// 都必须在读消息之前挡住（假的 Discord 一次请求都不该收到）。
func TestEmbedRestoreDenyBeforeRead(t *testing.T) {
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.Method+" "+r.URL.Path)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	old := discordgo.EndpointChannels
	discordgo.EndpointChannels = srv.URL + "/channels/"
	defer func() { discordgo.EndpointChannels = old }()

	const view = discordgo.PermissionViewChannel
	s, _ := discordgo.New("Bot x")
	g := &discordgo.Guild{ID: "g", OwnerID: "boss", Roles: []*discordgo.Role{
		{ID: "g", Permissions: view}, {ID: "admin"}, {ID: "member"}, {ID: "staff"},
	}}
	if err := s.State.GuildAdd(g); err != nil {
		t.Fatal(err)
	}
	if err := s.State.GuildAdd(&discordgo.Guild{ID: "other"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*discordgo.Channel{
		{ID: "open", GuildID: "g", Type: discordgo.ChannelTypeGuildText},
		// 只有 staff 看得到的频道，和它下面的帖子
		{ID: "secret", GuildID: "g", Type: discordgo.ChannelTypeGuildText, PermissionOverwrites: []*discordgo.PermissionOverwrite{
			{ID: "g", Type: discordgo.PermissionOverwriteTypeRole, Deny: view},
			{ID: "staff", Type: discordgo.PermissionOverwriteTypeRole, Allow: view},
		}},
		{ID: "secret-thread", GuildID: "g", ParentID: "secret", Type: discordgo.ChannelTypeGuildPublicThread, OwnerID: "someone"},
		{ID: "mine", GuildID: "g", ParentID: "open", Type: discordgo.ChannelTypeGuildPublicThread, OwnerID: "u"},
		{ID: "theirs", GuildID: "g", ParentID: "open", Type: discordgo.ChannelTypeGuildPublicThread, OwnerID: "someone"},
		{ID: "elsewhere", GuildID: "other", Type: discordgo.ChannelTypeGuildText},
	} {
		if err := s.State.ChannelAdd(c); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{Grants: []config.Grant{
		{Name: "管理", Roles: []string{"admin"}, Actions: map[string]config.Rule{kindEmbedRestore: {}}},
		{Name: "帖主", Roles: []string{"member"}, Actions: map[string]config.Rule{kindEmbedRestore: {OwnThread: true}}},
	}}
	rt := &core.Runtime{S: s, Cfg: cfg, Policy: policy.New(cfg)}

	admin := policy.Subject{UserID: "a", RoleIDs: []string{"admin"}}
	staffAdmin := policy.Subject{UserID: "sa", RoleIDs: []string{"admin", "staff"}}
	member := policy.Subject{UserID: "u", RoleIDs: []string{"member"}}
	nobody := policy.Subject{UserID: "n"}
	cases := []struct {
		name     string
		actor    policy.Subject
		ch, msg  string
		want     string // 空 = 放行；"权限" = 没有能力的那句
		wantDeny bool
	}{
		{"没有能力的人", nobody, "open", "1", "权限", true},
		{"没有能力的人问看不到的频道，回的话一样", nobody, "secret", "1", "权限", true},
		{"管理在看得到的频道", admin, "open", "1", "", false},
		{"管理自己看不到的频道", admin, "secret", "1", msgEmbedNoChannel, true},
		{"管理自己看不到的频道下的帖子", admin, "secret-thread", "1", msgEmbedNoChannel, true},
		{"看得到那个频道的管理", staffAdmin, "secret-thread", "1", "", false},
		{"别的服务器的频道", admin, "elsewhere", "1", msgEmbedNoChannel, true},
		{"不存在的频道和看不到的回同一句", admin, "nope", "1", msgEmbedNoChannel, true},
		{"帖主恢复自己帖子的首楼", member, "mine", "mine", "", false},
		{"帖主恢复自己帖子的别的楼", member, "mine", "9", msgEmbedOwnFirstOnly, true},
		{"帖主恢复别人的帖子", member, "theirs", "theirs", msgEmbedOwnFirstOnly, true},
		{"帖主问看不到的帖子，不透露它在不在", member, "secret-thread", "secret-thread", msgEmbedNoChannel, true},
	}
	for _, c := range cases {
		hits = nil
		got := embedRestoreDeny(context.Background(), rt, "g", c.actor, c.ch, c.msg)
		switch {
		case !c.wantDeny && got != "":
			t.Errorf("%s：应放行，得到 %q", c.name, got)
		case c.wantDeny && c.want == "权限" && !strings.Contains(got, "权限"):
			t.Errorf("%s：应提示没有权限，得到 %q", c.name, got)
		case c.wantDeny && c.want != "权限" && got != c.want:
			t.Errorf("%s：得到 %q，应为 %q", c.name, got, c.want)
		}
		for _, h := range hits {
			if strings.Contains(h, "/messages") {
				t.Errorf("%s：验权阶段不该读消息，却请求了 %s", c.name, h)
			}
		}
		// 没有能力的人连频道都不该去查
		if c.want == "权限" && len(hits) != 0 {
			t.Errorf("%s：没有能力时不该发任何请求，却有 %v", c.name, hits)
		}
	}
}
