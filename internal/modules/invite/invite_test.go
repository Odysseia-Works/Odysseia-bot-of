package invite

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	mainG = "1000000000000000001"
	subG  = "1000000000000000003"
	userA = "100000000000000001"
	userB = "100000000000000002"
)

func TestDecideJoin(t *testing.T) {
	cases := []struct {
		active, inMain, ban bool
		want                joinOutcome
	}{
		{true, true, true, joinAllow},
		{true, true, false, joinAllow},
		{true, false, true, joinLeftMain},
		{false, true, true, joinNoRecordInMain},
		{false, false, true, joinStrangerBan},
		{false, false, false, joinStrangerKick},
	}
	for _, c := range cases {
		if got := decideJoin(c.active, c.inMain, c.ban); got != c.want {
			t.Errorf("decideJoin(%v,%v,%v)=%v，应为 %v", c.active, c.inMain, c.ban, got, c.want)
		}
	}
}

func TestLogColorAndEmbed(t *testing.T) {
	cases := map[string]int{
		"🔴 **陌生人非法加入 - 已封禁**":      colorRed,
		"⚠️ **无邀请记录加入（在主服）- 已踢出**": colorYellow,
		"🟡 **码疑似泄漏**":              colorYellow,
		"✅ **合法加入**":               colorGreen,
		"📋 **邀请码申请**":              colorBlue,
	}
	for msg, want := range cases {
		if got := logColor(msg); got != want {
			t.Errorf("logColor(%q)=%x，应为 %x", msg, got, want)
		}
	}
	e := logEmbed("📋 **邀请码申请**\n用户: <@1>\n邀请码: `abc`", mainG, subG)
	if e.Title != "📋 邀请码申请" || !strings.Contains(e.Description, "邀请码: `abc`") || !strings.Contains(e.Footer.Text, subG) {
		t.Errorf("日志 embed 不对：%+v", e)
	}
	if e := logEmbed("**只有标题**", mainG, subG); e.Description != "（无详细内容）" {
		t.Errorf("没有内容时应写（无详细内容）：%q", e.Description)
	}
}

func TestEntryMessage(t *testing.T) {
	embeds, comps := entryMessage([]entrySub{{GuildID: subG, Name: "卡区", MaxAge: 15 * time.Minute}})
	if !strings.Contains(embeds[0].Description, "邀请码有效期为 15 分钟") {
		t.Errorf("入口说明不对：%s", embeds[0].Description)
	}
	b := comps[0].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	// custom_id 必须和 TPB 一样，旧入口消息才能继续用
	if b.CustomID != "ci_request:"+subG || b.Label != "申请邀请码 - 卡区" {
		t.Errorf("按钮不对：%+v", b)
	}
	_, comps = entryMessage([]entrySub{{GuildID: subG, Name: "卡区", MaxAge: time.Hour}, {GuildID: "2", Name: "二区", MaxAge: time.Hour}})
	if row := comps[0].(discordgo.ActionsRow); len(row.Components) != 2 || row.Components[1].(discordgo.Button).Label != "二区" {
		t.Errorf("多分服每个一个按钮：%+v", row)
	}
	embeds, comps = entryMessage(nil)
	if len(comps) != 0 || !strings.Contains(embeds[0].Description, "没有可用的分服入口") {
		t.Errorf("全关时应提示没有入口")
	}
}

func TestToggleTargets(t *testing.T) {
	ci := &config.ControlledInvite{MainGuild: mainG, Subs: []config.InviteSub{{Guild: "1"}, {Guild: "2"}}}
	off := map[string]bool{"2": true}
	isOff := func(g string) bool { return off[g] }
	if ch, total := toggleTargets(ci, "", true, isOff); total != 2 || len(ch) != 1 || ch[0] != "2" {
		t.Errorf("全部开启只改关着的：%v %d", ch, total)
	}
	if ch, _ := toggleTargets(ci, "", false, isOff); len(ch) != 1 || ch[0] != "1" {
		t.Errorf("全部关闭只改开着的：%v", ch)
	}
	if ch, _ := toggleTargets(ci, "1", true, isOff); len(ch) != 0 {
		t.Errorf("已经开着就不用改：%v", ch)
	}
}

func TestSuspectDue(t *testing.T) {
	exp := time.Unix(1000, 0)
	if suspectDue(exp, exp.Add(4*time.Minute)) || !suspectDue(exp, exp.Add(5*time.Minute)) {
		t.Error("过期 5 分钟后才二次确认")
	}
}

func TestLimiter(t *testing.T) {
	l := newLimiter()
	if o, b := l.acquire("s", "u"); o || b {
		t.Fatal("第一次应能占到")
	}
	if _, b := l.acquire("s", "u"); !b {
		t.Error("同一个人连点应提示处理中")
	}
	l.release("s", "u")
	if _, b := l.acquire("s", "u"); b {
		t.Error("处理完应能再点")
	}
	l.release("s", "u")
	for k := 0; k < maxInflightSub; k++ {
		l.acquire("s", string(rune('a'+k)))
	}
	if o, _ := l.acquire("s", "zz"); !o {
		t.Error("单分服超过上限应提示人多")
	}
}

func TestJoinLimited(t *testing.T) {
	lines := []string{strings.Repeat("a", 30), strings.Repeat("b", 30), strings.Repeat("c", 30)}
	got := joinLimited(lines, 100)
	if !strings.Contains(got, "\n…… 还有 1 条没显示") {
		t.Errorf("超长要截断：%q", got)
	}
	if got := joinLimited(lines[:1], 100); got != lines[0] {
		t.Errorf("不超长原样：%q", got)
	}
}

func TestEligibleRoles(t *testing.T) {
	cfg := &config.Config{Grants: []config.Grant{
		{Roles: []string{"r1"}, Actions: map[string]config.Rule{kindRequest: {}}},
		{Roles: []string{"r2"}, Actions: map[string]config.Rule{kindView: {}}},
		{Roles: []string{"r1", "r3"}, Actions: map[string]config.Rule{kindRequest: {}}},
	}}
	if got := eligibleRoles(cfg); strings.Join(got, ",") != "r1,r3" {
		t.Errorf("资格身份组：%v", got)
	}
}

func openStore(t *testing.T) (*store.Store, *inviteStore) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, &inviteStore{db: st.DB()}
}

func TestStoreFlow(t *testing.T) {
	ctx := context.Background()
	_, s := openStore(t)
	now := time.Now()
	r := &request{MainGuild: mainG, SubGuild: subG, Owner: userA, Code: "abc", URL: "https://discord.gg/abc", CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute)}
	if err := s.insertRequest(ctx, r); err != nil {
		t.Fatal(err)
	}
	// 同一人同一分服只能有一个有效的
	dup := *r
	dup.Code = "def"
	if err := s.insertRequest(ctx, &dup); err != errActiveExists {
		t.Fatalf("第二个有效邀请码应被拒：%v", err)
	}
	got, err := s.activeByOwner(ctx, mainG, subG, userA)
	if err != nil || got == nil || got.Code != "abc" || got.ExpiresAt.Unix() != r.ExpiresAt.Unix() {
		t.Fatalf("查有效邀请码：%+v %v", got, err)
	}
	// 状态只变一次
	if ok, _ := s.setStatus(ctx, r.ID, stActive, stSuspect, now); !ok {
		t.Error("active → suspect 应成功")
	}
	if ok, _ := s.setStatus(ctx, r.ID, stActive, stConsumed, now); ok {
		t.Error("已经不是 active 了，不应再改")
	}
	if list, _ := s.activeForSub(ctx, subG); len(list) != 1 || list[0].Status != stSuspect {
		t.Errorf("活跃列表要含 suspect：%+v", list)
	}
	if list, _ := s.suspects(ctx); len(list) != 1 {
		t.Errorf("suspect 列表：%+v", list)
	}
	// 不再是 active 后可以再申请
	if err := s.insertRequest(ctx, &dup); err != nil {
		t.Fatalf("前一个不是 active 了应能再记：%v", err)
	}
	// 过期清理
	old := &request{MainGuild: mainG, SubGuild: "2", Owner: userA, Code: "old", URL: "u", CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(-time.Minute)}
	_ = s.insertRequest(ctx, old)
	if n, _ := s.expireDue(ctx, now); n != 1 {
		t.Errorf("应清理 1 个过期的，得到 %d", n)
	}
	if list, _ := s.activeNotExpiringSoon(ctx, now, 90*time.Second); len(list) != 1 || list[0].Code != "def" {
		t.Errorf("巡检列表：%+v", list)
	}
	// 撤销
	if list, _ := s.revokeActive(ctx, mainG, "", userA); len(list) != 1 || list[0].Code != "def" {
		t.Errorf("撤销：%+v", list)
	}
	if got, _ := s.activeByOwner(ctx, mainG, subG, userA); got != nil {
		t.Error("撤销后不应还有有效邀请码")
	}

	// 冷却
	if next, _ := s.cooldown(ctx, mainG, subG, userA); !next.IsZero() {
		t.Error("没冷却时应为零值")
	}
	_ = s.setCooldown(ctx, mainG, subG, userA, now.Add(3*time.Hour))
	if next, _ := s.cooldown(ctx, mainG, subG, userA); next.Unix() != now.Add(3*time.Hour).Unix() {
		t.Errorf("冷却：%v", next)
	}

	// 黑名单：分服条目只挡这个分服，全局条目挡全部
	_ = s.addBlacklist(ctx, mainG, userA, subG, "测试", 1, createdBySystem, now)
	if bl, _ := s.blacklisted(ctx, mainG, userA, subG, now); !bl {
		t.Error("应在黑名单里")
	}
	if bl, _ := s.blacklisted(ctx, mainG, userA, "2", now); bl {
		t.Error("分服条目不挡别的分服")
	}
	_ = s.addBlacklist(ctx, mainG, userB, "", "", 0, "999", now)
	if bl, _ := s.blacklisted(ctx, mainG, userB, "2", now); !bl {
		t.Error("全局条目挡所有分服")
	}
	if list, _ := s.blacklistList(ctx, mainG, ""); len(list) != 2 {
		t.Errorf("不填分服列出全部：%+v", list)
	}
	if list, _ := s.blacklistList(ctx, mainG, "2"); len(list) != 1 || list[0].UserID != userB {
		t.Errorf("填分服列出全局和这个分服的：%+v", list)
	}
	if n, _ := s.removeBlacklist(ctx, mainG, userA, ""); n != 1 {
		t.Errorf("不填分服移除这个人的全部：%d", n)
	}
	if bl, _ := s.blacklisted(ctx, mainG, userA, subG, now); bl {
		t.Error("移除后不应还在黑名单")
	}
	if byText(createdBySystem) != "🤖 系统" || byText("admin") != "👤 管理员" || byText("999") != "👤 <@999>" {
		t.Error("拉黑人显示不对")
	}
}

// tpbSchema 是 TPB controlledInvite.sqlite 的表结构（按 TPB 源码）。
const tpbSchema = `
CREATE TABLE ci_configs (main_guild_id TEXT NOT NULL, sub_guild_id TEXT NOT NULL, sub_invite_channel_id TEXT, entry_channel_id TEXT, entry_message_id TEXT,
  log_channel_id TEXT, invite_max_age_seconds INTEGER NOT NULL DEFAULT 900, cooldown_seconds INTEGER NOT NULL DEFAULT 10800,
  ban_on_unknown_join INTEGER NOT NULL DEFAULT 1, blacklist_owner_on_misuse INTEGER NOT NULL DEFAULT 1, enabled INTEGER NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL, PRIMARY KEY (main_guild_id, sub_guild_id));
CREATE TABLE ci_eligible_roles (main_guild_id TEXT NOT NULL, role_id TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY (main_guild_id, role_id));
CREATE TABLE ci_invite_requests (id INTEGER PRIMARY KEY AUTOINCREMENT, main_guild_id TEXT NOT NULL, sub_guild_id TEXT NOT NULL, owner_user_id TEXT NOT NULL,
  invite_code TEXT NOT NULL, invite_url TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active', created_at TEXT NOT NULL, expires_at TEXT NOT NULL,
  consumed_at TEXT, suspect_at TEXT, misuse_confirmed_at TEXT, misuse_action_json TEXT);
CREATE TABLE ci_cooldowns (main_guild_id TEXT NOT NULL, sub_guild_id TEXT NOT NULL, user_id TEXT NOT NULL, next_available_at TEXT NOT NULL,
  PRIMARY KEY (main_guild_id, sub_guild_id, user_id));
CREATE TABLE ci_blacklist (main_guild_id TEXT NOT NULL, user_id TEXT NOT NULL, sub_guild_id TEXT DEFAULT '', reason TEXT, source_request_id INTEGER,
  created_by TEXT NOT NULL DEFAULT 'admin', created_at TEXT NOT NULL, expires_at TEXT, PRIMARY KEY (main_guild_id, user_id, sub_guild_id));
`

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func TestImportTPB(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	path := filepath.Join(t.TempDir(), "controlledInvite.sqlite")
	src, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{tpbSchema,
		`INSERT INTO ci_configs VALUES('` + mainG + `','` + subG + `','11','22','33','44',900,10800,1,1,1,'x')`,
		`INSERT INTO ci_configs VALUES('` + mainG + `','555555555555555555','11',NULL,NULL,NULL,900,10800,1,1,0,'x')`,
		`INSERT INTO ci_eligible_roles VALUES('` + mainG + `','1000000000000000002','x')`,
		`INSERT INTO ci_blacklist VALUES('` + mainG + `','` + userA + `','` + subG + `','邀请码被他人使用（系统自动检测）',7,'system','` + iso(now.Add(-time.Hour)) + `',NULL)`,
		`INSERT INTO ci_blacklist VALUES('` + mainG + `','` + userB + `','',NULL,NULL,'admin','` + iso(now) + `',NULL)`,
		`INSERT INTO ci_cooldowns VALUES('` + mainG + `','` + subG + `','` + userA + `','` + iso(now.Add(time.Hour)) + `')`,
		`INSERT INTO ci_cooldowns VALUES('` + mainG + `','` + subG + `','` + userB + `','` + iso(now.Add(-time.Hour)) + `')`,
		`INSERT INTO ci_invite_requests(main_guild_id,sub_guild_id,owner_user_id,invite_code,invite_url,status,created_at,expires_at) VALUES('` + mainG + `','` + subG + `','` + userA + `','live','https://discord.gg/live','active','` + iso(now) + `','` + iso(now.Add(10*time.Minute)) + `')`,
		`INSERT INTO ci_invite_requests(main_guild_id,sub_guild_id,owner_user_id,invite_code,invite_url,status,created_at,expires_at) VALUES('` + mainG + `','` + subG + `','` + userB + `','gone','u','active','` + iso(now.Add(-time.Hour)) + `','` + iso(now.Add(-30*time.Minute)) + `')`,
		`INSERT INTO ci_invite_requests(main_guild_id,sub_guild_id,owner_user_id,invite_code,invite_url,status,created_at,expires_at,suspect_at) VALUES('` + mainG + `','` + subG + `','` + userB + `','sus','u','suspect','` + iso(now.Add(-time.Hour)) + `','` + iso(now.Add(-50*time.Minute)) + `','` + iso(now.Add(-55*time.Minute)) + `')`,
		`INSERT INTO ci_invite_requests(main_guild_id,sub_guild_id,owner_user_id,invite_code,invite_url,status,created_at,expires_at) VALUES('` + mainG + `','` + subG + `','` + userB + `','done','u','consumed','` + iso(now.Add(-time.Hour)) + `','` + iso(now.Add(-50*time.Minute)) + `')`,
	}
	for _, q := range stmts {
		if _, err := src.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	src.Close()

	st, s := openStore(t)
	rep, err := ImportTPB(ctx, path, st, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blacklist != 2 || rep.Cooldowns != 1 || rep.Requests != 2 || !rep.EntrySet || len(rep.Disabled) != 1 {
		t.Errorf("第一次导入：%+v", rep)
	}
	if !strings.Contains(rep.String(), "有效期 15 分钟，冷却 3 小时") || !strings.Contains(rep.String(), "1000000000000000002") {
		t.Errorf("报告里要有 TPB 设置：\n%s", rep)
	}
	// 再跑一次不重复写
	rep, err = ImportTPB(ctx, path, st, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blacklist != 0 || rep.Cooldowns != 0 || rep.Requests != 0 || rep.EntrySet {
		t.Errorf("重复导入不应再写：%+v", rep)
	}
	if bl, _ := s.blacklisted(ctx, mainG, userA, subG, now); !bl {
		t.Error("黑名单没导进来")
	}
	if list, _ := s.blacklistList(ctx, mainG, ""); len(list) != 2 || byText(list[0].CreatedBy) == "" {
		t.Errorf("黑名单：%+v", list)
	}
	if next, _ := s.cooldown(ctx, mainG, subG, userA); next.Before(now) {
		t.Error("冷却没导进来")
	}
	if r, _ := s.activeByOwner(ctx, mainG, subG, userA); r == nil || r.Code != "live" {
		t.Errorf("有效邀请码没导进来：%+v", r)
	}
	if list, _ := s.suspects(ctx); len(list) != 1 || list[0].Code != "sus" {
		t.Errorf("suspect 没导进来：%+v", list)
	}
	if v, _ := st.Get(ctx, entryKey); v != "22/33" {
		t.Errorf("入口消息位置：%q", v)
	}
	if v, _ := st.Get(ctx, offKey("555555555555555555")); v != "1" {
		t.Error("TPB 里关着的分服导入后也要关着")
	}
	if v, _ := st.Get(ctx, offKey(subG)); v != "" {
		t.Error("开着的分服不该关")
	}
}

// 分服这段时间里真有人没领码进来才算泄漏；别的服务器、时间段外的不算。
func TestStrangerJoined(t *testing.T) {
	st, _ := openStore(t)
	rt := &core.Runtime{Store: st}
	ctx, now := context.Background(), time.Now()
	check := func(guild string, from, to time.Time) bool {
		t.Helper()
		got, err := strangerJoined(ctx, rt, guild, from, to)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if check("sub", now.Add(-time.Minute), now.Add(time.Minute)) {
		t.Fatal("没人进来过")
	}
	if err := st.Log(ctx, "", createdBySystem, "invite_ban", map[string]any{"guild": "sub", "user": "u"}); err != nil {
		t.Fatal(err)
	}
	if !check("sub", now.Add(-time.Minute), now.Add(time.Minute)) {
		t.Fatal("有陌生人进来应算")
	}
	if check("other", now.Add(-time.Minute), now.Add(time.Minute)) || check("sub", now.Add(-time.Hour), now.Add(-time.Minute)) {
		t.Fatal("别的服务器、时间段外的不算")
	}
}
