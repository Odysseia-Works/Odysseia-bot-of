package manage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := ensureSchema(context.Background(), st.DB()); err != nil {
		t.Fatal(err)
	}
	return st.DB()
}

type fakeInvites struct {
	until map[string]time.Time
	sets  int
	fail  error
}

func (f *fakeInvites) PausedUntil(_ context.Context, g string) (time.Time, error) {
	return f.until[g], nil
}

func (f *fakeInvites) SetPause(_ context.Context, g string, until time.Time, _ string) error {
	if f.fail != nil {
		return f.fail
	}
	f.sets++
	f.until[g] = until
	return nil
}

func nolog(string, ...any) {}

func TestParseResumeTime(t *testing.T) {
	now := time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC) // 北京时间 12:00
	got, err := parseResumeTime(" 2026-11-22 13:00 ", now)
	if err != nil || !got.Equal(time.Date(2026, 11, 22, 5, 0, 0, 0, time.UTC)) {
		t.Fatalf("按北京时间解析不对：%v %v", got, err)
	}
	if formatBeijing(got) != "2026-11-22 13:00" {
		t.Errorf("显示不对：%s", formatBeijing(got))
	}
	for in, want := range map[string]string{
		"2026/11/22 13:00": "恢复时间格式错误，请使用 YYYY-MM-DD HH:mm（北京时间）",
		"2026-11-22 13:0":  "恢复时间格式错误，请使用 YYYY-MM-DD HH:mm（北京时间）",
		"2026-02-30 13:00": "无效的恢复时间，请检查年月日和时分",
		"2026-11-22 25:00": "无效的恢复时间，请检查年月日和时分",
		"2026-11-22 12:59": "预约恢复时间必须至少提前 1 小时",
		"2020-01-01 00:00": "预约恢复时间必须至少提前 1 小时",
	} {
		if _, err := parseResumeTime(in, now); err == nil || err.Error() != want {
			t.Errorf("%q：得到 %v，应为 %s", in, err, want)
		}
	}
}

func TestPauseUntilAndRenew(t *testing.T) {
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	h := func(n float64) time.Time { return now.Add(time.Duration(n * float64(time.Hour))) }
	if u, _ := pauseUntil(now, time.Time{}); !u.Equal(h(24)) {
		t.Errorf("无限期应暂停 24 小时：%v", u)
	}
	if u, _ := pauseUntil(now, h(5)); !u.Equal(h(5)) {
		t.Errorf("预约在 24 小时内应暂停到预约时间：%v", u)
	}
	if u, _ := pauseUntil(now, h(50)); !u.Equal(h(24)) {
		t.Errorf("预约在 24 小时外应先暂停 24 小时：%v", u)
	}
	if _, err := pauseUntil(now, h(-1)); err == nil {
		t.Error("预约时间已过应报错")
	}
	cases := []struct {
		name            string
		current, resume time.Time
		want            bool
	}{
		{"没在暂停", time.Time{}, time.Time{}, true},
		{"已过期", h(-1), time.Time{}, true},
		{"还剩 30 分钟", h(0.5), time.Time{}, true},
		{"还剩 5 小时", h(5), time.Time{}, false},
		{"预约很远，还剩 5 小时", h(5), h(100), false},
		{"预约很远，还剩 30 分钟", h(0.5), h(100), true},
		{"预约在 24 小时内，已对齐", h(10), h(10), false},
		{"预约在 24 小时内，没对齐", h(20), h(10), true},
	}
	for _, c := range cases {
		if got := needsRenew(now, c.current, c.resume); got != c.want {
			t.Errorf("%s：得到 %v", c.name, got)
		}
	}
}

func TestDoorFlow(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	api := &fakeInvites{until: map[string]time.Time{}}
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)

	// 没关门就开门：什么都不动
	if managed, err := openDoor(ctx, db, api, "g1", ""); managed || err != nil || api.sets != 0 {
		t.Fatalf("没托管时开门不该动 Discord：%v %v", managed, err)
	}

	// 无限期关门
	until, err := closeDoor(ctx, db, api, "g1", "u1", "a1", time.Time{}, now)
	if err != nil || !until.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("关门：%v %v", until, err)
	}
	if r, _ := getPause(ctx, db, "g1"); r == nil || !r.ResumeAt.IsZero() || r.EnabledBy != "u1" {
		t.Fatalf("托管记录不对：%+v", r)
	}
	// 刚关，不用续
	if n := renewSweep(ctx, db, api, now.Add(time.Hour), nolog); n != 0 {
		t.Errorf("还早，不该续期")
	}
	// 快到期了，续到再往后 24 小时
	later := now.Add(23*time.Hour + 30*time.Minute)
	if n := renewSweep(ctx, db, api, later, nolog); n != 1 || !api.until["g1"].Equal(later.Add(24*time.Hour)) {
		t.Errorf("应续期：%d %v", n, api.until["g1"])
	}
	// 无限期的不会被到期检查恢复
	if done := dueSweep(ctx, db, api, later.Add(100*time.Hour), nolog); len(done) != 0 {
		t.Errorf("无限期关门不该自动开门")
	}
	// 开门
	if managed, err := openDoor(ctx, db, api, "g1", ""); !managed || err != nil || !api.until["g1"].IsZero() {
		t.Fatalf("开门：%v %v", managed, err)
	}
	if r, _ := getPause(ctx, db, "g1"); r != nil {
		t.Fatal("开门后不该还有托管记录")
	}

	// 预约关门：30 小时后恢复
	resume := now.Add(30 * time.Hour)
	if until, _ := closeDoor(ctx, db, api, "g1", "u1", "a2", resume, now); !until.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("预约在 24 小时外，先暂停 24 小时：%v", until)
	}
	// 进入最后 24 小时：对齐到预约时间
	if n := renewSweep(ctx, db, api, now.Add(10*time.Hour), nolog); n != 1 || !api.until["g1"].Equal(resume) {
		t.Errorf("应对齐到预约时间：%v", api.until["g1"])
	}
	if done := dueSweep(ctx, db, api, now.Add(29*time.Hour), nolog); len(done) != 0 {
		t.Errorf("没到预约时间不该开门")
	}
	// 到点：恢复并停止托管；到点后续期检查也不再续
	at := resume.Add(-time.Second)
	api.until["g1"] = resume.Add(time.Hour) // 假设有人手动延长过
	_ = at
	if done := dueSweep(ctx, db, api, resume, nolog); len(done) != 1 || !api.until["g1"].IsZero() {
		t.Errorf("到预约时间应开门：%v %v", done, api.until["g1"])
	}
	if r, _ := getPause(ctx, db, "g1"); r != nil {
		t.Error("到点开门后不该还有托管记录")
	}
	if n := renewSweep(ctx, db, api, resume.Add(time.Hour), nolog); n != 0 {
		t.Error("开门后不该再续期")
	}

	// Discord 拒绝：不留托管记录
	api.fail = errors.New("boom")
	if _, err := closeDoor(ctx, db, api, "g2", "u1", "a3", time.Time{}, now); err == nil {
		t.Fatal("Discord 失败应报错")
	}
	if r, _ := getPause(ctx, db, "g2"); r != nil {
		t.Error("关门失败不该留下托管记录")
	}
}

func TestCloseDoorText(t *testing.T) {
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	if s := closeDoorText(now.Add(24*time.Hour), time.Time{}); s != "🔒 **已关门：服务器邀请已暂停**\n\n已启用无限期托管，直到执行 `/管理 开门` 才恢复邀请。\nDiscord 当前暂停截止：<t:1795392000:F>\nBot 会在 Discord 的 24 小时限制到期前自动续期。" {
		t.Errorf("文案和 TPB 不一致：\n%s", s)
	}
}
