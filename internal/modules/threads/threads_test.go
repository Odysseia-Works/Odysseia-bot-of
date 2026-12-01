package threads

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// snowflakeAt 造一个指定时间的消息 ID。
func snowflakeAt(t time.Time, seq int64) string {
	ms := t.UnixMilli() - 1420070400000
	return strconv.FormatInt(ms<<22|seq, 10)
}

func TestSplitByAge(t *testing.T) {
	now := time.Now()
	var ids []string
	// 150 条新的、3 条 20 天前的、1 条认不出的
	for i := 0; i < 150; i++ {
		ids = append(ids, snowflakeAt(now.Add(-time.Duration(i)*time.Minute), int64(i)))
	}
	for i := 0; i < 3; i++ {
		ids = append(ids, snowflakeAt(now.Add(-20*24*time.Hour), int64(i)))
	}
	ids = append(ids, "abc")
	bulk, single := splitByAge(ids, now)
	if len(bulk) != 2 || len(bulk[0]) != 100 || len(bulk[1]) != 50 {
		t.Fatalf("批量分组不对：%d 批", len(bulk))
	}
	if len(single) != 4 {
		t.Fatalf("逐条应有 4 条，实际 %d", len(single))
	}
	if countOld(ids, now) != 4 {
		t.Fatalf("countOld 不对：%d", countOld(ids, now))
	}
}

func TestSplitByAgeSingleRecentGoesSingle(t *testing.T) {
	now := time.Now()
	// 101 条新的：第二批只剩 1 条，不能批量删，要改逐条
	var ids []string
	for i := 0; i < 101; i++ {
		ids = append(ids, snowflakeAt(now.Add(-time.Hour), int64(i)))
	}
	bulk, single := splitByAge(ids, now)
	if len(bulk) != 1 || len(bulk[0]) != 100 || len(single) != 1 {
		t.Fatalf("bulk=%d single=%d", len(bulk), len(single))
	}
	// 只有 1 条新消息
	bulk, single = splitByAge(ids[:1], now)
	if len(bulk) != 0 || len(single) != 1 {
		t.Fatalf("1 条时应逐条删")
	}
	// 正好在边界附近（13 天 23.5 小时前）应该按逐条删，留出余量
	edge := snowflakeAt(now.Add(-(14*24*time.Hour - 30*time.Minute)), 1)
	_, single = splitByAge([]string{edge, ids[0]}, now)
	if len(single) != 2 {
		t.Fatalf("边界消息应逐条删，实际逐条 %d 条", len(single))
	}
}

func msg(id, author string, opts ...func(*discordgo.Message)) *discordgo.Message {
	m := &discordgo.Message{ID: id, Author: &discordgo.User{ID: author}}
	for _, o := range opts {
		o(m)
	}
	return m
}

func TestPickPurgeAndAuthors(t *testing.T) {
	pinned := func(m *discordgo.Message) { m.Pinned = true }
	bot := func(m *discordgo.Message) { m.Author.Bot = true }
	hook := func(m *discordgo.Message) { m.WebhookID = "w" }
	msgs := []*discordgo.Message{
		msg("10", "a"), msg("9", "b", pinned), msg("8", "actor"), msg("7", "bot", bot),
		msg("6", "a"), msg("5", "c"), msg("4", "h", hook), msg("1", "owner"), // 1 是帖子首楼
	}
	got := pickPurge(msgs, "1", "", 100)
	if len(got) != 6 {
		t.Fatalf("应挑出 6 条（跳过标注和首楼），实际 %d", len(got))
	}
	targets, self, bots := purgeAuthors(got, "actor")
	if strings.Join(targets, ",") != "a,c" || self != 1 || bots != 2 {
		t.Fatalf("targets=%v self=%d bots=%d", targets, self, bots)
	}
	if got := pickPurge(msgs, "1", "", 2); len(got) != 2 {
		t.Fatalf("条数限制不对")
	}
	only := pickPurge(msgs, "1", "a", 100)
	if len(only) != 2 || only[0].ID != "10" || only[1].ID != "6" {
		t.Fatalf("只删某人不对：%v", only)
	}
}

func TestMessageSummary(t *testing.T) {
	m := &discordgo.Message{Content: "  你好\n世界  " + strings.Repeat("长", 100)}
	s := messageSummaryText(m, 10)
	if s != "你好 世界 长长长长…" {
		t.Fatalf("摘要不对：%q", s)
	}
	empty := &discordgo.Message{Attachments: []*discordgo.MessageAttachment{{}}}
	if messageSummaryText(empty, 10) != "[附件 1 个]" {
		t.Fatalf("附件摘要不对：%q", messageSummaryText(empty, 10))
	}
	if messageSummaryText(&discordgo.Message{}, 10) != "（看不到内容）" {
		t.Fatal("空消息摘要不对")
	}
}

func TestDescribePurge(t *testing.T) {
	a := &core.Action{Kind: "purge", ChannelID: "100", Messages: []string{"1", "2", "3"},
		Targets: []string{"a", "b"}, Reason: "刷屏",
		Extra: map[string]string{"member": "", "bots": "1", "self": "0", "old": "0", "preview": "<@a>：甲\n<@b>：乙"}}
	got := strings.Join(describePurge(a), "\n")
	for _, want := range []string{"频道：<#100>", "条数：3 条", "涉及：<@a> <@b>（共 2 人）", "bot / webhook 消息：1 条", "· <@a>：甲", "理由：刷屏"} {
		if !strings.Contains(got, want) {
			t.Errorf("确认卡缺少 %q：\n%s", want, got)
		}
	}
	if strings.Contains(got, "只删") || strings.Contains(got, "你自己") {
		t.Errorf("不该出现的行：\n%s", got)
	}
}

func TestDescribeThreadOps(t *testing.T) {
	cases := []struct {
		a    core.Action
		want []string
	}{
		{core.Action{Kind: "thread_mute", ChannelID: "5", Targets: []string{"9"}, Duration: 24 * time.Hour},
			[]string{"帖子：<#5>", "对象：<@9>", "时长：1 天"}},
		{core.Action{Kind: "thread_mute", ChannelID: "5", Targets: []string{"9"}, Extra: map[string]string{"lift": "1"}},
			[]string{"对象：<@9>", "操作：解除帖内禁言"}},
		{core.Action{Kind: "slowmode", ChannelID: "5", Extra: map[string]string{"seconds": "120"}},
			[]string{"慢速：每人每 2 分钟只能发一条"}},
		{core.Action{Kind: "slowmode", ChannelID: "5", Extra: map[string]string{"seconds": "0"}},
			[]string{"慢速：关闭"}},
		{core.Action{Kind: "thread_rename", ChannelID: "5", Extra: map[string]string{"old": "旧", "name": "新"}},
			[]string{"原名称：旧", "新名称：新"}},
		{core.Action{Kind: "thread_pin", ChannelID: "5", Extra: map[string]string{"pin": "0"}},
			[]string{"操作：取消置顶"}},
		{core.Action{Kind: "thread_kick", ChannelID: "5", Targets: []string{"9"}, Reason: "捣乱"},
			[]string{"对象：<@9>", "理由：捣乱"}},
	}
	for _, c := range cases {
		lines := describeThreadOp(&c.a)
		for _, w := range c.want {
			found := false
			for _, l := range lines {
				if l == w {
					found = true
				}
			}
			if !found {
				t.Errorf("%s 确认卡缺少一行 %q：%v", c.a.Kind, w, lines)
			}
		}
	}
	if l := describeThreadOp(&core.Action{Kind: "thread_mute", ChannelID: "5", Targets: []string{"9"}, Extra: map[string]string{"lift": "1"}}); strings.Contains(strings.Join(l, ""), "时长") {
		t.Errorf("解除禁言不该显示时长：%v", l)
	}
}

func TestDescribeMessageOps(t *testing.T) {
	a := &core.Action{Kind: "delete_message", GuildID: "1", ChannelID: "2", Messages: []string{"3"}, Targets: []string{"4"},
		Extra: map[string]string{"preview": "内容"}}
	got := strings.Join(describeDeleteMessage(a), "\n")
	for _, w := range []string{"对象：<@4>", "消息：https://discord.com/channels/1/2/3", "内容：内容"} {
		if !strings.Contains(got, w) {
			t.Errorf("缺少 %q：%s", w, got)
		}
	}
	p := describeMessagePin(&core.Action{Kind: "message_pin", ChannelID: "2", Messages: []string{"3"}, Extra: map[string]string{"pin": "1"}})
	if p[0] != "操作：标注" {
		t.Errorf("标注卡不对：%v", p)
	}
	r := strings.Join(describeChannelRename(&core.Action{ChannelID: "7", Extra: map[string]string{"old": "a", "name": "b"}}), "\n")
	if r != "频道：<#7>\n原名称：a\n新名称：b" {
		t.Errorf("改名卡不对：%q", r)
	}
}

func TestMuteSetExpiry(t *testing.T) {
	s := newMuteSet()
	now := time.Now()
	s.set("t1", "u1", muteEntry{Until: now.Add(time.Hour), ActionID: "x"})
	s.set("t1", "u2", muteEntry{Until: now.Add(-time.Second)})
	if _, ok := s.active("t1", "u1", now); !ok {
		t.Fatal("未到期应生效")
	}
	if _, ok := s.active("t2", "u1", now); ok {
		t.Fatal("别的帖子不该生效")
	}
	if _, ok := s.active("t1", "u2", now); ok {
		t.Fatal("已到期不该生效")
	}
	// 到期那一刻起就失效
	if _, ok := s.active("t1", "u1", now.Add(time.Hour)); ok {
		t.Fatal("到期时刻应失效")
	}
	s.set("t3", "u", muteEntry{Until: now.Add(time.Minute)})
	if n := s.prune(now.Add(2 * time.Minute)); n != 1 {
		t.Fatalf("prune 应清 1 条，实际 %d", n)
	}
	if len(s.m) != 0 {
		t.Fatalf("清理后应为空：%v", s.m)
	}
	if !muteActive(now.Add(time.Second), now) || muteActive(now, now) {
		t.Fatal("muteActive 边界不对")
	}
}

func TestMuteDB(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	db := st.DB()
	now := time.Now()
	if err := saveMute(ctx, db, muteRow{GuildID: "g", ThreadID: "t", UserID: "u", Until: now.Add(time.Hour), ActionID: "a1"}); err != nil {
		t.Fatal(err)
	}
	// 再禁一次覆盖时长
	if err := saveMute(ctx, db, muteRow{GuildID: "g", ThreadID: "t", UserID: "u", Until: now.Add(2 * time.Hour), ActionID: "a2"}); err != nil {
		t.Fatal(err)
	}
	if err := saveMute(ctx, db, muteRow{GuildID: "g", ThreadID: "t", UserID: "old", Until: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	list, err := loadMutes(ctx, db, now)
	if err != nil || len(list) != 1 || list[0].ActionID != "a2" {
		t.Fatalf("加载不对：%v %v", list, err)
	}
	if n, err := pruneMutes(ctx, db, now); err != nil || n != 1 {
		t.Fatalf("清理不对：%d %v", n, err)
	}
	had, err := deleteMute(ctx, db, "t", "u", now)
	if err != nil || !had {
		t.Fatalf("解除不对：%v %v", had, err)
	}
	had, err = deleteMute(ctx, db, "t", "u", now)
	if err != nil || had {
		t.Fatalf("重复解除应返回 false：%v %v", had, err)
	}
}

func TestRenameWait(t *testing.T) {
	now := time.Now()
	if w := renameWaitFor(nil, time.Time{}, now); w != 0 {
		t.Fatalf("没改过应能直接改：%v", w)
	}
	one := []time.Time{now.Add(-time.Minute)}
	if w := renameWaitFor(one, time.Time{}, now); w != 0 {
		t.Fatalf("改过 1 次还能改：%v", w)
	}
	two := []time.Time{now.Add(-8 * time.Minute), now.Add(-time.Minute)}
	if w := renameWaitFor(two, time.Time{}, now); w != 2*time.Minute {
		t.Fatalf("应等 2 分钟：%v", w)
	}
	// 窗口外的不算
	old := []time.Time{now.Add(-11 * time.Minute), now.Add(-time.Minute)}
	if w := renameWaitFor(old, time.Time{}, now); w != 0 {
		t.Fatalf("10 分钟前的不该算：%v", w)
	}
	// Discord 说的限速时间更长时以它为准
	if w := renameWaitFor(one, now.Add(5*time.Minute), now); w != 5*time.Minute {
		t.Fatalf("应以限速时间为准：%v", w)
	}

	tr := &renameTracker{hist: map[string][]time.Time{}, blocked: map[string]time.Time{}}
	tr.record("c", now.Add(-3*time.Minute))
	tr.record("c", now.Add(-2*time.Minute))
	if w := tr.wait("c", now); w != 7*time.Minute {
		t.Fatalf("tracker 等待不对：%v", w)
	}
	if w := tr.wait("other", now); w != 0 {
		t.Fatalf("别的频道不受影响：%v", w)
	}
}

func TestFormatWait(t *testing.T) {
	cases := map[time.Duration]string{
		0:                              "0 秒",
		1500 * time.Millisecond:        "2 秒",
		45 * time.Second:               "45 秒",
		5 * time.Minute:                "5 分钟",
		7*time.Minute + 30*time.Second: "7 分 30 秒",
		9*time.Minute + 59*time.Second + time.Millisecond: "10 分钟",
	}
	for d, want := range cases {
		if got := formatWait(d); got != want {
			t.Errorf("formatWait(%v)=%q，应为 %q", d, got, want)
		}
	}
	if !strings.Contains(renameWaitMessage(2*time.Minute), "10 分钟内最多改 2 次") {
		t.Error("改名限速说明不对")
	}
}

func TestAuditReasonText(t *testing.T) {
	a := &core.Action{ID: "abc", ActorID: "42", Reason: "刷屏"}
	if got := auditReasonText(a); got != "操作编号 abc 发起人 42 理由：刷屏" {
		t.Fatalf("审计原因不对：%q", got)
	}
	a.Extra = map[string]string{"approver": "7"}
	if got := auditReasonText(a); got != "操作编号 abc 发起人 42 批准人 7 理由：刷屏" {
		t.Fatalf("审计原因不对：%q", got)
	}
}

func TestPinFlags(t *testing.T) {
	cur := discordgo.ChannelFlagRequireTag
	on := pinFlags(cur, true)
	if on&discordgo.ChannelFlagPinned == 0 || on&discordgo.ChannelFlagRequireTag == 0 {
		t.Fatal("置顶要保留别的标记")
	}
	if off := pinFlags(on, false); off != cur {
		t.Fatal("取消置顶不对")
	}
}

// 所有动作都要注册，并且都是配置里认识的动作名。
func TestHandlersRegistered(t *testing.T) {
	kinds := append([]string{"delete_message", "purge", "message_pin", "channel_rename"}, threadKinds...)
	for _, k := range kinds {
		if !config.KnownAction(k) {
			t.Errorf("%s 不在 config/actions.go 里", k)
		}
		if _, ok := core.HandlerFor(k); !ok {
			t.Errorf("%s 没注册", k)
		}
	}
	for sub, k := range threadSubKinds {
		if _, ok := core.HandlerFor(k); !ok {
			t.Errorf("子命令 %s 对应的 %s 没注册", sub, k)
		}
	}
}

// 命令定义：管理命令不能设默认权限（帖主要能用），子命令都要有处理。
func TestCommands(t *testing.T) {
	cmds := New().Commands()
	for _, c := range cmds {
		if c.DefaultMemberPermissions != nil {
			t.Errorf("%s 不该设 DefaultMemberPermissions", c.Name)
		}
		if c.Name == cmdThread {
			for _, o := range c.Options {
				if _, ok := threadSubKinds[o.Name]; !ok {
					t.Errorf("子命令 %s 没有对应动作", o.Name)
				}
			}
			if len(c.Options) != len(threadSubKinds) {
				t.Errorf("子命令数量对不上")
			}
		}
	}
}

// 右键「子区禁言/解除」：没被禁言 → 禁言；正在禁言 → 解除；禁言到期后 → 又是禁言。
func TestMuteToggle(t *testing.T) {
	s := newMuteSet()
	now := time.Now()
	if muteToggleLift(s, "th", "u", now) {
		t.Fatal("没被禁言时应该是禁言")
	}
	s.set("th", "u", muteEntry{Until: now.Add(time.Hour), ActionID: "a"})
	if !muteToggleLift(s, "th", "u", now) {
		t.Fatal("正在禁言时应该是解除")
	}
	if muteToggleLift(s, "other", "u", now) || muteToggleLift(s, "th", "v", now) {
		t.Fatal("别的帖子、别的人不受影响")
	}
	if muteToggleLift(s, "th", "u", now.Add(2*time.Hour)) {
		t.Fatal("到期后应该又是禁言")
	}
}

// 用户右键只剩一条「子区禁言/解除」，/帖子 里没有禁言、解除禁言。
func TestMuteEntryPoints(t *testing.T) {
	users := 0
	for _, c := range New().Commands() {
		if c.Type == discordgo.UserApplicationCommand {
			users++
			if c.Name != "子区禁言/解除" {
				t.Errorf("多了用户右键 %q", c.Name)
			}
		}
		if c.Name == cmdThread {
			for _, o := range c.Options {
				if o.Name == "禁言" || o.Name == "解除禁言" {
					t.Errorf("/帖子 不该再有 %s", o.Name)
				}
			}
		}
	}
	if users != 1 {
		t.Errorf("用户右键应为 1 条，实际 %d", users)
	}
}
