package roles

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

type auditFake struct {
	entries []string // 新的在前
	status  int
}

func (f *auditFake) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := 200, `{}`
	switch {
	case strings.Contains(r.URL.Path, "/audit-logs"):
		body = `{"users":[{"id":"900","bot":true}],"audit_log_entries":[` + strings.Join(f.entries, ",") + `]}`
		if f.status != 0 {
			status, body = f.status, `{"message":"Missing Permissions","code":50013}`
		}
	case strings.Contains(r.URL.Path, "/members/"):
		body = `{"user":{"id":"x"},"roles":[]}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// entry n 越大越新。
func auditEntry(n int, by, target, key, role string) string {
	id := (time.Now().Add(-time.Hour).UnixMilli()-1420070400000)<<22 + int64(n)<<22
	return fmt.Sprintf(`{"id":"%d","user_id":"%s","target_id":"%s","action_type":25,"changes":[{"key":"%s","new_value":[{"name":"r","id":"%s"}]}]}`, id, by, target, key, role)
}

func auditRuntime(t *testing.T) (*core.Runtime, *auditFake) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := &auditFake{}
	s, _ := discordgo.New("Bot test")
	s.Client = &http.Client{Transport: f}
	s.MaxRestRetries = 0
	cfg := &config.Config{Guilds: []config.Guild{{ID: "g", Primary: true}}}
	rt := core.NewRuntime(s, cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := rt.SetHonorRoles(context.Background(), []string{"77"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.SetHonorRoles(context.Background(), nil) })
	return rt, f
}

func TestHonorRemovedByHand(t *testing.T) {
	ctx := context.Background()
	rt, f := auditRuntime(t)
	for _, u := range []string{"byhand", "self", "bybot", "back"} {
		if _, err := rt.Store.RecordHonor(ctx, "g", u, "77", "event", time.Now().Add(-48*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := rt.Store.Set(ctx, honorAuditKey+"g", "1"); err != nil { // 不是第一次读
		t.Fatal(err)
	}
	f.entries = []string{
		auditEntry(7, "mod", "back", changeRoleAdd, "77"), // 摘了又发回来：只看最近一次
		auditEntry(6, "mod", "back", changeRoleRemove, "77"),
		auditEntry(4, "900", "bybot", changeRoleRemove, "77"),
		auditEntry(3, "self", "self", changeRoleRemove, "77"),
		auditEntry(2, "mod", "byhand", changeRoleRemove, "77"),
		auditEntry(1, "mod", "nobody", changeRoleRemove, "88"), // 不是荣誉组
	}
	if err := honorAuditSync(ctx, rt, "g"); err != nil {
		t.Fatal(err)
	}
	revoked := func(u string) bool {
		r, err := rt.Store.HonorRecordOf(ctx, "g", u, "77")
		if err != nil {
			t.Fatal(err)
		}
		return r != nil && r.Revoked()
	}
	for u, want := range map[string]bool{"byhand": true, "self": false, "bybot": false, "back": false} {
		if got := revoked(u); got != want {
			t.Errorf("%s：撤销=%v，想要 %v", u, got, want)
		}
	}
	m := &discordgo.Member{User: &discordgo.User{ID: "byhand"}}
	if ids, _ := restorable(ctx, rt, "g", m); len(ids) != 0 {
		t.Fatalf("被人摘掉的不能找回：%v", ids)
	}
	// 重新发给他，资格恢复
	// 撤销时间按审核日志算（精确到秒），把新条目推后几秒
	f.entries = append([]string{auditEntry(9000, "mod", "byhand", changeRoleAdd, "77")}, f.entries...)
	if err := honorAuditSync(ctx, rt, "g"); err != nil {
		t.Fatal(err)
	}
	if revoked("byhand") {
		t.Fatal("重新发了应恢复资格")
	}
}

// 没权限看审核日志时照旧能找回；临时出错时让人稍后再试。
func TestHonorAuditErrors(t *testing.T) {
	ctx := context.Background()
	rt, f := auditRuntime(t)
	f.status = 403
	if why := honorAuditBeforeRestore(ctx, rt, "g"); why != "" {
		t.Fatalf("没权限不能拦住所有人：%s", why)
	}
	f.status = 500
	if why := honorAuditBeforeRestore(ctx, rt, "g"); why == "" {
		t.Fatal("临时出错应让人稍后再试")
	}
	if isForbidden(errors.New("x")) {
		t.Fatal("普通错误不是没权限")
	}
}

// 第一次往回读只列名单，不动资格；admin 点了确认才取消。普通管理点了没用。
func TestHonorPastNeedsConfirm(t *testing.T) {
	ctx := context.Background()
	rt, f := auditRuntime(t)
	rt.Cfg.SuperUsers = []string{"boss"}
	if _, err := rt.Store.RecordHonor(ctx, "g", "u", "77", "event", time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.entries = []string{
		auditEntry(3, "900", "x", changeRoleRemove, "77"), // bot 摘的不列
		auditEntry(2, "mod", "u", changeRoleRemove, "77"),
	}
	if err := honorAuditSync(ctx, rt, "g"); err != nil {
		t.Fatal(err)
	}
	revoked := func() bool {
		r, err := rt.Store.HonorRecordOf(ctx, "g", "u", "77")
		if err != nil {
			t.Fatal(err)
		}
		return r.Revoked()
	}
	raw, _ := rt.Store.Get(ctx, honorPastKey+"g")
	if revoked() || !strings.Contains(raw, `"u"`) || strings.Contains(raw, `"x"`) {
		t.Fatalf("只该列名单：%v %s", revoked(), raw)
	}
	click := func(uid string) {
		onHonorPast(ctx, rt, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{ID: "i" + uid, Token: "t", GuildID: "g",
			Type: discordgo.InteractionMessageComponent, Member: &discordgo.Member{User: &discordgo.User{ID: uid}}}}, "g")
	}
	click("mod")
	if revoked() {
		t.Fatal("普通管理不能确认")
	}
	click("boss")
	if !revoked() {
		t.Fatal("确认后应取消资格")
	}
}

// honor_self_restore 里的组：被手动摘掉也能找回，以前发出去的名单作废；禁止领取以后不能找回，也不能申请。
func TestHonorSelfRestore(t *testing.T) {
	ctx := context.Background()
	rt, f := auditRuntime(t)
	rt.Cfg.HonorSelfRestore = []string{"77"}
	if err := rt.SetHonorRoles(ctx, []string{"77", "78"}); err != nil {
		t.Fatal(err)
	}
	if got := handLocked(ctx, rt); len(got) != 1 || got[0] != "78" {
		t.Fatalf("不能自己找回的组：%v", got)
	}
	if len(rt.HonorRoles(ctx)) != 2 {
		t.Fatal("不能改动荣誉名单")
	}
	for _, r := range []string{"77", "78"} {
		if _, err := rt.Store.RecordHonor(ctx, "g", "u", r, "event", time.Now().Add(-48*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := rt.Store.Set(ctx, honorAuditKey+"g", "1"); err != nil {
		t.Fatal(err)
	}
	f.entries = []string{
		auditEntry(2, "mod", "u", changeRoleRemove, "78"),
		auditEntry(1, "mod", "u", changeRoleRemove, "77"),
	}
	if err := honorAuditSync(ctx, rt, "g"); err != nil {
		t.Fatal(err)
	}
	m := &discordgo.Member{User: &discordgo.User{ID: "u"}}
	if ids, err := restorable(ctx, rt, "g", m); err != nil || len(ids) != 1 || ids[0] != "77" {
		t.Fatalf("能找回的：%v %v", ids, err)
	}

	if err := rt.Store.SetClaimBan(ctx, store.ClaimBan{GuildID: "g", UserID: "u", RoleID: "77", Reason: "x", By: "admin", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if ids, err := restorable(ctx, rt, "g", m); err != nil || len(ids) != 0 {
		t.Fatalf("禁止领取后还能找回：%v %v", ids, err)
	}
	claim := &core.Action{Kind: kindClaim, GuildID: "g", ActorID: "u", Targets: []string{"u"}, RoleID: "77"}
	if _, err := (roleHandler{kind: kindClaim}).Request(ctx, rt, claim, policy.Subject{UserID: "u"}); err == nil || !strings.Contains(err.Error(), "被禁止领取") {
		t.Fatalf("禁止领取后还能申请：%v", err)
	}
}

func TestHonorPastVoid(t *testing.T) {
	ctx := context.Background()
	rt, _ := auditRuntime(t)
	rt.Cfg.HonorSelfRestore = []string{"77"}
	rt.Cfg.SuperUsers = []string{"admin"}
	if _, err := rt.Store.RecordHonor(ctx, "g", "u", "77", "event", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := rt.Store.Set(ctx, honorPastKey+"g", `[{"UserID":"u","RoleID":"77","ByID":"mod"}]`); err != nil {
		t.Fatal(err)
	}
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{GuildID: "g", Member: &discordgo.Member{User: &discordgo.User{ID: "admin"}}}}
	onHonorPast(ctx, rt, i, "g")
	if raw, _ := rt.Store.Get(ctx, honorPastKey+"g"); raw != "" {
		t.Fatalf("名单没作废：%s", raw)
	}
	if r, err := rt.Store.HonorRecordOf(ctx, "g", "u", "77"); err != nil || r == nil || r.Revoked() {
		t.Fatalf("作废的名单不能再取消资格：%+v %v", r, err)
	}
}
