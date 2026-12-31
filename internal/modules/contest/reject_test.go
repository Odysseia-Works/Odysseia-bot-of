package contest

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 「本页全部拒稿」只认面板上列着的投稿，不认别的菜单。
func TestListedSubs(t *testing.T) {
	menu := func(id string, vals ...string) discordgo.MessageComponent {
		sel := &discordgo.SelectMenu{CustomID: id}
		for _, v := range vals {
			sel.Options = append(sel.Options, discordgo.SelectMenuOption{Value: v})
		}
		return &discordgo.ActionsRow{Components: []discordgo.MessageComponent{sel}}
	}
	msg := &discordgo.Message{Components: []discordgo.MessageComponent{menu("x", "1"), menu(idSelect+"c1", "7", "9")}}
	if got := listedSubs(msg, "c1"); !slices.Equal(got, []int64{7, 9}) {
		t.Fatalf("得到 %v", got)
	}
	if got := listedSubs(msg, "c2"); got != nil {
		t.Fatalf("别的赛事的菜单不算：%v", got)
	}
	if listedSubs(nil, "c1") != nil {
		t.Fatal("没有消息")
	}
}

// 私信没发出去要如实写；找不到的投稿不算拒成功。
func TestRejectSaysDMFailed(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, _ := discordgo.New("Bot test")
	s.Client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Header: http.Header{}, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"message":"Cannot send messages to this user","code":50007}`))}, nil
	})}
	rt := &core.Runtime{S: s, Cfg: &config.Config{}, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	m, ctx := &Module{}, context.Background()
	if err := m.store(rt).Init(ctx); err != nil {
		t.Fatal(err)
	}
	sub := &Submission{ContestChannelID: "c1", SubmitterID: "u1", IsValid: true}
	if err := m.store(rt).AddSubmission(ctx, sub); err != nil {
		t.Fatal(err)
	}
	c := &Channel{ChannelID: "c1"}
	msg, err := m.deleteWithReason(ctx, rt, c, sub.GlobalID, "不合要求")
	if err != nil || !strings.Contains(msg, "私信没发出去") {
		t.Fatalf("%q %v", msg, err)
	}
	if got, _, err := m.rejectOne(ctx, rt, c, sub.GlobalID, "x"); err != nil || got != nil {
		t.Fatalf("删过的不算拒成功：%v %v", got, err)
	}
}
