package wishboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// fakeDiscord 一个许愿论坛和里面的帖子。
type fakeDiscord struct {
	tags    []discordgo.ForumTag
	threads map[string]map[string]any // 帖子 ID → 当前的 locked、archived、applied_tags、content……
	posts   []string                  // 帖子里 bot 说的话
	reply   string                    // 最近一次只给本人看的回复
	modal   string                    // 最近一次弹出的表单
	deleted []string                  // 删掉的消息：频道/消息
	down    bool                      // 改帖子时报 500
}

func (f *fakeDiscord) RoundTrip(r *http.Request) (*http.Response, error) {
	var in map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	out, code := any(map[string]any{}), 200
	path := r.URL.Path[strings.Index(r.URL.Path, "/v")+1:]
	path = path[strings.Index(path, "/"):]
	parts := strings.Split(strings.Trim(path, "/"), "/")
	forum := func() any {
		return map[string]any{"id": "forum", "type": discordgo.ChannelTypeGuildForum, "available_tags": f.tags}
	}
	switch {
	case parts[0] == "interactions":
		if d, ok := in["data"].(map[string]any); ok {
			if c, ok := d["content"].(string); ok {
				f.reply = c
			}
			f.modal, _ = d["custom_id"].(string)
		}
	case parts[0] == "webhooks":
		f.reply, _ = in["content"].(string)
	case path == "/channels/forum" && r.Method == http.MethodPatch:
		b, _ := json.Marshal(in["available_tags"])
		_ = json.Unmarshal(b, &f.tags)
		for i := range f.tags {
			f.tags[i].ID = "tag-" + f.tags[i].Name
		}
		out = forum()
	case path == "/channels/forum":
		out = forum()
	case path == "/channels/forum/threads":
		id := fmt.Sprintf("t%d", len(f.threads)+1)
		f.threads[id] = map[string]any{"id": id, "name": in["name"], "applied_tags": in["applied_tags"], "content": in["message"].(map[string]any)["content"]}
		out = f.threads[id]
	case len(parts) == 2 && parts[0] == "channels":
		th := f.threads[parts[1]]
		switch {
		case th == nil:
			code, out = 404, map[string]any{"code": 10003, "message": "Unknown Channel"}
		case r.Method == http.MethodPatch && f.down:
			code = 403
		case r.Method == http.MethodPatch:
			for k, v := range in {
				th[k] = v
			}
			out = th
		}
	case len(parts) == 4 && parts[2] == "messages" && r.Method == http.MethodDelete:
		f.deleted = append(f.deleted, parts[1]+"/"+parts[3])
	case len(parts) == 4 && parts[2] == "messages" && r.Method == http.MethodPatch:
		if f.threads[parts[1]]["archived"] == true {
			code, out = 400, map[string]any{"code": 50083, "message": "Thread is archived"}
			break
		}
		f.threads[parts[1]]["content"] = in["content"]
		b, _ := json.Marshal(in["components"])
		f.threads[parts[1]]["buttons"] = string(b)
	case len(parts) == 3 && parts[2] == "messages":
		f.posts = append(f.posts, in["content"].(string))
	}
	b, _ := json.Marshal(out)
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, nil
}

type env struct {
	t  *testing.T
	d  *fakeDiscord
	rt *core.Runtime
	m  *Module
	n  int
}

func setup(t *testing.T) *env {
	t.Helper()
	cfg := &config.Config{Guilds: []config.Guild{{ID: "g", Key: "main", Primary: true}},
		Grants: []config.Grant{{Name: "许愿区", Roles: []string{"admin"}, Actions: map[string]config.Rule{actManage: {}, actLarge: {}}}}}
	cfg.WishBoard = config.WishBoard{Enabled: true, Forum: "forum"}
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, _ := discordgo.New("Bot x")
	d := &fakeDiscord{threads: map[string]map[string]any{}}
	s.Client = &http.Client{Transport: d}
	return &env{t: t, d: d, rt: core.NewRuntime(s, cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil))), m: New(cfg)}
}

func (e *env) interaction(user, channel string, typ discordgo.InteractionType, data discordgo.InteractionData) string {
	e.t.Helper()
	e.n++
	mem := &discordgo.Member{User: &discordgo.User{ID: user}}
	if strings.HasPrefix(user, "admin") {
		mem.Roles = []string{"admin"}
	}
	e.d.reply, e.d.modal = "", ""
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{ID: fmt.Sprint("i", e.n), AppID: "app", Token: "tok",
		Type: typ, GuildID: "g", ChannelID: channel, Member: mem, Data: data}}
	if !e.m.HandleComponent(context.Background(), e.rt, i) {
		e.t.Fatal("应该由许愿区处理")
	}
	return e.d.reply
}

func (e *env) click(user, channel, id string, vals ...string) string {
	return e.interaction(user, channel, discordgo.InteractionMessageComponent, discordgo.MessageComponentInteractionData{CustomID: id, Values: vals})
}

func (e *env) submit(user, channel, id string, kv ...string) string {
	var rows []discordgo.MessageComponent
	for n := 0; n < len(kv); n += 2 {
		rows = append(rows, &discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: kv[n], Value: kv[n+1]}}})
	}
	return e.interaction(user, channel, discordgo.InteractionModalSubmit, discordgo.ModalSubmitInteractionData{CustomID: id, Components: rows})
}

func (e *env) wish(user, kind, title string) string {
	return e.submit(user, "panel", idNew, fKind, kind, fTitle, title, fWant, "想要", fOffer, "能做", fNeed, "帮忙")
}

func (e *env) want(got, sub string) {
	e.t.Helper()
	if !strings.Contains(got, sub) {
		e.t.Fatalf("回复 %q 里应该有 %q", got, sub)
	}
}

// state 核对库里的状态和帖子的锁定、归档、标签。
func (e *env) state(thread, status string, locked, archived bool) {
	e.t.Helper()
	w, err := e.m.st.byThread(context.Background(), thread)
	if err != nil || w == nil {
		e.t.Fatalf("找不到愿望：%v", err)
	}
	th := e.d.threads[thread]
	a, _ := th["archived"].(bool)
	if w.Status != status || (th["locked"] == true) != locked || a != archived {
		e.t.Fatalf("状态 %s locked=%v archived=%v，应为 %s %v %v", w.Status, th["locked"], a, status, locked, archived)
	}
	if !strings.Contains(fmt.Sprint(th["applied_tags"]), "tag-"+tagNames[status]) {
		e.t.Fatalf("标签 %v 里没有 %s", th["applied_tags"], tagNames[status])
	}
}

func TestLifecycle(t *testing.T) {
	e := setup(t)
	e.want(e.wish("u", kindBuild, "做个\n工具"), "许愿成功")
	e.state("t1", stOpen, false, false)
	if e.d.threads["t1"]["name"] != "做个 工具" {
		t.Errorf("标题 %v", e.d.threads["t1"]["name"])
	}

	// 认领前：许愿人能改，别人不能；自己不能认领；没人做不能结愿
	e.want(e.click("x", "t1", idEdit), "只有许愿人")
	e.want(e.click("u", "t1", idClaim), "不能认领自己的")
	e.want(e.submit("u", "t1", idFinish), "还没有人认领")
	e.want(e.submit("u", "t1", idEdit, fKind, kindBuild, fTitle, "新标题", fWant, "改过", fOffer, "能做", fNeed, "帮忙"), "已修改")
	if th := e.d.threads["t1"]; th["name"] != "新标题" || !strings.Contains(th["content"].(string), "改过") {
		t.Errorf("帖子没跟着改：%v", th)
	}

	// 认领：开放讨论、可以有第二个冒险者；许愿人不能再改、不能撤下
	e.click("a", "t1", idClaim)
	if e.d.modal != idClaim {
		t.Errorf("应该弹认领表单，得到 %q", e.d.modal)
	}
	e.want(e.submit("a", "t1", idClaim, fNote, "写代码"), "认领成功")
	e.state("t1", stDoing, false, false)
	e.want(e.submit("a", "t1", idClaim, fNote, "再来"), "已经是这单的冒险者")
	e.want(e.submit("b", "t1", idClaim, fNote, "画图"), "认领成功")
	e.want(e.click("u", "t1", idEdit), "不能再修改")
	e.want(e.submit("u", "t1", idWithdraw), "不能撤下")

	// 退出：要写说明；还有人时继续执行，都走了才退回，且仍不能改需求
	e.want(e.submit("a", "t1", idQuit, fNote, " "), "要填")
	e.want(e.submit("a", "t1", idQuit, fNote, "没空了"), "已处理")
	e.state("t1", stDoing, false, false)
	e.want(e.submit("admin", "t1", idRemove+":b", fNote, "失联"), "已处理")
	e.state("t1", stOpen, false, false)
	e.want(e.click("u", "t1", idEdit), "不能再修改")

	// 再认领、结愿：锁帖归档，只记当时的冒险者
	e.want(e.submit("a", "t1", idClaim, fNote, "又有空了"), "认领成功")
	e.want(e.submit("a", "t1", idFinish), "只有许愿人")
	e.want(e.submit("u", "t1", idFinish, fNote, "谢谢"), "已结愿")
	e.state("t1", stDone, true, true)
	if e.d.threads["t1"]["buttons"] != "[]" {
		t.Errorf("结束后不该有按钮：%v", e.d.threads["t1"]["buttons"])
	}
	for u, n := range map[string]int{"a": 1, "b": 0} {
		if got, _ := e.m.st.doneCount(context.Background(), u); got != n {
			t.Errorf("%s 完成 %d 单，应为 %d", u, got, n)
		}
	}
	e.want(e.submit("b", "t1", idClaim, fNote, "晚了"), "已经结束")
}

func TestLargeOnlyByGrant(t *testing.T) {
	e := setup(t)
	e.wish("u", kindLarge, "大工程")
	e.want(e.submit("x", "t1", idClaim, fNote, "我来"), "大型工程")
	e.want(e.submit("admin", "t1", idClaim, fNote, "我来"), "认领成功")
	e.state("t1", stDoing, false, false)
}

func TestQuota(t *testing.T) {
	e := setup(t)
	for _, s := range []string{"一", "二", "三"} {
		e.want(e.wish("u", kindBuild, s), "许愿成功")
	}
	e.want(e.wish("u", kindBuild, "四"), "最多3个")
	e.want(e.wish("v", kindBuild, "别人的"), "许愿成功")
	// 撤下释放名额；帖子被直接删掉也释放
	e.want(e.submit("u", "t1", idWithdraw), "已撤下")
	e.state("t1", stWithdrawn, true, true)
	e.m.news = core.NewThrottle(100, 1)
	e.want(e.wish("u", kindBuild, "五"), "许愿成功")
	e.d.threads["t2"] = nil
	e.want(e.wish("u", kindBuild, "六"), "许愿成功")
	e.want(e.wish("u", kindBuild, "七"), "最多3个")
}

func TestManagerNeedsReason(t *testing.T) {
	e := setup(t)
	e.wish("u", kindBuild, "愿望")
	e.submit("a", "t1", idClaim, fNote, "我来")
	e.want(e.submit("x", "t1", idRemove+":a", fNote, "乱点"), "只有管理组")
	e.want(e.submit("admin", "t1", idWithdraw), "要填")
	e.want(e.submit("admin", "t1", idWithdraw, fNote, "重复"), "已撤下")
	e.state("t1", stWithdrawn, true, true)
	if n, _ := e.m.st.doneCount(context.Background(), "a"); n != 0 {
		t.Error("撤下不计完成")
	}
}

// 改帖子失败时库里的状态照样算数，后台重试把帖子补上。
func TestRetry(t *testing.T) {
	e := setup(t)
	e.wish("u", kindBuild, "愿望")
	e.d.down = true
	e.want(e.submit("a", "t1", idClaim, fNote, "我来"), "认领成功")
	if !strings.Contains(fmt.Sprint(e.d.threads["t1"]["applied_tags"]), "待认领") {
		t.Fatal("这时帖子标签应该还没改")
	}
	e.d.down = false
	e.m.retry(context.Background(), e.rt)
	e.state("t1", stDoing, false, false)
	if left, _ := e.m.st.dirty(context.Background()); len(left) != 0 {
		t.Errorf("还有 %d 个没补上", len(left))
	}
	// 归档了的帖子要先取消归档才能改首楼
	e.d.threads["t1"]["archived"] = true
	e.want(e.submit("a", "t1", idQuit, fNote, "不做了"), "已处理")
	e.state("t1", stOpen, false, false)
}

func TestTooLong(t *testing.T) {
	e := setup(t)
	got := e.submit("u", "panel", idNew, fKind, kindBuild, fTitle, "长", fWant, strings.Repeat("😀", 800), fOffer, strings.Repeat("😀", 300), fNeed, "x")
	e.want(got, "太长")
}

func TestMissingTags(t *testing.T) {
	if n := len(missingTags([]discordgo.ForumTag{{Name: "待认领"}, {Name: "求助"}})); n != len(tagOrder)-1 {
		t.Errorf("缺 %d 个", n)
	}
}

// 第一次启用自动发一个置顶、不锁的入口帖，重启不再发；以前锁着的会解锁。
func TestFirstPanelOnce(t *testing.T) {
	e := setup(t)
	e.m.firstPanel(context.Background(), e.rt)
	th := e.d.threads["t1"]
	th["locked"] = true
	e.m.firstPanel(context.Background(), e.rt)
	if len(e.d.threads) != 1 || th["locked"] != false || th["flags"] != float64(discordgo.ChannelFlagPinned) {
		t.Fatalf("入口帖 %v", e.d.threads)
	}
	if len(e.d.tags) != len(tagOrder) {
		t.Errorf("标签 %v", e.d.tags)
	}
}

// 入口帖、待认领的帖子里成员发的消息要删，管理的不删；执行中的不删；重启后照样认得。
func TestOnlyBotAndManagersSpeak(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	msg := func(ch string, bot bool, typ discordgo.MessageType) *discordgo.Message {
		return &discordgo.Message{ID: "m", ChannelID: ch, Type: typ, Author: &discordgo.User{ID: "x", Bot: bot}}
	}
	check := func(ch string, want bool) {
		t.Helper()
		if got := e.m.shouldDelete(msg(ch, false, discordgo.MessageTypeDefault)); got != want {
			t.Fatalf("%s 删不删：%v，应为 %v", ch, got, want)
		}
	}
	e.wish("u", kindBuild, "愿望")
	check("t1", true)
	check("别的频道", false)
	if e.m.shouldDelete(msg("t1", true, discordgo.MessageTypeDefault)) || e.m.shouldDelete(msg("t1", false, discordgo.MessageTypeChannelPinnedMessage)) {
		t.Fatal("bot 的消息和系统提示不删")
	}
	say := func(roles ...string) {
		m := msg("t1", false, discordgo.MessageTypeReply)
		m.Member = &discordgo.Member{Roles: roles}
		e.m.onMessage(ctx, e.rt, m)
	}
	say("admin")
	if len(e.d.deleted) != 0 {
		t.Fatal("管理的消息不删")
	}
	say("verified")
	if len(e.d.deleted) != 1 || e.d.deleted[0] != "t1/m" {
		t.Fatalf("删了 %v", e.d.deleted)
	}
	e.submit("a", "t1", idClaim, fNote, "我来")
	check("t1", false)
	e.submit("a", "t1", idQuit, fNote, "没空")
	check("t1", true)

	// 换个新模块＝重启：以前锁着的待认领帖子解锁，入口帖和待认领的继续删
	e.d.threads["t1"]["locked"] = true
	e.m = New(e.rt.Cfg)
	e.m.st.db = e.rt.Store.DB()
	if err := e.m.st.init(); err != nil {
		t.Fatal(err)
	}
	if err := e.m.unlockOld(ctx, e.rt); err != nil {
		t.Fatal(err)
	}
	e.m.loadQuiet(ctx, e.rt)
	e.m.firstPanel(ctx, e.rt)
	e.m.retry(ctx, e.rt)
	e.state("t1", stOpen, false, false)
	check("t1", true)
	check("t2", true)
}
