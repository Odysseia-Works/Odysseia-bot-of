package ticket

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/bwmarrin/discordgo"
)

// fakeArchive 假的归档频道：消息按新 → 旧排（和 Discord 一样）。
type fakeArchive struct {
	msgs    []*discordgo.Message
	next    int
	onSend  func(f *fakeArchive, content string) // 发完自己的消息之后（模拟别的 bot 同时发）
	deleted []string
	failDel bool
}

func (f *fakeArchive) add(content string) *discordgo.Message {
	f.next++
	m := &discordgo.Message{ID: "1000000000000000" + strconv.Itoa(100+f.next), Content: content}
	f.msgs = append([]*discordgo.Message{m}, f.msgs...)
	return m
}

func (f *fakeArchive) Recent(_ context.Context, _ string, limit int) ([]*discordgo.Message, error) {
	if len(f.msgs) > limit {
		return f.msgs[:limit], nil
	}
	return f.msgs, nil
}

func (f *fakeArchive) Send(_ context.Context, _ string, content string) (*discordgo.Message, error) {
	m := f.add(content)
	if f.onSend != nil {
		f.onSend(f, content)
	}
	return m, nil
}

func (f *fakeArchive) Delete(_ context.Context, _ string, id string) error {
	if f.failDel {
		return errors.New("删不掉")
	}
	f.deleted = append(f.deleted, id)
	for i, m := range f.msgs {
		if m.ID == id {
			f.msgs = append(f.msgs[:i:i], f.msgs[i+1:]...)
			break
		}
	}
	return nil
}

func TestParseCount(t *testing.T) {
	for in, want := range map[string]int{"[投诉计数]已发布0": 0, "[投诉计数]已发布123": 123, "前面有字 [投诉计数]已发布7 后面也有": 7} {
		if n, ok := parseCount(in); !ok || n != want {
			t.Errorf("%q → %d %v", in, n, ok)
		}
	}
	for _, in := range []string{"", "[投诉计数]已发布", "投诉计数已发布5", "[投诉计数]已发布abc", "[投诉计数]已发布99999999999999999999999"} {
		if _, ok := parseCount(in); ok {
			t.Errorf("%q 不该认", in)
		}
	}
	msgs := []*discordgo.Message{{Content: "[投诉计数]已发布5"}, {Content: "归档"}, {Content: "[投诉计数]已发布9"}, {Content: "[投诉计数]已发布7"}}
	if n, ok := latestCount(msgs); !ok || n != 9 {
		t.Errorf("取最大的：%d", n)
	}
	if _, ok := latestCount(nil); ok {
		t.Error("没有计数消息")
	}
	if counterText(10) != "[投诉计数]已发布10" {
		t.Error(counterText(10))
	}
}

func TestReserve(t *testing.T) {
	ctx := context.Background()
	f := &fakeArchive{}
	f.add("[投诉计数]已发布41") // 原工单 bot 发的
	f.add("投诉归档｜人身攻击（工单-41）")
	var c counter
	r, err := c.reserve(ctx, f, "ch")
	if err != nil || r.Number != 42 {
		t.Fatalf("占号：%+v %v", r, err)
	}
	if f.msgs[0].Content != "[投诉计数]已发布42" || r.MessageID != f.msgs[0].ID {
		t.Errorf("应发一条占号消息：%q", f.msgs[0].Content)
	}
	// 下一个接着走
	r2, _ := c.reserve(ctx, f, "ch")
	if r2.Number != 43 {
		t.Errorf("接着往下：%d", r2.Number)
	}
	// 回滚：删掉占号消息，号还回去
	if err := c.release(ctx, f, r2); err != nil || len(f.deleted) != 1 || f.deleted[0] != r2.MessageID {
		t.Fatalf("回滚：%v %v", err, f.deleted)
	}
	r3, _ := c.reserve(ctx, f, "ch")
	if r3.Number != 43 {
		t.Errorf("回滚后这个号能再用：%d", r3.Number)
	}
	if err := c.release(ctx, f, nil); err != nil {
		t.Error("nil 不用回滚")
	}
}

func TestReserveNoCounter(t *testing.T) {
	f := &fakeArchive{}
	f.add("随便一条")
	var c counter
	if _, err := c.reserve(context.Background(), f, "ch"); !errors.Is(err, errNoCounter) {
		t.Errorf("没有计数消息应报 errNoCounter：%v", err)
	}
	if len(f.msgs) != 1 {
		t.Error("没找到计数时不能发消息")
	}
}

// 和原工单 bot 撞号：对方同时发了同一个号，我们让出去、删掉自己的，再取下一个。
func TestReserveCollision(t *testing.T) {
	f := &fakeArchive{}
	f.add("[投诉计数]已发布10")
	first := true
	f.onSend = func(f *fakeArchive, content string) {
		if first {
			first = false
			f.add(content) // 原工单 bot 也占了 11
		}
	}
	var c counter
	r, err := c.reserve(context.Background(), f, "ch")
	if err != nil || r.Number != 12 {
		t.Fatalf("撞号后应让出去取 12：%+v %v", r, err)
	}
	if len(f.deleted) != 1 {
		t.Errorf("应删掉自己那条 11：%v", f.deleted)
	}
	n11 := 0
	for _, m := range f.msgs {
		if m.Content == "[投诉计数]已发布11" {
			n11++
		}
	}
	if n11 != 1 {
		t.Errorf("对方的 11 要留着、只剩一条：%d", n11)
	}
}

func TestReserveGivesUp(t *testing.T) {
	f := &fakeArchive{}
	f.add("[投诉计数]已发布1")
	f.onSend = func(f *fakeArchive, content string) { f.add(content) } // 每次都撞
	var c counter
	if _, err := c.reserve(context.Background(), f, "ch"); err == nil {
		t.Error("一直撞号应报错")
	}
	if len(f.deleted) != counterTries {
		t.Errorf("每次撞号都删掉自己的：%d", len(f.deleted))
	}
}
