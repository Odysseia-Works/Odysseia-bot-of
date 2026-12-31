package election

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// ---- 默认值和计票 ----

func TestDefaultWeights(t *testing.T) {
	s := DefaultSettings()
	if s.WeightPublic != 0.7 || s.WeightAdmin != 0.3 {
		t.Fatalf("默认权重应为 0.7:0.3（大众 70%% + 管理 30%%），得到 %v:%v", s.WeightPublic, s.WeightAdmin)
	}
	if !s.EnablePublic || !s.EnableAdmin || s.RequireConfirm || s.TieBreak != TiePublic || s.PollEnabled || s.PollIntervalMinutes != 60 {
		t.Fatalf("默认值和旧 bot 不一样：%+v", s)
	}
	r := &Round{EnablePublic: true, EnableAdmin: true, WeightPublic: s.WeightPublic, WeightAdmin: s.WeightAdmin}
	if p, a := jointSplit(r); p != 70 || a != 30 {
		t.Fatalf("联合投票面板上应写 70%% / 30%%，得到 %d / %d", p, a)
	}
}

func TestDecodeSettingsKeepsDefaults(t *testing.T) {
	s := DecodeSettings(`{"entryChannelId":"1","weightPublic":0.6}`)
	if s.EntryChannelID != "1" || s.WeightPublic != 0.6 || s.WeightAdmin != 0.3 || !s.EnableAdmin || s.TieBreak != TiePublic {
		t.Fatalf("缺的项要用默认值补：%+v", s)
	}
	if got := DecodeSettings("坏的"); got.WeightPublic != 0.7 {
		t.Fatal("读不出来要用默认值")
	}
	// 来回一次不变
	if EncodeSettings(DecodeSettings(EncodeSettings(s))) != EncodeSettings(s) {
		t.Fatal("编码不稳定，改配置的过期检查会误报")
	}
}

func TestParseWeights(t *testing.T) {
	for _, c := range []struct {
		p, a string
		ok   bool
	}{{"0.7", "0.3", true}, {"1", "0", true}, {"0", "0", false}, {"-1", "2", false}, {"x", "1", false}, {"NaN", "1", false}} {
		_, _, err := ParseWeights(c.p, c.a)
		if (err == nil) != c.ok {
			t.Errorf("%s/%s：err=%v", c.p, c.a, err)
		}
	}
}

func tally(m map[string]int) Tally {
	t := Tally{Counts: m}
	for _, n := range m {
		t.TotalVotes += n
	}
	return t
}

func TestComputeResultsWeighted(t *testing.T) {
	r := &Round{EnablePublic: true, EnableAdmin: true, WeightPublic: 0.7, WeightAdmin: 0.3, VacancyCount: 1, TieBreak: TiePublic}
	// a：大众 60%、管理 20% → 0.7*0.6+0.3*0.2 = 0.48；b：大众 40%、管理 80% → 0.28+0.24 = 0.52
	res := ComputeResults(r, []string{"a", "b"}, tally(map[string]int{"a": 6, "b": 4}), tally(map[string]int{"a": 1, "b": 4}))
	if res[0].UserID != "b" || !res[0].Elected || res[1].Elected {
		t.Fatalf("加权后 b 应当选：%+v", res)
	}
	if !near(res[0].FinalScore, 0.52) || !near(res[1].FinalScore, 0.48) {
		t.Fatalf("得分不对：%v %v", res[0].FinalScore, res[1].FinalScore)
	}
	// 只启用大众：大众占 100%
	r.EnableAdmin = false
	res = ComputeResults(r, []string{"a", "b"}, tally(map[string]int{"a": 6, "b": 4}), tally(map[string]int{"a": 1, "b": 4}))
	if res[0].UserID != "a" || !near(res[0].FinalScore, 0.6) {
		t.Fatalf("只启用大众时 a 应当选、得分 0.6：%+v", res)
	}
	// 权重全 0 时按启用项均分，不除零
	r.EnableAdmin, r.WeightPublic, r.WeightAdmin = true, 0, 0
	res = ComputeResults(r, []string{"a", "b"}, tally(map[string]int{"a": 6, "b": 4}), tally(map[string]int{"a": 1, "b": 4}))
	if !near(res[0].FinalScore, 0.6) || res[0].UserID != "b" {
		t.Fatalf("均分时 b=(0.4+0.8)/2=0.6：%+v", res)
	}
}

func TestComputeResultsTieBreakAndTie(t *testing.T) {
	// 综合分相同，按并列规则（大众优先）分出：a 大众高
	r := &Round{EnablePublic: true, EnableAdmin: true, WeightPublic: 0.5, WeightAdmin: 0.5, VacancyCount: 1, TieBreak: TiePublic}
	res := ComputeResults(r, []string{"b", "a"}, tally(map[string]int{"a": 6, "b": 4}), tally(map[string]int{"a": 4, "b": 6}))
	if res[0].UserID != "a" || !res[0].Elected || res[0].Tied {
		t.Fatalf("大众优先时 a 当选：%+v", res)
	}
	r.TieBreak = TieAdmin
	res = ComputeResults(r, []string{"a", "b"}, tally(map[string]int{"a": 6, "b": 4}), tally(map[string]int{"a": 4, "b": 6}))
	if res[0].UserID != "b" {
		t.Fatalf("管理优先时 b 当选：%+v", res)
	}
	// 完全平票、跨在录取线上：整组标平票，都不自动当选
	r.VacancyCount = 2
	res = ComputeResults(r, []string{"a", "b", "c"}, tally(map[string]int{"a": 4, "b": 2, "c": 2}), tally(map[string]int{"a": 4, "b": 2, "c": 2}))
	tied, seats := TieInfo(r.VacancyCount, res)
	if len(tied) != 2 || seats != 1 || !res[0].Elected || res[1].Elected || res[2].Elected {
		t.Fatalf("b、c 平票争 1 个名额：tied=%d seats=%d %+v", len(tied), seats, res)
	}
	// 平票组不跨录取线（都在线下）不算平票
	r.VacancyCount = 1
	res = ComputeResults(r, []string{"a", "b", "c"}, tally(map[string]int{"a": 4, "b": 2, "c": 2}), tally(map[string]int{"a": 4, "b": 2, "c": 2}))
	if tied, _ := TieInfo(1, res); len(tied) != 0 || !res[0].Elected {
		t.Fatalf("线下的平票不用裁定：%+v", res)
	}
	// 一票都没有：所有人平票
	r.VacancyCount = 1
	res = ComputeResults(r, []string{"a", "b"}, Tally{Counts: map[string]int{}}, Tally{Counts: map[string]int{}})
	if tied, _ := TieInfo(1, res); len(tied) != 2 || !noVotesAtAll(res) {
		t.Fatalf("无人投票时两人都待裁定：%+v", res)
	}
}

func TestApplyTieRuling(t *testing.T) {
	r := &Round{EnablePublic: true, VacancyCount: 2, WeightPublic: 1}
	res := ComputeResults(r, []string{"a", "b", "c"}, tally(map[string]int{"a": 4, "b": 2, "c": 2}), Tally{Counts: map[string]int{}})
	if _, why := ApplyTieRuling(2, res, []string{"a"}); !strings.Contains(why, "不在平票名单") {
		t.Fatalf("不能点名平票组外的人：%q", why)
	}
	if _, why := ApplyTieRuling(2, res, []string{"b", "c"}); !strings.Contains(why, "最多指定 1 人") {
		t.Fatalf("不能超过剩余名额：%q", why)
	}
	final, why := ApplyTieRuling(2, res, []string{"c", "c"})
	if why != "" {
		t.Fatal(why)
	}
	if w := Winners(final); len(w) != 2 || w[0] != "a" || !contains(w, "c") {
		t.Fatalf("裁定后 a、c 当选：%v", w)
	}
	if tied, _ := TieInfo(2, final); len(tied) != 0 {
		t.Fatal("裁定后不该再有平票")
	}
	// 少选＝名额空缺
	final, _ = ApplyTieRuling(2, res, nil)
	if w := Winners(final); len(w) != 1 {
		t.Fatalf("一个都不点名时只剩 a：%v", w)
	}
	plain := ComputeResults(r, []string{"a", "b"}, tally(map[string]int{"a": 4, "b": 2}), Tally{Counts: map[string]int{}})
	if _, why := ApplyTieRuling(2, plain, []string{"a"}); why == "" {
		t.Fatal("没有平票时要提示直接公示")
	}
}

// ---- 候选池 ----

func TestParsePoolText(t *testing.T) {
	text := "常态申请通过名单\n1. 某人 <@111111111111111111> 通过 <t:1700000000:f>\n2. <@!222222222222222222>\n重复 <@111111111111111111>\n说明行"
	got := parsePoolText(text)
	if len(got) != 2 || got[0].UserID != "111111111111111111" || got[0].PassedAt != 1700000000 || got[1].UserID != "222222222222222222" || got[1].PassedAt != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestFindPoolMessage(t *testing.T) {
	user := &discordgo.Message{Author: &discordgo.User{ID: "1"}, Content: "通过名单 <@111111111111111111>"}
	otherBot := &discordgo.Message{Author: &discordgo.User{ID: "2", Bot: true}, Embeds: []*discordgo.MessageEmbed{{Title: "随便", Description: "<@111111111111111111>"}}}
	pool := &discordgo.Message{Author: &discordgo.User{ID: "3", Bot: true}, Embeds: []*discordgo.MessageEmbed{{Title: "常态申请通过名单", Description: "<@333333333333333333> <t:1:f>"}}}
	msgs := []*discordgo.Message{user, otherBot, pool}
	if m := findPoolMessage(msgs, ""); m != pool {
		t.Fatal("没配旧 bot 时只认 bot 发的、带标题特征词的")
	}
	if m := findPoolMessage(msgs, "2"); m != otherBot {
		t.Fatal("配了旧 bot 就只认它（不看标题）")
	}
	if m := findPoolMessage(msgs, "9"); m != nil {
		t.Fatal("旧 bot 没发就是没有")
	}
	big := &discordgo.Message{Author: &discordgo.User{ID: "3", Bot: true}, Embeds: []*discordgo.MessageEmbed{{Description: strings.Repeat("字", 4000) + "<@333333333333333333>"}}}
	if _, trunc := parsePoolMessage(big); !trunc {
		t.Fatal("接近 4096 要提示可能截断")
	}
}

func TestFetchApproved(t *testing.T) {
	var gotAuth, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotQuery = r.Header.Get("Authorization"), r.URL.RawQuery
		if r.URL.Path != "/v1/continuous/approved" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"ok":true,"count":3,"items":[{"user_id":"111","display_name":"甲","approved_at":"2026-01-02T03:04:05Z"},{"user_id":"222","username":"yi"},{"user_id":"111"},{"user_id":""}]}`)
	}))
	defer srv.Close()
	cfg := apiConfig{BaseURL: srv.URL + "/", Token: "tok", GuildID: "g", ConfigID: "c1", FieldName: "管理组"}
	got, err := fetchApproved(context.Background(), srv.Client(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer tok" || !strings.Contains(gotQuery, "guild_id=g") || !strings.Contains(gotQuery, "config_id=c1") || !strings.Contains(gotQuery, "limit=100") || !strings.Contains(gotQuery, "field_name=") {
		t.Fatalf("请求参数不对：%s %s", gotAuth, gotQuery)
	}
	if len(got) != 2 || got[0].DisplayName != "甲" || got[0].PassedAt != time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Unix() || got[1].DisplayName != "yi" {
		t.Fatalf("%+v", got)
	}
	cfg.Token = "bad"
	if _, err := fetchApproved(context.Background(), srv.Client(), cfg); err == nil || !strings.Contains(err.Error(), "鉴权失败") {
		t.Fatalf("Token 错要说鉴权失败：%v", err)
	}
	if _, err := parseApproved([]byte(`{"ok":false,"error":"x"}`)); err == nil {
		t.Fatal("ok=false 要报错")
	}
}

func TestResolveAPI(t *testing.T) {
	t.Setenv(envAPIToken, "")
	if _, why := resolveAPI(DefaultSettings(), "g", nil); !strings.Contains(why, "Token") {
		t.Fatalf("没 Token：%q", why)
	}
	t.Setenv(envAPIToken, "tok")
	t.Setenv(envAPIBase, "")
	if _, why := resolveAPI(DefaultSettings(), "g", nil); !strings.Contains(why, "地址") {
		t.Fatalf("没地址：%q", why)
	}
	t.Setenv(envAPIBase, "https://env.example")
	t.Setenv(envAPIGuild, "")
	s := DefaultSettings()
	s.PoolConfigID = "def"
	cfg, why := resolveAPI(s, "g", nil)
	if why != "" || cfg.BaseURL != "https://env.example" || cfg.GuildID != "g" || cfg.ConfigID != "def" {
		t.Fatalf("%+v %q", cfg, why)
	}
	t.Setenv(envAPIHosts, "panel.example")
	s.APIBaseURL, s.APIGuildID = "https://panel.example", "pg"
	over := "tmp"
	cfg, _ = resolveAPI(s, "g", &over)
	if cfg.BaseURL != "https://panel.example" || cfg.GuildID != "pg" || cfg.ConfigID != "tmp" {
		t.Fatalf("面板优先、临时 config_id 覆盖：%+v", cfg)
	}
}

func TestPanelAPIBaseSSRF(t *testing.T) {
	t.Setenv(envAPIToken, "tok")
	t.Setenv(envAPIBase, "http://pool.internal:8080/pool")
	t.Setenv(envAPIHosts, "api.example.com")
	for _, ok := range []string{"", "http://pool.internal:8080/pool", "http://pool.internal:8080/pool/", "https://api.example.com", "https://API.example.com.:443/x", "https://pool.internal/x"} {
		if err := checkPanelAPIBase(ok); err != nil {
			t.Errorf("%q 应放行：%v", ok, err)
		}
	}
	for _, bad := range []string{
		"http://api.example.com", "https://127.0.0.1", "https://metadata.google.internal/latest", "https://api.example.com.evil.com",
		"https://evil.com#api.example.com", "https://api.example.com@evil.com", "https://u:p@api.example.com", "https://api.example.com:8443",
		"http://pool.internal:9090", "file:///etc/passwd", "gopher://api.example.com", "//api.example.com",
	} {
		if err := checkPanelAPIBase(bad); err == nil {
			t.Errorf("%q 应拒绝", bad)
		}
	}
	s := DefaultSettings()
	s.APIBaseURL = "https://127.0.0.1"
	if _, why := resolveAPI(s, "g", nil); why == "" {
		t.Fatal("面板填内网地址要拒绝")
	}
}

func TestSharedHTTPNoRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/", http.StatusFound)
	}))
	defer srv.Close()
	c := *sharedHTTP
	c.Transport = srv.Client().Transport
	_, err := fetchApproved(context.Background(), &c, apiConfig{BaseURL: srv.URL, Token: "tok", GuildID: "g"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("302 不跟随、当失败：%v", err)
	}
}

// ---- 数据库 ----

func openStore(t *testing.T) *electionStore {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &electionStore{db: st.DB()}
	if err := s.init(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStorePoolSync(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	r, err := s.syncPool(ctx, "g", []PoolEntry{{UserID: "a", PassedAt: 2}, {UserID: "b", PassedAt: 1}, {UserID: "a"}})
	if err != nil || r != (SyncResult{Total: 2, Added: 2}) {
		t.Fatalf("%+v %v", r, err)
	}
	r, _ = s.syncPool(ctx, "g", []PoolEntry{{UserID: "b"}, {UserID: "c"}})
	if r != (SyncResult{Total: 2, Added: 1, Removed: 1, Kept: 1}) {
		t.Fatalf("对账：%+v", r)
	}
	if in, _ := s.inPool(ctx, "g", "a"); in {
		t.Fatal("a 已离池")
	}
	if in, _ := s.inPool(ctx, "g", "c"); !in {
		t.Fatal("c 在池")
	}
	if in, _ := s.inPool(ctx, "other", "c"); in {
		t.Fatal("别的服务器不算")
	}
	_ = s.addToPool(ctx, "g", []PoolEntry{{UserID: "a"}})
	if list, _ := s.listPool(ctx, "g"); len(list) != 3 {
		t.Fatalf("追加后 3 人：%+v", list)
	}
	if n, _ := s.clearPool(ctx, "g"); n != 3 {
		t.Fatalf("清空 %d", n)
	}
}

func newRound(t *testing.T, s *electionStore, now time.Time) *Round {
	t.Helper()
	r := &Round{GuildID: "g", Title: "风纪委员", CreatedBy: "u", CreatedAt: now, NominateDeadline: now.Add(time.Hour), PublicityDeadline: now.Add(2 * time.Hour),
		VoteDeadline: now.Add(3 * time.Hour), EnablePublic: true, EnableAdmin: true, WeightPublic: 0.7, WeightAdmin: 0.3, VacancyCount: 2, TieBreak: TiePublic, EntryChannelID: "c"}
	id, err := s.createRound(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.round(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestStoreRoundLifecycle(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	r := newRound(t, s, now)
	if r.Status != StNominating || r.Title != "风纪委员" || !r.VoteDeadline.Equal(now.Add(3*time.Hour)) || r.WeightPublic != 0.7 {
		t.Fatalf("%+v", r)
	}
	if _, err := s.round(ctx, 999); err != errNoRound {
		t.Fatal("不存在要返回 errNoRound")
	}
	if moved, _ := s.transition(ctx, r.ID, StVoting, StPublicity); moved {
		t.Fatal("状态不对不能推进")
	}
	if moved, _ := s.transition(ctx, r.ID, StPublicity, StNominating); !moved {
		t.Fatal("应能进公示")
	}
	if moved, _ := s.transition(ctx, r.ID, StPublicity, StNominating); moved {
		t.Fatal("同一步只推进一次")
	}
	if list, _ := s.rounds(ctx, "g", []string{StPublicity}, false); len(list) != 1 {
		t.Fatal("列表")
	}
	if err := s.setField(ctx, r.ID, "status", "x"); err == nil {
		t.Fatal("setField 不能改状态")
	}
	_ = s.setWinners(ctx, r.ID, []string{"a", "b"})
	got, _ := s.round(ctx, r.ID)
	if len(got.Winners) != 2 {
		t.Fatal("当选者没存上")
	}

	// 自荐：改宣言不改先后；打回、恢复
	first, _ := s.upsertNomination(ctx, r.ID, "b", "我是 b")
	if !first {
		t.Fatal("第一次报名")
	}
	_, _ = s.upsertNomination(ctx, r.ID, "a", "我是 a")
	if again, _ := s.upsertNomination(ctx, r.ID, "b", "改了"); again {
		t.Fatal("改宣言不是第一次")
	}
	ns, _ := s.nominations(ctx, r.ID, false)
	if len(ns) != 2 || ns[0].UserID != "b" || ns[0].Statement != "改了" {
		t.Fatalf("按报名先后：%+v", ns)
	}
	if ok, _ := s.reject(ctx, r.ID, "b", "op", "理由"); !ok {
		t.Fatal("打回")
	}
	if ok, _ := s.reject(ctx, r.ID, "b", "op", "理由"); ok {
		t.Fatal("重复打回没变化")
	}
	if n, _ := s.countNominations(ctx, r.ID, true); n != 1 {
		t.Fatal("有效 1 人")
	}
	n, _ := s.nomination(ctx, r.ID, "b")
	if n == nil || !n.Rejected || n.RejectReason != "理由" || n.RejectedBy != "op" {
		t.Fatalf("%+v", n)
	}
	if ok, _ := s.restore(ctx, r.ID, "b"); !ok {
		t.Fatal("恢复")
	}
	if n, _ := s.countNominations(ctx, r.ID, true); n != 2 {
		t.Fatal("恢复后 2 人")
	}

	// 投票：不在投票阶段不记；投票中记录、改票覆盖；截止后不记
	if done, _ := s.castIfVoting(ctx, r.ID, KindPublic, "v1", []string{"a"}, now); done {
		t.Fatal("公示期不能投")
	}
	_, _ = s.transition(ctx, r.ID, StVoting, StPublicity)
	if done, err := s.castIfVoting(ctx, r.ID, KindPublic, "v1", []string{"a", "b"}, now); !done || err != nil {
		t.Fatal(err)
	}
	_, _ = s.castIfVoting(ctx, r.ID, KindPublic, "v1", []string{"b"}, now) // 改票
	_, _ = s.castIfVoting(ctx, r.ID, KindPublic, "v2", []string{"b", "a"}, now)
	_, _ = s.castIfVoting(ctx, r.ID, KindAdmin, "v1", []string{"a"}, now)
	if done, _ := s.castIfVoting(ctx, r.ID, KindPublic, "v3", []string{"a"}, now.Add(4*time.Hour)); done {
		t.Fatal("截止后不能投")
	}
	pub, _ := s.tally(ctx, r.ID, KindPublic)
	if pub.Counts["b"] != 2 || pub.Counts["a"] != 1 || pub.TotalVotes != 3 || pub.Voters != 2 {
		t.Fatalf("大众票：%+v", pub)
	}
	adm, _ := s.tally(ctx, r.ID, KindAdmin)
	if adm.Counts["a"] != 1 || adm.Voters != 1 {
		t.Fatalf("管理票：%+v", adm)
	}
	sel, _ := s.selections(ctx, r.ID, KindPublic, "v1")
	if len(sel) != 1 || sel[0] != "b" {
		t.Fatalf("改票后只剩 b：%v", sel)
	}
	vb, _ := s.votersByCandidate(ctx, r.ID, KindPublic)
	if len(vb["b"]) != 2 {
		t.Fatalf("%v", vb)
	}
	if n, _ := s.clearVotes(ctx, r.ID); n != 4 {
		t.Fatalf("清票 %d", n)
	}
	if n, _ := s.clearNominations(ctx, r.ID); n != 2 {
		t.Fatalf("清自荐 %d", n)
	}

	// 配置
	st, _ := s.settings(ctx, "g")
	if st.WeightPublic != 0.7 {
		t.Fatal("没配过用默认")
	}
	st.EntryChannelID = "e"
	_ = s.saveSettings(ctx, "g", st)
	if got, _ := s.settings(ctx, "g"); got.EntryChannelID != "e" {
		t.Fatal("配置没存上")
	}
	_ = s.saveAdminThread(ctx, r.ID, AdminThread{ChannelID: "c1", ThreadID: "t1", MessageID: "m1"})
	_ = s.saveAdminThread(ctx, r.ID, AdminThread{ChannelID: "c1", ThreadID: "t2", MessageID: "m2"})
	if th, _ := s.adminThreads(ctx, r.ID); len(th) != 1 || th[0].ThreadID != "t2" {
		t.Fatalf("%+v", th)
	}
}

// ---- 指令、按钮、阶段 ----

func TestDue(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := &Round{Status: StNominating, NominateDeadline: now, PublicityDeadline: now.Add(time.Hour), VoteDeadline: now.Add(2 * time.Hour)}
	if due(r, now.Add(-time.Second)) != "" || due(r, now) != opPublicity {
		t.Fatal("自荐截止 → 公示")
	}
	r.Status = StPublicity
	if due(r, now) != "" || due(r, now.Add(time.Hour)) != opVoting {
		t.Fatal("公示截止 → 投票")
	}
	r.Status = StVoting
	if due(r, now.Add(2*time.Hour)) != opSettle {
		t.Fatal("投票截止 → 结算")
	}
	r.Status = StPending
	if due(r, now.Add(100*time.Hour)) != "" {
		t.Fatal("待确认不自动处理")
	}
}

func TestParseID(t *testing.T) {
	for _, c := range []struct {
		id, what, kind string
		round          int64
		ok             bool
	}{
		{nominateID(5), "nom", "", 5, true},
		{nominateModalID(5), "nomm", "", 5, true},
		{voteID(7, KindAdmin), "vote", KindAdmin, 7, true},
		{ballotID(7, KindPublic), "ballot", KindPublic, 7, true},
		{confirmID(3), "ok", "", 3, true},
		{rejectID(3), "no", "", 3, true},
		{"elect:vote:7:xx", "vote", "", 0, false},
		{"elect:nom:abc", "nom", "", 0, false},
		{"elect:nom:0", "nom", "", 0, false},
		{"other:nom:1", "", "", 0, false},
	} {
		what, round, kind, ok := parseID(c.id)
		if ok != c.ok || (ok && (what != c.what || round != c.round || kind != c.kind)) {
			t.Errorf("%s → %s %d %s %v", c.id, what, round, kind, ok)
		}
	}
	if !strings.HasPrefix(cfgHub, prefix) {
		t.Fatal("配置面板也要用模块前缀")
	}
}

func size(c *discordgo.ApplicationCommand) int {
	n := len([]rune(c.Name)) + len([]rune(c.Description))
	var walk func([]*discordgo.ApplicationCommandOption)
	walk = func(opts []*discordgo.ApplicationCommandOption) {
		for _, o := range opts {
			n += len([]rune(o.Name)) + len([]rune(o.Description))
			for _, ch := range o.Choices {
				n += len([]rune(ch.Name)) + len([]rune(fmt.Sprint(ch.Value)))
			}
			walk(o.Options)
		}
	}
	walk(c.Options)
	return n
}

func TestCommands(t *testing.T) {
	cfg := &config.Config{}
	cmds := New().WithConfig(cfg).Commands()
	if len(cmds) != 1 || cmds[0].Name != CmdManage {
		t.Fatal("不是测试模式时只有 /募选管理")
	}
	cfg.Election.TestMode = true
	cmds = New().WithConfig(cfg).Commands()
	if len(cmds) != 2 || cmds[1].Name != CmdTest {
		t.Fatal("测试模式要有 /募选测试")
	}
	want := map[string][]string{
		CmdManage: {"配置", "导入候选池", "查看候选池", "发起", "取消", "查看报名", "列表", "打回", "恢复", "开启公示", "开启投票", "补发投票面板", "顺延投票截止", "结算", "公示", "裁定平票"},
		CmdTest:   {"注入候选池", "注入自荐", "模拟投票", "跳阶段", "重新公示", "清空"},
	}
	for _, c := range cmds {
		if n := size(c); n > 4000 {
			t.Errorf("/%s 文字总长 %d 超过 4000", c.Name, n)
		}
		var subs []string
		for _, o := range c.Options {
			subs = append(subs, o.Name)
			if len([]rune(o.Description)) > 100 {
				t.Errorf("%s 说明超过 100 字", o.Name)
			}
			required := true
			for _, x := range o.Options {
				if x.Required && !required {
					t.Errorf("/%s %s：必填参数 %s 要放在选填前面", c.Name, o.Name, x.Name)
				}
				required = x.Required
				if len([]rune(x.Description)) > 100 || x.Name != strings.ToLower(x.Name) {
					t.Errorf("/%s %s %s 名字或说明不合 Discord 要求", c.Name, o.Name, x.Name)
				}
			}
		}
		if strings.Join(subs, ",") != strings.Join(want[c.Name], ",") {
			t.Errorf("/%s 子指令：%v", c.Name, subs)
		}
	}
}

func TestKnownActions(t *testing.T) {
	for _, k := range []string{KindView, KindManage, KindConfig, KindTest} {
		if !config.KnownAction(k) {
			t.Errorf("%s 没加到 actions.go", k)
		}
		if _, ok := core.HandlerFor(k); !ok {
			t.Errorf("%s 没注册", k)
		}
	}
}

// ---- 发起、成员操作的纯逻辑 ----

func TestParseCreateAndDeadlines(t *testing.T) {
	a := &core.Action{Extra: map[string]string{"title": "风纪", "vacancy": "2", "nominate_hours": "24", "vote_hours": "48"}}
	c, err := parseCreate(a)
	if err != nil || c.publicDays != 3 {
		t.Fatalf("公示默认 3 天：%+v %v", c, err)
	}
	now := time.Unix(1_800_000_000, 0)
	nom, pub, vote := deadlines(now, c)
	if !nom.Equal(now.Add(24*time.Hour)) || !pub.Equal(nom.Add(72*time.Hour)) || !vote.Equal(pub.Add(48*time.Hour)) {
		t.Fatalf("%v %v %v", nom, pub, vote)
	}
	a.Extra["publicity_days"] = "0"
	c, _ = parseCreate(a)
	if _, pub, _ := deadlines(now, c); !pub.Equal(now.Add(24 * time.Hour)) {
		t.Fatal("公示 0 天＝自荐截止就开投票")
	}
	for k, v := range map[string]string{"vacancy": "0", "nominate_hours": "0.01", "title": " "} {
		bad := &core.Action{Extra: map[string]string{"title": "x", "vacancy": "1", "nominate_hours": "1", "vote_hours": "1"}}
		bad.Extra[k] = v
		if _, err := parseCreate(bad); err == nil {
			t.Errorf("%s=%q 应报错", k, v)
		}
	}
	s := DefaultSettings()
	s.EnableAdmin = false
	if p, ad := enabledFor(a, s); !p || ad {
		t.Fatal("不填就用配置值")
	}
	a.Extra["admin"] = "true"
	a.Extra["public"] = "false"
	if p, ad := enabledFor(a, s); p || !ad {
		t.Fatal("填了就覆盖")
	}
}

func TestEligibilityAndPicks(t *testing.T) {
	s := DefaultSettings()
	if why := eligibility(s, KindPublic, []string{"r1"}); !strings.Contains(why, "暂未开放") {
		t.Fatal("没配资格身份组＝暂未开放")
	}
	s.ActiveRoleIDs, s.AdminVoteRoleIDs = []string{"r1"}, []string{"r2"}
	if eligibility(s, KindPublic, []string{"x", "r1"}) != "" || eligibility(s, KindAdmin, []string{"r1"}) == "" {
		t.Fatal("大众看 r1、管理看 r2")
	}
	cands := []Nomination{{UserID: "a"}, {UserID: "b"}, {UserID: "c"}}
	if p := validPicks([]string{"x", "a", "a", "c", "b"}, cands, 2); strings.Join(p, ",") != "a,c" {
		t.Fatalf("只收有效候选人、去重、最多空位数：%v", p)
	}
	now := time.Unix(1_800_000_000, 0)
	r := &Round{GuildID: "g", Status: StVoting, VoteDeadline: now}
	if checkVotable(r, "g", now) != "" || checkVotable(r, "g", now.Add(time.Second)) == "" || checkVotable(r, "h", now) == "" {
		t.Fatal("投票阶段检查")
	}
	r.Status, r.NominateDeadline = StNominating, now
	if checkNominatable(r, "g", now) != "" || checkNominatable(r, "g", now.Add(time.Second)) == "" {
		t.Fatal("自荐阶段检查")
	}
	if voteEnabled(&Round{EnablePublic: true}, KindAdmin) {
		t.Fatal("没开管理投票")
	}
}

func TestDiffSettings(t *testing.T) {
	a := DefaultSettings()
	b := a
	if len(diffSettings(a, b)) != 0 {
		t.Fatal("一样就没有改动")
	}
	b.WeightPublic, b.WeightAdmin, b.EntryChannelID, b.TieBreak = 0.6, 0.4, "1", TieAdmin
	d := strings.Join(diffSettings(a, b), "\n")
	for _, w := range []string{"0.7:0.3 → 0.6:0.4", "入口频道", "管理得票率优先"} {
		if !strings.Contains(d, w) {
			t.Errorf("改动说明里没有 %q：%s", w, d)
		}
	}
}

func TestRender(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := &Round{ID: 3, Title: "风纪", VacancyCount: 2, EnablePublic: true, EnableAdmin: true, WeightPublic: 0.7, WeightAdmin: 0.3,
		NominateDeadline: now, PublicityDeadline: now, VoteDeadline: now}
	e, comps := entryMessage(r, 4, "")
	b := comps[0].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if b.Disabled || b.CustomID != nominateID(3) || e.Fields[0].Value != "4" || !strings.Contains(e.Description, "大众投票 + 管理内部投票") {
		t.Fatalf("入口面板：%+v %+v", e, b)
	}
	_, comps = entryMessage(r, 4, "🔒 自荐已结束")
	if b := comps[0].(discordgo.ActionsRow).Components[0].(discordgo.Button); !b.Disabled || b.Label != "🔒 自荐已结束" {
		t.Fatal("结束后按钮变灰")
	}
	pe, _ := votePanel(r, KindPublic, []Nomination{{UserID: "a", Statement: "你好"}}, map[string]string{"a": "甲"})
	if !strings.Contains(pe.Description, "大众得票率 × 70% + 管理内部得票率 × 30%") || !strings.Contains(pe.Description, "甲 <@a>") {
		t.Fatalf("大众面板要写联合投票比例：%s", pe.Description)
	}
	ae, _ := votePanel(r, KindAdmin, nil, nil)
	if strings.Contains(ae.Description, "联合投票") {
		t.Fatal("管理面板不写联合投票")
	}
	res := ComputeResults(r, []string{"a", "b", "c"}, tally(map[string]int{"a": 4, "b": 2, "c": 2}), tally(map[string]int{"a": 4, "b": 2, "c": 2}))
	re := resultEmbed(r, res, nil, false)
	if !strings.Contains(re.Description, "平票待裁定") || re.Color != colorTie || !strings.Contains(re.Description, "大众×0.7 + 管理×0.3") {
		t.Fatalf("结果：%s", re.Description)
	}
	many := make([]string, 60)
	for k := range many {
		many[k] = fmt.Sprint(k)
	}
	de, incomplete := detailEmbed(r, res[0], nil, many, []string{"x"})
	if !incomplete || de.Footer == nil || !strings.Contains(de.Description, "......") {
		t.Fatal("投票人过多要截断并附完整名单")
	}
	md := candidateMarkdown(r, res[0], map[string]string{"0": "a|b"}, many, nil)
	if !strings.Contains(md, `a\|b`) || !strings.Contains(md, "大众投票者（60 人）") {
		t.Fatal("完整名单表格")
	}
	pub := publicityEmbed(r, []Nomination{{UserID: "a"}, {UserID: "b", Rejected: true, RejectReason: "不合适"}}, nil)
	if !strings.Contains(pub.Description, "有效候选**：1 人") || !strings.Contains(pub.Description, "因「不合适」被管理组打回") {
		t.Fatalf("公示：%s", pub.Description)
	}
}
