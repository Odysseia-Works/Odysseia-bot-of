package voting

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func openStore(t *testing.T) *voteStore {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &voteStore{db: st.DB()}
}

func newTestVote(id string, now time.Time, d time.Duration) *Vote {
	return &Vote{ID: id, GuildID: "g", ChannelID: "c", Title: "t", Options: []string{"a", "b", "c"},
		Roles: []string{"r"}, Anonymous: true, RealTime: false, CreatedBy: "u", CreatedAt: now, EndAt: now.Add(d)}
}

func TestStoreCreateGet(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	v := newTestVote(testVoteID, now, time.Hour)
	if err := s.create(ctx, v); err != nil {
		t.Fatal(err)
	}
	if err := s.setMessage(ctx, v.ID, "m1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.get(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.MessageID != "m1" || got.Status != statusOpen || !got.Anonymous || got.RealTime || strings.Join(got.Options, ",") != "a,b,c" ||
		strings.Join(got.Roles, ",") != "r" || !got.EndAt.Equal(now.Add(time.Hour)) || got.CreatedBy != "u" {
		t.Fatalf("%+v", got)
	}
	if _, err := s.get(ctx, "vote_nope_00000000"); !errors.Is(err, errNotFound) {
		t.Fatalf("err = %v", err)
	}
	s.remove(ctx, v.ID)
	if _, err := s.get(ctx, v.ID); !errors.Is(err, errNotFound) {
		t.Fatal("删掉后还在")
	}
}

func TestStoreCast(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	v := newTestVote(testVoteID, now, time.Hour)
	if err := s.create(ctx, v); err != nil {
		t.Fatal(err)
	}
	at := now.Add(time.Minute)
	// 第一次投
	prev, canceled, err := s.cast(ctx, v.ID, "u1", 0, at)
	if err != nil || prev != -1 || canceled {
		t.Fatalf("%d %v %v", prev, canceled, err)
	}
	_, _, _ = s.cast(ctx, v.ID, "u2", 0, at.Add(time.Second))
	_, _, _ = s.cast(ctx, v.ID, "u3", 1, at.Add(2*time.Second))
	// 改票
	prev, canceled, err = s.cast(ctx, v.ID, "u1", 2, at.Add(3*time.Second))
	if err != nil || prev != 0 || canceled {
		t.Fatalf("改票：%d %v %v", prev, canceled, err)
	}
	// 再点同一个：取消
	prev, canceled, err = s.cast(ctx, v.ID, "u3", 1, at.Add(4*time.Second))
	if err != nil || prev != 1 || !canceled {
		t.Fatalf("取消：%d %v %v", prev, canceled, err)
	}
	tl, err := s.tally(ctx, v)
	if err != nil {
		t.Fatal(err)
	}
	if len(tl) != 3 || strings.Join(tl[0], ",") != "u2" || len(tl[1]) != 0 || strings.Join(tl[2], ",") != "u1" || tl.total() != 2 {
		t.Fatalf("tally = %v", tl)
	}
	// 截止后不能投
	if _, _, err := s.cast(ctx, v.ID, "u4", 0, now.Add(time.Hour+time.Second)); !errors.Is(err, errEnded) {
		t.Fatalf("截止后：%v", err)
	}
	// 截止那一秒还能投
	if _, _, err := s.cast(ctx, v.ID, "u4", 0, now.Add(time.Hour)); err != nil {
		t.Fatalf("截止那一秒：%v", err)
	}
	if _, _, err := s.cast(ctx, "vote_nope_00000000", "u", 0, at); !errors.Is(err, errNotFound) {
		t.Fatalf("不存在：%v", err)
	}
	// 已结算的不能投
	if ok, _ := s.close(ctx, v.ID, at); !ok {
		t.Fatal("第一次结算应成功")
	}
	if _, _, err := s.cast(ctx, v.ID, "u5", 0, at); !errors.Is(err, errEnded) {
		t.Fatalf("结算后：%v", err)
	}
}

func TestStoreDueAndClose(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	now := time.Unix(1_800_000_000, 0)
	early := newTestVote("vote_a_00000001", now, time.Minute)
	late := newTestVote("vote_b_00000002", now, time.Hour)
	for _, v := range []*Vote{late, early} {
		if err := s.create(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	due, err := s.due(ctx, now.Add(30*time.Minute))
	if err != nil || len(due) != 1 || due[0].ID != early.ID {
		t.Fatalf("due = %v %v", due, err)
	}
	due, _ = s.due(ctx, now.Add(2*time.Hour))
	if len(due) != 2 || due[0].ID != early.ID {
		t.Fatalf("应按截止时间排：%v", due)
	}
	// 结果只公布一次
	if ok, err := s.close(ctx, early.ID, now); !ok || err != nil {
		t.Fatal("第一次应成功")
	}
	if ok, _ := s.close(ctx, early.ID, now); ok {
		t.Fatal("第二次不该成功")
	}
	due, _ = s.due(ctx, now.Add(2*time.Hour))
	if len(due) != 1 || due[0].ID != late.ID {
		t.Fatalf("结算过的不该再出现：%v", due)
	}
	got, _ := s.get(ctx, early.ID)
	if got.Status != statusClosed {
		t.Fatalf("状态 %q", got.Status)
	}
}

const tpbVotesJSON = `{
  "vote_mbuoia09_5d90e04b": {
    "voteId": "vote_mbuoia09_5d90e04b", "title": "进行中", "options": ["赞成", "反对"], "allowedRoles": ["r1"],
    "endTime": "2030-01-01T00:00:00.000Z", "isAnonymous": false, "isRealTime": true,
    "channelId": "c1", "guildId": "g1", "createdBy": "u0",
    "votes": {"赞成": ["u1", "u2"], "反对": ["u3"]},
    "createdAt": "2029-12-31T00:00:00.000Z", "messageId": "m1"
  },
  "vote_mbuoia0a_00000000": {
    "voteId": "vote_mbuoia0a_00000000", "title": "已公布", "options": ["a", "b"], "allowedRoles": [],
    "endTime": "2020-01-01T00:00:00.000Z", "isAnonymous": true, "isRealTime": false,
    "channelId": "c1", "guildId": "g1", "createdBy": "u0", "votes": {"a": [], "b": ["u1"]},
    "createdAt": "2019-12-31T00:00:00.000Z", "messageId": "m2", "isProcessed": true
  },
  "vote_mbuoia0b_00000000": {
    "voteId": "vote_mbuoia0b_00000000", "title": "别的服", "options": ["a", "b"], "allowedRoles": [],
    "endTime": "2030-01-01T00:00:00.000Z", "channelId": "c9", "guildId": "other", "createdBy": "u0",
    "votes": {}, "createdAt": "2029-12-31T00:00:00.000Z"
  },
  "bad": {"voteId": "bad", "title": "x", "options": ["a", "b"], "guildId": "g1", "votes": {},
    "endTime": "2030-01-01T00:00:00.000Z", "createdAt": "2029-12-31T00:00:00.000Z"}
}`

func TestImportTPB(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	keep := func(g string) bool { return g == "g1" }
	n, err := s.importTPB(ctx, []byte(tpbVotesJSON), keep)
	if err != nil || n != 2 {
		t.Fatalf("导入 %d %v", n, err)
	}
	// 重复执行不会重复导入
	if n, err := s.importTPB(ctx, []byte(tpbVotesJSON), keep); err != nil || n != 0 {
		t.Fatalf("第二次导入 %d %v", n, err)
	}
	v, err := s.get(ctx, "vote_mbuoia09_5d90e04b")
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != statusOpen || v.MessageID != "m1" || v.Title != "进行中" || strings.Join(v.Roles, ",") != "r1" || !v.RealTime ||
		v.EndAt.UTC().Format(time.RFC3339) != "2030-01-01T00:00:00Z" {
		t.Fatalf("%+v", v)
	}
	tl, _ := s.tally(ctx, v)
	if strings.Join(tl[0], ",") != "u1,u2" || strings.Join(tl[1], ",") != "u3" {
		t.Fatalf("票没导对：%v", tl)
	}
	// 导入的投票可以接着投、改票
	if prev, _, err := s.cast(ctx, v.ID, "u3", 0, time.Unix(1_800_000_000, 0)); err != nil || prev != 1 {
		t.Fatalf("导入后改票：%d %v", prev, err)
	}
	done, _ := s.get(ctx, "vote_mbuoia0a_00000000")
	if done == nil || done.Status != statusClosed {
		t.Fatal("TPB 已公布过的应标成已结算，不再公布")
	}
	if _, err := s.get(ctx, "vote_mbuoia0b_00000000"); !errors.Is(err, errNotFound) {
		t.Fatal("别的服务器的不该导入")
	}
	if _, err := s.importTPB(ctx, []byte("{坏"), keep); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
}
