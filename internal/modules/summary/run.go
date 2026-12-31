package summary

// 真正执行一次总结：/总结 频道内容 和确认卡上的「开始总结」都走这里。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

type runParams struct {
	Start, End, Model, Extra string
	FromPreset               bool
	PresetName               string
}

// httpClient 测试时换成假的接口。
var httpClient = &http.Client{}

func (m *Module) cmdRun(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, o core.Opts) {
	deferEphemeral(rt, i)
	if d := m.decide(ctx, rt, i, kindRun, false); !d.Allowed {
		edit(rt, i, d.Reason, nil, nil)
		return
	}
	m.run(ctx, rt, i, runParams{Start: o.String(optStart), End: o.String(optEnd), Model: strings.TrimSpace(o.String(optModel)), Extra: o.String(optExtra)})
}

// textChannel 能不能在这种频道里总结：文字类频道或帖子。
func textChannel(t discordgo.ChannelType) bool {
	switch t {
	case discordgo.ChannelTypeGuildCategory, discordgo.ChannelTypeGuildDirectory, discordgo.ChannelTypeGuildForum,
		discordgo.ChannelTypeGuildMedia, discordgo.ChannelTypeGuildStore:
		return false
	}
	return true
}

// toMessage 把 Discord 消息转成要交给 AI、导出的格式。有服务器昵称用昵称，否则用全局显示名，再没有就用户名。
func toMessage(d *discordgo.Message) message {
	var m message
	m.MessageID = d.ID
	if d.Author != nil {
		m.Author.UserID, m.Author.Username, m.Author.DisplayName = d.Author.ID, d.Author.Username, d.Author.DisplayName()
	}
	if d.Member != nil && d.Member.Nick != "" {
		m.Author.DisplayName = d.Member.Nick
	}
	m.Content = d.Content
	if m.Content == "" {
		m.Content = "[无文本内容]"
	}
	m.Timestamp = d.Timestamp
	m.AttachmentCount = len(d.Attachments)
	m.HasAttachments = m.AttachmentCount > 0
	if d.MessageReference != nil && d.MessageReference.MessageID != "" {
		r := d.MessageReference.MessageID
		m.ReplyTo = &r
	}
	return m
}

// fetchPage 拿一页消息（新的在前）。测试时换掉。
type pageFetcher func(ctx context.Context, channelID string, limit int, before string) ([]message, error)

func discordFetcher(s *discordgo.Session) pageFetcher {
	return func(ctx context.Context, channelID string, limit int, before string) ([]message, error) {
		list, err := s.ChannelMessages(channelID, limit, before, "", "", discordgo.WithContext(ctx))
		if err != nil {
			return nil, err
		}
		out := make([]message, len(list))
		for k, d := range list {
			out[k] = toMessage(d)
		}
		return out, nil
	}
}

// collect 从结束时间往前翻，最多 max 条，早于开始时间就停。返回从早到晚。
func collect(ctx context.Context, fetch pageFetcher, channelID string, start, end time.Time, max int) ([]message, error) {
	c := &collectState{start: start, end: end, max: max, before: snowflakeAt(end.Add(time.Millisecond))}
	for !c.done {
		page, err := fetch(ctx, channelID, c.pageSize(), c.before)
		if err != nil {
			return nil, fmt.Errorf("收集消息时出错: %s", core.ExplainError(err))
		}
		c.add(page)
	}
	return c.chronological(), nil
}

// runSlots 全服同时生成总结的名额。
var runSlots = make(chan struct{}, 3)

// maxPublicParts 一次总结公开最多发几段（每段约 1900 字），超出的只在附带的文件里。
const maxPublicParts = 5

func (m *Module) run(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, p runParams) {
	ep, why := m.resolve(ctx, rt, i.GuildID, i.Member.User.ID)
	if why := precheck(ep, why, p.Model); why != "" {
		edit(rt, i, why, nil, nil)
		return
	}
	cfg := rt.Cfg.Summary
	ch, err := rt.Channel(ctx, i.ChannelID)
	if err != nil || ch == nil {
		edit(rt, i, "❌ 无法获取频道信息，请确保在正确的频道中使用此命令。", nil, nil)
		return
	}
	if !textChannel(ch.Type) {
		edit(rt, i, "❌ 此命令只能在文字频道或线程中使用。", nil, nil)
		return
	}
	now := m.now()
	tr, err := resolveRange(p.Start, p.End, now, cfg.DefaultDaysOr(), cfg.MaxDaysOr())
	if err != nil {
		edit(rt, i, "❌ "+err.Error(), nil, nil)
		return
	}
	if _, busy := m.busy.LoadOrStore(ch.ID, true); busy {
		edit(rt, i, "❌ 这个频道正在生成总结，请等它完成后再试。", nil, nil)
		return
	}
	defer m.busy.Delete(ch.ID)
	// 全服同时最多跑几个（每个要拉几千条消息、等 AI 最长 10 分钟；原来只有「同一频道一个」，一个人能在很多帖子里并行跑）
	select {
	case runSlots <- struct{}{}:
		defer func() { <-runSlots }()
	default:
		edit(rt, i, "❌ 现在同时在生成的总结太多了，请等几分钟再试。", nil, nil)
		return
	}

	model := p.Model
	if model == "" {
		model = ep.Model
	}
	// 记一条操作（每小时次数、留痕都按它算）
	a := &core.Action{ID: core.NewID(), Kind: kindRun, GuildID: i.GuildID, ChannelID: ch.ID, ActorID: i.Member.User.ID,
		Extra: map[string]string{"model": model, "start": tr.StartStr, "end": tr.EndStr}}
	a.Extra["detail"] = fmt.Sprintf("模型 %s（%s），%s 至 %s", model, ep.Source, tr.StartStr, tr.EndStr)
	if p.PresetName != "" {
		a.Extra["preset"] = p.PresetName
		a.Extra["detail"] += "，预设「" + p.PresetName + "」"
	}
	payload, _ := json.Marshal(a)
	if err := rt.Store.InsertAction(ctx, store.ActionRow{ID: a.ID, GuildID: a.GuildID, ChannelID: a.ChannelID, ActorID: a.ActorID,
		Kind: a.Kind, Payload: payload, Status: store.StatusRunning}); err != nil {
		edit(rt, i, "❌ 出错了："+err.Error(), nil, nil)
		return
	}
	finish := func(ok bool, result string) {
		status := store.StatusDone
		if !ok {
			status = store.StatusFailed
		}
		_ = rt.Store.Transition(context.Background(), a.ID, store.StatusRunning, status, "", result, time.Time{})
		_ = rt.Store.Log(context.Background(), a.ID, a.ActorID, status, map[string]any{"action": a, "result": result})
		if ok {
			rt.AuditResult(a, "", "✅ "+result)
		} else {
			rt.AuditResult(a, "", "❌ "+result)
		}
	}

	collecting := "⏳ 开始收集消息..."
	if tr.UsedDefault {
		if p.FromPreset {
			collecting += fmt.Sprintf("\n> 📌 预设未设置完整时间参数，已自动拉取本频道近 %d 天内的消息（上限 %d 条）进行总结。", cfg.DefaultDaysOr(), cfg.MaxMessagesOr())
		} else {
			collecting += fmt.Sprintf("\n> 📌 未检测到时间参数，已自动拉取本频道近 %d 天内的消息（上限 %d 条）进行总结。", cfg.DefaultDaysOr(), cfg.MaxMessagesOr())
		}
	}
	edit(rt, i, collecting, nil, nil)

	msgs, err := collect(ctx, discordFetcher(rt.S), ch.ID, tr.Start, tr.End, cfg.MaxMessagesOr())
	if err != nil {
		edit(rt, i, "❌ 执行总结时发生错误，请稍后重试。\n\n详细信息：\n```"+truncRunes(err.Error(), 1500)+"```", nil, nil)
		finish(false, err.Error())
		return
	}
	if len(msgs) == 0 {
		edit(rt, i, "❌ 在指定时间范围内没有找到任何消息。", nil, nil)
		finish(false, "时间范围内没有消息")
		return
	}
	edit(rt, i, fmt.Sprintf("📊 收集到 %d 条消息，正在生成AI总结...", len(msgs)), nil, nil)

	name := ch.Name
	if name == "" {
		name = "未命名频道"
	}
	info := channelInfo{ID: ch.ID, Name: name, Type: int(ch.Type), Start: tr.Start, End: tr.End}
	overview, aiErr := m.generate(ctx, ep, model, msgs, info, p.Extra, cfg.TimeoutOr())
	if aiErr != "" {
		rt.Log.Warn("频道总结：AI 生成失败，退回基础总结", "err", aiErr)
		msg := privateErrorMessage(aiErr)
		if ep.Source == srcUser {
			msg += "\n这次用的是你自己的接口（`/总结 我的接口 设置` 填的）。key 失效了就重新填一次，或者 `/总结 我的接口 清除` 改用本服务器共用的。"
		}
		followup(rt, i, msg)
	}

	edit(rt, i, "📝 正在生成文件和总结...", nil, nil)
	participants := len(stats(msgs))
	jsonName, jsonBody := messagesJSON(info, msgs, m.now())
	done := &discordgo.MessageEmbed{
		Color: 0x00ff00,
		Title: "✅ 频道内容总结完成",
		Fields: []*discordgo.MessageEmbedField{
			{Name: "频道", Value: truncField(name), Inline: true},
			{Name: "消息数量", Value: fmt.Sprint(len(msgs)), Inline: true},
			{Name: "参与用户", Value: fmt.Sprint(participants), Inline: true},
			{Name: "时间范围", Value: tr.StartStr + " 至 " + tr.EndStr},
			{Name: "文件大小", Value: fmt.Sprintf("%d KB", int(math.Round(float64(len(jsonBody))/1024))), Inline: true},
		},
		Description: "📁 消息数据已导出到JSON文件\n🤖 AI总结将以公开消息发送",
		Timestamp:   m.now().Format(time.RFC3339),
	}
	edit(rt, i, "处理完成！AI总结即将以公开消息发送...", []*discordgo.MessageEmbed{done}, nil,
		&discordgo.File{Name: jsonName, ContentType: "application/json", Reader: bytes.NewReader(jsonBody)})

	if err := m.post(rt, i, ch.ID, info, tr, overview, msgs); err != nil {
		followup(rt, i, "❌ 总结发不到这个频道："+core.ExplainError(err))
		finish(false, "总结发不出去："+core.ExplainError(err))
		return
	}
	result := fmt.Sprintf("已在 <#%s> 发出总结（%d 条消息，%d 人，%s 至 %s，模型 %s）", ch.ID, len(msgs), participants, tr.StartStr, tr.EndStr, model)
	if aiErr != "" {
		result += "；AI 生成失败，发的是基础总结：" + truncRunes(aiErr, 200)
	}
	finish(true, result)
}

// generate 调 AI；失败时返回只有统计的基础总结和错误。
func (m *Module) generate(ctx context.Context, ep endpoint, model string, msgs []message, info channelInfo, extra string, timeout time.Duration) (string, string) {
	hc := httpClient
	if ep.FromDB {
		hc = publicClient // 成员在 DC 里填的地址：不让连内网
	}
	c, err := newAIClient(ep.BaseURL, ep.Key, hc)
	if err != nil {
		return fallbackOverview(msgs), err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	text, err := c.complete(ctx, model, buildPrompt(msgs, info, extra))
	if err != nil {
		return fallbackOverview(msgs), err.Error()
	}
	return text, ""
}

// post 公开发总结：先发一条抬头，再分段发；分了好几段时最后一段附上完整的 txt。
func (m *Module) post(rt *core.Runtime, i *discordgo.InteractionCreate, channelID string, info channelInfo, tr timeRange, overview string, msgs []message) error {
	none := &discordgo.MessageAllowedMentions{}
	send := func(ms *discordgo.MessageSend) error {
		ms.AllowedMentions = none
		_, err := rt.S.ChannelMessageSendComplex(channelID, ms)
		return err
	}
	head := fmt.Sprintf("📋 **频道内容总结** (由 %s 发起)\n⏰ 时间范围: %s 至 %s", displayName(i.Member.User), tr.StartStr, tr.EndStr)
	if err := send(&discordgo.MessageSend{Content: head}); err != nil {
		return err
	}
	parts := splitLongText(plainTextSummary(overview, info, len(msgs), len(stats(msgs))), 1900)
	// 公开最多发 maxPublicParts 段，再长的只进文件（AI 回多长原来就发多长，自填接口的人能让 bot 连发几百条）
	cut := len(parts) > maxPublicParts
	if cut {
		parts = parts[:maxPublicParts]
	}
	for k, part := range parts {
		ms := &discordgo.MessageSend{Content: part}
		if k == len(parts)-1 && (len(parts) > 1 || cut) {
			fname, body := summaryTextFile(overview, info, msgs, m.now())
			ms.Content = part + "\n\n📄 **完整总结已保存为文件**"
			ms.Files = []*discordgo.File{{Name: fname, ContentType: "text/plain; charset=utf-8", Reader: strings.NewReader(body)}}
		}
		if err := send(ms); err != nil {
			return err
		}
		if k < len(parts)-1 {
			time.Sleep(500 * time.Millisecond)
		}
	}
	return nil
}
