package punish

import (
	"strings"
	"testing"
	"time"
)

func TestPriorNote(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	if s := priorNote(priorState{}, "timeout", true); s != "" {
		t.Fatalf("没有处罚不该提醒：%q", s)
	}
	p := priorState{MuteUntil: now.Add(24 * time.Hour), WarnUntil: now.Add(14 * 24 * time.Hour)}
	s := priorNote(p, "timeout", true)
	if !strings.Contains(s, "禁言到") || !strings.Contains(s, "警告到") || !strings.Contains(s, "不叠加") {
		t.Fatalf("禁言+警告提醒不对：%q", s)
	}
	if s := priorNote(p, "timeout", false); strings.Contains(s, "警告到") {
		t.Fatalf("只禁言不该提警告：%q", s)
	}
	if s := priorNote(p, "warn", false); strings.Contains(s, "禁言到") || !strings.Contains(s, "警告到") {
		t.Fatalf("只警告只提警告：%q", s)
	}
	if s := priorNote(p, "ban", true); s != "" {
		t.Fatalf("封禁不提醒：%q", s)
	}
	if s := priorNote(priorState{WarnRole: true}, "warn", false); !strings.Contains(s, "不是本 bot") {
		t.Fatalf("别的 bot 的警告身份组：%q", s)
	}
}
