package ticket

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	idIntakeCh  = "100000000000000051"
	idSender    = "100000000000000052"
	idReporter  = "100000000000000053"
	idTicketCh  = "100000000000000054"
	idTicketCh2 = "100000000000000055"
)

// testModule 带一个临时数据库的模块（只用库，不连 Discord）。
func testModule(t *testing.T) *Module {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := &config.Config{Ticket: *testCfg()}
	c.Ticket.IntakeChannelID, c.Ticket.IntakeSenderID = idIntakeCh, idSender
	m := New(c)
	m.st.db = st.DB()
	if err := m.st.init(); err != nil {
		t.Fatal(err)
	}
	return m
}

func openJSON(reportID string, mod func(map[string]any)) string {
	v := map[string]any{"v": 1, "kind": "platform_report", "reportId": reportID, "reporterDiscordId": idReporter, "type": "platform",
		"fields":    map[string]any{"target": "某帖子", "link": "https://example.com/p/1", "reason": "引战", "description": "说明", "evidence": ""},
		"handleUrl": "https://example.com/handle/1", "locale": "zh"}
	if mod != nil {
		mod(v)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func TestParseIntakeOpen(t *testing.T) {
	req, code := parseIntake(openJSON("r-1", nil))
	if code != "" {
		t.Fatalf("合格的开单请求：%s", code)
	}
	if req.Kind != intakeKindOpen || req.ReportID != "r-1" || req.ReporterID != idReporter || req.TypeID != "platform" ||
		req.Fields["target"] != "某帖子" || req.HandleURL != "https://example.com/handle/1" || req.En {
		t.Errorf("%+v", req)
	}
	// 外面包了代码块也认
	if _, code := parseIntake("```json\n" + openJSON("r-1", nil) + "\n```"); code != "" {
		t.Error("代码块里的也要认")
	}
	// 平台把整段 JSON 卡在 2000 字以内；中文一个字 3 字节，按字节算会把合格的请求当成超长
	long := openJSON("r-1", func(v map[string]any) { v["fields"] = map[string]any{"description": strings.Repeat("说", 1800)} })
	if req, code := parseIntake(long); code != "" || len([]rune(req.Fields["description"])) != 1800 {
		t.Errorf("1800 个汉字的说明要能收：%s", code)
	}
	if req, _ := parseIntake(openJSON("r-1", func(v map[string]any) { v["locale"] = "en"; delete(v, "handleUrl") })); !req.En || req.HandleURL != "" {
		t.Error("英文、没有处理页网址")
	}
}

func TestParseIntakeBad(t *testing.T) {
	cases := map[string]struct {
		content  string
		reportID string // 能读出来就要带上
	}{
		"空":         {"", ""},
		"不是 JSON":   {"你好 @everyone", ""},
		"JSON 坏了":   {`{"v":1,"reportId":"r"`, ""},
		"数组":        {`[1,2]`, ""},
		"没有编号":      {`{"v":1,"kind":"platform_report"}`, ""},
		"编号有空格":     {`{"v":1,"kind":"platform_report","reportId":"a b"}`, ""},
		"编号太长":      {`{"v":1,"reportId":"` + strings.Repeat("a", 129) + `"}`, ""},
		"编号不是字符串":   {`{"v":1,"reportId":5}`, ""},
		"太长":        {`{"reportId":"r","x":"` + strings.Repeat("a", 5000) + `"}`, ""},
		"版本不对":      {openJSON("r-2", func(v map[string]any) { v["v"] = 2 }), "r-2"},
		"不认识的 kind": {openJSON("r-3", func(v map[string]any) { v["kind"] = "hello" }), "r-3"},
		"举报人不是雪花":   {openJSON("r-4", func(v map[string]any) { v["reporterDiscordId"] = "<@&1>" }), "r-4"},
		"类型名不合规":    {openJSON("r-5", func(v map[string]any) { v["type"] = "../x" }), "r-5"},
		"字段不是字符串":   {openJSON("r-6", func(v map[string]any) { v["fields"] = map[string]any{"target": 1} }), "r-6"},
		"fields 不对": {openJSON("r-7", func(v map[string]any) { v["fields"] = "x" }), "r-7"},
		"网址不是字符串":   {openJSON("r-8", func(v map[string]any) { v["handleUrl"] = true }), "r-8"},
		"结果行不是两项":   {`{"v":1,"kind":"platform_result","reportId":"r-9","lines":[["只有一项"]]}`, "r-9"},
		"结果标题不是字符串": {`{"v":1,"kind":"platform_result","reportId":"r-10","title":1}`, "r-10"},
	}
	for name, c := range cases {
		req, code := parseIntake(c.content)
		if code != intakeErrBadRequest {
			t.Errorf("%s：应是 bad_request，得到 %q", name, code)
			continue
		}
		got := ""
		if req != nil {
			got = req.ReportID
		}
		if got != c.reportID {
			t.Errorf("%s：reportId %q，应为 %q", name, got, c.reportID)
		}
	}
}

func TestParseIntakeResult(t *testing.T) {
	req, code := parseIntake(`{"v":1,"kind":"platform_result","reportId":"r-1","title":"已处理","lines":[["处理人","管理员甲"],["结果","删除"]],"note":"谢谢"}`)
	if code != "" || req.Title != "已处理" || len(req.Lines) != 2 || req.Lines[1] != [2]string{"结果", "删除"} || req.Note != "谢谢" {
		t.Fatalf("%+v %s", req, code)
	}
	e := resultEmbed(req)
	if !strings.Contains(e.Title, "已处理") || e.Description != "谢谢" || len(e.Fields) != 2 || e.Fields[0].Name != "处理人" || e.Fields[0].Value != "管理员甲" {
		t.Errorf("结果嵌入：%+v", e)
	}
	// 空的、超长的都要能发出去（Discord 不收空字段）
	req.Lines = append(req.Lines, [2]string{"", ""}, [2]string{"长", strings.Repeat("字", 3000)})
	req.Title = ""
	e = resultEmbed(req)
	if e.Title == "" || e.Fields[2].Name == "" || e.Fields[2].Value == "" || len([]rune(e.Fields[3].Value)) > 1024 {
		t.Error("空字段、超长字段要处理")
	}
}

func TestIntakeReplyJSON(t *testing.T) {
	if got := intakeOpened("r-1", idTicketCh, 7).JSON(); got != `{"v":1,"reportId":"r-1","ok":true,"channelId":"`+idTicketCh+`","ticketNumber":7}` {
		t.Error(got)
	}
	if got := intakeFail("r-1", intakeErrNotMember).JSON(); got != `{"v":1,"reportId":"r-1","ok":false,"error":"not_member"}` {
		t.Error(got)
	}
	if got := (intakeReply{V: 1, ReportID: "r-1", OK: true}).JSON(); got != `{"v":1,"reportId":"r-1","ok":true}` {
		t.Error(got)
	}
}

func TestAcceptIntake(t *testing.T) {
	f := &config.Ticket{IntakeChannelID: idIntakeCh, IntakeSenderID: idSender}
	msg := func(ch, author string) *discordgo.Message {
		return &discordgo.Message{ID: "1", ChannelID: ch, Author: &discordgo.User{ID: author}}
	}
	if !acceptIntake(msg(idIntakeCh, idSender), f, idBot) {
		t.Error("收件频道里发送账号发的要处理")
	}
	for name, mm := range map[string]*discordgo.Message{
		"别人发的":   msg(idIntakeCh, idReporter),
		"别的频道":   msg(idTicketCh, idSender),
		"没有作者":   {ChannelID: idIntakeCh},
		"系统消息":   {ChannelID: idIntakeCh, Author: &discordgo.User{ID: idSender}, Type: discordgo.MessageTypeChannelPinnedMessage},
		"nil 消息": nil,
	} {
		if acceptIntake(mm, f, idBot) {
			t.Errorf("%s 不该处理", name)
		}
	}
	// 配错了把发送账号写成 bot 自己：不处理自己的回复，免得自己回自己
	if acceptIntake(msg(idIntakeCh, idBot), &config.Ticket{IntakeChannelID: idIntakeCh, IntakeSenderID: idBot}, idBot) {
		t.Error("bot 自己发的不处理")
	}
	if acceptIntake(msg(idIntakeCh, idSender), &config.Ticket{}, idBot) {
		t.Error("没配收件不处理")
	}
}

func TestPickCatchUp(t *testing.T) {
	f := &config.Ticket{IntakeChannelID: idIntakeCh, IntakeSenderID: idSender}
	now := time.Now()
	req := func(id string, age time.Duration) *discordgo.Message {
		return &discordgo.Message{ID: id, ChannelID: idIntakeCh, Author: &discordgo.User{ID: idSender}, Timestamp: now.Add(-age)}
	}
	msgs := []*discordgo.Message{ // 新 → 旧
		{ID: "100000000000000909", ChannelID: idIntakeCh, Author: &discordgo.User{ID: idBot}, MessageReference: &discordgo.MessageReference{MessageID: "100000000000000902"}},
		req("100000000000000903", time.Minute),
		req("100000000000000902", 2*time.Minute),
		{ID: "100000000000000901", ChannelID: idIntakeCh, Author: &discordgo.User{ID: idReporter}, Timestamp: now},
		req("99000000000000900", 3*time.Minute), // 位数少的更早
		req("100000000000000800", 48*time.Hour),
	}
	todo, replied := pickCatchUp(msgs, f, idBot, now.Add(-intakeCatchUpAge))
	if len(todo) != 2 || todo[0].ID != "99000000000000900" || todo[1].ID != "100000000000000903" {
		t.Errorf("要补的按先后：%v", ids(todo))
	}
	if len(replied) != 1 || replied[0].ID != "100000000000000902" {
		t.Errorf("已经回复过的：%v", ids(replied))
	}
}

func ids(ms []*discordgo.Message) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

// fakeSide 假的 Discord 操作：记下开了几次单、发了几次结果。
type fakeSide struct {
	member  bool
	memErr  error
	openErr error
	opens   []openReq
	posts   []*discordgo.MessageEmbed
	postErr error
	m       *Module
	nextCh  []string
}

func (f *fakeSide) IsMember(context.Context, string) (bool, error) { return f.member, f.memErr }

func (f *fakeSide) Open(ctx context.Context, _ *config.Ticket, req openReq) (*ticketRow, error) {
	f.opens = append(f.opens, req)
	if f.openErr != nil {
		return nil, f.openErr
	}
	ch := f.nextCh[0]
	f.nextCh = f.nextCh[1:]
	t := &ticketRow{ChannelID: ch, GuildID: req.GuildID, Number: 100 + len(f.opens), ComplainantID: req.UserID, TypeID: req.Type.ID,
		Form: req.Form, Locale: "zh", Source: req.Source, ReportID: req.ReportID, CreatedAt: time.Now()}
	return t, f.m.st.insert(ctx, t)
}

func (f *fakeSide) PostResult(_ context.Context, _ *ticketRow, e *discordgo.MessageEmbed) error {
	f.posts = append(f.posts, e)
	return f.postErr
}

func TestProcessIntakeIdempotent(t *testing.T) {
	ctx := context.Background()
	m := testModule(t)
	side := &fakeSide{member: true, m: m, nextCh: []string{idTicketCh, idTicketCh2}}
	req, _ := parseIntake(openJSON("r-1", func(v map[string]any) {
		v["fields"] = map[string]any{"target": "某帖子", "reason": strings.Repeat("长", 2000), "unknown": "不要"}
	}))
	r := m.processIntake(ctx, m.cfg(), side, idGuild, req)
	if !r.OK || r.ChannelID != idTicketCh || r.TicketNumber == nil || *r.TicketNumber != 101 {
		t.Fatalf("开单：%+v", r)
	}
	o := side.opens[0]
	if o.UserID != idReporter || o.Source != sourcePlatform || o.ReportID != "r-1" || o.HandleURL == "" || o.Type.ID != "platform" {
		t.Errorf("开单参数：%+v", o)
	}
	if _, ok := o.Form["unknown"]; ok || len([]rune(o.Form["reason"])) != config.TicketParagraphMax {
		t.Errorf("只留类型里有的字段、按长度截断：%v", o.Form)
	}
	// 同一个 reportId 再来：不再开单，回同样的结果
	again := m.processIntake(ctx, m.cfg(), side, idGuild, req)
	if len(side.opens) != 1 || again.JSON() != r.JSON() {
		t.Errorf("重复到达：开了 %d 次，回复 %s", len(side.opens), again.JSON())
	}
}

func TestProcessIntakeErrors(t *testing.T) {
	ctx := context.Background()
	m := testModule(t)
	side := &fakeSide{member: false, m: m, nextCh: []string{idTicketCh}}
	req, _ := parseIntake(openJSON("r-1", nil))
	if r := m.processIntake(ctx, m.cfg(), side, idGuild, req); r.OK || r.Error != intakeErrNotMember {
		t.Errorf("不在服务器：%+v", r)
	}
	unknown, _ := parseIntake(openJSON("r-2", func(v map[string]any) { v["type"] = "nope" }))
	if r := m.processIntake(ctx, m.cfg(), side, idGuild, unknown); r.Error != intakeErrUnknownType {
		t.Errorf("没有这个类型：%+v", r)
	}
	side.member, side.memErr = true, errors.New("网络")
	if r := m.processIntake(ctx, m.cfg(), side, idGuild, req); r.Error != intakeErrInternal {
		t.Errorf("查成员出错：%+v", r)
	}
	side.memErr, side.openErr = nil, &openError{Code: "internal", Msg: "缺权限"}
	if r := m.processIntake(ctx, m.cfg(), side, idGuild, req); r.Error != intakeErrInternal {
		t.Errorf("开单失败：%+v", r)
	}
	if len(side.opens) != 1 {
		t.Error("不在服务器、类型不对时不该去开单")
	}
	// 上次没开成的可以重来
	side.openErr = nil
	if r := m.processIntake(ctx, m.cfg(), side, idGuild, req); !r.OK || len(side.opens) != 2 {
		t.Errorf("没开成的重发应能开：%+v", r)
	}
}

// 上次开到一半断了（工单建好了、没来得及记成功）：不再开第二个，补记成功。
func TestIntakeResumeAfterCrash(t *testing.T) {
	ctx := context.Background()
	m := testModule(t)
	now := time.Now()
	if ok, _, err := m.st.intakeBegin(ctx, "r-1", now); !ok || err != nil {
		t.Fatal("第一次应能开", err)
	}
	if err := m.st.insert(ctx, &ticketRow{ChannelID: idTicketCh, GuildID: idGuild, Number: 9, ComplainantID: idReporter, TypeID: "platform",
		Source: sourcePlatform, ReportID: "r-1", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	side := &fakeSide{member: true, m: m}
	req, _ := parseIntake(openJSON("r-1", nil))
	r := m.processIntake(ctx, m.cfg(), side, idGuild, req)
	if !r.OK || r.ChannelID != idTicketCh || *r.TicketNumber != 9 || len(side.opens) != 0 {
		t.Errorf("应补记成已开单：%+v，开了 %d 次", r, len(side.opens))
	}
	row, _ := m.st.intake(ctx, "r-1")
	if row == nil || row.Status != intakeOK {
		t.Errorf("库里应记成 ok：%+v", row)
	}
	// 断在开单之前（只有 pending、没有工单）：可以接着开
	if ok, _, _ := m.st.intakeBegin(ctx, "r-2", now); !ok {
		t.Fatal()
	}
	if ok, prev, _ := m.st.intakeBegin(ctx, "r-2", now); !ok || prev != nil {
		t.Error("处理中断掉的应能重来")
	}
}

func TestProcessIntakeResult(t *testing.T) {
	ctx := context.Background()
	m := testModule(t)
	side := &fakeSide{member: true, m: m, nextCh: []string{idTicketCh}}
	res, code := parseIntake(`{"v":1,"kind":"platform_result","reportId":"r-1","title":"已处理","lines":[["处理人","甲"]],"note":"@everyone 谢谢"}`)
	if code != "" {
		t.Fatal(code)
	}
	if r := m.processIntake(ctx, m.cfg(), side, idGuild, res); r.OK || r.Error != intakeErrBadRequest {
		t.Errorf("没有这个举报的工单：%+v", r)
	}
	open, _ := parseIntake(openJSON("r-1", nil))
	m.processIntake(ctx, m.cfg(), side, idGuild, open)
	r := m.processIntake(ctx, m.cfg(), side, idGuild, res)
	if !r.OK || r.JSON() != `{"v":1,"reportId":"r-1","ok":true}` || len(side.posts) != 1 {
		t.Fatalf("结果回写：%+v", r)
	}
	side.postErr = errors.New("发不出去")
	if r := m.processIntake(ctx, m.cfg(), side, idGuild, res); r.Error != intakeErrInternal {
		t.Errorf("发不进去：%+v", r)
	}
	_ = m.st.setDeleted(ctx, idTicketCh, time.Now())
	side.postErr = nil
	if r := m.processIntake(ctx, m.cfg(), side, idGuild, res); r.Error != intakeErrInternal || len(side.posts) != 2 {
		t.Errorf("频道删了就不发：%+v", r)
	}
}

func TestStoreMessagesAndTickets(t *testing.T) {
	ctx := context.Background()
	m := testModule(t)
	if done, _ := m.st.messageDone(ctx, "m1"); done {
		t.Error("还没处理")
	}
	_ = m.st.markMessage(ctx, "m1", time.Now())
	_ = m.st.markMessage(ctx, "m1", time.Now())
	if done, _ := m.st.messageDone(ctx, "m1"); !done {
		t.Error("处理完了")
	}
	now := time.Now()
	for i, src := range []string{sourcePanel, sourcePanel, sourcePlatform} {
		_ = m.st.insert(ctx, &ticketRow{ChannelID: "c" + string(rune('0'+i)), GuildID: idGuild, Number: i, ComplainantID: idReporter, TypeID: "attack",
			Form: map[string]string{"target": "x"}, Locale: "en", Source: src, CreatedAt: now})
	}
	if n, _ := m.st.countRecent(ctx, idReporter, now.Add(-time.Hour)); n != 2 {
		t.Errorf("限频只算入口面板开的：%d", n)
	}
	got, _ := m.st.get(ctx, "c1")
	if got == nil || got.Form["target"] != "x" || !got.en() || got.Number != 1 {
		t.Errorf("读回来：%+v", got)
	}
	_ = m.st.setType(ctx, "c1", "proposal")
	_ = m.st.setArchived(ctx, "c1", "https://discord.com/channels/1/2/3", now)
	got, _ = m.st.get(ctx, "c1")
	if got.TypeID != "proposal" || got.ArchivedAt.IsZero() || got.ArchiveURL == "" {
		t.Errorf("转接、归档：%+v", got)
	}
	if none, err := m.st.get(ctx, "nope"); none != nil || err != nil {
		t.Error("没有的频道返回 nil, nil")
	}
}
