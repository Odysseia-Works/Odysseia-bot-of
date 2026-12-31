package punish

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

// mirrorDiscord 记着两个服务器里每个人的超时，改超时就照样生成审核日志。
type mirrorDiscord struct {
	until   map[string]string // "g1/u1" → 到期时间，空串＝在服务器里、没超时；没有这个键＝不在
	entries map[string][]*discordgo.AuditLogEntry
	seq     int64
	roles   []string        // 每个人都有的身份组
	banned  map[string]bool // "g2/u1"
	patches []string        // "g2/u1=到期时间"
	reasons []string
	status  int // 不为 0 时改超时回这个状态码
	notes   []string
}

func (f *mirrorDiscord) RoundTrip(r *http.Request) (*http.Response, error) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion+"/"), "/")
	status, body := 200, `{}`
	var sent []byte
	if r.Body != nil {
		sent, _ = io.ReadAll(r.Body)
	}
	switch {
	case len(parts) == 4 && parts[2] == "members":
		k := parts[1] + "/" + parts[3]
		cur, in := f.until[k]
		switch {
		case !in:
			status, body = 404, `{"message":"Unknown Member","code":10007}`
		case r.Method == "DELETE":
			delete(f.until, k)
			status, body = 204, ``
		case r.Method == "PATCH" && f.status != 0:
			status, body = f.status, `{"message":"x","code":0}`
		case r.Method == "PATCH":
			var b struct {
				Until *string `json:"communication_disabled_until"`
			}
			_ = json.Unmarshal(sent, &b)
			v := ""
			if b.Until != nil {
				v = *b.Until
			}
			reason, _ := url.PathUnescape(r.Header.Get("X-Audit-Log-Reason"))
			f.patches = append(f.patches, k+"="+v)
			f.reasons = append(f.reasons, reason)
			f.change(parts[1], parts[3], "self", v, reason)
		default:
			b, _ := json.Marshal(map[string]any{"user": map[string]string{"id": parts[3]}, "roles": f.roles, "communication_disabled_until": nullable(cur)})
			body = string(b)
		}
	case len(parts) == 4 && parts[2] == "bans":
		k := parts[1] + "/" + parts[3]
		if r.Method != "PUT" && !f.banned[k] {
			status, body = 404, `{"message":"Unknown Ban","code":10026}`
		} else if r.Method == "DELETE" {
			delete(f.banned, k)
			status, body = 204, ``
		}
	case len(parts) == 3 && parts[2] == "audit-logs":
		list := []*discordgo.AuditLogEntry{}
		before := r.URL.Query().Get("before")
		all := f.entries[parts[1]]
		for n := len(all) - 1; n >= 0 && len(list) < 100; n-- {
			if before == "" || laterID(before, all[n].ID) {
				list = append(list, all[n])
			}
		}
		b, _ := json.Marshal(map[string]any{"audit_log_entries": list})
		body = string(b)
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/messages"):
		f.notes = append(f.notes, string(sent))
		body = `{"id":"m1"}`
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// change 有人改了超时：更新状态、写一条审核日志，返回这条变化。
func (f *mirrorDiscord) change(gid, uid, actor, until, reason string) timeoutChange {
	f.seq++
	k := gid + "/" + uid
	action, key := discordgo.AuditLogActionMemberUpdate, discordgo.AuditLogChangeKeyCommunicationDisabledUntil
	e := &discordgo.AuditLogEntry{ID: fmt.Sprint((time.Now().UnixMilli()-1420070400000)<<22 + f.seq), TargetID: uid, UserID: actor, Reason: reason,
		ActionType: &action, Changes: []*discordgo.AuditLogChange{{Key: &key, OldValue: nullable(f.until[k]), NewValue: nullable(until)}}}
	if _, in := f.until[k]; in {
		f.until[k] = until
	}
	f.entries[gid] = append(f.entries[gid], e)
	c, _ := timeoutChangeOf(gid, e)
	return c
}

func mirrorRuntime(t *testing.T) (*mirrorer, *mirrorDiscord) {
	t.Helper()
	rt, _ := revokeRuntime(t)
	fd := &mirrorDiscord{until: map[string]string{"g1/u1": "", "g2/u1": ""}, entries: map[string][]*discordgo.AuditLogEntry{}}
	rt.S.Client = &http.Client{Transport: fd}
	return &mirrorer{rt: rt, self: "self", done: map[string]time.Time{}, told: map[string]bool{}, skipped: map[string]time.Time{}}, fd
}

func in(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }

// 手动禁言、改长、改短、解除都同步到另一边；同步产生的审核日志再读到不会传回来。
func TestMirrorFollows(t *testing.T) {
	ctx := context.Background()
	for _, dir := range [][2]string{{"g1", "g2"}, {"g2", "g1"}} {
		r, fd := mirrorRuntime(t)
		from, to := dir[0], dir[1]
		for n, until := range []string{in(time.Hour), in(48 * time.Hour), in(2 * time.Hour), ""} {
			if !r.handle(ctx, fd.change(from, "u1", "mod", until, "刷屏")) {
				t.Fatal("不该要重试")
			}
			if got := fd.until[to+"/u1"]; got != until {
				t.Fatalf("%s→%s 第 %d 步：另一边是 %q，应该是 %q", from, to, n, got, until)
			}
			if len(fd.patches) != n+1 {
				t.Fatalf("每步只改一次：%v", fd.patches)
			}
		}
		if !strings.Contains(fd.reasons[0], "操作人 mod") || !strings.Contains(fd.reasons[0], "刷屏") {
			t.Fatalf("理由要写明原操作人和理由：%q", fd.reasons[0])
		}
		for _, gid := range []string{from, to} {
			for _, e := range fd.entries[gid] { // 全部重放一遍，包括本 bot 自己产生的
				c, _ := timeoutChangeOf(gid, e)
				r.handle(ctx, c)
			}
		}
		if len(fd.patches) != 4 {
			t.Fatalf("重放不该再改：%v", fd.patches)
		}
	}
}

// 本 bot 自己的、平台联动 bot 的、不在另一边的，都不动。
func TestMirrorSkips(t *testing.T) {
	ctx := context.Background()
	r, fd := mirrorRuntime(t)
	r.handle(ctx, fd.change("g1", "u1", "self", in(time.Hour), "操作编号 1"))
	r.handle(ctx, fd.change("g1", "u1", "link", in(2*time.Hour), "[平台任务 pt_1] 理由"))
	fd.until["g1/u2"] = ""
	if !r.handle(ctx, fd.change("g1", "u2", "mod", in(time.Hour), "")) {
		t.Fatal("不在另一边不算失败")
	}
	if len(fd.patches) != 0 {
		t.Fatalf("都不该同步：%v", fd.patches)
	}
}

// 另一边有别的更长的禁言：新禁言不缩短它，解除时也不动它，并在监控频道说明。
func TestMirrorKeepsOther(t *testing.T) {
	ctx := context.Background()
	r, fd := mirrorRuntime(t)
	long := in(72 * time.Hour)
	fd.until["g2/u1"] = long
	r.handle(ctx, fd.change("g1", "u1", "mod", in(time.Hour), ""))
	r.handle(ctx, fd.change("g1", "u1", "mod", "", ""))
	if fd.until["g2/u1"] != long || len(fd.patches) != 0 {
		t.Fatalf("更长的要保留：%v", fd.patches)
	}
}

// 连着改几次：旧日志对不上现状就跳过，最后一次照样认得出另一边是同一次禁言。
func TestMirrorBurst(t *testing.T) {
	ctx := context.Background()
	for _, last := range []string{in(time.Hour), ""} {
		r, fd := mirrorRuntime(t)
		r.handle(ctx, fd.change("g1", "u1", "mod", in(72*time.Hour), ""))
		a := fd.change("g1", "u1", "mod", in(24*time.Hour), "")
		b := fd.change("g1", "u1", "mod", last, "")
		r.handle(ctx, a)
		r.handle(ctx, b)
		if got := fd.until["g2/u1"]; got != last || len(fd.patches) != 2 {
			t.Fatalf("另一边是 %q，应该是 %q：%v", got, last, fd.patches)
		}
	}
}

// 临时错误留着重试，没权限的提醒一次就算处理完。
func TestMirrorErrors(t *testing.T) {
	ctx := context.Background()
	r, fd := mirrorRuntime(t)
	if err := r.catchUp(ctx, "g1"); err != nil {
		t.Fatal(err)
	}
	until := in(time.Hour)
	c := fd.change("g1", "u1", "mod", until, "")
	fd.status = 500
	if r.handle(ctx, c) {
		t.Fatal("500 要重试")
	}
	if err := r.catchUp(ctx, "g1"); err != nil || fd.until["g2/u1"] != "" {
		t.Fatal(err, fd.until)
	}
	fd.status = 0
	if err := r.catchUp(ctx, "g1"); err != nil || fd.until["g2/u1"] != until {
		t.Fatal("恢复后补读要补上", err, fd.until)
	}
	fd.status = 403
	if !r.handle(ctx, fd.change("g1", "u1", "mod", in(5*time.Hour), "")) {
		t.Fatal("403 不用重试")
	}
}

// 第一次补读不动以前的；之后重启漏掉的能补上，已处理的不重复。
func TestMirrorCatchUp(t *testing.T) {
	ctx := context.Background()
	r, fd := mirrorRuntime(t)
	fd.change("g1", "u1", "mod", in(time.Hour), "")
	if err := r.catchUp(ctx, "g1"); err != nil || len(fd.patches) != 0 {
		t.Fatal("第一次只记进度", err, fd.patches)
	}
	until := in(3 * time.Hour)
	fd.change("g1", "u1", "mod", until, "")
	for n := 0; n < 2; n++ { // 换新的 mirrorer，相当于重启
		r = &mirrorer{rt: r.rt, self: "self", done: map[string]time.Time{}, told: map[string]bool{}, skipped: map[string]time.Time{}}
		for _, g := range []string{"g1", "g2"} {
			if err := r.catchUp(ctx, g); err != nil {
				t.Fatal(err)
			}
		}
	}
	if fd.until["g2/u1"] != until || len(fd.patches) != 1 {
		t.Fatalf("补一次就够：%v", fd.patches)
	}
}

// 网关事件的 JSON 能解出来，解除时只有 old_value。
func TestTimeoutChangeOf(t *testing.T) {
	var ev discordgo.GuildAuditLogEntryCreate
	raw := `{"guild_id":"g1","id":"1500000000000000000","action_type":24,"target_id":"u1","user_id":"mod","reason":"r","changes":[{"key":"nick","new_value":"x"},{"key":"communication_disabled_until","old_value":"2026-12-29T09:00:00.123000+00:00"}]}`
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	c, ok := timeoutChangeOf(ev.GuildID, ev.AuditLogEntry)
	if !ok || c.Old.IsZero() || !c.New.IsZero() || c.UserID != "u1" || c.ActorID != "mod" {
		t.Fatalf("%v %+v", ok, c)
	}
	other := discordgo.AuditLogActionMemberRoleUpdate
	if _, ok := timeoutChangeOf("g1", &discordgo.AuditLogEntry{ActionType: &other}); ok {
		t.Fatal("别的日志不算")
	}
}
