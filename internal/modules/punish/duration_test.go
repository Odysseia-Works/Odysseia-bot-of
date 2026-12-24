package punish

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// 改时长按钮：只有还在生效的禁言、警告有，排在「改理由」后面；五个按钮都有时一行刚好放下。
func TestRecordButtonsDuration(t *testing.T) {
	labels := func(kind string, lift, dur, pair bool) []string {
		var out []string
		for _, b := range recordButtons(7, kind, lift, dur, pair)[0].(discordgo.ActionsRow).Components {
			out = append(out, b.(discordgo.Button).Label)
		}
		return out
	}
	if got := labels("timeout", true, true, false); !slices.Equal(got, []string{"改理由", "改时长", "撤销", "提前解除"}) {
		t.Fatalf("禁言：%v", got)
	}
	if got := labels("timeout", true, true, true); !slices.Equal(got, []string{"改理由", "改时长", "只撤禁言", "一起撤销禁言和警告", "提前解除"}) {
		t.Fatalf("禁言 + 附加警告：%v", got)
	}
	if got := labels("warn", true, true, false); !slices.Equal(got, []string{"改理由", "改时长", "撤销"}) {
		t.Fatalf("警告：%v", got)
	}
	if got := labels("ban", true, true, false); slices.Contains(got, "改时长") {
		t.Fatalf("封禁没有时长：%v", got)
	}
	b := recordButtons(9, "warn", false, true, false)[0].(discordgo.ActionsRow).Components[1].(discordgo.Button)
	if op, pid, ok := parseReasonID(b.CustomID); !ok || op != "d" || pid != 9 {
		t.Fatalf("改时长按钮解析不回来：%s", b.CustomID)
	}
}

func TestDurationEditable(t *testing.T) {
	now := time.Now()
	cases := []struct {
		p    store.Punishment
		want bool
	}{
		{store.Punishment{Kind: "timeout", ExpiresAt: now.Add(time.Hour)}, true},
		{store.Punishment{Kind: "warn", ExpiresAt: now.Add(time.Hour)}, true},
		{store.Punishment{Kind: "timeout", ExpiresAt: now.Add(-time.Hour)}, false}, // 已到期
		{store.Punishment{Kind: "warn", ExpiresAt: now.Add(time.Hour), LiftedAt: now}, false},
		{store.Punishment{Kind: "timeout", ExpiresAt: now.Add(time.Hour), RevokedAt: now}, false},
		{store.Punishment{Kind: "timeout", ExpiresAt: now.Add(time.Hour), Source: store.HistorySourcePrefix + "x"}, false},
		{store.Punishment{Kind: "ban"}, false},
		{store.Punishment{Kind: "kick"}, false},
		{store.Punishment{Kind: kindAffMark}, false},
	}
	for _, c := range cases {
		if got := durationEditable(&c.p, now); got != c.want {
			t.Errorf("%+v：%v，应为 %v", c.p, got, c.want)
		}
	}
}

// 缩短随时可以；加长看自己的上限；发不了这种处罚的只能缩短；禁言不超过 365 天。
func TestCheckNewDuration(t *testing.T) {
	day := 24 * time.Hour
	cases := []struct {
		name     string
		kind     string
		d, orig  time.Duration
		super    bool
		canIssue bool
		lim      time.Duration
		ok       bool
	}{
		{"缩短", "timeout", day, 7 * day, false, false, 0, true},
		{"一样", "timeout", day, day, true, true, 0, false},
		{"零", "warn", 0, day, true, true, 0, false},
		{"上限内加长", "timeout", 3 * day, day, false, true, 7 * day, true},
		{"超出自己的上限", "timeout", 8 * day, day, false, true, 7 * day, false},
		{"中层警告上限", "warn", 10 * day, 3 * day, false, true, 7 * day, false},
		{"发不了只能缩短", "warn", 4 * day, 3 * day, false, false, 0, false},
		{"禁言可以超过 28 天", "timeout", 29 * day, day, true, true, 0, true},
		{"禁言不超过 365 天", "timeout", 366 * day, day, true, true, 0, false},
		{"能力表不限的禁言也到 365 天", "timeout", 365 * day, day, false, true, 0, true},
		{"能力表不限的禁言超过 365 天不行", "timeout", 366 * day, day, false, true, 0, false},
		{"能力表上限照旧", "timeout", 60 * day, day, false, true, 30 * day, false},
		{"长禁言缩到 28 天内", "timeout", 10 * day, 90 * day, false, false, 0, true},
		{"超管警告不限", "warn", 365 * day, day, true, true, 0, true},
	}
	for _, c := range cases {
		ceil := durationCap(c.kind, c.super, c.canIssue, c.lim, c.orig)
		if got := checkNewDuration(c.kind, c.d, c.orig, ceil, c.canIssue || c.super); (got == "") != c.ok {
			t.Errorf("%s：%q", c.name, got)
		}
	}
}

// DC 禁言改成新的结束时间：可以缩短；别的禁言记录、DC 上本来更长的禁言不会被缩掉；过了就解除。
func TestTimeoutTarget(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	oldExp := now.Add(6 * 24 * time.Hour)
	newExp := now.Add(time.Hour)
	if got, kept := timeoutTarget(newExp, oldExp, oldExp, nil, now); !got.Equal(newExp) || kept {
		t.Fatalf("应该缩短到新时间：%v %v", got, kept)
	}
	other := now.Add(2 * 24 * time.Hour)
	if got, kept := timeoutTarget(newExp, oldExp, oldExp, []time.Time{other}, now); !got.Equal(other) || !kept {
		t.Fatalf("别的禁言更长，应保留：%v %v", got, kept)
	}
	longer := oldExp.Add(24 * time.Hour)
	if got, kept := timeoutTarget(newExp, oldExp, longer, nil, now); !got.Equal(longer) || !kept {
		t.Fatalf("DC 上本来更长，应保留：%v %v", got, kept)
	}
	if got, _ := timeoutTarget(now.Add(-time.Minute), oldExp, oldExp, nil, now); !got.IsZero() {
		t.Fatalf("新时间已经过了，应解除：%v", got)
	}
	ext := now.Add(10 * 24 * time.Hour)
	if got, _ := timeoutTarget(ext, oldExp, oldExp, nil, now); !got.Equal(ext) {
		t.Fatalf("加长：%v", got)
	}
}

func TestDurationFieldName(t *testing.T) {
	// 表单里预填的原时长要能原样读回来
	for _, d := range []time.Duration{time.Hour, 7 * 24 * time.Hour, 27*24*time.Hour + 23*time.Hour + 59*time.Minute} {
		if back, err := parseFormDuration(shortDur(d)); err != nil || back != d {
			t.Fatalf("%v 预填后读不回来：%v %v", d, back, err)
		}
	}
	timeoutCard := PublicEmbed(Announcement{Kind: "timeout", Duration: time.Hour, WarnDuration: 24 * time.Hour}).Fields
	warnCard := PublicEmbed(Announcement{Kind: "warn", Duration: 24 * time.Hour}).Fields
	if durationFieldName(timeoutCard, "timeout") != "时长" || durationFieldName(timeoutCard, "warn") != "警告时长" || durationFieldName(warnCard, "warn") != "时长" {
		t.Fatal("要换的栏不对")
	}
}

// memberDiscord 在 fakeDiscord 的基础上：成员查得到，带着 until 的 DC 禁言；消息能读回一张禁言卡片。
type memberDiscord struct {
	fakeDiscord
	until   time.Time
	mu2     sync.Mutex
	patches []string
	edits   []string
}

func (f *memberDiscord) RoundTrip(r *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion)
	body := ""
	switch {
	case r.Method == "GET" && strings.Contains(path, "/members/"):
		body = `{"user":{"id":"u1"},"roles":[],"communication_disabled_until":"` + f.until.UTC().Format(time.RFC3339) + `"}`
	case r.Method == "PATCH" && strings.Contains(path, "/members/"):
		b, _ := io.ReadAll(r.Body)
		f.mu2.Lock()
		f.patches = append(f.patches, path+" "+string(b))
		f.mu2.Unlock()
		body = `{"user":{"id":"u1"}}`
	case r.Method == "GET" && strings.Contains(path, "/messages/"):
		body = `{"id":"lm","channel_id":"log1","embeds":[{"title":"禁言","fields":[{"name":"时长","value":"7天"},{"name":"警告时长","value":"无"}]}]}`
	case r.Method == "PATCH" && strings.Contains(path, "/messages/"):
		b, _ := io.ReadAll(r.Body)
		f.mu2.Lock()
		f.edits = append(f.edits, string(b))
		f.mu2.Unlock()
		body = `{"id":"lm","channel_id":"log1"}`
	default:
		return f.fakeDiscord.RoundTrip(r)
	}
	return &http.Response{StatusCode: 200, Status: "OK", Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// 端到端：超管把 7 天的禁言改成 1 天：记录、DC 禁言（两个服务器）、留痕卡片、私信、日志频道都跟着变。
func TestEditDurationTimeout(t *testing.T) {
	ctx := context.Background()
	rt, _ := revokeRuntime(t)
	rt.Cfg.SuperUsers = []string{"boss"}
	now := time.Now().Truncate(time.Second)
	created := now.Add(-2 * time.Hour)
	md := &memberDiscord{until: created.Add(7 * 24 * time.Hour)}
	rt.S.Client = &http.Client{Transport: md}
	p := insPunishment(t, rt, store.Punishment{ActionID: "a1", GuildID: "g1", UserID: "u1", Kind: "timeout", ActorID: "mod1", Reason: "刷屏",
		CreatedAt: created, ExpiresAt: created.Add(7 * 24 * time.Hour)})
	_ = rt.Store.AddPunishmentMessage(ctx, store.PunishmentMessage{PunishmentID: p.ID, Kind: "log", ChannelID: "log1", MessageID: "lm"})
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{GuildID: "g1"}}

	res, err := editDuration(ctx, rt, i, policySubject("boss"), p.ID, "1d", "多打了 6 天", now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "从 7 天 改成 1 天") {
		t.Fatalf("回执：%s", res)
	}
	q, _ := rt.Store.GetPunishment(ctx, p.ID)
	if !q.ExpiresAt.Equal(created.Add(24 * time.Hour)) {
		t.Fatalf("到期时间应从处罚时间算 1 天：%v", q.ExpiresAt)
	}
	if edits, _ := rt.Store.DurationEdits(ctx, p.ID); len(edits) != 1 || edits[0].By != "boss" || edits[0].Why != "多打了 6 天" {
		t.Fatalf("修改历史：%+v", edits)
	}
	if len(md.patches) != 2 {
		t.Fatalf("两个服务器都要重新设禁言：%v", md.patches)
	}
	want := created.Add(24 * time.Hour).UTC().Format("2006-01-02T15:04")
	for _, pt := range md.patches {
		if !strings.Contains(pt, want) {
			t.Fatalf("禁言结束时间不对（要 %s）：%s", want, pt)
		}
	}
	if len(md.edits) != 1 || !strings.Contains(md.edits[0], `"name":"时长","value":"1`) || !strings.Contains(md.edits[0], `"name":"警告时长","value":"无"`) {
		t.Fatalf("留痕卡片应只换「时长」：%v", md.edits)
	}
	if md.count("POST /users/@me/channels") != 1 {
		t.Fatal("要私信本人")
	}
	if md.count("POST /channels/") == 0 {
		t.Fatal("要发日志频道或私信消息")
	}

	// 再改一次但时间从处罚时间算已经过了：马上到期，解除禁言（timeout 设成 null），记录照旧有效
	md.patches = nil
	md.until = created.Add(24 * time.Hour)
	if _, err := editDuration(ctx, rt, i, policySubject("boss"), p.ID, "1h", "", now); err != nil {
		t.Fatal(err)
	}
	if len(md.patches) != 2 || !strings.Contains(md.patches[0], `"communication_disabled_until":null`) {
		t.Fatalf("应解除禁言：%v", md.patches)
	}
	q, _ = rt.Store.GetPunishment(ctx, p.ID)
	if !q.RevokedAt.IsZero() || q.ExpiresAt.After(now) {
		t.Fatalf("应是到期，不是撤销：%+v", q)
	}
	// 已经到期了：不能再改
	if _, err := editDuration(ctx, rt, i, policySubject("boss"), p.ID, "3d", "", now); err == nil {
		t.Fatal("已到期的不该能改")
	}
}

// 警告改短到已经过了：摘身份组（两个服务器）、标成已解除；时长看不懂、封禁都拒绝。
func TestEditDurationWarn(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	rt.Cfg.SuperUsers = []string{"boss"}
	now := time.Now().Truncate(time.Second)
	created := now.Add(-3 * 24 * time.Hour)
	w := insPunishment(t, rt, store.Punishment{ActionID: "a1", GuildID: "g1", UserID: "u1", Kind: "warn", ActorID: "mod1",
		CreatedAt: created, ExpiresAt: created.Add(30 * 24 * time.Hour)})
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{GuildID: "g1"}}
	if _, err := editDuration(ctx, rt, i, policySubject("boss"), w.ID, "七天", "", now); err == nil {
		t.Fatal("时长看不懂应报错")
	}
	if _, err := editDuration(ctx, rt, i, policySubject("boss"), w.ID, "1d", "", now); err != nil {
		t.Fatal(err)
	}
	if fd.count("DELETE /guilds/g1/members/u1/roles/w1") != 1 || fd.count("DELETE /guilds/g2/members/u1/roles/w2") != 1 {
		t.Fatalf("两个服务器都要摘警告身份组：%v", fd.reqs)
	}
	if q, _ := rt.Store.GetPunishment(ctx, w.ID); q.LiftedAt.IsZero() || !q.RevokedAt.IsZero() {
		t.Fatalf("应标成已解除（到期），不是撤销：%+v", q)
	}
	ban := insPunishment(t, rt, store.Punishment{GuildID: "g1", UserID: "u1", Kind: "ban", ActorID: "mod1"})
	if _, err := editDuration(ctx, rt, i, policySubject("boss"), ban.ID, "1d", "", now); err == nil {
		t.Fatal("封禁没有时长，不该能改")
	}
}
