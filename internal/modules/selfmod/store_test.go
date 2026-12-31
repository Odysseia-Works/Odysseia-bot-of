package selfmod

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func openDB(t *testing.T) *db {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &db{db: st.DB()}
}

func TestVoteRoundTrip(t *testing.T) {
	s, ctx := openDB(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	v := &Vote{ID: voteID("g", "m", typeSerious), GuildID: "g", ChannelID: "c", TargetChannelID: "tc", TargetMessageID: "m", TargetUserID: "u",
		Type: typeSerious, InitiatorID: "a", Initiators: []string{"a"}, StartAt: now, EndAt: now.Add(voteDuration), Status: statusActive,
		TargetExists: true, EarlyDelete: true, OriginalDesc: "描述", SeriousBase: 15, InitialPrev: 2}
	if err := s.insertVote(ctx, v); err != nil {
		t.Fatal(err)
	}
	if err := s.insertVote(ctx, v); err == nil {
		t.Error("同一条消息同类投票不能建两次")
	}
	got, err := s.vote(ctx, v.ID)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.SeriousBase != 15 || got.InitialPrev != 2 || !got.EarlyDelete || got.OriginalDesc != "描述" || !got.EndAt.Equal(v.EndAt) || !got.TargetExists {
		t.Errorf("读回不对：%+v", got)
	}
	if err := s.addInitiator(ctx, got, "b"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.vote(ctx, v.ID)
	if strings.Join(got.Initiators, ",") != "a,b" {
		t.Errorf("合并发起人：%v", got.Initiators)
	}
	// 状态流转：进行中 → 结束，结束的不在进行中列表里
	list, _ := s.activeVotes(ctx)
	if len(list) != 1 {
		t.Fatalf("进行中 %d", len(list))
	}
	got.Status, got.Executed, got.MutedMinutes, got.MuteEndAt = statusCompleted, true, 360, now.Add(6*time.Hour)
	if err := s.saveVote(ctx, got); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.activeVotes(ctx); len(list) != 0 {
		t.Error("结束的投票不应再数票")
	}
	got, _ = s.vote(ctx, v.ID)
	if !got.Executed || got.MutedMinutes != 360 || !got.MuteEndAt.Equal(now.Add(6*time.Hour)) {
		t.Errorf("保存后读回：%+v", got)
	}
	if v, _ := s.vote(ctx, "nope"); v != nil {
		t.Error("不存在应返回 nil")
	}
}

func TestUsageBlacklistSerious(t *testing.T) {
	s, ctx := openDB(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	if last, _ := s.lastUsed(ctx, "g", "u", typeMute); !last.IsZero() {
		t.Error("没用过")
	}
	_ = s.setUsed(ctx, "g", "u", typeMute, now)
	_ = s.setUsed(ctx, "g", "u", typeMute, now.Add(-time.Hour)) // 旧的不覆盖新的
	if last, _ := s.lastUsed(ctx, "g", "u", typeMute); !last.Equal(now) {
		t.Errorf("最后使用 %v", last)
	}
	if last, _ := s.lastUsed(ctx, "g", "u", typeDelete); !last.IsZero() {
		t.Error("不同类型分开算")
	}

	_ = s.ban(ctx, "g", banEntry{UserID: "p", BannedAt: now, BannedBy: "x"})
	_ = s.ban(ctx, "g", banEntry{UserID: "t", BannedAt: now, ExpiresAt: now.Add(time.Hour), Reason: "刷票"})
	if e, _ := s.banned(ctx, "g", "p", now.Add(1000*time.Hour)); e == nil {
		t.Error("永久黑名单")
	}
	if e, _ := s.banned(ctx, "g", "t", now); e == nil || e.Reason != "刷票" {
		t.Error("没到期应在黑名单里")
	}
	if e, _ := s.banned(ctx, "g", "t", now.Add(2*time.Hour)); e != nil {
		t.Error("到期了不算")
	}
	if n, _ := s.cleanBlacklist(ctx, "g", now.Add(2*time.Hour)); n != 1 {
		t.Errorf("清理过期 %d", n)
	}
	if ok, _ := s.unban(ctx, "g", "p"); !ok {
		t.Error("移除")
	}
	if ok, _ := s.unban(ctx, "g", "p"); ok {
		t.Error("移除两次")
	}

	_ = s.addSerious(ctx, "v1", "g", "u", now.Add(-14*24*time.Hour))
	_ = s.addSerious(ctx, "v1", "g", "u", now) // 同一次投票只算一次
	_ = s.addSerious(ctx, "v2", "g", "u", now.Add(-16*24*time.Hour))
	_ = s.addSerious(ctx, "v3", "g", "u", now.Add(-time.Hour))
	if n, _ := s.seriousCount(ctx, "g", "u", "", now); n != 2 {
		t.Errorf("近 15 天 %d 次，应为 2", n)
	}
	if n, _ := s.seriousCount(ctx, "g", "u", "v3", now); n != 1 {
		t.Errorf("不算当前投票 %d，应为 1", n)
	}
}

func TestMuteRows(t *testing.T) {
	s, ctx := openDB(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	a := &muteRow{VoteID: "a", GuildID: "g", UserID: "u", ChannelID: "c", EndAt: now.Add(10 * time.Minute), HadPrev: true, PrevAllow: 8, PrevDeny: 16, Status: statusActive}
	_ = s.saveMute(ctx, a)
	other, _ := s.otherActiveMute(ctx, "g", "u", "c", "b")
	if other == nil || !other.HadPrev || other.PrevDeny != 16 {
		t.Fatalf("应找到同频道的另一条禁言：%+v", other)
	}
	if o, _ := s.otherActiveMute(ctx, "g", "u", "c", "a"); o != nil {
		t.Error("不算自己")
	}
	if due, _ := s.dueMutes(ctx, now); len(due) != 0 {
		t.Error("没到期")
	}
	due, _ := s.dueMutes(ctx, now.Add(11*time.Minute))
	if len(due) != 1 {
		t.Fatal("到期了")
	}
	_ = s.finishMute(ctx, "a", "lifted", "", 0)
	if due, _ := s.dueMutes(ctx, now.Add(time.Hour)); len(due) != 0 {
		t.Error("解除后不再处理")
	}
}

func TestImportTPB(t *testing.T) {
	s, ctx := openDB(t), context.Background()
	dir := t.TempDir()
	votes := `{
 "g1_m1_mute": {"guildId":"g1","channelId":"c","targetChannelId":"tc","targetMessageId":"m1","targetUserId":"u","type":"mute","initiatorId":"a",
   "initiators":["a"],"startTime":"2026-11-20T10:00:00.000Z","endTime":"2026-11-20T10:10:00.000Z","status":"active","currentReactionCount":3,
   "voteAnnouncementMessageId":"ann","voteAnnouncementChannelId":"c","executedActions":[{"type":"mute","duration":10,"timestamp":"2026-11-20T10:05:00.000Z"}],
   "muteStatus":"active","muteChannelId":"pc","muteEndTime":"2026-11-20T10:15:00.000Z","executed":true},
 "g1_m2_serious_mute": {"guildId":"g1","channelId":"c","targetChannelId":"tc","targetMessageId":"m2","targetUserId":"u","type":"serious_mute","initiatorId":"a",
   "startTime":"2026-11-20T10:00:00.000Z","endTime":"2026-11-20T10:10:00.000Z","status":"completed","seriousBase":15,"initialPrev":0,"earlyDelete":true,
   "executedActions":[{"action":"delete_now","at":1},{"type":"mute","duration":180,"timestamp":"2026-11-20T10:06:00.000Z"}]},
 "other_m3_delete": {"guildId":"other","targetChannelId":"tc","targetMessageId":"m3","type":"delete","status":"completed"},
 "usage_g1_a_mute": {"guildId":"g1","userId":"a","type":"mute","lastUsed":"2026-11-20T10:00:00.000Z"}
}`
	bl := `{"g1":{"p":{"bannedAt":"2025-08-21T00:00:00.000Z","bannedBy":"x","reason":null,"expiresAt":null},
"t":{"bannedAt":"2025-08-21T00:00:00.000Z","bannedBy":"x","reason":"滥用","expiresAt":"2026-05-28T16:26:32.009Z"}}}`
	_ = os.WriteFile(filepath.Join(dir, "selfModerationVotes.json"), []byte(votes), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "selfModerationBlacklist.json"), []byte(bl), 0o600)
	known := func(g string) bool { return g == "g1" }
	now := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	n, err := importTPB(ctx, s, dir, known, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 { // 2 个投票 + 1 条冷却 + 2 条黑名单
		t.Errorf("搬了 %d 条，应为 5", n)
	}
	if n2, _ := importTPB(ctx, s, dir, known, now); n2 != 1 { // 再搬一次：只有冷却会再写（取较新的）
		t.Errorf("重复搬应不重复写投票和黑名单：%d", n2)
	}
	v, _ := s.vote(ctx, "g1_m1_mute")
	if v == nil || v.Status != statusActive || v.MutedMinutes != 10 || v.AnnMessageID != "ann" || v.Count != 3 {
		t.Fatalf("进行中的投票：%+v", v)
	}
	sv, _ := s.vote(ctx, "g1_m2_serious_mute")
	if sv == nil || !sv.EarlyDeleted || sv.SeriousBase != 15 || sv.MutedMinutes != 180 {
		t.Errorf("严肃禁言投票：%+v", sv)
	}
	if v, _ := s.vote(ctx, "other_m3_delete"); v != nil {
		t.Error("别的服务器不搬")
	}
	if c, _ := s.seriousCount(ctx, "g1", "u", "", now); c != 1 {
		t.Errorf("严肃禁言次数 %d", c)
	}
	if m, _ := s.mute(ctx, "g1_m1_mute"); m == nil || m.ChannelID != "pc" || m.HadPrev {
		t.Errorf("没解除的禁言：%+v", m)
	}
	if last, _ := s.lastUsed(ctx, "g1", "a", typeMute); last.IsZero() {
		t.Error("冷却")
	}
	if e, _ := s.banned(ctx, "g1", "p", now); e == nil {
		t.Error("永久黑名单")
	}
	if e, _ := s.banned(ctx, "g1", "t", now); e != nil {
		t.Error("已过期的黑名单")
	}
}

func TestConfigText(t *testing.T) {
	cfg, err := config.Parse([]byte(`
aliases: {服: "100000000000000001", 频: "100000000000000002", 组: "100000000000000003"}
guilds: [{key: m, id: 服, primary: true}]
grants:
  - name: 发起
    roles: [组]
    actions:
      selfmod_delete: {approval: direct, scope: [频]}
      selfmod_mute: {approval: direct, scope: [频]}
self_moderation:
  guild: 服
  archive_channel: 频
  message_max_age: 24h
  cooldowns: {delete: 5m, mute: 30m, serious_mute: 30m}
`))
	if err != nil {
		t.Fatal(err)
	}
	s := configText(cfg, settingsFromConfig(cfg), day)
	for _, want := range []string{"<@&100000000000000003>", "<#100000000000000002>", "删除 5 分钟", "1天", "删除 5 个⚠️", "严肃禁言 15 个🚫"} {
		if !strings.Contains(s, want) {
			t.Errorf("配置说明里没有 %q：\n%s", want, s)
		}
	}
}

func TestEmbeds(t *testing.T) {
	r := rules{}
	v := active(typeMute, day)
	v.GuildID, v.TargetChannelID, v.TargetMessageID, v.TargetUserID, v.InitiatorID = "g", "c", "m", "u", "a"
	e := r.startEmbed(v, 2, typeDelete, day)
	if !strings.Contains(e.Description, "10个🚫开始禁言(10分钟)，每票+3分钟 (☀️ 白天模式)") || len(e.Fields) != 1 {
		t.Errorf("禁言公告：%s %d", e.Description, len(e.Fields))
	}
	v.Count, v.Executed, v.MuteEndAt = 12, true, day.Add(time.Hour)
	if d := r.liveMuteDesc(v, day); !strings.Contains(d, "**当前总禁言时长：** 16分钟") || !strings.Contains(d, "已执行禁言") {
		t.Errorf("实时更新：%s", d)
	}
	s := active(typeSerious, night)
	s.SeriousBase, s.InitialPrev, s.EarlyDelete, s.OriginalDesc = 11, 1, true, "很恶心"
	e = r.startEmbed(s, 0, "", night)
	if !strings.HasPrefix(e.Title, "【严肃禁言】") || e.Fields[2].Value != "6小时" || e.Fields[3].Value != "很恶心" || !strings.Contains(e.Description, "达到 5 个 🚫") {
		t.Errorf("严肃禁言公告：%+v", e)
	}
	ex := expiredEmbed(v, 10, deleteOutcome{Tried: true, Deleted: true, Archived: true}, nil, day)
	if !strings.Contains(ex.Description, "✅ 已达到执行条件并执行") || !strings.Contains(ex.Description, "**归档状态：** ✅ 已归档") {
		t.Errorf("结算：%s", ex.Description)
	}
	if msgStatusText(true, deleteOutcome{Tried: true}, "没权限") != "❌ 删除失败 (没权限)" || msgStatusText(false, deleteOutcome{}, "") != "✅ 消息已被删除" {
		t.Error("消息处理状态")
	}
}
