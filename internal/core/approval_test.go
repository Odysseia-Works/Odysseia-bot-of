package core

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// apprDiscord 记下请求；down 里的路径片段回 500。
type apprDiscord struct {
	mu   sync.Mutex
	reqs []string
	down string
}

func (f *apprDiscord) RoundTrip(r *http.Request) (*http.Response, error) {
	b := ""
	if r.Body != nil {
		x, _ := io.ReadAll(r.Body)
		b = string(x)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, r.Method+" "+r.URL.Path+" "+b)
	down := f.down
	f.mu.Unlock()
	status, body := 200, `{"id":"1","user":{"id":"x"},"roles":["mod"]}`
	if down != "" && strings.Contains(r.URL.Path, down) {
		status, body = 500, `{"message":"x","code":0}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (f *apprDiscord) saw(parts ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.reqs {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(r, p)
		}
		if ok {
			return true
		}
	}
	return false
}

type apprHandler struct{ runs int }

func (h *apprHandler) Request(_ context.Context, _ *Runtime, a *Action, actor policy.Subject) (policy.Request, error) {
	return policy.Request{Action: a.Kind, Actor: actor}, nil
}
func (h *apprHandler) Describe(*Runtime, *Action) []string { return nil }
func (h *apprHandler) Execute(context.Context, *Runtime, *Action) (string, error) {
	h.runs++
	return "好了", nil
}

const apprKind = "test_approval"

func apprRuntime(t *testing.T) (*Runtime, *apprDiscord, *apprHandler) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := &apprHandler{}
	handlers[apprKind] = h
	t.Cleanup(func() { delete(handlers, apprKind) })
	s, _ := discordgo.New("Bot test")
	fd := &apprDiscord{}
	s.Client = &http.Client{Transport: fd}
	s.MaxRestRetries = 0
	cfg := &config.Config{
		Guilds: []config.Guild{
			{Key: "main", ID: "g1", Primary: true, Channels: map[string]string{"approval": "appr1"}},
			{Key: "card", ID: "g2"},
		},
		Grants: []config.Grant{{Name: "管理组", Roles: []string{"mod"}, Actions: map[string]config.Rule{apprKind: {Approval: "second"}}}},
	}
	cfg.Approval.ApproveTTL = config.Duration(time.Hour)
	return NewRuntime(s, cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil))), fd, h
}

func apprAction(t *testing.T, rt *Runtime, status string, need int) *Action {
	t.Helper()
	a := &Action{ID: "op1", Kind: apprKind, GuildID: "g2", ChannelID: "c2", ActorID: "u1", Need: need, Approvers: []string{"mod"}}
	b, _ := json.Marshal(a)
	if err := rt.Store.InsertAction(context.Background(), store.ActionRow{ID: a.ID, CreatedAt: time.Now(), GuildID: a.GuildID, ChannelID: a.ChannelID,
		ActorID: a.ActorID, Kind: a.Kind, Payload: b, Status: status, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return a
}

func click(guild, user string) *discordgo.InteractionCreate {
	return &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{ID: "i1", Token: "tok", AppID: "app", GuildID: guild, Type: discordgo.InteractionMessageComponent,
		Member: &discordgo.Member{User: &discordgo.User{ID: user}, Roles: []string{"mod"}}, Message: &discordgo.Message{Embeds: []*discordgo.MessageEmbed{{}}}}}
}

func status(t *testing.T, rt *Runtime) string {
	t.Helper()
	row, err := rt.Store.GetAction(context.Background(), "op1")
	if err != nil {
		t.Fatal(err)
	}
	return row.Status
}

// 卡区没配审批频道：待批准卡发到主服的，并写明是哪个服务器。
func TestApprovalFallsBackToPrimary(t *testing.T) {
	rt, fd, _ := apprRuntime(t)
	apprAction(t, rt, store.StatusPending, 0)
	rt.onConfirm(context.Background(), click("g2", "u1"), "op1")
	if s := status(t, rt); s != store.StatusApproval {
		t.Fatalf("状态 %s", s)
	}
	if !fd.saw("POST", "/channels/appr1/messages", "服务器：") {
		t.Fatalf("卡没发到主服审批频道：%v", fd.reqs)
	}
}

// 待批准卡没发出去：不能回「已提交」，操作作废。
func TestApprovalCardFailed(t *testing.T) {
	rt, fd, _ := apprRuntime(t)
	fd.down = "/channels/appr1/"
	apprAction(t, rt, store.StatusPending, 0)
	rt.onConfirm(context.Background(), click("g2", "u1"), "op1")
	if s := status(t, rt); s != store.StatusFailed {
		t.Fatalf("状态 %s", s)
	}
	if fd.saw("已提交") || !fd.saw("没有提交") {
		t.Fatalf("要如实说没提交：%v", fd.reqs)
	}
}

// 最后一位批准时 Discord 出错：操作和票都留着，同一个人再点一次就执行。批准人按点按钮的服务器（主服）查。
func TestApproveRetryAfterError(t *testing.T) {
	ctx := context.Background()
	rt, fd, h := apprRuntime(t)
	apprAction(t, rt, store.StatusApproval, 2)
	rt.onApprove(ctx, click("g1", "u2"), "op1", true)
	fd.down = "/members/u1"
	rt.onApprove(ctx, click("g1", "u3"), "op1", true)
	if s := status(t, rt); s != store.StatusApproval || h.runs != 0 {
		t.Fatalf("出错时应留着：%s %d", s, h.runs)
	}
	fd.down = ""
	rt.onApprove(ctx, click("g1", "u3"), "op1", true)
	if s := status(t, rt); s != store.StatusDone || h.runs != 1 {
		t.Fatalf("再点一次应执行：%s %d", s, h.runs)
	}
	if !fd.saw("GET", "/guilds/g1/members/u2") || fd.saw("GET", "/guilds/g2/members/u2") {
		t.Fatalf("批准人要在主服查：%v", fd.reqs)
	}
}

// 审批频道运行时换了：没有自己审批频道的服务器也跟着主服走。
func TestMoveApproval(t *testing.T) {
	cfg := &config.Config{Guilds: []config.Guild{
		{ID: "g1", Primary: true, Channels: map[string]string{"approval": "old"}}, {ID: "g2"}}}
	rt := &Runtime{Cfg: cfg}
	if rt.approvalChannel("g1") != "old" || rt.approvalChannel("g2") != "old" || rt.ApprovalChannel("g2") != "" {
		t.Error("没换时用配置里的")
	}
	rt.MoveApproval("g1", "new")
	if rt.approvalChannel("g1") != "new" || rt.approvalChannel("g2") != "new" {
		t.Error("换了要用新的")
	}
}
