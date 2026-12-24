// Package titleguard 是标题规范（/标题规范）。
//
// 检查论坛帖子的标题和 TAG 是否声明了互斥的分类（比如同时写「纯爱」和「NTR」），
// 发现问题就在帖子里发整改通知并 @ 作者，给作者一段宽限期自己改（通知上有自助面板），
// 逾期没改的由机器人按方案自动整改（能定的）或转交管理组（定不了的）。
// 判定规则（词典、互斥关系、分词词库、TAG 映射）存在数据库里，用 /标题规范 维护；
// 可选接一个 OpenAI 兼容的模型做语义定性和申诉复核（默认关）。
//
// 写操作分三类：
//   - 管理组的操作（改词表和设置、驳回申诉、人工覆盖、执行或关闭案件、豁免、还原）走 rt.Propose，
//     权限看能力表里的 titleguard_review / titleguard_override / titleguard_dict / titleguard_settings。
//   - 帖主自助（通知上的「我要修改」「申请复核」）不走确认卡：只有帖主本人（或管理组）能点，
//     改动记 oplog 和改动记录，紧急暂停时拒绝。
//   - 机器人自己做的（发整改通知、到期自动整改、复查结案）：记 oplog，紧急暂停时停下；
//     title_guard.dry_run（默认 true）时只把「本来要做什么」发到 report_channel，不发通知、不改帖子。
package titleguard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/llm"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// 能力表里的动作
const (
	kindReview   = "titleguard_review"
	kindOverride = "titleguard_override"
	kindDict     = "titleguard_dict"
	kindSettings = "titleguard_settings"
	kindAlert    = "titleguard_alert"
)

// staffKinds 管理组的任意一种操作能力（谁能替作者打开自助面板、提申诉）
var staffKinds = []string{kindReview, kindOverride, kindDict, kindSettings}

// custom_id
const (
	idPrefix      = "titleguard:"
	idFix         = idPrefix + "fix:"
	idAppeal      = idPrefix + "appeal:" // appeal:<案件>:ai|human|running
	idReject      = idPrefix + "reject:"
	idAI          = idPrefix + "ai:"
	idOverride    = idPrefix + "override:"
	idKeep        = idPrefix + "keep:"
	idTitle       = idPrefix + "title:"
	idApply       = idPrefix + "apply:"
	idModalTitle  = idPrefix + "mtitle:"
	idModalAppeal = idPrefix + "mappeal:" // mappeal:<案件>:ai|human
	idCases       = idPrefix + "cases:"   // cases:<页>
	idPanel       = idPrefix + "panel:"   // panel:<开关>
)

// Module 标题规范
type Module struct {
	core.Base
	apiKey string

	mu  sync.Mutex
	svc *service
	rt  *core.Runtime
	// 新帖、改帖后的延迟检查（同一帖子只排一次）
	pending map[string]bool
}

// New 读走模型接口的密钥：先看 systemd 凭据目录（LoadCredential），没有再读环境变量，读完从环境里去掉。
func New(cfg *config.Config) *Module {
	m := &Module{pending: map[string]bool{}}
	if cfg == nil {
		return m
	}
	l := cfg.TitleGuard.LLM
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, l.CredentialName())); err == nil {
			m.apiKey = strings.TrimSpace(string(b))
		}
	}
	if m.apiKey == "" {
		m.apiKey = strings.TrimSpace(os.Getenv(l.EnvName()))
	}
	os.Unsetenv(l.EnvName())
	return m
}

var _ core.Module = (*Module)(nil)

func (m *Module) Name() string { return "titleguard" }

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	return []*discordgo.ApplicationCommand{command()}
}

// 每个 Runtime 一份服务（动作的 Execute 只拿得到 Runtime）
var services sync.Map

func svcOf(rt *core.Runtime) *service {
	if v, ok := services.Load(rt); ok {
		return v.(*service)
	}
	return nil
}

func init() {
	for _, k := range []string{kindReview, kindOverride, kindDict, kindSettings} {
		core.Register(k, handler{kind: k})
	}
	core.Register(kindAlert, handler{kind: kindAlert})
}

// rolesWith 能力表里有这个动作的身份组（按配置顺序，去重）
func rolesWith(cfg *config.Config, action string) []string {
	var out []string
	seen := map[string]bool{}
	for _, g := range cfg.Grants {
		if _, ok := g.Actions[action]; !ok {
			continue
		}
		for _, r := range g.Roles {
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	return out
}

func (m *Module) guildOf(cfg *config.Config) string {
	if g := cfg.TitleGuard.Guild; g != "" {
		return g
	}
	if p := cfg.PrimaryGuild(); p != nil {
		return p.ID
	}
	return ""
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	cfg := rt.Cfg.TitleGuard
	if !cfg.Enabled {
		rt.Log.Info("标题规范未开启")
		return
	}
	st := newStore(rt.Store.DB())
	if err := st.init(); err != nil {
		rt.Log.Error("标题规范建表失败，不启动", "err", err)
		return
	}
	guild := m.guildOf(rt.Cfg)
	var client *llm.Client
	if cfg.LLM.Enabled {
		client = llm.New(llm.Config{BaseURL: cfg.LLM.BaseURL, APIKey: m.apiKey, Model: cfg.LLM.Model, Protocol: cfg.LLM.Protocol,
			Timeout: cfg.LLM.Timeout.D(), ToolMode: cfg.LLM.ToolMode, Stream: cfg.LLM.StreamOn()})
		if client == nil {
			rt.Log.Warn("标题规范：title_guard.llm 已打开，但没有读到密钥（凭据 " + cfg.LLM.CredentialName() + " 或环境变量 " + cfg.LLM.EnvName() + "），模型判定不可用")
		}
	}
	botID := ""
	if rt.S.State != nil && rt.S.State.User != nil {
		botID = rt.S.State.User.ID
	}
	svc := &service{
		api: sessionAPI{rt: rt}, st: st, log: rt.Log, cfg: cfg, guild: guild, llm: client, now: time.Now,
		paused: rt.Paused, botID: botID, drafts: newDrafts(),
		oplog: func(ctx context.Context, event string, detail map[string]any) {
			_ = rt.Store.Log(ctx, "", botID, event, detail)
		},
		reviewRoles: func() []string { return rolesWith(rt.Cfg, kindReview) },
		alertRoles:  func() []string { return rolesWith(rt.Cfg, kindAlert) },
	}
	if cfg.SeedDict {
		if ok, err := st.seedIfEmpty(ctx, guild); err != nil {
			rt.Log.Warn("标题规范：导入默认词表失败", "err", err)
		} else if ok {
			rt.Log.Info("标题规范：词典是空的，已导入内置默认词表")
		}
	}
	services.Store(rt, svc)
	m.mu.Lock()
	m.svc, m.rt = svc, rt
	m.mu.Unlock()

	offCreate := core.On(rt, "titleguard:新帖", func(_ *discordgo.Session, ev *discordgo.ThreadCreate) {
		if ev == nil || ev.Channel == nil || ev.GuildID != guild || !ev.NewlyCreated {
			return
		}
		m.schedule(ctx, rt, ev.ID, time.Minute) // 新帖刚发出来作者常常还在补 TAG
	})
	defer offCreate()
	offUpdate := core.On(rt, "titleguard:改帖", func(_ *discordgo.Session, ev *discordgo.ThreadUpdate) {
		if ev == nil || ev.Channel == nil || ev.GuildID != guild || ev.BeforeUpdate == nil {
			return
		}
		b := ev.BeforeUpdate
		if b.Name == ev.Name && sameSet(b.AppliedTags, ev.AppliedTags) {
			return
		}
		m.schedule(ctx, rt, ev.ID, 15*time.Second) // 改动后短暂等待，避免连续改几次触发多轮检测
	})
	defer offUpdate()

	rt.Log.Info("标题规范已启动", "guild", guild, "dry_run", cfg.IsDryRun(), "llm", client != nil)
	svc.runScheduler(ctx)
}

func (m *Module) schedule(ctx context.Context, rt *core.Runtime, threadID string, delay time.Duration) {
	m.mu.Lock()
	if m.pending[threadID] {
		m.mu.Unlock()
		return
	}
	m.pending[threadID] = true
	svc := m.svc
	m.mu.Unlock()
	time.AfterFunc(delay, func() {
		defer rt.Recover("titleguard:检查帖子")
		m.mu.Lock()
		delete(m.pending, threadID)
		m.mu.Unlock()
		if ctx.Err() == nil && svc != nil {
			svc.checkThread(ctx, threadID)
		}
	})
}

// ---------- Discord 接口的真实实现 ----------

type sessionAPI struct{ rt *core.Runtime }

func (a sessionAPI) Channel(ctx context.Context, id string) (*discordgo.Channel, error) {
	return a.rt.Channel(ctx, id)
}

func (a sessionAPI) EditChannel(ctx context.Context, id string, e *discordgo.ChannelEdit, reason string) (*discordgo.Channel, error) {
	return a.rt.S.ChannelEditComplex(id, e, discordgo.WithContext(ctx), discordgo.WithAuditLogReason(reason))
}

func (a sessionAPI) Send(ctx context.Context, channelID string, m *discordgo.MessageSend) (*discordgo.Message, error) {
	return a.rt.S.ChannelMessageSendComplex(channelID, m, discordgo.WithContext(ctx))
}

func (a sessionAPI) EditMessage(ctx context.Context, e *discordgo.MessageEdit) error {
	_, err := a.rt.S.ChannelMessageEditComplex(e, discordgo.WithContext(ctx))
	return err
}

func (a sessionAPI) Message(ctx context.Context, channelID, messageID string) (*discordgo.Message, error) {
	return a.rt.S.ChannelMessage(channelID, messageID, discordgo.WithContext(ctx))
}

func (a sessionAPI) Member(ctx context.Context, guildID, userID string) (*discordgo.Member, error) {
	return a.rt.Member(ctx, guildID, userID)
}

func (a sessionAPI) ActiveThreads(ctx context.Context, guildID string) ([]*discordgo.Channel, error) {
	l, err := a.rt.S.GuildThreadsActive(guildID, discordgo.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	return l.Threads, nil
}

func (a sessionAPI) ArchivedThreads(ctx context.Context, forumID string, before *time.Time, limit int) (*discordgo.ThreadsList, error) {
	return a.rt.S.ThreadsArchived(forumID, before, limit, discordgo.WithContext(ctx))
}

// ---------- 交互小工具 ----------

func userOf(i *discordgo.InteractionCreate) string {
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User.ID
	}
	if i.User != nil {
		return i.User.ID
	}
	return ""
}

func subjectOf(i *discordgo.InteractionCreate) policy.Subject {
	if i.Member == nil {
		return policy.Subject{UserID: userOf(i)}
	}
	return core.SubjectOf(i.Member)
}

func can(rt *core.Runtime, i *discordgo.InteractionCreate, kinds ...string) bool {
	s := subjectOf(i)
	for _, k := range kinds {
		if rt.Policy.Can(s, k) {
			return true
		}
	}
	return false
}

func respond(rt *core.Runtime, i *discordgo.InteractionCreate, t discordgo.InteractionResponseType, d *discordgo.InteractionResponseData) {
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: t, Data: d}); err != nil {
		rt.Log.Warn("标题规范：回应交互失败", "err", err)
	}
}

func ephemeral(rt *core.Runtime, i *discordgo.InteractionCreate, text string) {
	rt.ReplyEphemeral(i, text)
}

// editReply 改已经 Defer 过的回复（带 embed、组件、附件）
func editReply(rt *core.Runtime, i *discordgo.InteractionCreate, content string, embeds []*discordgo.MessageEmbed, comps []discordgo.MessageComponent, files []*discordgo.File) {
	if embeds == nil {
		embeds = []*discordgo.MessageEmbed{}
	}
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &content, Embeds: &embeds, Components: &comps,
		Files: files, AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("标题规范：改回复失败", "err", err)
	}
}

func deferUpdate(rt *core.Runtime, i *discordgo.InteractionCreate) {
	respond(rt, i, discordgo.InteractionResponseDeferredMessageUpdate, nil)
}

func modalValues(i *discordgo.InteractionCreate) map[string]string {
	out := map[string]string{}
	for _, row := range i.ModalSubmitData().Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if t, ok := c.(*discordgo.TextInput); ok {
				out[t.CustomID] = t.Value
			}
		}
	}
	return out
}

func caseIDOf(rest string) (int64, string) {
	id, tail, _ := strings.Cut(rest, ":")
	n, _ := strconv.ParseInt(id, 10, 64)
	return n, tail
}

// ---------- 按钮、下拉框、弹窗 ----------

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	var cid string
	switch i.Type {
	case discordgo.InteractionMessageComponent:
		cid = i.MessageComponentData().CustomID
	case discordgo.InteractionModalSubmit:
		cid = i.ModalSubmitData().CustomID
	default:
		return false
	}
	if !strings.HasPrefix(cid, idPrefix) {
		return false
	}
	svc := svcOf(rt)
	if svc == nil {
		ephemeral(rt, i, "标题规范没有开启。")
		return true
	}
	switch {
	case strings.HasPrefix(cid, idCases):
		m.onCasesPage(ctx, rt, svc, i, strings.TrimPrefix(cid, idCases))
		return true
	case strings.HasPrefix(cid, idPanel):
		m.onPanelToggle(ctx, rt, i, strings.TrimPrefix(cid, idPanel))
		return true
	}
	var rest string
	for _, p := range []string{idFix, idAppeal, idReject, idAI, idOverride, idKeep, idTitle, idApply, idModalTitle, idModalAppeal} {
		if strings.HasPrefix(cid, p) {
			rest = strings.TrimPrefix(cid, p)
			cid = p
			break
		}
	}
	id, tail := caseIDOf(rest)
	c, err := svc.st.Case(ctx, id)
	if err != nil || c == nil {
		ephemeral(rt, i, "❌ 这条记录已经不存在了。")
		return true
	}
	authorOrStaff := (c.AuthorID != "" && userOf(i) == c.AuthorID) || can(rt, i, staffKinds...)
	notAllowed := "❌ 只有帖子作者本人和管理组可以使用这个功能。"
	switch cid {
	case idOverride:
		m.propose(ctx, rt, i, kindOverride, map[string]string{"op": "override", "case": fmt.Sprint(c.ID)},
			fmt.Sprintf("人工覆盖：放行 <#%s> 的当前标题（案件 #%d）", c.ThreadID, c.ID))
	case idReject:
		if c.ClosedAt != 0 {
			ephemeral(rt, i, "这条记录已经结案了。")
			return true
		}
		m.propose(ctx, rt, i, kindReview, map[string]string{"op": "reject", "case": fmt.Sprint(c.ID)},
			fmt.Sprintf("驳回申诉：<#%s> 维持原判定，恢复倒计时（案件 #%d）", c.ThreadID, c.ID))
	case idAI:
		if !(c.AuthorID != "" && userOf(i) == c.AuthorID) && !can(rt, i, kindAlert) {
			ephemeral(rt, i, "❌ 只有帖子作者本人和有「接警」权限的管理组可以查看 AI 判定依据。")
			return true
		}
		respond(rt, i, discordgo.InteractionResponseChannelMessageWithSource, &discordgo.InteractionResponseData{
			Embeds: []*discordgo.MessageEmbed{aiDetailEmbed(c)}, Flags: discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{}})
	case idFix:
		if !authorOrStaff {
			ephemeral(rt, i, notAllowed)
			return true
		}
		rt.Defer(i)
		e, comps, errText := svc.fixPanel(ctx, c, "")
		if errText != "" {
			editReply(rt, i, errText, nil, nil, nil)
			return true
		}
		editReply(rt, i, "", []*discordgo.MessageEmbed{e}, comps, nil)
	case idAppeal:
		if !authorOrStaff {
			ephemeral(rt, i, notAllowed)
			return true
		}
		m.onAppealButton(ctx, rt, svc, i, c, tail)
	case idModalAppeal:
		if !authorOrStaff {
			ephemeral(rt, i, notAllowed)
			return true
		}
		if rt.Paused(ctx) {
			ephemeral(rt, i, "❌ bot 已被暂停，现在不能做写操作")
			return true
		}
		route := ""
		if tail == "ai" || tail == "human" {
			route = tail
		}
		respond(rt, i, discordgo.InteractionResponseDeferredChannelMessageWithSource, &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral})
		msg := svc.submitAppeal(ctx, c.ID, appealIn{userID: userOf(i), text: modalValues(i)["reason"], route: route, channelID: i.ChannelID})
		editReply(rt, i, msg, nil, nil, nil)
	case idKeep:
		if !authorOrStaff {
			ephemeral(rt, i, "❌ 只有帖子作者本人和管理组可以操作。")
			return true
		}
		if vals := i.MessageComponentData().Values; len(vals) > 0 {
			svc.drafts.setChoice(c.ID, vals[0])
		}
		deferUpdate(rt, i)
		e, comps, errText := svc.fixPanel(ctx, c, "")
		if errText != "" {
			editReply(rt, i, errText, nil, nil, nil)
			return true
		}
		editReply(rt, i, "", []*discordgo.MessageEmbed{e}, comps, nil)
	case idTitle:
		if !authorOrStaff {
			ephemeral(rt, i, "❌ 只有帖子作者本人和管理组可以操作。")
			return true
		}
		respond(rt, i, discordgo.InteractionResponseModal, &discordgo.InteractionResponseData{
			CustomID: idModalTitle + fmt.Sprint(c.ID), Title: "修改帖子标题",
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.TextInput{CustomID: "title", Label: "新标题", Style: discordgo.TextInputShort, MaxLength: 100, Required: true,
					Value: clipRunes(svc.titlePrefill(c), 100)}}}}})
	case idModalTitle:
		if !authorOrStaff {
			ephemeral(rt, i, "❌ 只有帖子作者本人和管理组可以操作。")
			return true
		}
		deferUpdate(rt, i)
		if msg := svc.checkAuthorTitle(ctx, c, modalValues(i)["title"]); msg != "" {
			_, _ = rt.S.FollowupMessageCreate(i.Interaction, false, &discordgo.WebhookParams{Content: msg, Flags: discordgo.MessageFlagsEphemeral,
				AllowedMentions: &discordgo.MessageAllowedMentions{}})
			return true
		}
		e, comps, errText := svc.fixPanel(ctx, c, "标题已通过检查，点「确认并提交」生效。")
		if errText != "" {
			editReply(rt, i, errText, nil, nil, nil)
			return true
		}
		editReply(rt, i, "", []*discordgo.MessageEmbed{e}, comps, nil)
	case idApply:
		if !authorOrStaff {
			ephemeral(rt, i, "❌ 只有帖子作者本人和管理组可以操作。")
			return true
		}
		respond(rt, i, discordgo.InteractionResponseDeferredChannelMessageWithSource, &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral})
		editReply(rt, i, svc.applyAuthor(ctx, c.ID, userOf(i)), nil, nil, nil)
	}
	return true
}

func (m *Module) onAppealButton(ctx context.Context, rt *core.Runtime, svc *service, i *discordgo.InteractionCreate, c *Case, encoded string) {
	if c.ClosedAt != 0 {
		ephemeral(rt, i, "这条记录已经结案了。")
		return
	}
	if c.State == statePendingAdmin {
		ephemeral(rt, i, "本帖已提请人工复核，正在等待管理组处理，无需重复提交。")
		return
	}
	cur := appealRoute(c)
	if cur == "running" {
		ephemeral(rt, i, "⏳ AI 复核正在进行中，请等待本次复核完成。")
		svc.refreshNotice(ctx, c.ID)
		return
	}
	route := encoded
	if route != "ai" && route != "human" {
		route = cur
	}
	if route == "ai" && cur != "ai" {
		ephemeral(rt, i, "这次 AI 复核已经完成。通知按钮已更新，如仍有异议请点击“申请人工复核”。")
		svc.refreshNotice(ctx, c.ID)
		return
	}
	title, ph := "申请复核", "例如：「纯爱」是作品名的一部分，不是分类标记"
	if route == "human" {
		title, ph = "申请人工复核", "说明为什么对上一次复核结论仍有异议"
	}
	respond(rt, i, discordgo.InteractionResponseModal, &discordgo.InteractionResponseData{
		CustomID: idModalAppeal + fmt.Sprint(c.ID) + ":" + route, Title: title,
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.TextInput{CustomID: "reason", Label: "你认为哪里判错了？", Placeholder: ph, Style: discordgo.TextInputParagraph,
				MinLength: 2, MaxLength: 150, Required: true}}}}})
}

// propose 管理组的写操作：走确认流程
func (m *Module) propose(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, kind string, extra map[string]string, desc string) {
	extra["desc"] = desc
	rt.Propose(ctx, i, &core.Action{Kind: kind, Extra: extra})
}

// ---------- 动作 ----------

type handler struct{ kind string }

func (h handler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain}, nil
}

func (h handler) Describe(_ *core.Runtime, a *core.Action) []string {
	if d := a.Extra["desc"]; d != "" {
		return []string{d}
	}
	return []string{"标题规范"}
}

func (h handler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	svc := svcOf(rt)
	if svc == nil {
		return "", fmt.Errorf("标题规范没有开启")
	}
	return svc.execute(ctx, rt, a)
}
