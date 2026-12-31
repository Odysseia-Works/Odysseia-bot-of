package manage

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

type okTransport struct{}

func (okTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
}

func TestClaimBan(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, _ := discordgo.New("Bot test")
	s.Client = &http.Client{Transport: okTransport{}}
	rt := core.NewRuntime(s, &config.Config{Guilds: []config.Guild{{ID: "g", Primary: true}}}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := rt.SetHonorRoles(ctx, []string{"77"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.SetHonorRoles(ctx, nil) })

	for _, c := range []struct{ op, role, user, reason, want string }{
		{claimBanSet, "77", "", "x", "要选用户和身份组"},
		{claimBanSet, "77", "u", " \n ", "要写原因"},
		{claimBanSet, "88", "u", "x", "只能选荣誉身份组"},
		{claimBanLift, "77", "u", "", "没有被禁止"},
		{claimBanList, "", "", "", "没有符合"},
		{claimBanSet, "77", "u", "转小号\n用", "✅ 已禁止"},
		{claimBanList, "", "u", "", "转小号 用"},
		{claimBanList, "", "other", "", "没有符合"},
		{claimBanLift, "77", "u", "", "✅ 已解除"},
	} {
		if got := claimBan(ctx, rt, "g", "admin", c.op, c.role, c.user, c.reason); !strings.Contains(got, c.want) {
			t.Fatalf("%+v：%s", c, got)
		}
	}
	if b, err := st.ClaimBanOf(ctx, "g", "u", "77"); err != nil || b != nil {
		t.Fatalf("解除后还在：%+v %v", b, err)
	}
}

func TestClaimBanListLength(t *testing.T) {
	list := make([]store.ClaimBan, 50)
	for n := range list {
		list[n] = store.ClaimBan{UserID: "1", RoleID: "2", By: "3", Reason: strings.Repeat("长", claimBanReasonMax)}
	}
	got := claimBanListText(list)
	if utf8.RuneCountInString(got) > 2000 || !strings.Contains(got, "还有") {
		t.Fatalf("太长或没写剩余条数：%d", utf8.RuneCountInString(got))
	}
}
