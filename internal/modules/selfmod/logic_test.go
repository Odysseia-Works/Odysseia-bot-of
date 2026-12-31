package selfmod

import (
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

// 北京时间的某个钟点。
func bj(hour, min int) time.Time { return time.Date(2026, 11, 24, hour, min, 0, 0, beijing) }

var (
	day   = bj(12, 0)
	night = bj(2, 0)
)

func TestDayNight(t *testing.T) {
	cases := map[time.Time]bool{bj(7, 59): false, bj(8, 0): true, bj(22, 59): true, bj(23, 0): false, bj(0, 30): false}
	for at, want := range cases {
		if got := isDay(at); got != want {
			t.Errorf("%s isDay=%v，应为 %v", at.Format("15:04"), got, want)
		}
	}
	// UTC 时间也按北京时间算：UTC 0 点＝北京 8 点
	if !isDay(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Error("UTC 0 点应是北京白天")
	}
}

func TestThresholds(t *testing.T) {
	r := rules{}
	for _, c := range []struct {
		at                 time.Time
		del, mute, serious int
	}{{day, 5, 10, 15}, {night, 3, 7, 11}} {
		if g := r.deleteThreshold(c.at); g != c.del {
			t.Errorf("删除门槛 %d，应为 %d", g, c.del)
		}
		if g := r.muteThreshold(c.at); g != c.mute {
			t.Errorf("禁言门槛 %d，应为 %d", g, c.mute)
		}
		if g := r.seriousBase(c.at); g != c.serious {
			t.Errorf("严肃禁言门槛 %d，应为 %d", g, c.serious)
		}
	}
	if r.voteDuration() != 10*time.Minute || r.earlyDeleteAt() != 5 {
		t.Error("投票 10 分钟、提前删除 5 票")
	}
	tr := rules{Test: 1, Duration: 2 * time.Minute}
	if tr.deleteThreshold(day) != 1 || tr.muteThreshold(night) != 1 || tr.seriousBase(day) != 1 || tr.earlyDeleteAt() != 1 || tr.voteDuration() != 2*time.Minute {
		t.Error("测试模式门槛应全是 1、投票 2 分钟")
	}
}

func TestLinearMute(t *testing.T) {
	r := rules{}
	for _, c := range []struct {
		n    int
		at   time.Time
		want int
	}{{9, day, 0}, {10, day, 10}, {11, day, 13}, {20, day, 40}, {6, night, 0}, {7, night, 10}, {10, night, 19}} {
		if got, _ := r.linearMute(c.n, c.at); got != c.want {
			t.Errorf("%d 票 → %d 分钟，应为 %d", c.n, got, c.want)
		}
	}
}

func TestSeriousTotal(t *testing.T) {
	want := []int{180, 180, 360, 720, 1440, 2880, 4320, 4320}
	for lv := 0; lv < len(want); lv++ {
		if g := seriousTotal(lv); g != want[lv] {
			t.Errorf("第 %d 次 %d 分钟，应为 %d", lv, g, want[lv])
		}
	}
}

func active(typ string, start time.Time) *Vote {
	return &Vote{ID: "v", Type: typ, Status: statusActive, StartAt: start, EndAt: start.Add(voteDuration), TargetExists: true}
}

func TestDecideDelete(t *testing.T) {
	r := rules{}
	v := active(typeDelete, day)
	if p := r.decide(v, 4, true, day.Add(time.Minute)); p.Kind != stepNone {
		t.Errorf("4 票应不动，得到 %v", p.Kind)
	}
	if p := r.decide(v, 5, true, day.Add(time.Minute)); p.Kind != stepExecute {
		t.Errorf("白天 5 票应执行，得到 %v", p.Kind)
	}
	if p := r.decide(active(typeDelete, night), 3, true, night.Add(time.Minute)); p.Kind != stepExecute {
		t.Errorf("夜晚 3 票应执行，得到 %v", p.Kind)
	}
	if p := r.decide(v, 9, false, day.Add(time.Minute)); p.Kind != stepTargetGone {
		t.Errorf("目标没了应结束，得到 %v", p.Kind)
	}
	// 截止时才够票的补执行；没够票的、停机太久的只结算；执行过的不再执行
	if p := r.decide(v, 9, true, v.EndAt); p.Kind != stepExecute {
		t.Errorf("截止时够票应补执行，得到 %+v", p)
	}
	if p := r.decide(v, 2, true, v.EndAt); p.Kind != stepExpire || p.Reached {
		t.Errorf("没够票应结算，得到 %+v", p)
	}
	if p := r.decide(v, 9, true, v.EndAt.Add(lateExecute+time.Second)); p.Kind != stepExpire || !p.Reached {
		t.Errorf("停机太久应只结算，得到 %+v", p)
	}
	mute := active(typeMute, day)
	if p := r.decide(mute, 10, true, mute.EndAt); p.Kind != stepExecute || p.MuteTotal != 10 {
		t.Errorf("禁言截止时够票应补执行，得到 %+v", p)
	}
	mute.Executed = true
	if p := r.decide(mute, 10, true, mute.EndAt); p.Kind != stepExpire {
		t.Errorf("执行过的到时间应结算，得到 %+v", p)
	}
	done := active(typeDelete, day)
	done.Status = statusCompleted
	if p := r.decide(done, 9, true, day); p.Kind != stepNone {
		t.Error("结束了的投票不应再动")
	}
}

func TestDecideMute(t *testing.T) {
	r := rules{}
	v := active(typeMute, day)
	now := day.Add(time.Minute)
	p := r.decide(v, 10, true, now)
	if p.Kind != stepExecute || p.MuteTotal != 10 || p.MuteAdd != 10 {
		t.Fatalf("第一次到门槛应禁 10 分钟，得到 %+v", p)
	}
	// 执行后票数涨到 12：总时长 16，追加 6
	v.Executed, v.MutedMinutes, v.LastTargetTotal = true, 10, 10
	p = r.decide(v, 12, false, now)
	if p.Kind != stepExecute || p.MuteTotal != 16 || p.MuteAdd != 6 {
		t.Fatalf("追加时长不对：%+v", p)
	}
	// 票数没涨：不用动
	v.MutedMinutes, v.LastTargetTotal = 16, 16
	if p := r.decide(v, 12, false, now); p.Kind != stepAlreadyDone {
		t.Errorf("时长没变应不动，得到 %v", p.Kind)
	}
	// 禁言投票目标消息没了不会结束（只有删除投票会）
	if p := r.decide(active(typeMute, day), 0, false, now); p.Kind != stepNone {
		t.Errorf("禁言投票目标没了也继续，得到 %v", p.Kind)
	}
	// 结束：到过门槛
	if p := r.decide(v, 12, false, v.EndAt.Add(time.Second)); p.Kind != stepExpire || !p.Reached || p.Jump != nil {
		t.Errorf("结算不对：%+v", p)
	}
}

func TestDecideSerious(t *testing.T) {
	r := rules{}
	v := active(typeSerious, day)
	v.SeriousBase, v.InitialPrev, v.EarlyDelete = 15, 1, true
	now := day.Add(time.Minute)
	// 5 票：提前删除，但不到门槛
	p := r.decide(v, 5, true, now)
	if !p.EarlyDelete || p.Kind != stepNone {
		t.Fatalf("5 票应只提前删除：%+v", p)
	}
	v.EarlyDeleted = true
	if p := r.decide(v, 6, true, now); p.EarlyDelete {
		t.Error("提前删除只做一次")
	}
	noEarly := active(typeSerious, day)
	noEarly.SeriousBase = 15
	if p := r.decide(noEarly, 14, true, now); p.EarlyDelete || p.Kind != stepNone {
		t.Error("没选提前删除时不删")
	}
	// 15 票：近 15 天已有 1 次 → 第 2 次 6 小时
	p = r.decide(v, 15, false, now)
	if p.Kind != stepExecute || p.MuteTotal != 360 || p.MuteAdd != 360 {
		t.Fatalf("严肃禁言时长不对：%+v", p)
	}
	v.Executed, v.MutedMinutes, v.LastTargetTotal = true, 360, 360
	// 投票期间票数再涨也不跳档
	if p := r.decide(v, 40, false, now); p.Kind != stepAlreadyDone {
		t.Errorf("投票期间不应跳档：%v", p.Kind)
	}
	// 门槛在发起时冻结：夜里结算仍按 15
	if p := r.decide(v, 14, false, v.EndAt); p.Reached {
		t.Error("冻结门槛 15，14 票不算到")
	}
	// 结束时 31 票 → 2 倍 → 第 1+2=3 次 12 小时，追加 6 小时
	p = r.decide(v, 31, false, v.EndAt)
	if p.Kind != stepExpire || p.Jump == nil || p.Jump.Multiplier != 2 || p.Jump.Total != 720 || p.Jump.Add != 360 {
		t.Fatalf("跳档不对：%+v %+v", p, p.Jump)
	}
	// 没执行过就不跳
	v.Executed = false
	if p := r.decide(v, 31, false, v.EndAt); p.Jump != nil {
		t.Error("没执行过不应跳档")
	}
}

func TestMuteEnd(t *testing.T) {
	now := day
	old := now.Add(time.Hour)
	if got := muteEnd(typeSerious, old, now, 360, 180); !got.Equal(old.Add(180 * time.Minute)) {
		t.Errorf("严肃禁言应在原解禁时间上累加：%v", got)
	}
	if got := muteEnd(typeSerious, now.Add(-time.Hour), now, 360, 180); !got.Equal(now.Add(360 * time.Minute)) {
		t.Errorf("原禁言已过期应从现在起算总时长：%v", got)
	}
	if got := muteEnd(typeMute, old, now, 16, 6); !got.Equal(now.Add(16 * time.Minute)) {
		t.Errorf("普通禁言从现在起算总时长：%v", got)
	}
}

func TestCooldownAndAge(t *testing.T) {
	now := day
	if cooldownLeft(0, now.Add(-time.Minute), now) != 0 || cooldownLeft(30*time.Minute, time.Time{}, now) != 0 {
		t.Error("没冷却或没用过应为 0")
	}
	if g := cooldownLeft(30*time.Minute, now.Add(-10*time.Minute-30*time.Second), now); g != 20 {
		t.Errorf("冷却剩 %d 分钟，应为 20", g)
	}
	if g := cooldownLeft(5*time.Minute, now.Add(-6*time.Minute), now); g != 0 {
		t.Errorf("冷却已过：%d", g)
	}
	if hm(90) != "1小时30分钟" || hm(60) != "1小时" || hm(5) != "5分钟" {
		t.Errorf("hm：%s %s %s", hm(90), hm(60), hm(5))
	}
	if old, _ := tooOld(24*time.Hour, now.Add(-23*time.Hour), now); old {
		t.Error("23 小时前的消息不算超时")
	}
	if old, h := tooOld(24*time.Hour, now.Add(-25*time.Hour-10*time.Minute), now); !old || h != 25 {
		t.Errorf("25 小时前的消息应超时：%v %d", old, h)
	}
	if old, _ := tooOld(0, now.Add(-1000*time.Hour), now); old {
		t.Error("0＝不限")
	}
	if limitText(24*time.Hour) != "1天" || limitText(30*time.Hour) != "1天6小时" || limitText(5*time.Hour) != "5小时" {
		t.Error("limitText")
	}
	if formatMinutes(45) != "45分钟" || formatMinutes(90) != "1小时30分钟" || formatMinutes(360) != "6小时" || formatMinutes(4320) != "3天" || formatMinutes(1500) != "1天1小时" {
		t.Error("formatMinutes")
	}
}

func TestParse(t *testing.T) {
	g, c, m, ok := parseLink(" https://discord.com/channels/1/22/333 ")
	if !ok || g != "1" || c != "22" || m != "333" {
		t.Errorf("parseLink：%s %s %s %v", g, c, m, ok)
	}
	if _, _, _, ok := parseLink("https://ptb.discordapp.com/channels/1/2/3"); !ok {
		t.Error("ptb 链接也认")
	}
	if _, _, _, ok := parseLink("1/2/3"); ok {
		t.Error("不是链接")
	}
	for raw, want := range map[string]bool{"": true, "是": true, "YES": true, "否": false, "no": false, "0": false} {
		if v, ok := parseEarlyDelete(raw); !ok || v != want {
			t.Errorf("parseEarlyDelete(%q)=%v,%v", raw, v, ok)
		}
	}
	if _, ok := parseEarlyDelete("也许"); ok {
		t.Error("认不出的应报错")
	}
}

// 右键「搬石公投」后的选择分支：只列有权限的。
func TestMenuChoices(t *testing.T) {
	cases := []struct {
		del, mute bool
		want      []string
	}{
		{true, true, []string{typeDelete, typeMute, typeSerious}},
		{true, false, []string{typeDelete}},
		{false, true, []string{typeMute, typeSerious}},
		{false, false, nil},
	}
	for _, c := range cases {
		got := menuChoices(func(k string) bool { return (k == kindDelete && c.del) || (k == kindMute && c.mute) })
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("删=%v 禁=%v：%v，应为 %v", c.del, c.mute, got, c.want)
		}
	}
	rows := pickComponents([]string{typeDelete, typeMute, typeSerious}, "12345678901234567890", "12345678901234567891")
	btns := rows[0].(discordgo.ActionsRow).Components
	if len(btns) != 4 {
		t.Fatalf("应有 3 个类型按钮 + 取消，得到 %d", len(btns))
	}
	for n, typ := range []string{typeDelete, typeMute, typeSerious} {
		id := btns[n].(discordgo.Button).CustomID
		if len(id) > 100 {
			t.Errorf("custom_id 超过 100：%s", id)
		}
		parts := strings.Split(strings.TrimPrefix(id, idPick), ":")
		if len(parts) != 3 || typeFromCode(parts[0]) != typ || parts[2] != "12345678901234567891" {
			t.Errorf("按钮 %s 解析不回来", id)
		}
	}
	if len(idSerious+"12345678901234567890_12345678901234567891") > 100 {
		t.Error("极端不适弹窗 custom_id 超过 100")
	}
}
