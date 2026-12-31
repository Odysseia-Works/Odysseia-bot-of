package titleguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// 核心流程测试：检查 → 提醒 → 作者自改 / 到期整改 → 还原，全程用假的 Discord 接口。

type sent struct {
	channel string
	msg     *discordgo.MessageSend
}

type fakeAPI struct {
	mu       sync.Mutex
	channels map[string]*discordgo.Channel
	members  map[string]bool
	sends    []sent
	edits    []*discordgo.ChannelEdit
	msgEdits int
	nextID   int
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{channels: map[string]*discordgo.Channel{}, members: map[string]bool{}}
}

func (f *fakeAPI) Channel(_ context.Context, id string) (*discordgo.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch, ok := f.channels[id]
	if !ok {
		return nil, errors.New("unknown channel")
	}
	cp := *ch
	cp.AppliedTags = append([]string(nil), ch.AppliedTags...)
	if ch.ThreadMetadata != nil {
		md := *ch.ThreadMetadata
		cp.ThreadMetadata = &md
	}
	return &cp, nil
}

func (f *fakeAPI) EditChannel(_ context.Context, id string, e *discordgo.ChannelEdit, _ string) (*discordgo.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch, ok := f.channels[id]
	if !ok {
		return nil, errors.New("unknown channel")
	}
	f.edits = append(f.edits, e)
	if e.Name != "" {
		ch.Name = e.Name
	}
	if e.AppliedTags != nil {
		ch.AppliedTags = append([]string(nil), (*e.AppliedTags)...)
	}
	if e.Archived != nil && ch.ThreadMetadata != nil {
		ch.ThreadMetadata.Archived = *e.Archived
	}
	return ch, nil
}

func (f *fakeAPI) Send(_ context.Context, channelID string, m *discordgo.MessageSend) (*discordgo.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.sends = append(f.sends, sent{channel: channelID, msg: m})
	return &discordgo.Message{ID: "m" + string(rune('0'+f.nextID)), ChannelID: channelID}, nil
}

func (f *fakeAPI) EditMessage(context.Context, *discordgo.MessageEdit) error {
	f.mu.Lock()
	f.msgEdits++
	f.mu.Unlock()
	return nil
}

func (f *fakeAPI) Message(context.Context, string, string) (*discordgo.Message, error) {
	return &discordgo.Message{Content: "正文"}, nil
}

func (f *fakeAPI) Member(_ context.Context, _, userID string) (*discordgo.Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.members[userID] {
		return nil, nil
	}
	return &discordgo.Member{User: &discordgo.User{ID: userID}}, nil
}

func (f *fakeAPI) ActiveThreads(context.Context, string) ([]*discordgo.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*discordgo.Channel
	for _, ch := range f.channels {
		if ch.Type == discordgo.ChannelTypeGuildPublicThread {
			cp := *ch
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (f *fakeAPI) ArchivedThreads(context.Context, string, *time.Time, int) (*discordgo.ThreadsList, error) {
	return &discordgo.ThreadsList{}, nil
}

func (f *fakeAPI) sendsTo(ch string) []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sent
	for _, s := range f.sends {
		if s.channel == ch {
			out = append(out, s)
		}
	}
	return out
}

func (f *fakeAPI) title(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.channels[id].Name
}

const (
	tGuild  = "g1"
	tForum  = "f1"
	tThread = "t1"
	tAuthor = "u1"
	tReport = "rep"
	tAlert  = "alert"
)

type harness struct {
	svc   *service
	api   *fakeAPI
	clock time.Time
	ops   []string
}

func newHarness(t *testing.T, dryRun bool, title string, tags ...string) *harness {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "tg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	st := newStore(db.DB())
	if err := st.init(); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.seedIfEmpty(ctx, tGuild); err != nil || !ok {
		t.Fatalf("导入默认词表：%v %v", ok, err)
	}
	fa := newFakeAPI()
	fa.members[tAuthor] = true
	forum := &discordgo.Channel{ID: tForum, GuildID: tGuild, Name: "测试论坛", Type: discordgo.ChannelTypeGuildForum,
		AvailableTags: []discordgo.ForumTag{{ID: "tag_pure", Name: "纯爱"}, {ID: "tag_ntr", Name: "NTR"}, {ID: "tag_ntl", Name: "NTL"}, {ID: "tag_multi", Name: "多路线"}}}
	fa.channels[tForum] = forum
	fa.channels[tThread] = &discordgo.Channel{ID: tThread, GuildID: tGuild, ParentID: tForum, OwnerID: tAuthor, Name: title,
		Type: discordgo.ChannelTypeGuildPublicThread, AppliedTags: tags, ThreadMetadata: &discordgo.ThreadMetadata{}}

	h := &harness{api: fa, clock: time.Now()}
	dr := dryRun
	h.svc = &service{api: fa, st: st, log: slog.New(slog.NewTextHandler(io.Discard, nil)), guild: tGuild,
		cfg: config.TitleGuard{Enabled: true, DryRun: &dr, ReportChannel: tReport}, now: func() time.Time { return h.clock },
		drafts: newDrafts(), botID: "bot",
		oplog:       func(_ context.Context, event string, _ map[string]any) { h.ops = append(h.ops, event) },
		reviewRoles: func() []string { return []string{"r_review"} },
		alertRoles:  func() []string { return []string{"r_alert"} },
	}
	if err := st.UpsertForum(ctx, tGuild, tForum, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.autoMapTags(ctx, tGuild, forum); err != nil {
		t.Fatal(err)
	}
	// 多路线 TAG 不在词典的分类组里，手工映射（和线上用 /标题规范 tag映射 修改 一样）
	if err := st.SetTagMapping(ctx, tGuild, tForum, "tag_multi", "多路线", "多路线"); err != nil {
		t.Fatal(err)
	}
	s, _ := st.Settings(ctx, tGuild)
	s.Enabled, s.AutoFixEnabled, s.AlertChannelID = true, true, tAlert
	if err := st.SaveSettings(ctx, tGuild, s); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) openCase(t *testing.T) *Case {
	t.Helper()
	ctx := context.Background()
	h.svc.checkThread(ctx, tThread)
	c, err := h.svc.st.OpenCase(ctx, tThread)
	if err != nil || c == nil {
		t.Fatalf("应该建案：%v", err)
	}
	return c
}

func (h *harness) has(op string) bool {
	for _, o := range h.ops {
		if o == op {
			return true
		}
	}
	return false
}

const badTitle = "【纯爱 NTR】某某的故事"
const fixedTitle = "【NTR】某某的故事"

func TestFlowDeadlineAutoFixAndRevert(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, false, badTitle, "tag_ntr")
	c := h.openCase(t)
	if c.State != stateDetected || c.Plan == nil || !c.Plan.AutoFixable || c.Plan.NewTitle != fixedTitle {
		t.Fatalf("案件不对：%+v plan=%+v", c, c.Plan)
	}
	if !h.has("titleguard_case_open") {
		t.Error("建案没记操作日志")
	}

	h.svc.processUnnotified(ctx)
	notes := h.api.sendsTo(tThread)
	if len(notes) != 1 || notes[0].msg.Content != "<@"+tAuthor+">" || len(notes[0].msg.Embeds) != 1 || len(notes[0].msg.Components) == 0 {
		t.Fatalf("应在帖子里发一条 @ 作者的通知：%+v", notes)
	}
	c, _ = h.svc.st.Case(ctx, c.ID)
	if c.State != stateNotified || c.NoticeMessageID == "" {
		t.Fatalf("通知后状态不对：%s %q", c.State, c.NoticeMessageID)
	}

	// 宽限期内不动手
	h.svc.processDue(ctx)
	if h.api.title(tThread) != badTitle {
		t.Fatal("宽限期内不该改标题")
	}

	h.clock = h.clock.Add(25 * time.Hour)
	h.svc.processDue(ctx)
	if got := h.api.title(tThread); got != fixedTitle {
		t.Fatalf("到期后应改成 %q，实际 %q", fixedTitle, got)
	}
	c, _ = h.svc.st.Case(ctx, c.ID)
	if c.ClosedAt == 0 || c.State != stateResolved {
		t.Fatalf("整改后应结案：%s", c.State)
	}
	msgs := h.api.sendsTo(tThread)
	if len(msgs) != 2 || !strings.Contains(msgs[1].msg.Content, fixedTitle) {
		t.Fatalf("整改后应在帖子里说明改了什么：%+v", msgs)
	}
	if !h.has("titleguard_apply") {
		t.Error("整改没记操作日志")
	}

	// 还原
	th, _ := h.api.Channel(ctx, tThread)
	res, err := h.svc.revertLast(ctx, th, "admin")
	if err != nil || h.api.title(tThread) != badTitle {
		t.Fatalf("还原失败：%v %q", err, h.api.title(tThread))
	}
	if !strings.Contains(res, badTitle) || !h.has("titleguard_revert") {
		t.Errorf("还原结果/日志不对：%s", res)
	}
	if _, err := h.svc.revertLast(ctx, th, "admin"); err == nil {
		t.Error("同一次改动不该能还原两次")
	}
}

func TestFlowDryRun(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, true, badTitle, "tag_ntr")
	c := h.openCase(t)
	h.svc.processUnnotified(ctx)
	if n := len(h.api.sendsTo(tThread)); n != 0 {
		t.Fatalf("试运行不该在帖子里发消息，发了 %d 条", n)
	}
	reps := h.api.sendsTo(tReport)
	if len(reps) != 1 || !strings.HasPrefix(reps[0].msg.Content, "🧪 **试运行** ") || len(reps[0].msg.Embeds) != 1 {
		t.Fatalf("试运行应把通知发到报告频道：%+v", reps)
	}
	h.clock = h.clock.Add(25 * time.Hour)
	h.svc.processDue(ctx)
	if h.api.title(tThread) != badTitle || len(h.api.edits) != 0 {
		t.Fatal("试运行不该改帖子")
	}
	c, _ = h.svc.st.Case(ctx, c.ID)
	if c.State != stateDryRun || c.ClosedAt == 0 {
		t.Fatalf("试运行到期应按 dry_run 结案：%s", c.State)
	}
	reps = h.api.sendsTo(tReport)
	if len(reps) != 2 || !strings.Contains(reps[1].msg.Content, fixedTitle) {
		t.Fatalf("试运行到期应报告本来要改成什么：%+v", reps)
	}
	if !h.has("titleguard_notice_dry_run") || !h.has("titleguard_apply_dry_run") {
		t.Errorf("试运行也要记操作日志：%v", h.ops)
	}
}

func TestFlowPausedSkipsChecks(t *testing.T) {
	h := newHarness(t, false, badTitle, "tag_ntr")
	h.svc.paused = func(context.Context) bool { return true }
	h.svc.checkThread(context.Background(), tThread)
	if c, _ := h.svc.st.OpenCase(context.Background(), tThread); c != nil {
		t.Fatal("暂停时不该建案")
	}
	if got := h.svc.applyAuthor(context.Background(), 1, tAuthor); !strings.Contains(got, "暂停") {
		t.Errorf("暂停时作者自改应被拒：%s", got)
	}
}

func TestFlowAuthorSelfFix(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, false, badTitle, "tag_ntr")
	c := h.openCase(t)
	h.svc.processUnnotified(ctx)

	// 作者选保留「纯爱」：标题去掉 NTR，TAG 换成纯爱
	if _, _, errText := h.svc.fixPanel(ctx, c, ""); errText != "" {
		t.Fatalf("整改面板打不开：%s", errText)
	}
	h.svc.drafts.setChoice(c.ID, "纯爱")
	got := h.svc.applyAuthor(ctx, c.ID, tAuthor)
	if !strings.HasPrefix(got, "✅") {
		t.Fatalf("作者自改失败：%s", got)
	}
	if h.api.title(tThread) != "【纯爱】某某的故事" {
		t.Fatalf("标题不对：%s", h.api.title(tThread))
	}
	th, _ := h.api.Channel(ctx, tThread)
	if len(th.AppliedTags) != 1 || th.AppliedTags[0] != "tag_pure" {
		t.Errorf("TAG 应换成纯爱：%v", th.AppliedTags)
	}
	c, _ = h.svc.st.Case(ctx, c.ID)
	if c.ClosedAt == 0 || c.State != stateResolved {
		t.Fatalf("作者改完应结案：%s", c.State)
	}
	last := h.api.sendsTo(tThread)
	if !strings.Contains(last[len(last)-1].msg.Content, "已自行完成调整") {
		t.Errorf("应在帖子里说明作者已自行调整：%q", last[len(last)-1].msg.Content)
	}
	// 结案后到期复查不再动手
	h.clock = h.clock.Add(25 * time.Hour)
	before := len(h.api.edits)
	h.svc.processDue(ctx)
	if len(h.api.edits) != before {
		t.Error("结案后不该再改")
	}
}

func TestFlowAuthorManualTitleValidated(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, false, badTitle, "tag_ntr")
	c := h.openCase(t)
	if msg := h.svc.checkAuthorTitle(ctx, c, "【纯爱 NTR】还是不行"); msg == "" {
		t.Error("仍然违规的标题应被拒")
	}
	if msg := h.svc.checkAuthorTitle(ctx, c, "【NTR】某某的新故事"); msg != "" {
		t.Errorf("合规标题应通过：%s", msg)
	}
	if got := h.svc.applyAuthor(ctx, c.ID, tAuthor); !strings.HasPrefix(got, "✅") || h.api.title(tThread) != "【NTR】某某的新故事" {
		t.Fatalf("作者自填标题应生效：%s %q", got, h.api.title(tThread))
	}
}

func TestFlowAuthorEditsTitleClosesCase(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, false, badTitle, "tag_ntr")
	c := h.openCase(t)
	h.svc.processUnnotified(ctx)
	// 作者自己在 Discord 里改了标题 → 改帖事件重新判定 → 合规即结案
	h.api.channels[tThread].Name = fixedTitle
	h.svc.checkThread(ctx, tThread)
	c, _ = h.svc.st.Case(ctx, c.ID)
	if c.ClosedAt == 0 {
		t.Fatal("标题合规后应结案")
	}
	if !h.svc.st.IsClean(ctx, tGuild, tThread) {
		t.Error("合规帖应记为已核查")
	}
}

func TestFlowAppealWithoutLLMEscalates(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, false, badTitle, "tag_ntr")
	c := h.openCase(t)
	h.svc.processUnnotified(ctx)
	if got := h.svc.submitAppeal(ctx, c.ID, appealIn{userID: tAuthor, text: "x", channelID: tThread}); !strings.HasPrefix(got, "❌") {
		t.Errorf("太短的申诉应被拒：%s", got)
	}
	got := h.svc.submitAppeal(ctx, c.ID, appealIn{userID: tAuthor, text: "这是两个不同的故事线", route: "ai", channelID: tThread})
	if !strings.Contains(got, "已提请人工复核") {
		t.Fatalf("没配模型时申诉应直接转人工：%s", got)
	}
	c, _ = h.svc.st.Case(ctx, c.ID)
	if c.State != statePendingAdmin || c.Deadline != 0 {
		t.Fatalf("转人工后倒计时应暂停：%s %d", c.State, c.Deadline)
	}
	pub := h.api.sendsTo(tThread)
	if !strings.Contains(pub[len(pub)-1].msg.Content, "<@&r_review>") {
		t.Errorf("应 @ 负责复核的身份组：%q", pub[len(pub)-1].msg.Content)
	}
	if len(h.api.sendsTo(tAlert)) == 0 {
		t.Error("应发到接警频道")
	}
	// 转人工后到期也不动手
	h.clock = h.clock.Add(48 * time.Hour)
	h.svc.processDue(ctx)
	if h.api.title(tThread) != badTitle {
		t.Error("转人工后不该自动整改")
	}
	// 管理组放行
	if _, err := h.svc.override(ctx, c.ID, "admin", tThread); err != nil {
		t.Fatal(err)
	}
	c, _ = h.svc.st.Case(ctx, c.ID)
	if c.ClosedAt == 0 {
		t.Fatal("放行后应结案")
	}
}

func TestFlowExemptSkips(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, false, badTitle, "tag_ntr")
	if err := h.svc.st.AddExempt(ctx, tGuild, tThread, badTitle, "admin", ""); err != nil {
		t.Fatal(err)
	}
	h.svc.checkThread(ctx, tThread)
	if c, _ := h.svc.st.OpenCase(ctx, tThread); c != nil {
		t.Fatal("豁免的帖子不该建案")
	}
}

func TestFlowAuthorGoneGoesStraightToFix(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, false, badTitle, "tag_ntr")
	h.api.members = map[string]bool{}
	h.openCase(t)
	h.svc.processUnnotified(ctx)
	if len(h.api.sendsTo(tThread)) != 0 {
		t.Fatal("作者不在服务器时不发通知")
	}
	h.svc.processDue(ctx)
	if h.api.title(tThread) != fixedTitle {
		t.Fatalf("作者不在时应直接整改：%q", h.api.title(tThread))
	}
}

func TestScanDryRunAndCSV(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, true, badTitle, "tag_ntr")
	h.api.channels["t2"] = &discordgo.Channel{ID: "t2", GuildID: tGuild, ParentID: tForum, Name: "【NTR】干净的标题",
		Type: discordgo.ChannelTypeGuildPublicThread, AppliedTags: []string{"tag_ntr"}, ThreadMetadata: &discordgo.ThreadMetadata{}}
	res := h.svc.scanForums(ctx, tGuild, []string{tForum}, true, nil)
	if res.progress.scanned != 2 || res.progress.flagged != 1 || len(res.rows) != 1 {
		t.Fatalf("扫描结果不对：%+v", res.progress)
	}
	if res.rows[0].suggestedTitle != fixedTitle || res.rows[0].disposition != "可自动整改" {
		t.Errorf("报表行不对：%+v", res.rows[0])
	}
	csv := scanCSV(res.rows)
	if !bytes.HasPrefix(csv, []byte("\uFEFF论坛,")) || !strings.Contains(string(csv), fixedTitle) {
		t.Errorf("CSV 不对：%s", csv)
	}
	if c, _ := h.svc.st.OpenCase(ctx, tThread); c != nil {
		t.Error("静默扫描不该建案")
	}
	// 非静默：违规的入队、合格的记已核查
	h.svc.scanForums(ctx, tGuild, []string{tForum}, false, nil)
	if !h.svc.st.IsClean(ctx, tGuild, "t2") {
		t.Error("合格帖应记为已核查")
	}
	if item, _ := h.svc.st.NextQueueItem(ctx, tGuild, "fast"); item == nil || item.ThreadID != tThread {
		t.Errorf("违规的活跃帖应进快队列：%+v", item)
	}
}

func TestDictExportImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, true, badTitle)
	raw, n, err := h.svc.st.exportDict(ctx, tGuild)
	if err != nil || n.dict == 0 || n.sets == 0 || n.cross == 0 {
		t.Fatalf("导出：%v %+v", err, n)
	}
	var f dictFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st2 := newStore(db.DB())
	if err := st2.init(); err != nil {
		t.Fatal(err)
	}
	n2, err := st2.importDict(ctx, "g2", raw)
	if err != nil || n2.dict != n.dict || n2.cross != n.cross {
		t.Fatalf("导回去不一致：%v %+v vs %+v", err, n2, n)
	}
	if _, err := st2.importDict(ctx, "g2", []byte(`{"dict":[{"word":"x","kind":"乱写"}]}`)); err == nil {
		t.Error("认不出的类型应报错")
	}
}
