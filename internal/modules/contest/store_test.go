package contest

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := NewStore(st.DB())
	if err := s.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStoreSubmissions(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.SaveChannel(ctx, &Channel{ChannelID: "c1", GuildID: "g", ApplicantID: "u", Submissions: []int64{}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveChannel(ctx, &Channel{ChannelID: "c2", GuildID: "g", Submissions: []int64{}}); err != nil {
		t.Fatal(err)
	}
	add := func(ch string) *Submission {
		sub := &Submission{ContestChannelID: ch, SubmitterID: "x", IsValid: true, SubmittedAt: nowISO()}
		if err := s.AddSubmission(ctx, sub); err != nil {
			t.Fatal(err)
		}
		return sub
	}
	a, b, c := add("c1"), add("c1"), add("c2")
	if a.GlobalID != 1 || b.GlobalID != 2 || c.GlobalID != 3 || a.ContestSubmissionID != 1 || b.ContestSubmissionID != 2 || c.ContestSubmissionID != 1 {
		t.Errorf("编号：%d/%d %d/%d %d/%d", a.GlobalID, a.ContestSubmissionID, b.GlobalID, b.ContestSubmissionID, c.GlobalID, c.ContestSubmissionID)
	}
	ch, _ := s.Channel(ctx, "c1")
	if ch.TotalSubmissions != 2 || len(ch.Submissions) != 2 {
		t.Errorf("频道投稿列表：%+v", ch)
	}
	// 删掉最大的全局编号，新的不复用
	if err := s.DeleteSubmission(ctx, c.GlobalID); err != nil {
		t.Fatal(err)
	}
	d := add("c2")
	if d.GlobalID != 4 || d.ContestSubmissionID != 1 {
		t.Errorf("删除后新投稿：全局 %d 比赛内 %d", d.GlobalID, d.ContestSubmissionID)
	}
	if err := s.DeleteSubmission(ctx, a.GlobalID); err != nil {
		t.Fatal(err)
	}
	ch, _ = s.Channel(ctx, "c1")
	if len(ch.Submissions) != 1 || ch.Submissions[0] != b.GlobalID {
		t.Errorf("删除后频道列表：%v", ch.Submissions)
	}
	got, _ := s.UpdateSubmission(ctx, b.GlobalID, func(x *Submission) { x.AwardInfo = &Award{AwardName: "一等奖"} })
	if got == nil || !got.HasAward() {
		t.Error("设奖没存上")
	}
	if x, _ := s.Submission(ctx, b.GlobalID); x == nil || !x.HasAward() {
		t.Error("设奖读回来没有")
	}
	if x, err := s.UpdateSubmission(ctx, 999, func(*Submission) {}); x != nil || err != nil {
		t.Error("不存在的投稿应返回 nil, nil")
	}
}

func TestStoreApplicationsAndSettings(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	a := &Application{GuildID: "g", ApplicantID: "u", Status: statusPending}
	if err := s.NewApplication(ctx, a); err != nil || a.ID != 1 {
		t.Fatalf("申请编号 %d %v", a.ID, err)
	}
	a.ThreadID = "th"
	if err := s.SaveApplication(ctx, a); err != nil {
		t.Fatal(err)
	}
	if x, _ := s.ApplicationByThread(ctx, "th"); x == nil || x.ID != 1 {
		t.Error("按帖子找申请")
	}
	b := &Application{GuildID: "g"}
	_ = s.NewApplication(ctx, b)
	if b.ID != 2 {
		t.Errorf("第二个申请 %d", b.ID)
	}
	if err := s.deleteApplication(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if x, _ := s.Application(ctx, b.ID); x != nil {
		t.Error("删掉的申请还在")
	}
	st, err := s.UpdateSettings(ctx, "g", func(st *Settings) error { st.ReviewerRoles = append(st.ReviewerRoles, "r"); return nil })
	if err != nil || st.ItemsPerPage != 6 {
		t.Fatalf("新建设置：%+v %v", st, err)
	}
	if x, _ := s.Settings(ctx, "g"); x == nil || len(x.ReviewerRoles) != 1 {
		t.Error("设置读回")
	}
	if ok, _ := s.AddExclusion(ctx, "g", "c"); !ok {
		t.Error("加排除")
	}
	if ok, _ := s.AddExclusion(ctx, "g", "c"); ok {
		t.Error("重复加排除")
	}
	if l, _ := s.Exclusions(ctx, "g"); len(l) != 1 {
		t.Error("排除名单")
	}
	if ok, _ := s.RemoveExclusion(ctx, "g", "c"); !ok {
		t.Error("移除排除")
	}
}

func writeJSON(t *testing.T, dir, name string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestImportTPB(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	writeJSON(t, dir, "contestSettings.json", map[string]any{"g": map[string]any{"guildId": "g", "reviewForumId": "f", "contestCategoryId": "c",
		"reviewerRoles": []string{"r"}}})
	writeJSON(t, dir, "contestApplications.json", map[string]any{"1": map[string]any{"id": 1, "guildId": "g", "applicantId": "u",
		"threadId": "th", "status": "approved", "formData": map[string]any{"title": "比赛"}}})
	writeJSON(t, dir, "contestChannels.json", map[string]any{"ch": map[string]any{"channelId": "ch", "guildId": "g", "applicantId": "u",
		"applicationId": 1, "contestTitle": "比赛", "submissions": []int{1, 2}}})
	writeJSON(t, dir, "contestSubmissions.json", map[string]any{
		"1": map[string]any{"globalId": 1, "contestSubmissionId": 1, "contestChannelId": "ch", "submitterId": "x", "isValid": true,
			"awardInfo": map[string]any{"awardName": "一等奖"}},
		"2": map[string]any{"globalId": 2, "contestSubmissionId": 2, "contestChannelId": "ch", "submitterId": "y", "isValid": true}})
	writeJSON(t, dir, "contestSyncExclusions.json", map[string]any{"g": []any{"111", 222}})

	s := newStore(t)
	rep, err := ImportTPB(ctx, dir, s)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Settings.Inserted != 1 || rep.Applications.Inserted != 1 || rep.Channels.Inserted != 1 || rep.Submissions.Inserted != 2 ||
		rep.Exclusions.Inserted != 2 || rep.ValidSubmissions != 2 || rep.Awarded != 1 {
		t.Errorf("第一次导入：%s", rep)
	}
	st, _ := s.Settings(ctx, "g")
	if st == nil || st.Tracks["default"] == nil || st.Tracks["default"].ReviewForumID != "f" {
		t.Errorf("老设置迁成默认轨道：%+v", st)
	}
	// 本 bot 改一条、删一条，再导入：都不被覆盖，也不导回来
	if _, err := s.UpdateSubmission(ctx, 2, func(x *Submission) { x.SubmissionDescription = "改过" }); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSubmission(ctx, 1); err != nil {
		t.Fatal(err)
	}
	rep, err = ImportTPB(ctx, dir, s)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Submissions.Inserted != 0 || rep.Submissions.Tombstoned != 1 || rep.Submissions.BotOwned != 1 ||
		rep.Applications.Unchanged != 1 || rep.Exclusions.Unchanged != 2 {
		t.Errorf("第二次导入：%s", rep)
	}
	if x, _ := s.Submission(ctx, 1); x != nil {
		t.Error("删掉的投稿被导回来了")
	}
	if x, _ := s.Submission(ctx, 2); x == nil || x.SubmissionDescription != "改过" {
		t.Error("本 bot 改过的被覆盖了")
	}
	// 新投稿的全局编号接在 TPB 后面
	sub := &Submission{ContestChannelID: "ch", IsValid: true}
	if err := s.AddSubmission(ctx, sub); err != nil || sub.GlobalID != 3 || sub.ContestSubmissionID != 3 {
		t.Errorf("新投稿编号 %d/%d %v", sub.GlobalID, sub.ContestSubmissionID, err)
	}
}

// 书单接口：请求头、路径、内容与 TPB 的 forumApiService 相同。
func TestForumClient(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var calls []string
	items := map[string]bool{"t-old": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "k" {
			w.WriteHeader(401)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/items") && r.Method == http.MethodGet:
			var res []map[string]any
			for id := range items {
				res = append(res, map[string]any{"thread_id": id})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": res})
		case strings.HasPrefix(r.URL.Path, "/v1/tournament/list/page"):
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{
				{"tournament_channel_id": 555, "title": "", "item_count": 3}, {"tournament_channel_id": "999", "title": "别的服"}}})
		case strings.HasSuffix(r.URL.Path, "/items/add") && strings.Contains(string(body), "t-bad"):
			w.WriteHeader(500)
			_, _ = w.Write([]byte("boom k"))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	s := newStore(t)
	m := &Module{forumKey: "k"}
	m.st = s
	m.stOnce.Do(func() {})
	rt := &core.Runtime{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	f := &forumClient{base: srv.URL, key: "k", timeout: 5 * time.Second, hc: srv.Client(), ctx: ctx}

	sub := &Submission{ContestChannelID: "555", ParsedInfo: ParsedInfo{ChannelID: "t1"}, SubmittedAt: "2025-06-05T02:52:45.403Z", SubmissionDescription: "说明"}
	if err := f.addSubmission(sub); err != nil {
		t.Fatal(err)
	}
	if err := f.removeSubmission(sub); err != nil {
		t.Fatal(err)
	}
	if err := f.updateTitle("555", "新标题"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /v1/tournament/555/items/add {"items":[{"thread_id":"t1","tournament_participated_at":"2025-06-05T02:52:45.403","comment":"说明"}]}`,
		`DELETE /v1/tournament/555/items/delete {"thread_ids":["t1"]}`,
		`PATCH /v1/tournament/555 {"title":"新标题"}`,
	}
	for k, w := range want {
		if calls[k] != w {
			t.Errorf("第 %d 个请求：\n得到 %s\n应为 %s", k, calls[k], w)
		}
	}

	// 补同步：建书单、改标题简介、只补索引页没有的有效投稿；排除名单里的跳过
	ctxb := context.Background()
	_ = s.SaveChannel(ctxb, &Channel{ChannelID: "555", GuildID: "g", ApplicantID: "u", ContestTitle: "赛", ContestTheme: "主题"})
	_ = s.SaveChannel(ctxb, &Channel{ChannelID: "556", GuildID: "g", ContestTitle: "被排除"})
	_, _ = s.AddExclusion(ctxb, "g", "556")
	for _, th := range []string{"t-old", "t-new", "t-bad"} {
		_ = s.AddSubmission(ctxb, &Submission{ContestChannelID: "555", IsValid: true, ParsedInfo: ParsedInfo{ChannelID: th}})
	}
	_ = s.AddSubmission(ctxb, &Submission{ContestChannelID: "555", IsValid: false, ParsedInfo: ParsedInfo{ChannelID: "t-invalid"}})
	calls = nil
	stats, err := f.retroSync(ctxb, m, rt, "g", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 || stats.Synced != 1 || stats.Added != 1 || stats.Skipped != 1 || stats.Excluded != 1 {
		t.Errorf("补同步统计：%+v", stats)
	}
	if !strings.Contains(calls[0], `POST /v1/tournament/create {"description":"主题","owner_id":"u","title":"赛","tournament_channel_id":"555"}`) {
		t.Errorf("建书单请求：%s", calls[0])
	}
	bls, err := f.listGuildBooklists(ctxb, m, rt, "g")
	if err != nil {
		t.Fatal(err)
	}
	if len(bls) != 1 || bls[0].ChannelID != "555" || bls[0].Title != "赛" || bls[0].ItemCount != 3 {
		t.Errorf("本服书单（别的服的不算）：%+v", bls)
	}
	// 出错信息里不带密钥
	err = f.addItems(ctxb, "555", []forumItem{{ThreadID: "t-bad"}})
	if err == nil || strings.Contains(err.Error(), "boom k") {
		t.Errorf("错误信息：%v", err)
	}
}
