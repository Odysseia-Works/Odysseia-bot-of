package verify

import (
	"context"
	"database/sql"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func sp(s string) *string { return &s }

func single(ans string, choices ...string) config.Question {
	return config.Question{Type: config.QSingle, Answer: ans, ZhCN: config.QuestionT{Question: "问", Choices: choices}}
}

func TestPickQuestions(t *testing.T) {
	bank := make([]config.Question, 10)
	for i := range bank {
		bank[i] = single(string(rune('A'+i)), "A. x", "B. y")
	}
	r := rand.New(rand.NewPCG(1, 2))
	got := pickQuestions(bank, 5, r)
	if len(got) != 5 {
		t.Fatal(len(got))
	}
	seen := map[string]bool{}
	for _, q := range got {
		if seen[q.Answer] {
			t.Fatal("抽到重复的题")
		}
		seen[q.Answer] = true
	}
	if pickQuestions(bank[:3], 5, r) != nil {
		t.Fatal("题不够应该返回 nil")
	}
}

func TestCorrect(t *testing.T) {
	s := single("B", "A. x", "B. y")
	m := config.Question{Type: config.QMultiple, Answer: "ACD"}
	f := config.Question{Type: config.QFill, Answer: "同意"}
	cases := []struct {
		q    config.Question
		a    *string
		want bool
	}{
		{s, sp("b"), true}, {s, sp(" B "), true}, {s, sp("A"), false}, {s, nil, false},
		{m, sp("DCA"), true}, {m, sp("acd"), true}, {m, sp("AC"), false}, {m, sp(""), false},
		{f, sp(" 同意 "), true}, {f, sp("不同意"), false},
		{config.Question{Type: config.QFill, Answer: "OK"}, sp("ok"), false}, // 填空区分大小写（和 Main 一样）
	}
	for i, c := range cases {
		if got := correct(c.q, c.a); got != c.want {
			t.Errorf("第 %d 个：得到 %v", i, got)
		}
	}
	if n := countCorrect([]config.Question{s, m, f}, []*string{sp("B"), sp("CAD"), nil}); n != 2 {
		t.Fatal(n)
	}
}

func TestToggleAndStreak(t *testing.T) {
	if got := toggleChoice("", "C"); got != "C" {
		t.Fatal(got)
	}
	if got := toggleChoice("C", "A"); got != "AC" {
		t.Fatal(got)
	}
	if got := toggleChoice("AC", "C"); got != "A" {
		t.Fatal(got)
	}
	if n := countFailStreak([]bool{false, false, true, false}); n != 2 {
		t.Fatal(n)
	}
	cds := []config.Duration{config.Duration(10 * time.Minute), config.Duration(time.Hour)}
	if d, left := failCooldown(1, 3, cds); d != 0 || left != 2 {
		t.Fatal(d, left)
	}
	if d, _ := failCooldown(3, 3, cds); d != 10*time.Minute {
		t.Fatal(d)
	}
	if d, _ := failCooldown(4, 3, cds); d != time.Hour {
		t.Fatal(d)
	}
	now := time.Unix(1000, 0)
	if m := minutesLeft(now.Add(10*time.Minute), now); m != 11 { // Main：整分钟 + 1
		t.Fatal(m)
	}
	if m := minutesLeft(now.Add(-time.Second), now); m != 0 {
		t.Fatal(m)
	}
}

func TestFormat(t *testing.T) {
	cases := map[time.Duration]string{
		2*24*time.Hour + 3*time.Hour + 4*time.Minute: "2天 3小时 4分钟",
		5*time.Hour + 6*time.Minute:                  "5小时 6分钟",
		59 * time.Second:                             "0分钟",
		-time.Hour:                                   "0分钟",
	}
	for d, want := range cases {
		if got := formatTD(d); got != want {
			t.Errorf("%v：得到 %q，应为 %q", d, got, want)
		}
	}
	if days(8*24*time.Hour) != "8天" {
		t.Fatal(days(8 * 24 * time.Hour))
	}
}

func TestUpgradeCheck(t *testing.T) {
	v := &config.Verify{VerifiedRole: "v", BufferRole: "b", UpperBufferRole: "u",
		BufferUpgradeAfter: config.Duration(8 * 24 * time.Hour), UpperBufferUpgradeAfter: config.Duration(3 * 24 * time.Hour)}
	day := 24 * time.Hour
	cases := []struct {
		roles     []string
		since     time.Duration
		in, due   bool
		name      string
		hasAnyExp bool
	}{
		{[]string{"b"}, 7 * day, true, false, "缓冲区 7 天", true},
		{[]string{"b"}, 8 * day, true, true, "缓冲区 8 天", true},
		{[]string{"b", "u"}, 3 * day, true, true, "高级缓冲区按 3 天算", true},
		{[]string{"x"}, 30 * day, false, false, "不在缓冲区", false},
		{[]string{"v"}, 30 * day, false, false, "已验证", true},
	}
	for _, c := range cases {
		in, due := upgradeCheck(v, c.roles, c.since)
		if in != c.in || due != c.due {
			t.Errorf("%s：得到 %v %v", c.name, in, due)
		}
		if hasAnyRole(v, c.roles) != c.hasAnyExp {
			t.Errorf("%s：hasAnyRole 不对", c.name)
		}
	}
	if minUpgradeAfter(v) != 3*day {
		t.Fatal(minUpgradeAfter(v))
	}
}

func TestQuizIDAndRender(t *testing.T) {
	id := quizID("abc123", opChoice, "B")
	if len(id) > 100 {
		t.Fatal("custom_id 太长")
	}
	sid, op, arg, ok := parseQuizID(id)
	if !ok || sid != "abc123" || op != opChoice || arg != "B" {
		t.Fatal(sid, op, arg, ok)
	}
	if _, _, _, ok := parseQuizID("verify:q:abc"); ok {
		t.Fatal("缺 op 应该失败")
	}
	choices := []string{"A. 1", "B. 2", "C. 3", "D. 4", "E. 5", "F. 6"}
	s := &session{SID: "s1", Lang: config.LangEN, Questions: []config.Question{
		single("B", choices...),
		{Type: config.QFill, Answer: "x", ZhCN: config.QuestionT{Question: "填"}},
	}, Answers: []*string{sp("B"), nil}}
	e, comps := renderQuiz(s)
	if !strings.Contains(e.Title, "(1/2)") || e.Footer.Text != "Progress: 1/2" {
		t.Fatalf("标题不对：%+v", e)
	}
	// 6 个选项分两行（每行最多 5 个），再一行「下一题」
	if len(comps) != 3 {
		t.Fatalf("应该 3 行，得到 %d", len(comps))
	}
	b := comps[0].(discordgo.ActionsRow).Components[1].(discordgo.Button)
	if b.Label != "B" || b.Style != discordgo.SuccessButton || b.CustomID != "verify:q:s1:c:B" {
		t.Fatalf("选中的按钮不对：%+v", b)
	}
	next := comps[2].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if next.Label != "Next ➡️" {
		t.Fatal(next.Label)
	}
	s.Current = 1
	_, comps = renderQuiz(s)
	row := comps[1].(discordgo.ActionsRow).Components
	if comps[0].(discordgo.ActionsRow).Components[0].(discordgo.Button).CustomID != "verify:q:s1:f" ||
		row[0].(discordgo.Button).CustomID != "verify:q:s1:p" || row[1].(discordgo.Button).CustomID != "verify:q:s1:s" {
		t.Fatalf("最后一题应该是 填入答案 / 上一题 / 提交：%+v", comps)
	}
}

func TestBankEmbed(t *testing.T) {
	v := &config.Verify{QuestionsPerQuiz: 5}
	for i := 0; i < 10; i++ {
		v.Questions = append(v.Questions, single("A", "A. 1", "B. 2"))
	}
	if e := bankEmbed(v, 2); len(e.Fields) != 2 || !strings.HasPrefix(e.Fields[0].Name, "#9 ") {
		t.Fatalf("第 2 页不对：%+v", e.Fields)
	}
	if e := bankEmbed(v, 99); !strings.Contains(e.Description, "第 **2** / **2** 页") {
		t.Fatal(e.Description)
	}
}

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := EnsureSchema(context.Background(), st.DB()); err != nil {
		t.Fatal(err)
	}
	return st.DB()
}

func TestStoreAttempts(t *testing.T) {
	ctx, db := context.Background(), testDB(t)
	now := time.Unix(1_700_000_000, 0)
	at := func(min int) time.Time { return now.Add(time.Duration(min) * time.Minute) }
	for i, ok := range []bool{false, true, false, false} {
		if err := recordAttempt(ctx, db, "g", "u", ok, at(i), "buf", true); err != nil {
			t.Fatal(err)
		}
	}
	n, err := recentFailures(ctx, db, "g", "u", at(4), 24*time.Hour)
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	// 超出窗口的不算
	if n, _ := recentFailures(ctx, db, "g", "u", at(4), 90*time.Second); n != 1 {
		t.Fatal(n)
	}
	u, err := getUser(ctx, db, "g", "u")
	if err != nil || u.Total != 4 || u.Successes != 1 || !u.LastSuccess.Equal(at(1)) || u.GrantedRole != "buf" || !u.Pending {
		t.Fatalf("%+v %v", u, err)
	}
	if err := setCooldown(ctx, db, "g", "u", at(30)); err != nil {
		t.Fatal(err)
	}
	if u, _ := getUser(ctx, db, "g", "u"); !u.CooldownUntil.Equal(at(30)) {
		t.Fatal(u.CooldownUntil)
	}
	// 重置：冷却清掉，之前的连续答错不再算
	if err := resetUser(ctx, db, "g", "u", at(5)); err != nil {
		t.Fatal(err)
	}
	if u, _ := getUser(ctx, db, "g", "u"); !u.CooldownUntil.IsZero() {
		t.Fatal("冷却没清")
	}
	if n, _ := recentFailures(ctx, db, "g", "u", at(6), 24*time.Hour); n != 0 {
		t.Fatal(n)
	}
	_ = recordAttempt(ctx, db, "g", "u", false, at(7), "", false)
	if n, _ := recentFailures(ctx, db, "g", "u", at(8), 24*time.Hour); n != 1 {
		t.Fatal(n)
	}
	// 没记录的人
	if u, err := getUser(ctx, db, "g", "nobody"); err != nil || u.Total != 0 || !u.LastSuccess.IsZero() {
		t.Fatal(u, err)
	}
}

func TestStoreSession(t *testing.T) {
	ctx, db := context.Background(), testDB(t)
	now := time.Unix(1_700_000_000, 0)
	s := &session{SID: "s1", Lang: config.LangZH, Questions: []config.Question{single("A", "A. 1", "B. 2")}, Answers: []*string{nil}}
	if err := saveSession(ctx, db, "g", "u", s, now); err != nil {
		t.Fatal(err)
	}
	got, err := loadSession(ctx, db, "g", "u", "s1", now.Add(time.Minute), 10*time.Minute)
	if err != nil || got == nil || got.Questions[0].Answer != "A" || got.Answers[0] != nil {
		t.Fatal(got, err)
	}
	if got, _ := loadSession(ctx, db, "g", "u", "old", now, 10*time.Minute); got != nil {
		t.Fatal("编号对不上应该当过期")
	}
	if got, _ := loadSession(ctx, db, "g", "u", "s1", now.Add(11*time.Minute), 10*time.Minute); got != nil {
		t.Fatal("超时应该当过期")
	}
	// 新的覆盖旧的
	s2 := &session{SID: "s2", Questions: s.Questions, Answers: []*string{sp("B")}}
	_ = saveSession(ctx, db, "g", "u", s2, now)
	if got, _ := loadSession(ctx, db, "g", "u", "s1", now, time.Hour); got != nil {
		t.Fatal("旧的应该失效")
	}
	if got, _ := loadSession(ctx, db, "g", "u", "s2", now, time.Hour); got == nil || *got.Answers[0] != "B" {
		t.Fatal("新的没存上")
	}
	if ok, _ := claimSession(ctx, db, "g", "u", "s1"); ok {
		t.Fatal("旧编号不该交得了")
	}
	if ok, _ := claimSession(ctx, db, "g", "u", "s2"); !ok {
		t.Fatal("应该交得了")
	}
	if ok, _ := claimSession(ctx, db, "g", "u", "s2"); ok {
		t.Fatal("连点第二次不该再交")
	}
	_ = saveSession(ctx, db, "g", "u", s2, now)
	_ = purgeSessions(ctx, db, now.Add(time.Second))
	if got, _ := loadSession(ctx, db, "g", "u", "s2", now, time.Hour); got != nil {
		t.Fatal("应该清掉了")
	}
}

func TestStoreUpgradeSettings(t *testing.T) {
	ctx, db := context.Background(), testDB(t)
	if on, err := autoUpgradeEnabled(ctx, db, "g"); err != nil || !on {
		t.Fatal("默认应该开着")
	}
	_ = setAutoUpgrade(ctx, db, "g", false)
	if on, _ := autoUpgradeEnabled(ctx, db, "g"); on {
		t.Fatal("应该关了")
	}
	now := time.Unix(1_700_000_000, 0)
	_ = recordAttempt(ctx, db, "g", "old", true, now.Add(-9*24*time.Hour), "b", true)
	_ = recordAttempt(ctx, db, "g", "new", true, now.Add(-time.Hour), "b", true)
	_ = recordAttempt(ctx, db, "g", "verified", true, now.Add(-9*24*time.Hour), "v", false)
	rows, err := pendingUpgrades(ctx, db, "g", now.Add(-8*24*time.Hour), 10)
	if err != nil || len(rows) != 1 || rows[0].UserID != "old" {
		t.Fatal(rows, err)
	}
	if n, _ := countPending(ctx, db, "g"); n != 2 {
		t.Fatal(n)
	}
	_ = clearPending(ctx, db, "g", "old")
	if rows, _ := pendingUpgrades(ctx, db, "g", now, 10); len(rows) != 1 || rows[0].UserID != "new" {
		t.Fatal(rows)
	}
}

// 按 Odysseia-Main 的 database.py 的表结构建一个假的 verify.db 来导。
func TestImportMain(t *testing.T) {
	ctx, dst := context.Background(), testDB(t)
	src, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "verify.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec(`
CREATE TABLE verify_users (guild_id INTEGER NOT NULL, user_id INTEGER NOT NULL, last_success TEXT, timeout_until TEXT, quiz_cooldown_until TEXT, PRIMARY KEY (guild_id, user_id));
CREATE TABLE verify_attempts (id INTEGER PRIMARY KEY AUTOINCREMENT, guild_id INTEGER NOT NULL, user_id INTEGER NOT NULL, timestamp TEXT NOT NULL, success INTEGER NOT NULL);
CREATE TABLE verify_question_cache (guild_id INTEGER NOT NULL, user_id INTEGER NOT NULL, questions TEXT NOT NULL, PRIMARY KEY (guild_id, user_id));
CREATE TABLE verify_guild_settings (guild_id INTEGER PRIMARY KEY, auto_upgrade_enabled INTEGER NOT NULL DEFAULT 0);
INSERT INTO verify_users VALUES (1000000000000000001, 111111111111111111, '2026-11-20T08:00:00.123456+00:00', NULL, '2026-11-24T09:00:00+00:00');
INSERT INTO verify_users VALUES (1000000000000000001, 222222222222222222, '2025-01-01T00:00:00+00:00', NULL, NULL);
INSERT INTO verify_users VALUES (1000000000000000001, 333333333333333333, NULL, 'garbage', NULL);
INSERT INTO verify_users VALUES (999, 444, '2026-11-20T08:00:00+00:00', NULL, NULL);
INSERT INTO verify_attempts(guild_id,user_id,timestamp,success) VALUES (1000000000000000001, 111111111111111111, '2026-11-20T07:59:00+00:00', 0);
INSERT INTO verify_attempts(guild_id,user_id,timestamp,success) VALUES (1000000000000000001, 111111111111111111, '2026-11-20T08:00:00.123456+00:00', 1);
INSERT INTO verify_attempts(guild_id,user_id,timestamp,success) VALUES (999, 444, '2026-11-20T08:00:00', 1);
INSERT INTO verify_guild_settings VALUES (1000000000000000001, 0);
`); err != nil {
		t.Fatal(err)
	}
	g := "1000000000000000001"
	now := time.Date(2026, 11, 24, 8, 0, 0, 0, time.UTC)
	rep, err := ImportMain(ctx, src, dst, map[string]bool{g: true}, now, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Users != 3 || rep.Attempts != 2 || rep.Settings != 1 || rep.Pending != 1 || rep.SkippedGuild != 2 || rep.BadTime != 1 {
		t.Fatalf("%+v", rep)
	}
	u, _ := getUser(ctx, dst, g, "111111111111111111")
	if u.Total != 2 || u.Successes != 1 || !u.Pending || u.LastSuccess.UTC().Format(time.RFC3339) != "2026-11-20T08:00:00Z" ||
		u.CooldownUntil.UTC().Format(time.RFC3339) != "2026-11-24T09:00:00Z" {
		t.Fatalf("%+v", u)
	}
	if u, _ := getUser(ctx, dst, g, "222222222222222222"); u.Pending {
		t.Fatal("太久以前通过的不该标成待升级")
	}
	if on, _ := autoUpgradeEnabled(ctx, dst, g); on {
		t.Fatal("自动升级开关没导过来")
	}
	if u, _ := getUser(ctx, dst, "999", "444"); u.Total != 0 || !u.LastSuccess.IsZero() {
		t.Fatal("不在配置里的服务器不该导")
	}
	// 重复导不会重复写
	rep, err = ImportMain(ctx, src, dst, map[string]bool{g: true}, now, 30*24*time.Hour)
	if err != nil || rep.Attempts != 0 || rep.Settings != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	if u, _ := getUser(ctx, dst, g, "111111111111111111"); u.Total != 2 {
		t.Fatal(u.Total)
	}
	// 不是 Main 的库
	empty, _ := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "x.db"))
	defer empty.Close()
	if _, err := ImportMain(ctx, empty, dst, nil, now, time.Hour); err == nil {
		t.Fatal("应该报错")
	}
}

func TestParseMainTime(t *testing.T) {
	for _, s := range []string{"2026-11-20T08:00:00+00:00", "2026-11-20T08:00:00.5+00:00", "2026-11-20T08:00:00", "2026-11-20 08:00:00"} {
		got, ok := parseMainTime(s)
		if !ok || got.UTC().Format("2006-01-02T15:04") != "2026-11-20T08:00" {
			t.Errorf("%q → %v %v", s, got, ok)
		}
	}
	if got, ok := parseMainTime(""); !ok || !got.IsZero() {
		t.Fatal("空应该是零值")
	}
	if _, ok := parseMainTime("nope"); ok {
		t.Fatal("应该失败")
	}
}
