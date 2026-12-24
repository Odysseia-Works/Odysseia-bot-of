package invitelog

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	guildA  = "1000000000000000001"
	joinCh  = "1000000000000000011"
	leaveCh = "1000000000000000012"
	userA   = "100000000000000001"
	userB   = "100000000000000002"
	userC   = "100000000000000003"
	alice   = "100000000000000101"
	bob     = "100000000000000102"
)

var t0 = time.Unix(1_800_000_000, 0)

func inv(code string, uses int, inviter, name string) inviteInfo {
	return inviteInfo{Code: code, Uses: uses, InviterID: inviter, InviterName: name}
}

func snap(vanityUses int, list ...inviteInfo) snapshot {
	s := snapshot{Invites: map[string]inviteInfo{}, VanityCode: "home", VanityUses: vanityUses}
	for _, i := range list {
		s.Invites[i.Code] = i
	}
	return s
}

// ---- 对账 ----

func TestTrackerSingleJoin(t *testing.T) {
	var tr tracker
	tr.observe(snap(10, inv("aaa", 3, alice, "Alice"), inv("bbb", 0, bob, "Bob")), t0)
	if got := tr.claim(1, t0); got[0].Source != srcUnknown {
		t.Fatalf("刚打底不该对上任何链接：%+v", got)
	}
	tr.observe(snap(10, inv("aaa", 4, alice, "Alice"), inv("bbb", 0, bob, "Bob")), t0)
	got := tr.claim(1, t0)
	if len(got) != 1 || got[0].Source != srcInvite || got[0].Code != "aaa" || got[0].InviterID != alice || got[0].Guess {
		t.Fatalf("应该对上 aaa：%+v", got)
	}
	// 专属链接
	tr.observe(snap(11, inv("aaa", 4, alice, "Alice"), inv("bbb", 0, bob, "Bob")), t0)
	got = tr.claim(1, t0)
	if got[0].Source != srcVanity || got[0].Code != "home" || got[0].VanityUses != 11 || got[0].Guess {
		t.Fatalf("应该对上专属链接：%+v", got)
	}
	// 什么都没涨
	tr.observe(snap(11, inv("aaa", 4, alice, "Alice"), inv("bbb", 0, bob, "Bob")), t0)
	if got = tr.claim(1, t0); got[0].Source != srcUnknown {
		t.Fatalf("没涨应该是 unknown：%+v", got)
	}
}

func TestTrackerNewInviteSeenFirstTime(t *testing.T) {
	var tr tracker
	tr.observe(snap(0), t0)
	// 上次还没有的链接，这次出现且已经用了 1 次
	tr.observe(snap(0, inv("new", 1, alice, "Alice")), t0)
	if got := tr.claim(1, t0); got[0].Code != "new" || got[0].Guess {
		t.Fatalf("新链接应该对上：%+v", got)
	}
}

func TestTrackerSameCodeBatch(t *testing.T) {
	var tr tracker
	tr.observe(snap(0, inv("aaa", 0, alice, "Alice")), t0)
	tr.observe(snap(0, inv("aaa", 3, alice, "Alice")), t0)
	got := tr.claim(3, t0)
	for _, h := range got {
		if h.Code != "aaa" || h.Guess {
			t.Fatalf("三个人都用同一个链接，不算猜：%+v", got)
		}
	}
}

func TestTrackerMixedBatchIsGuess(t *testing.T) {
	var tr tracker
	tr.observe(snap(5, inv("aaa", 0, alice, "Alice")), t0)
	tr.observe(snap(6, inv("aaa", 1, alice, "Alice")), t0)
	got := tr.claim(2, t0)
	codes := map[string]bool{}
	for _, h := range got {
		codes[h.key()] = true
		if !h.Guess {
			t.Errorf("两个人用了不同的链接，分不清，应该标成猜的：%+v", h)
		}
	}
	if len(codes) != 2 {
		t.Fatalf("两个链接各配一个人：%+v", got)
	}
}

func TestTrackerLeftoverCarriesAndExpires(t *testing.T) {
	var tr tracker
	tr.observe(snap(0, inv("aaa", 0, alice, "Alice"), inv("bbb", 0, bob, "Bob")), t0)
	// 列表里涨了两个链接，但只收到一个人的进服事件
	tr.observe(snap(0, inv("aaa", 1, alice, "Alice"), inv("bbb", 1, bob, "Bob")), t0)
	first := tr.claim(1, t0)
	if !first[0].Guess {
		t.Fatalf("两个候选只来一个人，是猜的：%+v", first)
	}
	// 第二个人的事件几秒后到，列表没再变：用剩下的那个，仍然算猜的
	tr.observe(snap(0, inv("aaa", 1, alice, "Alice"), inv("bbb", 1, bob, "Bob")), t0.Add(3*time.Second))
	second := tr.claim(1, t0.Add(3*time.Second))
	if second[0].Source != srcInvite || second[0].Code == first[0].Code || !second[0].Guess {
		t.Fatalf("应该用剩下的那个链接：%+v（第一个是 %+v）", second, first)
	}
	// 剩下的过了有效期就作废
	tr.observe(snap(0, inv("aaa", 2, alice, "Alice"), inv("bbb", 1, bob, "Bob")), t0.Add(10*time.Second))
	if got := tr.claim(1, t0.Add(10*time.Second+unitTTL+time.Second)); got[0].Source != srcUnknown {
		t.Fatalf("过期的不该再配：%+v", got)
	}
}

func TestTrackerUsedUpInviteVanishes(t *testing.T) {
	var tr tracker
	tr.observe(snap(0), t0)
	// 收到「邀请创建」：只能用一次的链接
	tr.add(inviteInfo{Code: "once", MaxUses: 1, InviterID: alice, InviterName: "Alice"})
	// 有人进服，列表里它已经没了（用完被删）
	tr.observe(snap(0), t0)
	got := tr.claim(1, t0)
	if got[0].Source != srcInvite || got[0].Code != "once" || got[0].InviterID != alice {
		t.Fatalf("用完消失的链接应该对上：%+v", got)
	}
	// 不限次数的链接消失（被撤销）、已到期的限次链接消失，都不算
	tr.add(inviteInfo{Code: "revoked", InviterID: bob})
	tr.add(inviteInfo{Code: "expired", MaxUses: 1, InviterID: bob, ExpiresAt: t0.Add(-time.Minute)})
	tr.observe(snap(0), t0)
	if got = tr.claim(1, t0); got[0].Source != srcUnknown {
		t.Fatalf("撤销、到期的链接不该对上：%+v", got)
	}
	// 次数涨了的优先于消失的
	tr.add(inviteInfo{Code: "once2", MaxUses: 1, InviterID: bob})
	tr.observe(snap(1), t0)
	if got = tr.claim(1, t0); got[0].Source != srcVanity || got[0].Guess {
		t.Fatalf("应该优先用次数涨了的专属链接：%+v", got)
	}
}

func TestTrackerVanityReadFailureKeepsCount(t *testing.T) {
	var tr tracker
	tr.observe(snap(7), t0)
	miss := snapshot{Invites: map[string]inviteInfo{}} // 这次专属链接没读到
	tr.observe(miss, t0)
	if got := tr.claim(1, t0); got[0].Source != srcUnknown {
		t.Fatalf("没读到不该算涨：%+v", got)
	}
	tr.observe(snap(8), t0)
	if got := tr.claim(1, t0); got[0].Source != srcVanity {
		t.Fatalf("下次读到应该接着上次的数算：%+v", got)
	}
}

// ---- 数据库 ----

func openStore(t *testing.T) *logStore {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &logStore{db: st.DB()}
	if err := s.init(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRecordJoinCountsAndTotals(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	h := hit{Source: srcInvite, Code: "aaa", InviterID: alice, InviterName: "Alice"}
	rec, err := s.recordJoin(ctx, guildA, userA, t0, h, []string{"aaa"})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Count != 1 || !rec.First.Equal(t0) || !rec.Prev.IsZero() || !rec.HasTotal || rec.Total != 1 {
		t.Fatalf("第一次进服：%+v", rec)
	}
	// 同一条事件来两次不重复算
	rec, _ = s.recordJoin(ctx, guildA, userA, t0, h, nil)
	if rec.Count != 1 || rec.Total != 1 {
		t.Fatalf("重复事件不该重复算：%+v", rec)
	}
	// 退了再进：次数 +1，邀请人不重复加
	t1 := t0.Add(time.Hour)
	rec, _ = s.recordJoin(ctx, guildA, userA, t1, h, nil)
	if rec.Count != 2 || !rec.First.Equal(t0) || !rec.Prev.Equal(t0) || rec.Total != 1 {
		t.Fatalf("第二次进服：%+v", rec)
	}
	// 另一个人第一次进：邀请人 +1
	rec, _ = s.recordJoin(ctx, guildA, userB, t1, h, nil)
	if rec.Count != 1 || rec.Total != 2 {
		t.Fatalf("另一个人：%+v", rec)
	}
	// 专属链接、没对上的不带累计数
	rec, _ = s.recordJoin(ctx, guildA, userC, t1, hit{Source: srcVanity, Code: "home"}, nil)
	if rec.HasTotal || rec.Count != 1 {
		t.Fatalf("专属链接：%+v", rec)
	}
}

func TestInviterStartsFromImportedBase(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	for code, total := range map[string]int{"old1": 120, "old2": 340, "other": 9999} {
		if _, err := s.db.Exec(`INSERT INTO invitelog_code_base(guild_id,code,inviter_name,total) VALUES(?,?,?,?)`, guildA, code, "x", total); err != nil {
			t.Fatal(err)
		}
	}
	// 邀请人名下有 old1、old2 两个链接，这次用的是 old1：从两个里最大的底数起步
	h := hit{Source: srcInvite, Code: "old1", InviterID: alice, InviterName: "Alice"}
	rec, err := s.recordJoin(ctx, guildA, userA, t0, h, []string{"old1", "old2"})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Total != 341 {
		t.Fatalf("应该从 340 起步加 1，得到 %d", rec.Total)
	}
	rec, _ = s.recordJoin(ctx, guildA, userB, t0, h, []string{"old1", "old2"})
	if rec.Total != 342 {
		t.Fatalf("之后接着往上加，得到 %d", rec.Total)
	}
}

func TestRecordLeave(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	rec, err := s.recordLeave(ctx, guildA, userA, t0)
	if err != nil || rec.Found {
		t.Fatalf("没有进服记录：%+v %v", rec, err)
	}
	h := hit{Source: srcInvite, Code: "aaa", InviterID: alice, InviterName: "Alice"}
	s.recordJoin(ctx, guildA, userA, t0, h, nil)
	s.recordJoin(ctx, guildA, userA, t0.Add(time.Hour), hit{Source: srcVanity, Code: "home"}, nil)
	rec, err = s.recordLeave(ctx, guildA, userA, t0.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Found || rec.Count != 2 || !rec.First.Equal(t0) || !rec.Prev.Equal(t0) || !rec.JoinedAt.Equal(t0.Add(time.Hour)) || rec.Source != srcVanity || rec.HasTotal {
		t.Fatalf("退服记录不对：%+v", rec)
	}
	var left int64
	s.db.QueryRow(`SELECT left_at FROM invitelog_joins WHERE guild_id=? AND user_id=? ORDER BY joined_at DESC LIMIT 1`, guildA, userA).Scan(&left)
	if left != t0.Add(3*time.Hour).Unix() {
		t.Errorf("最近一次进服应该标上离开时间，得到 %d", left)
	}
	// 通过邀请进来的人离开：带邀请人现在的累计数
	s.recordJoin(ctx, guildA, userB, t0, h, nil)
	rec, _ = s.recordLeave(ctx, guildA, userB, t0.Add(time.Minute))
	if rec.Source != srcInvite || rec.InviterName != "Alice" || !rec.HasTotal || rec.Total != 2 {
		t.Fatalf("邀请进来的人离开：%+v", rec)
	}
	// 导入的历史记录只有链接和当时的名字：用导入的历史底数
	s.db.Exec(`INSERT INTO invitelog_code_base(guild_id,code,inviter_name,total) VALUES(?,?,?,?)`, guildA, "old", "老邀请人", 77)
	s.db.Exec(`INSERT INTO invitelog_joins(guild_id,user_id,joined_at,source,code,inviter_name,imported) VALUES(?,?,?,?,?,?,1)`, guildA, userC, t0.Unix(), srcInvite, "old", "老邀请人")
	rec, _ = s.recordLeave(ctx, guildA, userC, t0.Add(time.Minute))
	if rec.InviterName != "老邀请人" || !rec.HasTotal || rec.Total != 77 {
		t.Fatalf("导入的记录离开：%+v", rec)
	}
}

// ---- 文字 ----

func TestTexts(t *testing.T) {
	h := hit{Source: srcInvite, Code: "aaa", InviterName: "A*lice"}
	got := joinText(userA, "new_user", t0, h, joinRecord{Count: 1, First: t0, Total: 12, HasTotal: true})
	want := "<@" + userA + ">**（new\\_user）** 已加入！\n" +
		"加入日期：<t:1800000000:f>，首次加入：<t:1800000000:f>，上一次加入：**无**，加入次数：**1**。\n" +
		"被**A\\*lice**（总邀请人数：**12**）通过链接**aaa**邀请。"
	if got != want {
		t.Errorf("进服播报不对：\n%s\n应为：\n%s", got, want)
	}
	got = joinText(userA, "u", t0, hit{Source: srcVanity, Code: "home", VanityUses: 9, Guess: true}, joinRecord{Count: 2, First: t0.Add(-time.Hour), Prev: t0.Add(-time.Hour)})
	if !strings.Contains(got, "通过服务器专属链接**home**加入（这个链接累计用了 **9** 次）。（同一时间有多人进服，链接可能配错了人）") ||
		!strings.Contains(got, "上一次加入：<t:1799996400:f>，加入次数：**2**") {
		t.Errorf("专属链接播报不对：\n%s", got)
	}
	if got = joinText(userA, "u", t0, hit{Source: srcUnknown}, joinRecord{Count: 1, First: t0}); !strings.HasSuffix(got, "没查到是通过哪个链接加入的。") {
		t.Errorf("没对上的播报不对：\n%s", got)
	}
	got = leaveText(userA, "u", t0.Add(26*time.Hour), leaveRecord{Found: true, JoinedAt: t0, First: t0, Count: 1, Source: srcInvite, Code: "aaa", InviterName: "Alice", Total: 3, HasTotal: true})
	want = "<@" + userA + ">**（u）** 已离开！\n" +
		"加入日期：<t:1800000000:f>，首次加入：<t:1800000000:f>，上一次加入：**无**，本次加入时长：**1 天 2 小时**，加入次数：**1**。\n" +
		"被**Alice**（总邀请人数：**3**）通过链接**aaa**邀请。"
	if got != want {
		t.Errorf("退服播报不对：\n%s\n应为：\n%s", got, want)
	}
	if got = leaveText(userA, "u", t0, leaveRecord{}); !strings.HasSuffix(got, "没有这位成员的进服记录。") {
		t.Errorf("没记录的退服播报不对：\n%s", got)
	}
}

// 名字里的提及写法、表情写法要转义成普通文字，不能显示成身份组、频道、@everyone 的样子。
func TestPlainEscapesMentions(t *testing.T) {
	cases := []struct{ in, want string }{
		{"<@&123>", `\<\@&123\>`},
		{"<@123>", `\<\@123\>`},
		{"<#123>", `\<\#123\>`},
		{"@everyone", `\@everyone`},
		{"<:a:123>", `\<:a:123\>`},
		{"a<b>c@d", `a\<b\>c\@d`},
		{"普通名字", "普通名字"},
	}
	for _, c := range cases {
		if got := plain(c.in); got != c.want {
			t.Errorf("plain(%q) = %q，应该是 %q", c.in, got, c.want)
		}
	}
	if got := head("1", "<@&9>", "已加入"); got != `<@1>**（\<\@&9\>）** 已加入！` {
		t.Errorf("%s", got)
	}
}

func TestStay(t *testing.T) {
	cases := map[time.Duration]string{
		0:                                  "不到 1 秒",
		5 * time.Second:                    "5 秒",
		90 * time.Second:                   "1 分钟 30 秒",
		3*time.Hour + 4*time.Minute:        "3 小时 4 分钟",
		50*time.Hour + 59*time.Minute:      "2 天 2 小时",
		400 * 24 * time.Hour:               "1 年 35 天",
		-time.Second:                       "不到 1 秒",
		24*time.Hour + 30*time.Second:      "1 天 30 秒",
		365*24*time.Hour + 2*time.Hour + 1: "1 年 2 小时",
	}
	for d, want := range cases {
		if got := stay(d); got != want {
			t.Errorf("stay(%v)=%q，应为 %q", d, got, want)
		}
	}
}

func TestPack(t *testing.T) {
	got := pack([]string{"aaaa", "bbbb", "cccc"}, 10)
	if len(got) != 2 || got[0] != "aaaa\n\nbbbb" || got[1] != "cccc" {
		t.Errorf("拼消息不对：%q", got)
	}
	if got = pack(nil, 10); len(got) != 0 {
		t.Errorf("没有内容不该出消息：%q", got)
	}
}

// ---- 整条流程 ----

type fakeSide struct {
	snaps []snapshot // 每读一次用掉一个，用完了就一直返回最后一个
	err   error
	reads int
	sent  map[string][]string
}

func (f *fakeSide) snapshot(context.Context, string) (snapshot, error) {
	f.reads++
	if f.err != nil {
		return snapshot{}, f.err
	}
	s := f.snaps[0]
	if len(f.snaps) > 1 {
		f.snaps = f.snaps[1:]
	}
	// 每次给一份新的，和真接口一样（tracker 会往自己那份里记新建的链接）
	out := snapshot{Invites: map[string]inviteInfo{}, VanityCode: s.VanityCode, VanityUses: s.VanityUses}
	for k, v := range s.Invites {
		out.Invites[k] = v
	}
	return out, nil
}

func (f *fakeSide) send(ch, content string) error {
	if f.sent == nil {
		f.sent = map[string][]string{}
	}
	f.sent[ch] = append(f.sent[ch], content)
	return nil
}

type nopLog struct{}

func (nopLog) Warn(string, ...any) {}
func (nopLog) Info(string, ...any) {}

func newTestWorker(t *testing.T, side *fakeSide, silent bool) *worker {
	w := newWorker(config.InviteLogGuild{Guild: guildA, JoinChannel: joinCh, LeaveChannel: leaveCh, Silent: silent}, side, openStore(t), nopLog{})
	w.now = func() time.Time { return t0 }
	w.retries = nil
	return w
}

func TestWorkerJoinThenLeave(t *testing.T) {
	ctx := context.Background()
	side := &fakeSide{snaps: []snapshot{
		snap(0, inv("aaa", 0, alice, "Alice")),
		snap(0, inv("aaa", 1, alice, "Alice")),
	}}
	w := newTestWorker(t, side, false)
	w.baseline(ctx)
	// 进来几秒就走：同一批里先进后出
	w.process(ctx, []event{
		{kind: evJoin, userID: userA, username: "ua", at: t0},
		{kind: evLeave, userID: userA, username: "ua", at: t0.Add(5 * time.Second)},
	})
	if side.reads != 2 {
		t.Errorf("一批只读一次邀请列表（加上打底共 2 次），实际 %d", side.reads)
	}
	if len(side.sent[joinCh]) != 1 || !strings.Contains(side.sent[joinCh][0], "被**Alice**（总邀请人数：**1**）通过链接**aaa**邀请。") {
		t.Fatalf("进服播报不对：%q", side.sent[joinCh])
	}
	if len(side.sent[leaveCh]) != 1 || !strings.Contains(side.sent[leaveCh][0], "本次加入时长：**5 秒**") ||
		!strings.Contains(side.sent[leaveCh][0], "通过链接**aaa**邀请") {
		t.Fatalf("退服播报不对：%q", side.sent[leaveCh])
	}
}

func TestWorkerBatchPacksMessagesAndSkipsBots(t *testing.T) {
	ctx := context.Background()
	side := &fakeSide{snaps: []snapshot{snap(0), snap(2)}}
	w := newTestWorker(t, side, false)
	w.baseline(ctx)
	w.process(ctx, []event{
		{kind: evJoin, userID: userA, username: "ua", at: t0},
		{kind: evJoin, userID: userC, username: "robot", bot: true, at: t0},
		{kind: evJoin, userID: userB, username: "ub", at: t0},
	})
	if len(side.sent[joinCh]) != 1 {
		t.Fatalf("三条应该拼成一条消息：%q", side.sent[joinCh])
	}
	msg := side.sent[joinCh][0]
	if strings.Count(msg, "通过服务器专属链接**home**加入") != 2 || strings.Count(msg, "这是机器人，由管理员添加。") != 1 {
		t.Errorf("两个人走专属链接、机器人不占名额：\n%s", msg)
	}
}

func TestWorkerInviteCreateThenUsedUp(t *testing.T) {
	ctx := context.Background()
	side := &fakeSide{snaps: []snapshot{snap(0)}}
	w := newTestWorker(t, side, false)
	w.baseline(ctx)
	w.process(ctx, []event{
		{kind: evInvite, inv: inviteInfo{Code: "once", MaxUses: 1, InviterID: bob, InviterName: "Bob"}},
		{kind: evJoin, userID: userA, username: "ua", at: t0},
	})
	if len(side.sent[joinCh]) != 1 || !strings.Contains(side.sent[joinCh][0], "被**Bob**（总邀请人数：**1**）通过链接**once**邀请。") {
		t.Fatalf("只用一次的链接应该对上：%q", side.sent[joinCh])
	}
}

func TestWorkerSilentRecordsOnly(t *testing.T) {
	ctx := context.Background()
	side := &fakeSide{snaps: []snapshot{snap(0), snap(1)}}
	w := newTestWorker(t, side, true)
	w.baseline(ctx)
	w.process(ctx, []event{{kind: evJoin, userID: userA, username: "ua", at: t0}})
	if len(side.sent) != 0 {
		t.Fatalf("silent 不该发消息：%v", side.sent)
	}
	var n int
	w.st.db.QueryRow(`SELECT COUNT(*) FROM invitelog_joins WHERE source='vanity'`).Scan(&n)
	if n != 1 {
		t.Errorf("silent 也要记录，记了 %d 条", n)
	}
}

func TestWorkerSnapshotFailure(t *testing.T) {
	ctx := context.Background()
	side := &fakeSide{snaps: []snapshot{snap(0)}}
	w := newTestWorker(t, side, false)
	w.baseline(ctx)
	side.err = errors.New("boom")
	w.process(ctx, []event{{kind: evJoin, userID: userA, username: "ua", at: t0}})
	if len(side.sent[joinCh]) != 1 || !strings.Contains(side.sent[joinCh][0], "没查到是通过哪个链接加入的。") {
		t.Fatalf("读不到邀请列表时照常播报，只是没对上：%q", side.sent[joinCh])
	}
	// 恢复后第一次只能重新打底（中间涨的分不清是谁的），再下一次才对得上
	side.err = nil
	side.snaps = []snapshot{snap(5), snap(6)}
	w.process(ctx, []event{{kind: evJoin, userID: userB, username: "ub", at: t0}})
	if !strings.Contains(side.sent[joinCh][1], "没查到是通过哪个链接加入的。") {
		t.Errorf("重新打底的那一批不该乱配：%q", side.sent[joinCh][1])
	}
	w.process(ctx, []event{{kind: evJoin, userID: userC, username: "uc", at: t0}})
	if !strings.Contains(side.sent[joinCh][2], "通过服务器专属链接**home**加入") {
		t.Errorf("打底之后应该对得上：%q", side.sent[joinCh][2])
	}
}

func TestWorkerRunCollectsBatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	side := &fakeSide{snaps: []snapshot{snap(0), snap(2)}}
	w := newTestWorker(t, side, false)
	w.settle = 150 * time.Millisecond
	done := make(chan struct{})
	go func() { w.run(ctx); close(done) }()
	w.push(event{kind: evJoin, userID: userA, username: "ua", at: t0})
	w.push(event{kind: evJoin, userID: userB, username: "ub", at: t0})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		w.st.db.QueryRow(`SELECT COUNT(*) FROM invitelog_joins`).Scan(&n)
		if n == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if side.reads != 2 {
		t.Errorf("前后脚进来的两个人应该并成一批只读一次（加打底共 2 次），实际 %d", side.reads)
	}
}

func TestWorkerRetriesWhenCountLags(t *testing.T) {
	ctx := context.Background()
	// 专属链接的次数晚了一拍才涨：第一次读没变，再读才 +1
	side := &fakeSide{snaps: []snapshot{snap(5), snap(5), snap(6)}}
	w := newTestWorker(t, side, false)
	w.retries = []time.Duration{time.Millisecond, time.Millisecond}
	w.baseline(ctx)
	w.process(ctx, []event{{kind: evJoin, userID: userA, username: "ua", at: t0}})
	if side.reads != 3 {
		t.Errorf("对上了就不用再读：应读 3 次（打底 1 + 进服 2），实际 %d", side.reads)
	}
	if len(side.sent[joinCh]) != 1 || !strings.Contains(side.sent[joinCh][0], "通过服务器专属链接**home**加入") ||
		strings.Contains(side.sent[joinCh][0], "可能配错") {
		t.Fatalf("晚涨的次数应该对上：%q", side.sent[joinCh])
	}
	// 一直没涨：读满次数后照实写没查到
	side.snaps = []snapshot{snap(6)}
	side.reads = 0
	w.process(ctx, []event{{kind: evJoin, userID: userB, username: "ub", at: t0}})
	if side.reads != 3 || !strings.Contains(side.sent[joinCh][1], "没查到是通过哪个链接加入的。") {
		t.Errorf("读了 %d 次：%q", side.reads, side.sent[joinCh][1])
	}
}
