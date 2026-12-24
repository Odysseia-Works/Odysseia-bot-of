package ticket

// 平台收件：平台（另一个 bot 账号）把举报和处理结果发到「收件频道」，这里开工单、发结果，然后引用回复那条消息。
//
// 只认配置文件里 intake_sender_id 那个账号在 intake_channel_id 里发的消息，别的一律不理。消息 content 是 JSON：
//
//	开单  {"v":1,"kind":"platform_report","reportId":"…","reporterDiscordId":"<雪花>","type":"platform_report",
//	       "fields":{"target":…,"link":…,"reason":…,"description":…,"evidence":…},"handleUrl":"https://…或空","locale":"zh"}
//	      → 按 type 开工单（投诉人＝该成员，不走选类型和二次确认），handleUrl 是 https 时头部消息下带「在平台上处理」按钮。
//	      回复 {"v":1,"reportId":"…","ok":true,"channelId":"…","ticketNumber":N}
//	        或 {"v":1,"reportId":"…","ok":false,"error":"not_member|unknown_type|bad_request|internal"}
//	结果  {"v":1,"kind":"platform_result","reportId":"…","title":"…","lines":[["处理人","…"],…],"note":"…"}
//	      → 在那个工单频道发一条结果嵌入，回复 {"v":1,"reportId":"…","ok":true} 或带 error。
//
// 同一个 reportId 只开一个工单（存库）；重复到达时回同样的成功结果。回复发出去以后才把消息记成处理完，
// bot 重启后补收（catchUpIntake）会把最近 24 小时里还没回复的请求再处理一遍。
// 回复带「回复提醒」：平台那边的 bot 没开 Message Content 也读得到回复的内容。
//
// 平台发来的文字只当表单内容或嵌入里的文字，提及一律不触发。

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	intakeKindOpen   = "platform_report"
	intakeKindResult = "platform_result"

	intakeErrNotMember   = "not_member"
	intakeErrUnknownType = "unknown_type"
	intakeErrBadRequest  = "bad_request"
	intakeErrInternal    = "internal"

	intakeMaxContent   = 4000
	intakeMaxReportID  = 128
	intakeMaxResultRow = 25
	intakeCatchUpPages = 5
	intakeCatchUpAge   = 24 * time.Hour
)

var (
	intakeFence     = regexp.MustCompile("(?s)^```(?:json)?\\s*(.*?)\\s*```$")
	intakeSnowflake = regexp.MustCompile(`^\d{15,22}$`)
	intakeTypeID    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
)

// intakeRequest 解析好的一条收件。
type intakeRequest struct {
	Kind     string
	ReportID string

	// 开单
	ReporterID string
	TypeID     string
	Fields     map[string]string
	HandleURL  string
	En         bool

	// 结果
	Title string
	Lines [][2]string
	Note  string
}

// intakeReply 回给平台的 JSON（字段名和平台那边约定好的，不能改）。
type intakeReply struct {
	V            int    `json:"v"`
	ReportID     string `json:"reportId"`
	OK           bool   `json:"ok"`
	ChannelID    string `json:"channelId,omitempty"`
	TicketNumber *int   `json:"ticketNumber,omitempty"`
	Error        string `json:"error,omitempty"`
}

func intakeFail(reportID, code string) intakeReply {
	return intakeReply{V: 1, ReportID: reportID, OK: false, Error: code}
}

func intakeOpened(reportID, channelID string, number int) intakeReply {
	n := number
	return intakeReply{V: 1, ReportID: reportID, OK: true, ChannelID: channelID, TicketNumber: &n}
}

func (r intakeReply) JSON() string {
	b, _ := json.Marshal(r)
	return string(b)
}

// validReportID 平台的举报编号：不空、不太长、没有空白和控制字符。
func validReportID(s string) bool {
	if s == "" || len([]rune(s)) > intakeMaxReportID {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// jsonString 读一个可以不写的字符串字段：没写或 null＝空；写了别的类型＝不合格。
func jsonString(raw map[string]json.RawMessage, key string) (string, bool) {
	v, ok := raw[key]
	if !ok || string(v) == "null" {
		return "", true
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return "", false
	}
	return s, true
}

// parseIntake 解析收件频道里的一条消息。code 不空＝不合格（bad_request）；这时 req 里能读出 reportId 的话也带上，
// 好回复平台是哪一条错了；连 reportId 都读不出来时 req 是 nil。只做解析和检查，内容不执行、不拼接。
func parseIntake(content string) (*intakeRequest, string) {
	text := strings.TrimSpace(content)
	if m := intakeFence.FindStringSubmatch(text); m != nil {
		text = m[1]
	}
	// 按字数算（Discord 一条消息最多 2000 字，中文一个字 3 字节，不能按字节卡）
	if text == "" || len(text) > 4*intakeMaxContent || utf8.RuneCountInString(text) > intakeMaxContent || !strings.HasPrefix(text, "{") {
		return nil, intakeErrBadRequest
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &raw); err != nil || raw == nil {
		return nil, intakeErrBadRequest
	}
	id, ok := jsonString(raw, "reportId")
	if !ok || !validReportID(id) {
		return nil, intakeErrBadRequest
	}
	req := &intakeRequest{ReportID: id}
	var v float64
	if err := json.Unmarshal(raw["v"], &v); err != nil || v != 1 {
		return req, intakeErrBadRequest
	}
	kind, ok := jsonString(raw, "kind")
	if !ok {
		return req, intakeErrBadRequest
	}
	req.Kind = kind
	switch kind {
	case intakeKindOpen:
		if req.ReporterID, ok = jsonString(raw, "reporterDiscordId"); !ok || !intakeSnowflake.MatchString(req.ReporterID) {
			return req, intakeErrBadRequest
		}
		if req.TypeID, ok = jsonString(raw, "type"); !ok || !intakeTypeID.MatchString(req.TypeID) {
			return req, intakeErrBadRequest
		}
		var fields map[string]json.RawMessage
		if f, has := raw["fields"]; has && string(f) != "null" {
			if err := json.Unmarshal(f, &fields); err != nil {
				return req, intakeErrBadRequest
			}
		}
		req.Fields = map[string]string{}
		for k := range fields {
			s, ok := jsonString(fields, k)
			if !ok {
				return req, intakeErrBadRequest
			}
			req.Fields[k] = s
		}
		if req.HandleURL, ok = jsonString(raw, "handleUrl"); !ok {
			return req, intakeErrBadRequest
		}
		req.HandleURL = strings.TrimSpace(req.HandleURL)
		locale, ok := jsonString(raw, "locale")
		if !ok {
			return req, intakeErrBadRequest
		}
		req.En = locale == "en"
	case intakeKindResult:
		if req.Title, ok = jsonString(raw, "title"); !ok {
			return req, intakeErrBadRequest
		}
		if req.Note, ok = jsonString(raw, "note"); !ok {
			return req, intakeErrBadRequest
		}
		if l, has := raw["lines"]; has && string(l) != "null" {
			var lines [][]string
			if err := json.Unmarshal(l, &lines); err != nil {
				return req, intakeErrBadRequest
			}
			for _, ln := range lines {
				if len(ln) != 2 {
					return req, intakeErrBadRequest
				}
				req.Lines = append(req.Lines, [2]string{ln[0], ln[1]})
			}
		}
	default:
		return req, intakeErrBadRequest
	}
	return req, ""
}

// isRelayResult 共用收件频道里收件箱代发那条路的消息（kind 以 ody_send 开头），工单不管。
func isRelayResult(content string) bool {
	return strings.Contains(content, `"kind":"ody_send`)
}

// acceptIntake 这条消息是不是该处理的收件：收件频道里、发送账号对、不是 bot 自己发的普通消息。
func acceptIntake(msg *discordgo.Message, f *config.Ticket, botID string) bool {
	if msg == nil || msg.Author == nil || !f.IntakeOn() {
		return false
	}
	if msg.ChannelID != f.IntakeChannelID || msg.Author.ID != f.IntakeSenderID || msg.Author.ID == botID {
		return false
	}
	return msg.Type == discordgo.MessageTypeDefault || msg.Type == discordgo.MessageTypeReply
}

// pickCatchUp 补收：从收件频道最近的消息（任意顺序）里挑出要处理的（按时间从早到晚），
// 和已经被 bot 回复过、只差记一笔的。太早的（cutoff 之前）不管。
func pickCatchUp(msgs []*discordgo.Message, f *config.Ticket, botID string, cutoff time.Time) (todo, replied []*discordgo.Message) {
	answered := map[string]bool{}
	for _, mm := range msgs {
		if mm != nil && mm.Author != nil && mm.Author.ID == botID && mm.MessageReference != nil {
			answered[mm.MessageReference.MessageID] = true
		}
	}
	for _, mm := range msgs {
		if !acceptIntake(mm, f, botID) || mm.Timestamp.Before(cutoff) {
			continue
		}
		if answered[mm.ID] {
			replied = append(replied, mm)
		} else {
			todo = append(todo, mm)
		}
	}
	byID := func(a, b *discordgo.Message) int { return compareSnowflake(a.ID, b.ID) }
	slices.SortFunc(todo, byID)
	slices.SortFunc(replied, byID)
	return todo, replied
}

// compareSnowflake 比较两个雪花 ID 的先后（位数多的大）。
func compareSnowflake(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

// resultEmbed 平台处理结果的嵌入。平台的文字都当纯文字（嵌入里的提及不会提醒人），超长的截掉。
func resultEmbed(req *intakeRequest) *discordgo.MessageEmbed {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "平台处理结果"
	}
	e := &discordgo.MessageEmbed{Title: cut("📮 "+title, 256), Color: colorSuccess, Description: cut(strings.TrimSpace(req.Note), 4000)}
	for n, ln := range req.Lines {
		if n >= intakeMaxResultRow {
			break
		}
		name, value := strings.TrimSpace(ln[0]), strings.TrimSpace(ln[1])
		if name == "" {
			name = "—"
		}
		if value == "" {
			value = "—"
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: cut(name, 256), Value: cut(value, 1024), Inline: len([]rune(value)) <= 40})
	}
	e.Footer = &discordgo.MessageEmbedFooter{Text: cut("平台举报 "+req.ReportID, 2048)}
	return e
}

// intakeSide 收件处理要用到的 Discord 操作（测试里换成假的）。
type intakeSide interface {
	// IsMember 这个人在不在服务器里。
	IsMember(ctx context.Context, userID string) (bool, error)
	// Open 开工单（失败返回 *openError）。
	Open(ctx context.Context, cfg *config.Ticket, req openReq) (*ticketRow, error)
	// PostResult 在工单频道发结果嵌入。
	PostResult(ctx context.Context, t *ticketRow, e *discordgo.MessageEmbed) error
}

// processIntake 处理一条合格的收件，返回要回给平台的结果。
func (m *Module) processIntake(ctx context.Context, cfg *config.Ticket, side intakeSide, guildID string, req *intakeRequest) intakeReply {
	switch req.Kind {
	case intakeKindOpen:
		return m.processOpen(ctx, cfg, side, guildID, req)
	case intakeKindResult:
		return m.processResult(ctx, side, req)
	}
	return intakeFail(req.ReportID, intakeErrBadRequest)
}

func (m *Module) processOpen(ctx context.Context, cfg *config.Ticket, side intakeSide, guildID string, req *intakeRequest) intakeReply {
	now := time.Now()
	start, prev, err := m.st.intakeBegin(ctx, req.ReportID, now)
	if err != nil {
		return intakeFail(req.ReportID, intakeErrInternal)
	}
	if !start {
		return intakeOpened(req.ReportID, prev.ChannelID, prev.Number) // 开过了：回同样的结果
	}
	fail := func(code string) intakeReply {
		_ = m.st.intakeFail(context.WithoutCancel(ctx), req.ReportID, code, time.Now())
		return intakeFail(req.ReportID, code)
	}
	tp := cfg.Type(req.TypeID)
	if tp == nil {
		return fail(intakeErrUnknownType)
	}
	ok, err := side.IsMember(ctx, req.ReporterID)
	if err != nil {
		return fail(intakeErrInternal)
	}
	if !ok {
		return fail(intakeErrNotMember)
	}
	t, err := side.Open(ctx, cfg, openReq{GuildID: guildID, UserID: req.ReporterID, Type: tp, Form: cleanForm(tp, req.Fields), En: req.En,
		Source: sourcePlatform, ReportID: req.ReportID, HandleURL: req.HandleURL})
	if err != nil {
		return fail(intakeErrInternal)
	}
	// 记不上也没关系：工单行里有 report_id，同一个 reportId 再来时 intakeBegin 会补记成已开单，照样回成功
	_ = m.st.intakeDone(context.WithoutCancel(ctx), req.ReportID, t.ChannelID, t.Number, time.Now())
	return intakeOpened(req.ReportID, t.ChannelID, t.Number)
}

func (m *Module) processResult(ctx context.Context, side intakeSide, req *intakeRequest) intakeReply {
	t, err := m.st.byReport(ctx, req.ReportID)
	if err != nil {
		return intakeFail(req.ReportID, intakeErrInternal)
	}
	if t == nil {
		return intakeFail(req.ReportID, intakeErrBadRequest) // 没有这个举报开的工单
	}
	if !t.DeletedAt.IsZero() {
		return intakeFail(req.ReportID, intakeErrInternal) // 工单频道已经删了，发不进去
	}
	if err := side.PostResult(ctx, t, resultEmbed(req)); err != nil {
		return intakeFail(req.ReportID, intakeErrInternal)
	}
	return intakeReply{V: 1, ReportID: req.ReportID, OK: true}
}

// liveIntake 真的 Discord 操作。
type liveIntake struct {
	m       *Module
	rt      *core.Runtime
	guildID string
}

func (d liveIntake) IsMember(ctx context.Context, userID string) (bool, error) {
	mem, err := d.rt.Member(ctx, d.guildID, userID)
	return mem != nil, err
}

func (d liveIntake) Open(ctx context.Context, cfg *config.Ticket, req openReq) (*ticketRow, error) {
	t, err := d.m.open(ctx, d.rt, cfg, req)
	if err != nil {
		d.rt.Log.Warn("工单：平台举报开单失败", "report", req.ReportID, "user", req.UserID, "type", req.Type.ID, "err", err)
	}
	return t, err
}

func (d liveIntake) PostResult(ctx context.Context, t *ticketRow, e *discordgo.MessageEmbed) error {
	_, err := d.rt.S.ChannelMessageSendComplex(t.ChannelID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}, AllowedMentions: noMentions()},
		discordgo.WithContext(ctx))
	if err != nil {
		d.rt.Log.Warn("工单：平台处理结果发不进工单频道", "report", t.ReportID, "channel", t.ChannelID, "err", err)
		if core.IsNotFound(err) {
			_ = d.m.st.setDeleted(context.WithoutCancel(ctx), t.ChannelID, time.Now())
		}
	}
	return err
}

// handleIntake 处理收件频道里的一条消息（实时收到的，或补收时读到的）。一次只处理一条。
func (m *Module) handleIntake(ctx context.Context, rt *core.Runtime, guildID string, msg *discordgo.Message) {
	m.intakeMu.Lock()
	defer m.intakeMu.Unlock()
	f := m.fileTicket()
	if !acceptIntake(msg, f, rt.S.State.User.ID) {
		return
	}
	if done, err := m.st.messageDone(ctx, msg.ID); err != nil {
		rt.Log.Error("工单：查收件记录失败", "message", msg.ID, "err", err)
		return
	} else if done {
		return
	}
	if msg.Content == "" {
		// 网关事件里没有内容（bot 登录时没要 Message Content）：再从接口读一次
		full, err := rt.S.ChannelMessage(msg.ChannelID, msg.ID, discordgo.WithContext(ctx))
		if err != nil {
			rt.Log.Warn("工单：读收件消息失败", "message", msg.ID, "err", err)
			return
		}
		if full.Content == "" {
			rt.Log.Error("工单：收件消息读不到内容。请在 Discord 开发者后台给 bot 打开 Message Content Intent", "message", msg.ID)
			return
		}
		msg.Content = full.Content
	}
	if isRelayResult(msg.Content) {
		// 收件箱代发的回执（Odysseia 回 ody_send_result），不是工单，记一笔不处理
		_ = m.st.markMessage(ctx, msg.ID, time.Now())
		return
	}
	req, code := parseIntake(msg.Content)
	var reply intakeReply
	switch {
	case code != "" && req == nil:
		rt.Log.Warn("工单：收件消息格式不对，连 reportId 都读不出来，不回复", "message", msg.ID, "len", len(msg.Content))
		_ = m.st.markMessage(ctx, msg.ID, time.Now())
		return
	case code != "":
		rt.Log.Warn("工单：收件消息格式不对", "message", msg.ID, "report", req.ReportID, "kind", req.Kind)
		reply = intakeFail(req.ReportID, code)
	default:
		reply = m.processIntake(ctx, m.cfg(), liveIntake{m: m, rt: rt, guildID: guildID}, guildID, req)
		rt.Log.Info("工单：处理平台收件", "message", msg.ID, "kind", req.Kind, "report", req.ReportID, "ok", reply.OK, "error", reply.Error)
	}
	no := false
	if _, err := rt.S.ChannelMessageSendComplex(msg.ChannelID, &discordgo.MessageSend{
		Content:   reply.JSON(),
		Reference: &discordgo.MessageReference{MessageID: msg.ID, ChannelID: msg.ChannelID, GuildID: guildID, FailIfNotExists: &no},
		// 只提醒被回复的那个账号（平台的 bot 没开 Message Content 也能读到回复）
		AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}, RepliedUser: true},
	}, discordgo.WithContext(ctx)); err != nil {
		rt.Log.Error("工单：回复平台收件失败（重启后补收时会再回一次）", "message", msg.ID, "report", reply.ReportID, "err", err)
		return
	}
	if err := m.st.markMessage(context.WithoutCancel(ctx), msg.ID, time.Now()); err != nil {
		rt.Log.Warn("工单：记收件记录失败", "message", msg.ID, "err", err)
	}
}

// catchUpIntake 启动时补收：收件频道最近 24 小时里还没回复过的请求，按先后再处理一遍。
func (m *Module) catchUpIntake(ctx context.Context, rt *core.Runtime, guildID string) {
	f := m.fileTicket()
	botID := rt.S.State.User.ID
	cutoff := time.Now().Add(-intakeCatchUpAge)
	var all []*discordgo.Message
	before := ""
	for page := 0; page < intakeCatchUpPages; page++ {
		batch, err := rt.S.ChannelMessages(f.IntakeChannelID, 100, before, "", "", discordgo.WithContext(ctx))
		if err != nil {
			rt.Log.Warn("工单：补收时读收件频道失败", "channel", f.IntakeChannelID, "err", err)
			break
		}
		all = append(all, batch...)
		if len(batch) < 100 || batch[len(batch)-1].Timestamp.Before(cutoff) {
			break
		}
		before = batch[len(batch)-1].ID
	}
	todo, replied := pickCatchUp(all, f, botID, cutoff)
	for _, mm := range replied {
		_ = m.st.markMessage(ctx, mm.ID, time.Now())
	}
	if len(todo) > 0 {
		rt.Log.Info("工单：补收平台收件", "count", len(todo))
	}
	for _, mm := range todo {
		if ctx.Err() != nil {
			return
		}
		m.handleIntake(ctx, rt, guildID, mm)
	}
}
