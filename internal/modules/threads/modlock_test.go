package threads

import (
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

func TestValidateModLock(t *testing.T) {
	const id = "1000000000000000001"
	cases := []struct {
		id, reason string
		unlock     bool
		want       string
	}{
		{id, "引战", false, ""},
		{id, "", true, ""},
		{id, "", false, "锁帖原因要写 1～300 个字。"},
		{id, strings.Repeat("字", 300), false, ""},
		{id, strings.Repeat("字", 301), false, "锁帖原因要写 1～300 个字。"},
		{"123", "x", false, "请填帖子的数字 ID（17～20 位）。"},
		{"<#" + id + ">", "x", false, "请填帖子的数字 ID（17～20 位）。"},
		{"0" + id[1:], "x", true, "请填帖子的数字 ID（17～20 位）。"},
	}
	for _, c := range cases {
		if got := ValidateModLock(c.id, c.reason, c.unlock); got != c.want {
			t.Errorf("%q %q：得到 %q", c.id, c.reason, got)
		}
	}
}

func TestModLockNotice(t *testing.T) {
	at := time.Unix(1795392000, 0)
	lock := &core.Action{ID: "abc123", Kind: "thread_lock", ActorID: "42", Reason: "引战", Extra: map[string]string{extraModLock: "1"}}
	e := ModLockNotice(lock, at, "")
	if e.Title != "🔒 帖子已锁定" || e.Color != 0xe74c3c || e.Footer.Text != "thread-moderation:abc123" ||
		e.Description != "原因：引战\n处理人：<@42>\n时间：<t:1795392000:F>\n\n这个帖子已经锁定并归档，大家暂时不能再回复了。" {
		t.Errorf("锁帖公示不对：%+v", e)
	}
	unlock := &core.Action{ID: "abc124", Kind: "thread_unlock", ActorID: "42"}
	e = ModLockNotice(unlock, at, "")
	if e.Title != "🔓 帖子已解锁" || e.Color != 0x2ecc71 ||
		e.Description != "处理人：<@42>\n时间：<t:1795392000:F>\n\n这个帖子解锁了，可以继续聊了。" {
		t.Errorf("解锁公示不对：%+v", e)
	}
	e = ModLockNotice(lock, at, "这次操作没做完。")
	if e.Title != "⚠️ 这次操作没做完" || e.Color != 0xe6a23c || !strings.HasSuffix(e.Description, "\n\n这次操作没做完。") {
		t.Errorf("更正公示不对：%+v", e)
	}
}

func TestModLockNoop(t *testing.T) {
	cases := []struct {
		kind             string
		locked, archived bool
		noop             bool
	}{
		{"thread_lock", true, true, true},
		{"thread_lock", true, false, false}, // 锁了没归档：还要归档
		{"thread_lock", false, true, false}, // 归档了没锁：要打开、公示、再锁
		{"thread_lock", false, false, false},
		{"thread_unlock", false, false, true},
		{"thread_unlock", false, true, true}, // 只是归档，不算锁定，不动
		{"thread_unlock", true, true, false},
		{"thread_unlock", true, false, false},
	}
	for _, c := range cases {
		if got := modLockNoop(c.kind, c.locked, c.archived) != ""; got != c.noop {
			t.Errorf("%s locked=%v archived=%v：得到 %v", c.kind, c.locked, c.archived, got)
		}
	}
	a := &core.Action{Kind: "thread_lock", ChannelID: "1", Reason: "r", Extra: map[string]string{extraModLock: "1", "archive": "1"}}
	if lines := describeThreadOp(a); len(lines) != 3 || !strings.Contains(lines[1], "公示原因") || lines[2] != "理由：r" {
		t.Errorf("确认卡不对：%v", lines)
	}
}

func TestThreadOpNotice(t *testing.T) {
	at := time.Unix(1795392000, 0)
	lock := &core.Action{ID: "abc125", Kind: "thread_lock", ActorID: "42", Reason: "不符合分区发帖规则"}
	e := ThreadOpNotice(lock, at, byMod)
	if e.Title != "🔒 帖子已被管理组锁定" || e.Footer.Text != "thread-moderation:abc125" ||
		e.Description != "原因：不符合分区发帖规则\n处理人：<@42>（管理组）\n时间：<t:1795392000:F>\n\n这个帖子已经锁定，之后只有管理能在这里发言。" {
		t.Errorf("锁帖公示不对：%+v", e)
	}
	lock.Reason = ""
	e = ThreadOpNotice(lock, at, byOwner)
	if e.Title != "🔒 帖子已被帖主锁定" || !strings.HasPrefix(e.Description, "原因：（未填写）\n处理人：<@42>（帖主）") {
		t.Errorf("没填原因的锁帖公示不对：%+v", e)
	}
	unlock := &core.Action{ID: "abc126", Kind: "thread_unlock", ActorID: "42"}
	e = ThreadOpNotice(unlock, at, byMod)
	if e.Title != "🔓 帖子已被管理组解锁" || strings.Contains(e.Description, "原因") {
		t.Errorf("解锁公示不对：%+v", e)
	}
}
