package rotation

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func openStore(t *testing.T) *rstore {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return newStore(st.DB())
}

func TestConfigCRUD(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	c, err := s.createConfig(ctx, &Config{GuildID: "g", RoleID: "frog", Capacity: 30, ScheduleDay: 15, ScheduleTime: "09:00",
		Timezone: "Asia/Shanghai", InquiryHours: 48, Enabled: true, NextRunAt: now, CreatedBy: "u"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.createConfig(ctx, &Config{GuildID: "g", RoleID: "frog", Capacity: 1}, now); err == nil {
		t.Error("同一个组不能建两个配置")
	}
	c.NotifyChannels = []string{"n1", "n2"}
	c.RecruitChannels = []string{"r1"}
	c.ConflictRoles = []string{"x"}
	c.Enabled = false
	if err := s.saveConfig(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, err := s.configByRole(ctx, "g", "frog")
	if err != nil || len(got.NotifyChannels) != 2 || got.RecruitChannels[0] != "r1" || got.ConflictRoles[0] != "x" || got.Enabled ||
		!got.NextRunAt.Equal(now) || got.Capacity != 30 {
		t.Fatalf("%+v %v", got, err)
	}
	if list, _ := s.listConfigs(ctx, "", true); len(list) != 0 {
		t.Error("停用的不在自动执行名单里")
	}
	if list, _ := s.listConfigs(ctx, "g", false); len(list) != 1 {
		t.Error("按服务器列")
	}
	if err := s.deleteConfig(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.configByRole(ctx, "g", "frog"); err != errNoConfig {
		t.Errorf("删除后应找不到：%v", err)
	}
}

func TestRoundsAndResponses(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	c, _ := s.createConfig(ctx, &Config{GuildID: "g", RoleID: "frog", Capacity: 3, NextRunAt: now}, now)
	r, err := s.createRound(ctx, &Round{ConfigID: c.ID, GuildID: "g", RoleID: "frog", CycleKey: "2026-11", Status: statusInquiry,
		OpenedAt: now, InquiryDeadline: now.Add(48 * time.Hour)}, []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.createRound(ctx, &Round{ConfigID: c.ID, CycleKey: "2026-11", Status: statusInquiry}, nil); err == nil {
		t.Error("同一周期只能有一个场次")
	}
	if a, _ := s.activeRound(ctx, c.ID); a == nil || a.ID != r.ID {
		t.Fatal("应有进行中的场次")
	}
	if ok, _ := s.recordResponse(ctx, r.ID, "a", respKeep, now); !ok {
		t.Error("第一次回答应记下")
	}
	if ok, _ := s.recordResponse(ctx, r.ID, "a", respLeave, now); ok {
		t.Error("选择一经提交不可修改")
	}
	if ok, _ := s.recordResponse(ctx, r.ID, "zz", respKeep, now); ok {
		t.Error("不在快照里的人不能回答")
	}
	_ = s.markRemoval(ctx, r.ID, "b", "", now)
	_ = s.markRemoval(ctx, r.ID, "c", "权限不够", now)
	ps, _ := s.participants(ctx, r.ID)
	if len(ps) != 3 || ps[0].Response != respKeep || ps[1].RemovedAt.IsZero() || !ps[2].RemovedAt.IsZero() || ps[2].RemoveError != "权限不够" {
		t.Fatalf("%+v", ps)
	}
	if err := s.setRoundStatus(ctx, r.ID, statusRecruiting, time.Time{}, now, 2, ""); err != nil {
		t.Fatal(err)
	}
	got, _ := s.round(ctx, r.ID)
	if got.Status != statusRecruiting || got.VacanciesAtOpen != 2 || !got.RecruitmentOpenedAt.Equal(now) || !got.ClosedAt.IsZero() {
		t.Fatalf("%+v", got)
	}
	_ = s.setRoundStatus(ctx, r.ID, statusClosed, now, time.Time{}, -1, "")
	got, _ = s.round(ctx, r.ID)
	if got.Status != statusClosed || got.VacanciesAtOpen != 2 || !got.RecruitmentOpenedAt.Equal(now) {
		t.Fatalf("关闭时不该改空位、招募时间：%+v", got)
	}
	if a, _ := s.activeRound(ctx, c.ID); a != nil {
		t.Error("关闭后没有进行中的场次")
	}

	// 失败场次可以重开
	f, _ := s.createRound(ctx, &Round{ConfigID: c.ID, GuildID: "g", RoleID: "frog", CycleKey: "2026-12", Status: statusFailed, OpenedAt: now}, nil)
	re, err := s.reopenFailed(ctx, f.ID, now.Add(time.Hour))
	if err != nil || re.Status != statusInquiry || !re.InquiryDeadline.Equal(now.Add(time.Hour)) {
		t.Fatalf("%+v %v", re, err)
	}

	// 面板和申请
	_ = s.saveMessage(ctx, r.ID, PanelMsg{Phase: phaseRecruit, DestinationID: "forum", ChannelID: "post", MessageID: "post"})
	if ms, _ := s.messages(ctx, r.ID, phaseRecruit); len(ms) != 1 || ms[0].ChannelID != "post" {
		t.Errorf("%+v", ms)
	}
	if ms, _ := s.messages(ctx, r.ID, phaseInquiry); len(ms) != 0 {
		t.Error("阶段分开存")
	}
	_ = s.recordApplication(ctx, r.ID, "d", now)
	if ok, _ := s.hasApplication(ctx, r.ID, "d"); !ok {
		t.Error("申请记录")
	}
}

func TestFrogCooldown(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	cd := time.Minute
	if ok, _, err := s.claimFrogCall(ctx, "g", "u", cd, now); !ok || err != nil {
		t.Fatal("第一次应允许", err)
	}
	ok, retry, _ := s.claimFrogCall(ctx, "g", "u", cd, now.Add(10*time.Second))
	if ok || !retry.Equal(now.Add(cd)) {
		t.Errorf("冷却中：%v %v", ok, retry)
	}
	if at, _ := s.frogRetryAt(ctx, "g", "u", cd); !at.Equal(now.Add(cd)) {
		t.Errorf("预查：%v", at)
	}
	if ok, _, _ := s.claimFrogCall(ctx, "g", "other", cd, now.Add(time.Second)); !ok {
		t.Error("冷却按人算")
	}
	// 发送失败退回：不消耗冷却
	_ = s.releaseFrogCall(ctx, "g", "u", now)
	if ok, _, _ := s.claimFrogCall(ctx, "g", "u", cd, now.Add(20*time.Second)); !ok {
		t.Error("退回后应可以再呼唤")
	}
	if ok, _, _ := s.claimFrogCall(ctx, "g", "u", cd, now.Add(80*time.Second)); !ok {
		t.Error("冷却过了应允许")
	}

	f, _ := s.frogSettings(ctx, "g")
	if f.RoleSet || f.Cooldown != 0 {
		t.Errorf("没设置过：%+v", f)
	}
	_ = s.setFrogCooldown(ctx, "g", 90*time.Second, "u")
	_ = s.setFrogRole(ctx, "g", "frog", "u")
	f, _ = s.frogSettings(ctx, "g")
	if !f.RoleSet || f.RoleID != "frog" || f.Cooldown != 90*time.Second {
		t.Errorf("%+v", f)
	}
	_ = s.setFrogRole(ctx, "g", "", "u")
	f, _ = s.frogSettings(ctx, "g")
	if !f.RoleSet || f.RoleID != "" || f.Cooldown != 90*time.Second {
		t.Errorf("清除后不再用配置文件的初始值：%+v", f)
	}
}

func TestMembersStoreAndSync(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	_ = s.setMember(ctx, "g", "frog", "a", false, true)
	_ = s.setMember(ctx, "g", "frog", "bot", true, true)
	_ = s.setMember(ctx, "g", "frog", "gone", false, true)
	_ = s.setMember(ctx, "g", "frog", "gone", false, false)
	sets, err := s.loadMembers(ctx)
	if err != nil || len(sets[memberKey("g", "frog")]) != 2 {
		t.Fatalf("%v %v", sets, err)
	}
	m := newMembers()
	m.load(sets)
	m.setManaged(map[string][]string{"g": {"frog", "other"}})
	if n, b := m.counts("g", "frog"); n != 1 || b != 1 {
		t.Errorf("人数不计 Bot：%d %d", n, b)
	}
	if !m.set("g", "frog", "c", false, true) || m.set("g", "frog", "c", false, true) {
		t.Error("只有真的变化才返回 true")
	}

	// 全服核对：核对期间的变动要在替换后补上
	if !m.beginSync("g") || m.beginSync("g") {
		t.Fatal("同一服务器同时只跑一个核对")
	}
	m.set("g", "frog", "late", false, true) // 核对期间有人拿到了组
	m.set("g", "frog", "a", false, false)   // 核对期间有人被摘了组
	final := m.finishSync("g", []string{"frog"}, map[string]map[string]bool{"frog": {"a": false, "x": false, "bot": true}})
	if got := m.nonBots("g", "frog"); len(got) != 2 || got[0] != "late" || got[1] != "x" {
		t.Errorf("核对结果：%v", got)
	}
	if len(final["frog"]) != 3 {
		t.Errorf("写数据库的名单：%v", final)
	}
	if _, ok := final["other"]; ok {
		t.Error("没扫的组不该被替换")
	}
	if err := s.replaceMembers(ctx, "g", "frog", final["frog"]); err != nil {
		t.Fatal(err)
	}
	sets, _ = s.loadMembers(ctx)
	if len(sets[memberKey("g", "frog")]) != 3 {
		t.Errorf("%v", sets)
	}
}

func TestAudit(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	base := time.Unix(1_800_000_000, 0)
	for i, ev := range []string{"config_created", "inquiry_started", "response_keep"} {
		_ = s.addAudit(ctx, "g", AuditRow{ConfigID: int64(1 + i%2), Event: ev, CreatedAt: base.Add(time.Duration(i) * time.Minute)})
	}
	all, _ := s.listAudit(ctx, "g", 0, 20)
	if len(all) != 3 || all[0].Event != "response_keep" {
		t.Errorf("按时间倒序：%+v", all)
	}
	one, _ := s.listAudit(ctx, "g", 2, 20)
	if len(one) != 1 || one[0].Event != "inquiry_started" {
		t.Errorf("按配置筛：%+v", one)
	}
}
