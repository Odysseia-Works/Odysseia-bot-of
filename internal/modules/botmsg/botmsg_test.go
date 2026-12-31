package botmsg

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/cmdperm"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func TestPayloadRoundTrip(t *testing.T) {
	embeds := []*discordgo.MessageEmbed{{Title: "t", Description: "d", Color: 5}}
	cases := []struct {
		kind string
		msgs []string
		p    payload
	}{
		{kindSend, nil, payload{Op: opSend, Act: actSend, Content: "hi", Note: "n"}},
		{kindSendPing, nil, payload{Op: opSend, Act: actSend, Embeds: embeds}},
		{kindSend, nil, payload{Op: opThread, Act: actThread, Content: "首楼", Title: "标题", Tags: []string{"1", "2"}}},
		{kindEdit, []string{mid}, payload{Op: opEdit, Act: actEditContent, Content: "", HasContent: true, Rearchive: true}},
		{kindEdit, []string{mid}, payload{Op: opEdit, Act: actDeleteEmbed, Embeds: []*discordgo.MessageEmbed{}, HasEmbeds: true}},
		{kindEdit, []string{mid}, payload{Op: opEdit, Act: actReplace, Content: "c", HasContent: true, Embeds: embeds, HasEmbeds: true}},
	}
	for n, c := range cases {
		a := &core.Action{Kind: c.kind, Messages: c.msgs, Extra: c.p.extra()}
		got, err := decode(a)
		if err != nil {
			t.Fatalf("#%d：%v", n, err)
		}
		if got.Op != c.p.Op || got.Act != c.p.Act || got.Content != c.p.Content || got.HasContent != (c.p.HasContent || c.p.Content != "") ||
			got.Title != c.p.Title || strings.Join(got.Tags, ",") != strings.Join(c.p.Tags, ",") || got.Note != c.p.Note || got.Rearchive != c.p.Rearchive ||
			len(got.Embeds) != len(c.p.Embeds) || got.HasEmbeds != (c.p.HasEmbeds || len(c.p.Embeds) > 0) {
			t.Fatalf("#%d：%+v", n, got)
		}
		if len(got.Embeds) > 0 && (got.Embeds[0].Title != "t" || got.Embeds[0].Color != 5) {
			t.Fatalf("#%d 卡片：%+v", n, got.Embeds[0])
		}
	}
}

func TestDecodeRejects(t *testing.T) {
	long := strings.Repeat("字", limitContent+1)
	many := make([]*discordgo.MessageEmbed, limitEmbeds+1)
	for i := range many {
		many[i] = &discordgo.MessageEmbed{Title: "x"}
	}
	bad := []struct {
		kind string
		msgs []string
		p    payload
	}{
		{kindEdit, nil, payload{Op: opSend, Content: "x"}},                             // 动作和内容对不上
		{kindSend, nil, payload{Op: opSend}},                                           // 没内容
		{kindSend, nil, payload{Op: opThread, Content: "x"}},                           // 没标题
		{kindSend, []string{mid}, payload{Op: opEdit, Content: "x", HasContent: true}}, // 发送的权限不能改消息
		{kindEdit, nil, payload{Op: opEdit, Content: "x", HasContent: true}},           // 没指定消息
		{kindEdit, []string{mid}, payload{Op: opEdit}},                                 // 没要改的
		{kindEdit, []string{mid}, payload{Op: "什么"}},                                   // 不认识
		{kindSend, nil, payload{Op: opSend, Content: long}},                            // 太长
		{kindEdit, []string{mid}, payload{Op: opEdit, Embeds: many, HasEmbeds: true}},  // 卡片太多
	}
	for n, c := range bad {
		if _, err := decode(&core.Action{Kind: c.kind, Messages: c.msgs, Extra: c.p.extra()}); err == nil {
			t.Errorf("#%d 应该报错", n)
		}
	}
	a := &core.Action{Kind: kindEdit, Messages: []string{mid}, Extra: map[string]string{"op": opEdit, "has_embeds": "1", "embeds": "坏"}}
	if _, err := decode(a); err == nil {
		t.Fatal("坏卡片 JSON 应报错")
	}
}

func TestDescribe(t *testing.T) {
	a := &core.Action{Kind: kindSendPing, GuildID: gid, ChannelID: cid, Extra: payload{Op: opSend, Act: actSend, Content: "@everyone 开会"}.extra()}
	lines := strings.Join(handler{}.Describe(nil, a), "\n")
	if !strings.Contains(lines, "以 bot 名义在 <#"+cid+"> 发一条消息") || !strings.Contains(lines, "允许提及") || !strings.Contains(lines, "> @everyone 开会") {
		t.Fatalf("%s", lines)
	}
	a = &core.Action{Kind: kindEdit, GuildID: gid, ChannelID: cid, Messages: []string{mid},
		Extra: payload{Op: opEdit, Act: actEditContent, HasContent: true}.extra()}
	lines = strings.Join(handler{}.Describe(nil, a), "\n")
	if !strings.Contains(lines, "编辑正文：https://discord.com/channels/"+gid+"/"+cid+"/"+mid) || !strings.Contains(lines, "正文：清空") {
		t.Fatalf("%s", lines)
	}
	a.Extra = payload{Op: opEdit, Act: actDeleteEmbed, Embeds: []*discordgo.MessageEmbed{}, HasEmbeds: true}.extra()
	if lines := strings.Join(handler{}.Describe(nil, a), "\n"); !strings.Contains(lines, "嵌入卡片：全部去掉") {
		t.Fatalf("%s", lines)
	}
}

func TestMentionNote(t *testing.T) {
	ping := &core.Action{Kind: kindSendPing}
	quiet := &core.Action{Kind: kindSend}
	no := func() (bool, bool) { return false, true }
	yes := func() (bool, bool) { return true, true }
	unknown := func() (bool, bool) { return false, false }
	embedOnly := payload{Embeds: []*discordgo.MessageEmbed{{Title: "x"}}}
	if mentionNote(quiet, embedOnly, cid, no) != "" {
		t.Fatal("不允许提及时不提醒")
	}
	if !strings.Contains(mentionNote(ping, embedOnly, cid, no), "永远不会推送通知") {
		t.Fatal("只有卡片时要提醒")
	}
	everyone := payload{Content: "@here 来开会"}
	if !strings.Contains(mentionNote(ping, everyone, cid, no), "没有「提及所有人」权限") {
		t.Fatal("没有权限时要提醒")
	}
	if mentionNote(ping, everyone, cid, yes) != "" || mentionNote(ping, everyone, cid, unknown) != "" || mentionNote(ping, everyone, cid, nil) != "" {
		t.Fatal("有权限或查不到时不提醒")
	}
}

func TestPicker(t *testing.T) {
	msg := &discordgo.Message{ID: mid, GuildID: gid, ChannelID: cid, Content: "你好",
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{}}}
	for range 9 {
		msg.Embeds = append(msg.Embeds, &discordgo.MessageEmbed{Title: "x"})
	}
	msg.Embeds = append(msg.Embeds, &discordgo.MessageEmbed{Type: discordgo.EmbedTypeLink})
	text, rows := picker(msg)
	if !strings.Contains(text, "正文 2 字　|　嵌入卡片 9 个") || !strings.Contains(text, "带按钮") || !strings.Contains(text, "1 个由 Discord 自动生成的链接预览") {
		t.Fatalf("%s", text)
	}
	n := 0
	for _, r := range rows {
		comps := r.(discordgo.ActionsRow).Components
		if len(comps) > 5 {
			t.Fatal("一行最多 5 个按钮")
		}
		for _, c := range comps {
			b := c.(discordgo.Button)
			if len(b.CustomID) > 100 {
				t.Fatalf("custom_id 太长：%q", b.CustomID)
			}
			n++
		}
	}
	// 正文 + 8 张卡片（最多显示 8 个）+ 新增 + 取消
	if n != 11 || len(rows) != 3 {
		t.Fatalf("按钮 %d 个、%d 行", n, len(rows))
	}
}

func TestAtoi(t *testing.T) {
	for in, want := range map[string]int{"0": 0, "12": 12, "": -1, "new": -1, "-1": -1, "99999": -1} {
		if got := atoi(in); got != want {
			t.Errorf("%q：%d", in, got)
		}
	}
}

func TestCallEmbed(t *testing.T) {
	e := callEmbed(&core.Action{ActorID: "u", Reason: "开会"})
	if e.Title != "📢 讨论呼叫" || len(e.Fields) != 2 || e.Fields[0].Value != "开会" || e.Fields[1].Value != "<@u>" {
		t.Fatalf("%+v", e)
	}
	if e := callEmbed(&core.Action{ActorID: "u"}); len(e.Fields) != 1 {
		t.Fatal("没原因时不显示原因栏")
	}
}

func TestLogEmbed(t *testing.T) {
	a := &core.Action{ID: "op1", Kind: kindSendPing, GuildID: gid, ActorID: "u", Extra: map[string]string{"approver": "boss"}}
	before := &snapshot{Content: strings.Repeat("长", 1000)}
	e := logEmbed(a, mid, cid, actEditContent, before, snapshot{Content: "```新```"}, "备注")
	var names []string
	for _, f := range e.Fields {
		names = append(names, f.Name)
		if len([]rune(f.Value)) > 1024 {
			t.Fatalf("字段 %s 超过 1024 字", f.Name)
		}
	}
	if got := strings.Join(names, ","); got != "操作人,所在频道,目标消息,允许提及,批准人,变更前,变更后,备注,完整内容" {
		t.Fatalf("%s", got)
	}
	if strings.Contains(e.Fields[6].Value, "```新```") {
		t.Fatal("内容里的 ``` 要换掉，不然会把代码块截断")
	}
}

// 新指令都登记在 cmdperm 里，不会全员可见。
func TestCommandsRegistered(t *testing.T) {
	cfg := &config.Config{Grants: []config.Grant{{Name: "管理组", Roles: []string{"2"},
		Actions: map[string]config.Rule{kindSend: {}, kindEdit: {}, kindCall: {}}}}}
	for _, p := range cmdperm.Build(cfg, "1", map[string]bool{"2": true}, New().Commands()) {
		if p.Public {
			t.Errorf("指令 %q 会全员可见：%s", p.Name, p.Note)
		}
	}
}

func openHistory(t *testing.T) (*historyStore, *sql.DB) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &historyStore{db: st.DB()}, st.DB()
}

func TestHistoryStore(t *testing.T) {
	s, _ := openHistory(t)
	ctx := context.Background()
	if r, err := s.latest(ctx, "g", "m"); err != nil || r != nil {
		t.Fatalf("没记录时：%v %v", r, err)
	}
	base := time.Unix(1_800_000_000, 0)
	// 发送：没有「改动前」
	if err := s.insert(ctx, record{GuildID: "g", ChannelID: "c", MessageID: "m", EditorID: "u1", Action: actSend,
		After: snapshot{Content: "v0"}, CreatedAt: base, ActionID: "a0"}); err != nil {
		t.Fatal(err)
	}
	r, _ := s.latest(ctx, "g", "m")
	if r == nil || r.HasBefore || r.After.Content != "v0" || r.Action != actSend {
		t.Fatalf("%+v", r)
	}
	// 改 40 次，只留最近 30 条
	for i := 1; i <= 40; i++ {
		err := s.insert(ctx, record{GuildID: "g", ChannelID: "c", MessageID: "m", EditorID: "u2", Action: actEditEmbed, HasBefore: true,
			Before: snapshot{Content: fmt.Sprintf("v%d", i-1)}, After: snapshot{Content: fmt.Sprintf("v%d", i),
				Embeds: []*discordgo.MessageEmbed{{Type: discordgo.EmbedTypeRich, Title: "t"}}},
			CreatedAt: base.Add(time.Duration(i) * time.Minute), ActionID: fmt.Sprintf("a%d", i)})
		if err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.list(ctx, "g", "m", 100)
	if err != nil || len(list) != maxHistory {
		t.Fatalf("应留 %d 条，实际 %d %v", maxHistory, len(list), err)
	}
	if list[0].After.Content != "v40" || list[0].Before.Content != "v39" || !list[0].HasBefore || list[len(list)-1].After.Content != "v11" {
		t.Fatalf("顺序不对：%+v … %+v", list[0], list[len(list)-1])
	}
	if e := list[0].After.Embeds; len(e) != 1 || e[0].Title != "t" || e[0].Type != "" {
		t.Fatalf("卡片：%+v", e)
	}
	// 别的消息不受影响
	_ = s.insert(ctx, record{GuildID: "g", ChannelID: "c", MessageID: "m2", EditorID: "u", Action: actSend, After: snapshot{Content: "x"}})
	if l, _ := s.list(ctx, "g", "m2", 10); len(l) != 1 {
		t.Fatal("别的消息的记录")
	}
}

func TestImportTPBHistory(t *testing.T) {
	s, _ := openHistory(t)
	ctx := context.Background()
	// 按 TPB 的 botMessage.sqlite 的表结构建一个小库
	path := filepath.Join(t.TempDir(), "botMessage.sqlite")
	src, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = src.Exec(`CREATE TABLE bot_message_history (
            id INTEGER PRIMARY KEY AUTOINCREMENT, guild_id TEXT NOT NULL, channel_id TEXT NOT NULL, message_id TEXT NOT NULL,
            editor_id TEXT NOT NULL, action TEXT NOT NULL, before_content TEXT, before_embeds TEXT, after_content TEXT,
            after_embeds TEXT, created_at TEXT NOT NULL);
INSERT INTO bot_message_history(guild_id,channel_id,message_id,editor_id,action,before_content,before_embeds,after_content,after_embeds,created_at) VALUES
 ('g','c','m','u1','send',NULL,NULL,'第一版','[]','2026-07-29T04:34:01.086Z'),
 ('g','c','m','u2','edit_embed','第一版','[]','第一版','[{"type":"rich","title":"规则","color":6737151,"content_scan_version":0}]','2026-07-29T05:12:30.730Z'),
 ('other','c','m9','u1','send',NULL,NULL,'x','[]','2026-07-29T05:14:44.084Z');`)
	src.Close()
	if err != nil {
		t.Fatal(err)
	}
	keep := func(g string) bool { return g == "g" }
	n, err := s.importTPB(ctx, path, keep)
	if err != nil || n != 2 {
		t.Fatalf("搬了 %d %v", n, err)
	}
	if n, err := s.importTPB(ctx, path, keep); err != nil || n != 0 {
		t.Fatalf("重复搬：%d %v", n, err)
	}
	list, _ := s.list(ctx, "g", "m", 10)
	if len(list) != 2 || list[0].Action != actEditEmbed || list[0].EditorID != "u2" || list[0].ActionID != "tpb:2" ||
		list[0].CreatedAt.UTC().Format(time.RFC3339) != "2026-07-29T05:12:30Z" || list[1].HasBefore {
		t.Fatalf("%+v", list)
	}
	if e := list[0].After.Embeds; len(e) != 1 || e[0].Title != "规则" || e[0].Type != "" || e[0].Color != 6737151 {
		t.Fatalf("卡片：%+v", e)
	}
	// 撤销用的是「改动前」
	if !list[0].HasBefore || list[0].Before.Content != "第一版" || len(list[0].Before.Embeds) != 0 {
		t.Fatalf("改动前：%+v", list[0].Before)
	}
	if l, _ := s.list(ctx, "other", "m9", 10); len(l) != 0 {
		t.Fatal("别的服务器的不该搬")
	}
	if _, err := s.importTPB(ctx, filepath.Join(t.TempDir(), "没有.sqlite"), keep); err == nil {
		t.Fatal("文件不存在应报错")
	}
}

// /呼叫所有人 并进 /机器人消息，作为子指令「呼叫所有人」（可选的原因）。
func TestCallMerged(t *testing.T) {
	var found bool
	for _, c := range New().Commands() {
		if c.Name == "呼叫所有人" {
			t.Fatal("不该再有单独的 /呼叫所有人")
		}
		if c.Name != cmdMain {
			continue
		}
		for _, o := range c.Options {
			if o.Name == subCall {
				found = len(o.Options) == 1 && o.Options[0].Name == optReason && !o.Options[0].Required
			}
		}
	}
	if !found {
		t.Fatal("/机器人消息 下没有「呼叫所有人」子指令")
	}
}

func TestProtectedChannel(t *testing.T) {
	cfg := &config.Config{
		Guilds: []config.Guild{{Key: "main", ID: "g1", Channels: map[string]string{
			"log": "c-log", "announce": "c-ann", "approval": "c-appr", "bot_monitor": "c-mon", "botmsg_log": "c-bml", "appoint": "c-apt",
		}}},
		RoleApply: map[string]config.RoleApply{
			"r1": {Announce: "c-thread"},
			"r2": {Announce: config.AnnounceOff},
		},
	}
	for _, ch := range []string{"c-log", "c-ann", "c-appr", "c-mon", "c-bml", "c-apt", "c-thread"} {
		if protectedChannel(cfg, "g1", ch) == "" {
			t.Errorf("%s 应该禁止编辑", ch)
		}
	}
	for _, ch := range []string{"c-other", "", config.AnnounceOff} {
		if protectedChannel(cfg, "g1", ch) != "" {
			t.Errorf("%q 不应该禁止编辑", ch)
		}
	}
	// 别的服务器的频道键不串
	if protectedChannel(cfg, "g2", "c-log") != "" {
		t.Error("g2 没配 log，不应拦")
	}
}

// 右键消息「编辑机器人消息」：是消息右键菜单，登记在 cmdperm 里按 botmsg_edit 决定谁看得到。
func TestEditMenu(t *testing.T) {
	var menu *discordgo.ApplicationCommand
	for _, c := range New().Commands() {
		if c.Type == discordgo.MessageApplicationCommand {
			menu = c
		}
	}
	if menu == nil || menu.Name != MenuEdit || len(menu.Options) != 0 || menu.Description != "" {
		t.Fatalf("右键菜单：%+v", menu)
	}
	cfg := &config.Config{Grants: []config.Grant{
		{Name: "管理组", Roles: []string{"2"}, Actions: map[string]config.Rule{kindEdit: {}}},
		{Name: "只能发", Roles: []string{"3"}, Actions: map[string]config.Rule{kindSend: {}}},
	}}
	for _, p := range cmdperm.Build(cfg, "1", map[string]bool{"2": true, "3": true}, []*discordgo.ApplicationCommand{menu}) {
		allowed := map[string]bool{}
		for _, perm := range p.Perms {
			if perm.Permission {
				allowed[perm.ID] = true
			}
		}
		if p.Public || !allowed["2"] || allowed["3"] || allowed["1"] {
			t.Errorf("「%s」应该只有能编辑的组看得到：%+v %v", p.Name, p, allowed)
		}
	}
}

// 留档频道下面的子区、帖子也算留档：沿上级链逐级查，命中哪一级都拦。
func TestProtectedChain(t *testing.T) {
	cfg := &config.Config{
		Guilds:    []config.Guild{{Key: "main", ID: "g1", Channels: map[string]string{"announce": "c-ann", "log": "c-log"}}},
		RoleApply: map[string]config.RoleApply{"r1": {Announce: "c-thread"}},
	}
	cases := []struct {
		chain []string
		hit   string
	}{
		{[]string{"c-ann", "cat"}, "c-ann"},
		{[]string{"th-under-ann", "c-ann", "cat"}, "c-ann"}, // 公示下面的子区（批量永封的逐人公示）
		{[]string{"th-under-log", "c-log"}, "c-log"},
		{[]string{"c-thread", "c-other", "cat"}, "c-thread"},
		{[]string{"th", "c-other", "cat"}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		id, name := protectedChain(cfg, "g1", c.chain)
		if id != c.hit || (name == "") != (c.hit == "") {
			t.Errorf("%v：命中 %q %q，应该是 %q", c.chain, id, name, c.hit)
		}
	}
	if w := protectedWhere("c-ann", "c-ann", "处罚公示频道"); w != "<#c-ann> 是处罚公示频道" {
		t.Errorf("%s", w)
	}
	if w := protectedWhere("th", "c-ann", "处罚公示频道"); !strings.Contains(w, "<#th>") || !strings.Contains(w, "<#c-ann> 下面的子区") {
		t.Errorf("%s", w)
	}
}

// 发起编辑时（Request）和取消息时（fetch）都要拦住留档频道下面子区里的 bot 消息；别处的子区照常。
func TestEditProtectedThread(t *testing.T) {
	s, _ := discordgo.New("Bot test")
	s.Client = &http.Client{Transport: fakeAPI{}}
	s.MaxRestRetries = 0
	s.State.User = &discordgo.User{ID: "bot"}
	if err := s.State.GuildAdd(&discordgo.Guild{ID: "g1", Channels: []*discordgo.Channel{
		{ID: "100000000000002001", GuildID: "g1", Type: discordgo.ChannelTypeGuildText},
		{ID: "100000000000002002", GuildID: "g1", Type: discordgo.ChannelTypeGuildText},
	}, Threads: []*discordgo.Channel{
		{ID: "100000000000003001", GuildID: "g1", ParentID: "100000000000002001", Type: discordgo.ChannelTypeGuildPublicThread},
		{ID: "100000000000003002", GuildID: "g1", ParentID: "100000000000002002", Type: discordgo.ChannelTypeGuildPublicThread},
	}}); err != nil {
		t.Fatal(err)
	}
	rt := &core.Runtime{S: s, Cfg: &config.Config{
		Guilds: []config.Guild{{Key: "main", ID: "g1", Channels: map[string]string{"announce": "100000000000002001"}}},
	}}
	ctx := context.Background()
	edit := func(ch string) *core.Action {
		return &core.Action{Kind: kindEdit, GuildID: "g1", ChannelID: ch, Messages: []string{mid},
			Extra: payload{Op: opEdit, Act: actEditContent, Content: "改掉", HasContent: true}.extra()}
	}
	actor := policy.Subject{UserID: "u1"}
	for _, ch := range []string{"100000000000002001", "100000000000003001"} {
		if _, err := (handler{}).Request(ctx, rt, edit(ch), actor); err == nil || !strings.Contains(err.Error(), "留档记录") {
			t.Errorf("%s 里的 bot 消息不该能发起编辑：%v", ch, err)
		}
	}
	if _, err := (handler{}).Request(ctx, rt, edit("100000000000003002"), actor); err != nil {
		t.Errorf("别处的子区应该能编辑：%v", err)
	}
	// 发消息不受这条限制
	send := &core.Action{Kind: kindSend, GuildID: "g1", ChannelID: "100000000000003001", Extra: payload{Op: opSend, Act: actSend, Content: "x"}.extra()}
	if _, err := (handler{}).Request(ctx, rt, send, actor); err != nil {
		t.Errorf("在子区里发消息不该被拦：%v", err)
	}

	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{GuildID: "g1", ChannelID: "100000000000002002",
		Member: &discordgo.Member{User: &discordgo.User{ID: "u1"}}}}
	for _, ch := range []string{"100000000000002001", "100000000000003001"} {
		if msg, why := fetch(ctx, rt, i, ch+"-"+mid, true); msg != nil || !strings.Contains(why, "留档记录") {
			t.Errorf("%s：取来编辑应该被拦：%q", ch, why)
		}
		if msg, why := fetch(ctx, rt, i, ch+"-"+mid, false); msg == nil {
			t.Errorf("%s：只读取用（复制内容）不该被拦：%q", ch, why)
		}
	}
	if msg, why := fetch(ctx, rt, i, "100000000000003002-"+mid, true); msg == nil {
		t.Errorf("别处子区里的 bot 消息应该能取来编辑：%q", why)
	}
}

// fakeAPI 任何消息查询都回一条 bot 自己发的消息。
type fakeAPI struct{}

func (fakeAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Status: "OK", Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"id":"` + mid + `","author":{"id":"bot"}}`)), Request: r}, nil
}

// /机器人消息 推送通知：只认 notify_roles 里的组；发出去只放行这一个组的提及。
func TestPushNotify(t *testing.T) {
	cfg := &config.Config{NotifyRoles: []config.NotifyRole{{Role: "100000000000000031", Description: "API 重置提醒"}}}
	if !isNotifyRole(cfg, "100000000000000031") || isNotifyRole(cfg, "100000000000000032") || isNotifyRole(cfg, "") {
		t.Fatal("只有 notify_roles 里的组算通知身份组")
	}
	var found bool
	for _, c := range New().Commands() {
		if c.Name != cmdMain {
			continue
		}
		for _, o := range c.Options {
			if o.Name == subPush {
				found = len(o.Options) == 2 && o.Options[0].Name == optRole && o.Options[0].Required && o.Options[1].Name == optContent && o.Options[1].Required
			}
		}
	}
	if !found {
		t.Fatal("/机器人消息 下没有「推送通知」子指令")
	}
	a := &core.Action{Kind: kindPush, ChannelID: "100000000000000041", ActorID: "100000000000000021", RoleID: "100000000000000031", Reason: "额度重置了"}
	if e := pushEmbed(a); e.Description != "额度重置了" || len(e.Fields) != 1 {
		t.Fatalf("卡片不对：%+v", e)
	}
	lines := strings.Join(pushHandler{}.Describe(nil, a), "\n")
	if !strings.Contains(lines, "<@&100000000000000031>") || !strings.Contains(lines, "额度重置了") {
		t.Fatalf("确认卡不对：%s", lines)
	}
	if _, ok := core.HandlerFor(kindPush); !ok {
		t.Fatal("notify_push 没注册")
	}
}
