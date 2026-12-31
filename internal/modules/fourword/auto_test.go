package fourword

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

type fake struct {
	reqs []string
	fail bool
}

func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	_, path, _ := strings.Cut(r.URL.Path, "/api/v"+discordgo.APIVersion)
	f.reqs = append(f.reqs, r.Method+" "+path)
	status, body := 200, `{"user":{"id":"u"},"roles":["ban"]}`
	if f.fail && r.Method != "GET" {
		status, body = 500, `{}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (f *fake) count(s string) int {
	n := 0
	for _, r := range f.reqs {
		if r == s {
			n++
		}
	}
	return n
}

// 禁言先到期、警告还没到期时不动；警告也结束了才在办公厅提醒，只提醒一次，不动身份组。失败了下一轮再试。
func TestRemindEnded(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := &fake{}
	s, _ := discordgo.New("Bot test")
	s.Client = &http.Client{Transport: f}
	s.MaxRestRetries = 0
	cfg := &config.Config{FourWord: config.FourWord{NormalRole: "ok", PenaltyRole: "ban"}, Guilds: []config.Guild{{ID: "g", Primary: true, Channels: map[string]string{"approval": "office"}}}}
	rt := core.NewRuntime(s, cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now()
	payload, _ := json.Marshal(&core.Action{ID: "a", Kind: KindPunish, GuildID: "g", Targets: []string{"u"}})
	if err := st.InsertAction(ctx, store.ActionRow{ID: "a", CreatedAt: now, GuildID: "g", ActorID: "m", Kind: KindPunish, Payload: payload, Status: store.StatusDone}); err != nil {
		t.Fatal(err)
	}
	add := func(kind string, end time.Time) int64 {
		id, err := st.InsertPunishment(ctx, store.Punishment{ActionID: "a", GuildID: "g", UserID: "u", Kind: kind, ActorID: "m", ExpiresAt: end})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	add("timeout", now.Add(-time.Hour))
	warn := add("warn", now.Add(time.Hour))
	const send = "POST /channels/office/messages"

	remindEnded(ctx, rt, now)
	if len(f.reqs) != 0 {
		t.Fatalf("警告还没到期不该动：%v", f.reqs)
	}
	if err := st.RevokePunishment(ctx, warn, "m", "误判"); err != nil {
		t.Fatal(err)
	}
	f.fail = true
	remindEnded(ctx, rt, now)
	f.fail = false
	f.reqs = nil
	remindEnded(ctx, rt, now)
	remindEnded(ctx, rt, now)
	if f.count(send) != 1 {
		t.Fatalf("应该正好提醒一次：%v", f.reqs)
	}
	for _, r := range f.reqs {
		if strings.Contains(r, "/roles/") {
			t.Fatalf("到期不该自己动身份组：%v", f.reqs)
		}
	}
}

// guildState 假的 Discord：记着成员的身份组，加减身份组会真的生效。
type guildState struct {
	roles map[string]bool
	reply string // 最后一次回给点按钮的人的话
	card  string // 提醒卡改成了什么
}

func (g *guildState) RoundTrip(r *http.Request) (*http.Response, error) {
	b := ""
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		b = string(raw)
	}
	_, role, isRole := strings.Cut(r.URL.Path, "/members/u/roles/")
	body := `{}`
	switch {
	case isRole && r.Method == "DELETE":
		delete(g.roles, role)
	case isRole && r.Method == "PUT":
		g.roles[role] = true
	case strings.HasSuffix(r.URL.Path, "/members/u"):
		var ids []string
		for id := range g.roles {
			ids = append(ids, id)
		}
		raw, _ := json.Marshal(map[string]any{"user": map[string]string{"id": "u"}, "roles": ids})
		body = string(raw)
	case strings.HasSuffix(r.URL.Path, "/channels/office"):
		body = `{"id":"office","guild_id":"g"}`
	case strings.HasSuffix(r.URL.Path, "/channels/office/messages/card"):
		g.card = b
	case strings.HasSuffix(r.URL.Path, "/messages/@original"):
		g.reply = b
	case strings.HasSuffix(r.URL.Path, "/roles"), strings.HasSuffix(r.URL.Path, "/channels"):
		body = `[]`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// 点「恢复」：没有权限的不行；后来又被罚了的不行；可以恢复时换回身份组，并把提醒卡改成已处理。
func TestRestoreButton(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := &guildState{roles: map[string]bool{"ban": true}}
	s, _ := discordgo.New("Bot test")
	s.Client = &http.Client{Transport: g}
	s.MaxRestRetries = 0
	cfg := &config.Config{FourWord: config.FourWord{NormalRole: "ok", PenaltyRole: "ban"},
		Guilds: []config.Guild{{ID: "g", Primary: true, Channels: map[string]string{"approval": "office"}}},
		Grants: []config.Grant{{Name: "管理", Roles: []string{"mod"}, Actions: map[string]config.Rule{KindRestore: {Approval: "direct"}}}}}
	rt := core.NewRuntime(s, cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	n := 0
	click := func(role string) {
		t.Helper()
		n++
		g.reply = ""
		i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{ID: string(rune('a' + n)), AppID: "app", Token: "tok",
			Type: discordgo.InteractionMessageComponent, GuildID: "g", ChannelID: "office",
			Message: &discordgo.Message{ID: "card", Embeds: []*discordgo.MessageEmbed{{Title: "四字处罚到期，等管理确认恢复"}}},
			Member:  &discordgo.Member{User: &discordgo.User{ID: "m"}, Roles: []string{role}},
			Data:    discordgo.MessageComponentInteractionData{CustomID: restorePrefix + "u"}}}
		if !New().HandleComponent(ctx, rt, i) {
			t.Fatal("应该由四字模块处理")
		}
	}

	click("member")
	if !g.roles["ban"] || g.card != "" {
		t.Fatalf("没有权限的人点了不该生效：%v %s", g.roles, g.reply)
	}

	payload, _ := json.Marshal(&core.Action{ID: "new", Kind: KindPunish, GuildID: "g", Targets: []string{"u"}})
	if err := st.InsertAction(ctx, store.ActionRow{ID: "new", CreatedAt: time.Now(), GuildID: "g", ActorID: "m", Kind: KindPunish, Payload: payload, Status: store.StatusDone}); err != nil {
		t.Fatal(err)
	}
	click("mod")
	if !g.roles["ban"] || !strings.Contains(g.reply, "又被四字处罚") {
		t.Fatalf("又被罚了的不该放：%v %s", g.roles, g.reply)
	}

	if err := st.Log(ctx, "new", "", eventClosed, nil); err != nil {
		t.Fatal(err)
	}
	click("mod")
	if g.roles["ban"] || !g.roles["ok"] {
		t.Fatalf("应该换回正常身份组：%v %s", g.roles, g.reply)
	}
	if !strings.Contains(g.card, "四字处罚已处理") || !strings.Contains(g.card, `"components":[]`) {
		t.Fatalf("提醒卡应该改成已处理、去掉按钮：%s", g.card)
	}
}
