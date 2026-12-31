package botmsg

// 能力表里的三个动作：
//
//	botmsg_send       以 bot 名义发消息、在论坛发帖（不 @ 提醒任何人）
//	botmsg_send_ping  同上，但消息里的 @ 会真的提醒到人（@everyone 也算），所以单独一个动作
//	botmsg_edit       改 bot 已经发出的消息（编辑、整体替换、撤销）
//
// 要发、要改的内容整个放在 Action 里，确认卡、第二人批准、执行看到的是同一份。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	kindSend     = "botmsg_send"
	kindSendPing = "botmsg_send_ping"
	kindEdit     = "botmsg_edit"

	opSend   = "send"
	opThread = "thread"
	opEdit   = "edit"

	// 改动的种类，写进历史和日志（和 TPB 的一样）。
	actEditContent = "edit_content"
	actEditEmbed   = "edit_embed"
	actAddEmbed    = "add_embed"
	actDeleteEmbed = "delete_embed"
	actReplace     = "replace"
	actUndo        = "undo"
	actSend        = "send"
	actThread      = "create_thread"

	// 在已归档的帖子里操作完，等回执发出去再归档回去。
	rearchiveDelay = 4 * time.Second
)

var actLabels = map[string]string{
	actEditContent: "编辑正文",
	actEditEmbed:   "编辑嵌入卡片",
	actAddEmbed:    "新增嵌入卡片",
	actDeleteEmbed: "删除嵌入卡片",
	actReplace:     "整体替换",
	actUndo:        "撤销上一次改动",
	actSend:        "发送新消息",
	actThread:      "发布论坛帖子",
}

func actLabel(act string) string {
	if l, ok := actLabels[act]; ok {
		return l
	}
	return act
}

func init() {
	core.Register(kindSend, handler{})
	core.Register(kindSendPing, handler{})
	core.Register(kindEdit, handler{})
	core.Register(kindCall, callHandler{})
	core.Register(kindPush, pushHandler{})
}

var stores sync.Map

func storeOf(rt *core.Runtime) *historyStore {
	db := rt.Store.DB()
	if s, ok := stores.Load(db); ok {
		return s.(*historyStore)
	}
	s, _ := stores.LoadOrStore(db, &historyStore{db: db})
	return s.(*historyStore)
}

// payload 是 Action.Extra 里的内容。
type payload struct {
	Op         string
	Act        string
	Content    string
	HasContent bool // 编辑时：要不要改正文
	Embeds     []*discordgo.MessageEmbed
	HasEmbeds  bool // 编辑时：要不要改卡片
	Title      string
	Tags       []string
	Note       string
	Rearchive  bool   // 交互所在的帖子是为了这次操作临时解除归档的，做完要归档回去
	FilesFrom  string // 发新消息时带的附件在哪条消息上（频道ID/消息ID），见 post.go
	FileCount  int
}

func flag(b bool) string {
	if b {
		return "1"
	}
	return ""
}

func (p payload) extra() map[string]string {
	m := map[string]string{"op": p.Op, "act": p.Act}
	if p.HasContent || p.Content != "" {
		m["content"], m["has_content"] = p.Content, "1"
	}
	if p.HasEmbeds || len(p.Embeds) > 0 {
		m["embeds"], m["has_embeds"] = embedsJSON(p.Embeds), "1"
	}
	if p.Title != "" {
		m["title"] = p.Title
	}
	if len(p.Tags) > 0 {
		m["tags"] = strings.Join(p.Tags, ",")
	}
	if p.Note != "" {
		m["note"] = p.Note
	}
	if p.Rearchive {
		m["rearchive"] = "1"
	}
	if p.FilesFrom != "" {
		m["files_from"], m["file_count"] = p.FilesFrom, strconv.Itoa(p.FileCount)
	}
	return m
}

func decode(a *core.Action) (payload, error) {
	e := a.Extra
	p := payload{Op: e["op"], Act: e["act"], Content: e["content"], HasContent: e["has_content"] == "1",
		HasEmbeds: e["has_embeds"] == "1", Title: e["title"], Note: e["note"], Rearchive: e["rearchive"] == "1", FilesFrom: e["files_from"]}
	p.FileCount, _ = strconv.Atoi(e["file_count"])
	if e["tags"] != "" {
		p.Tags = strings.Split(e["tags"], ",")
	}
	if p.HasEmbeds {
		if err := json.Unmarshal([]byte(e["embeds"]), &p.Embeds); err != nil {
			return p, errors.New("嵌入卡片的内容读不出来")
		}
	}
	switch p.Op {
	case opSend, opThread:
		if a.Kind != kindSend && a.Kind != kindSendPing {
			return p, errors.New("动作和内容对不上")
		}
		if p.Content == "" && len(p.Embeds) == 0 && p.FileCount == 0 {
			return p, errors.New("没有要发的内容")
		}
		if p.Op == opThread && p.Title == "" {
			return p, errors.New("帖子标题不能为空")
		}
	case opEdit:
		if a.Kind != kindEdit || len(a.Messages) != 1 || a.Messages[0] == "" {
			return p, errors.New("要指定一条消息")
		}
		if !p.HasContent && !p.HasEmbeds {
			return p, errors.New("没有要改的内容")
		}
	default:
		return p, errors.New("不认识的操作")
	}
	if utf8.RuneCountInString(p.Content) > limitContent {
		return p, fmt.Errorf("正文超过 %d 字上限", limitContent)
	}
	if len(p.Embeds) > limitEmbeds {
		return p, fmt.Errorf("一条消息最多只能有 %d 个嵌入卡片", limitEmbeds)
	}
	return p, nil
}

type handler struct{}

// viewParent 帖子按它的上级频道算可见性。
func viewParent(ctx context.Context, rt *core.Runtime, ch *discordgo.Channel) *discordgo.Channel {
	if ch.IsThread() && ch.ParentID != "" {
		if p, err := rt.Channel(ctx, ch.ParentID); err == nil && p != nil {
			return p
		}
	}
	return ch
}

// visibleTo 操作的人自己看不看得到这个频道。服务器信息查不到时不拦（能力表的范围仍然管着）。
func visibleTo(ctx context.Context, rt *core.Runtime, ch *discordgo.Channel, userID string, roles []string) bool {
	if rt.S == nil || rt.S.State == nil {
		return true
	}
	g, err := rt.S.State.Guild(ch.GuildID)
	if err != nil || g == nil || len(g.Roles) == 0 {
		return true
	}
	return core.CanView(g, viewParent(ctx, rt, ch), userID, roles)
}

// VisibleTo 给别的模块用的同一条规则（比如 /嵌入恢复 读消息之前先看发起人看不看得到那个频道）。
func VisibleTo(ctx context.Context, rt *core.Runtime, ch *discordgo.Channel, userID string, roles []string) bool {
	return visibleTo(ctx, rt, ch, userID, roles)
}

func (handler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	if _, err := decode(a); err != nil {
		return policy.Request{}, err
	}
	chain, ch, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil || ch == nil {
		return policy.Request{}, fmt.Errorf("找不到频道或帖子 %s，可能已被删除，或 bot 没有权限访问它", a.ChannelID)
	}
	if ch.GuildID != a.GuildID {
		return policy.Request{}, errors.New("目标不在本服务器，出于安全考虑不允许跨服务器操作")
	}
	// 防止越权：操作的人必须自己看得到目标频道（用他现在的身份组算）
	if !visibleTo(ctx, rt, ch, actor.UserID, actor.RoleIDs) {
		return policy.Request{}, fmt.Errorf("你没有查看 <#%s> 的权限，不能让 bot 在那里发言或改消息", ch.ID)
	}
	// 留痕、公示、待批准、监控这些频道里的 bot 消息是记录，不能改
	if a.Kind == kindEdit {
		if id, why := protectedHere(rt, a.GuildID, chain); why != "" {
			return policy.Request{}, fmt.Errorf("%s，里面的 bot 消息是留档记录，不能用机器人消息编辑修改", protectedWhere(ch.ID, id, why))
		}
	}
	return policy.Request{Channels: chain}, nil
}

// protectedKeys 服务器 channels 里这些键对应的频道不许编辑 bot 消息。
var protectedKeys = []struct{ key, name string }{
	{"log", "处罚留痕区"},
	{"announce", "处罚公示区"},
	{"approval", "待批准频道"},
	{"bot_monitor", "BOT监控室"},
	{"botmsg_log", "机器人消息日志频道"},
	{"appoint", "任命公示区"},
}

// protectedChannel 频道是留档类频道就返回它的名字，否则返回空。包括各身份组领取规则 announce 指定的任免公示子区。
func protectedChannel(cfg *config.Config, guildID, channelID string) string {
	if cfg == nil || channelID == "" {
		return ""
	}
	if g := cfg.Guild(guildID); g != nil {
		for _, k := range protectedKeys {
			if id := g.Channels[k.key]; id != "" && id == channelID {
				return k.name
			}
		}
	}
	for _, r := range cfg.RoleApply {
		if a := r.Announce; a != "" && a != config.AnnounceOff && a == channelID {
			return "任免公示子区"
		}
	}
	return ""
}

// protectedChain 沿「频道 → 上级 → 再上级」逐级查：留档类频道下面的子区、帖子也算留档，
// 命中哪一级就返回那一级的 ID 和名字，都没命中返回空。
func protectedChain(cfg *config.Config, guildID string, chain []string) (id, name string) {
	for _, c := range chain {
		if name := protectedChannel(cfg, guildID, c); name != "" {
			return c, name
		}
	}
	return "", ""
}

// protectedHere 同 protectedChain，另外认运行时换过的审批频道。
func protectedHere(rt *core.Runtime, guildID string, chain []string) (id, name string) {
	if ch := rt.ApprovalChannel(guildID); ch != "" && slices.Contains(chain, ch) {
		return ch, "审批频道"
	}
	return protectedChain(rt.Cfg, guildID, chain)
}

// protectedWhere 拒绝提示的前半句：目标本身就是留档频道，或者是留档频道下面的子区。
func protectedWhere(channelID, hitID, name string) string {
	if hitID == channelID {
		return fmt.Sprintf("<#%s> 是%s", channelID, name)
	}
	return fmt.Sprintf("<#%s> 是%s <#%s> 下面的子区", channelID, name, hitID)
}

func preview(content string, embeds []*discordgo.MessageEmbed) []string {
	var lines []string
	if content != "" {
		lines = append(lines, "正文：\n"+quote(truncate(content, 500)))
	}
	for i, e := range embeds {
		if i >= 3 {
			lines = append(lines, fmt.Sprintf("……共 %d 张卡片", len(embeds)))
			break
		}
		s := fmt.Sprintf("嵌入卡片 #%d", i+1)
		if e.Title != "" {
			s += "：" + truncate(e.Title, 80)
		}
		if e.Description != "" {
			s += "\n" + quote(truncate(e.Description, 300))
		}
		lines = append(lines, s)
	}
	return lines
}

func quote(s string) string { return "> " + strings.ReplaceAll(s, "\n", "\n> ") }

func (handler) Describe(rt *core.Runtime, a *core.Action) []string {
	p, err := decode(a)
	if err != nil {
		return []string{"以 bot 名义发言"}
	}
	var lines []string
	switch p.Op {
	case opSend:
		lines = append(lines, fmt.Sprintf("以 bot 名义在 <#%s> 发一条消息", a.ChannelID))
	case opThread:
		lines = append(lines, fmt.Sprintf("以 bot 名义在论坛 <#%s> 发帖：**%s**", a.ChannelID, p.Title))
	case opEdit:
		lines = append(lines, fmt.Sprintf("%s：%s", actLabel(p.Act), messageLink(a.GuildID, a.ChannelID, a.Messages[0])))
	}
	if a.Kind == kindSendPing {
		lines = append(lines, "⚠️ 允许提及：正文里的 @（包括 @everyone、身份组）会真的提醒到人")
	}
	switch {
	case p.Op != opEdit:
		lines = append(lines, preview(p.Content, p.Embeds)...)
	case p.HasContent && p.Content == "" && !p.HasEmbeds:
		lines = append(lines, "正文：清空")
	default:
		lines = append(lines, preview(p.Content, p.Embeds)...)
		if p.HasEmbeds && len(p.Embeds) == 0 {
			lines = append(lines, "嵌入卡片：全部去掉")
		}
	}
	if p.Note != "" {
		lines = append(lines, p.Note)
	}
	return lines
}

func (handler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	p, err := decode(a)
	if err != nil {
		return "", err
	}
	switch p.Op {
	case opSend:
		return execSend(ctx, rt, a, p)
	case opThread:
		return execThread(ctx, rt, a, p)
	default:
		return execEdit(ctx, rt, a, p)
	}
}

func mentions(a *core.Action) *discordgo.MessageAllowedMentions {
	if a.Kind == kindSendPing {
		return &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{
			discordgo.AllowedMentionTypeUsers, discordgo.AllowedMentionTypeRoles, discordgo.AllowedMentionTypeEveryone}}
	}
	return &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}
}

var everyoneRe = regexp.MustCompile(`@everyone|@here`)

// mentionNote 「允许提及」开着但其实提醒不到人的情况（和 TPB 一样提醒两种）：
// 内容只在卡片里（卡片里的 @ 永远只显示不提醒）；正文有 @everyone/@here 但 bot 在那里没有「提及所有人」权限。
// canEveryone 为 nil 表示查不到 bot 的权限，不提醒第二种。
func mentionNote(a *core.Action, p payload, channelID string, canEveryone func() (bool, bool)) string {
	if a.Kind != kindSendPing {
		return ""
	}
	var notes []string
	if p.Content == "" && len(p.Embeds) > 0 {
		notes = append(notes, "⚠️ 嵌入卡片里的提及只会显示成高亮文字，**永远不会推送通知**，「允许提及」对卡片内容无效。")
	}
	if everyoneRe.MatchString(p.Content) && canEveryone != nil {
		if ok, known := canEveryone(); known && !ok {
			notes = append(notes, fmt.Sprintf("⚠️ 正文里有 @everyone/@here，但机器人在 <#%s> 没有「提及所有人」权限，这部分不会真正推送。", channelID))
		}
	}
	if len(notes) == 0 {
		return ""
	}
	return "\n" + strings.Join(notes, "\n")
}

// botCanEveryone 查 bot 在频道里有没有「提及所有人」权限。第二个返回值 false 表示查不到。
func botCanEveryone(rt *core.Runtime, channelID string) func() (bool, bool) {
	return func() (bool, bool) {
		if rt.S == nil || rt.S.State == nil || rt.S.State.User == nil {
			return false, false
		}
		// 帖子没有自己的权限覆盖，按上级频道算
		if ch, err := rt.S.State.Channel(channelID); err == nil && ch.IsThread() && ch.ParentID != "" {
			channelID = ch.ParentID
		}
		perms, err := rt.S.State.UserChannelPermissions(rt.S.State.User.ID, channelID)
		if err != nil {
			return false, false
		}
		return perms&discordgo.PermissionMentionEveryone != 0, true
	}
}

// setArchived 归档或解除归档一个帖子。
func setArchived(ctx context.Context, rt *core.Runtime, channelID string, archived bool, why string) error {
	_, err := rt.S.ChannelEdit(channelID, &discordgo.ChannelEdit{Archived: &archived}, discordgo.WithContext(ctx), core.AuditReason(why))
	return err
}

// unarchive 如果是已归档的帖子就解除归档。返回是不是解除过（之后可能要归档回去）。
func unarchive(ctx context.Context, rt *core.Runtime, channelID, why string) (bool, error) {
	ch, err := rt.Channel(ctx, channelID)
	if err != nil || ch == nil || !ch.IsThread() || ch.ThreadMetadata == nil || !ch.ThreadMetadata.Archived {
		return false, nil
	}
	if err := setArchived(ctx, rt, channelID, false, why); err != nil {
		hint := "bot 缺少解除该子区归档所需的权限（「管理子区」或「在子区发言」）。"
		if ch.ThreadMetadata.Locked {
			hint = "该子区已归档并被锁定，bot 需要「管理子区」权限才能临时解除归档。"
		}
		return false, fmt.Errorf("这条消息所在的子区已归档，且无法自动解除。%s请手动解除归档后重试（%s）", hint, core.ExplainError(err))
	}
	return true, nil
}

func rearchiveLater(rt *core.Runtime, channelID string) {
	time.AfterFunc(rearchiveDelay, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := setArchived(ctx, rt, channelID, true, "机器人消息操作完成，恢复归档"); err != nil {
			rt.Log.Warn("恢复子区归档失败", "channel", channelID, "err", core.ExplainError(err))
		}
	})
}

func execSend(ctx context.Context, rt *core.Runtime, a *core.Action, p payload) (string, error) {
	why := fmt.Sprintf("机器人消息模块发送消息 操作编号 %s 发起人 %s", a.ID, a.ActorID)
	// 目标是已归档的帖子时先解除归档，否则 Discord 拒收。发完不归档回去：
	// 正常成员往归档帖发言时帖子本来就会保持活跃，立刻归档的话刚发的消息反而被折叠起来看不见。
	files, err := p.files(ctx, rt)
	if err != nil {
		return "", err
	}
	was, err := unarchive(ctx, rt, a.ChannelID, why)
	if err != nil {
		return "", err
	}
	sent, err := rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{
		Content: p.Content, Embeds: p.Embeds, Files: files, AllowedMentions: mentions(a),
	}, discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("发送失败：%w", err)
	}
	after := snapshotOf(sent)
	link := messageLink(a.GuildID, a.ChannelID, sent.ID)
	record1(ctx, rt, a, sent.ID, a.ChannelID, actSend, nil, after, p.Note)
	res := fmt.Sprintf("已在 <#%s> 发送消息。[点击查看](%s)", a.ChannelID, link) + mentionNote(a, p, a.ChannelID, botCanEveryone(rt, a.ChannelID))
	if was {
		res += "\n🗄️ 目标帖子原本处于归档状态，已解除归档以便发言；为了让新消息可见，**未再归档回去**，如需归档请手动操作。"
	}
	return res, nil
}

func execThread(ctx context.Context, rt *core.Runtime, a *core.Action, p payload) (string, error) {
	files, err := p.files(ctx, rt)
	if err != nil {
		return "", err
	}
	th, err := rt.S.ForumThreadStartComplex(a.ChannelID, &discordgo.ThreadStart{Name: p.Title, AppliedTags: p.Tags},
		&discordgo.MessageSend{Content: p.Content, Embeds: p.Embeds, Files: files, AllowedMentions: mentions(a)},
		discordgo.WithContext(ctx), core.AuditReason(fmt.Sprintf("机器人消息模块发帖 操作编号 %s 发起人 %s", a.ID, a.ActorID)))
	if err != nil {
		return "", fmt.Errorf("发帖失败：%w", err)
	}
	// 论坛帖的首楼消息 ID 和帖子 ID 相同
	after := snapshot{Content: p.Content, Embeds: p.Embeds}
	note := strings.TrimSpace(fmt.Sprintf("论坛：<#%s>\n标题：%s\n%s", a.ChannelID, p.Title, p.Note))
	record1(ctx, rt, a, th.ID, th.ID, actThread, nil, after, note)
	return fmt.Sprintf("已在 <#%s> 发布帖子 <#%s>。\n**标题：** %s\n首楼由机器人发出，之后可以用 `/管理 机器人消息 编辑`（贴首楼链接）修改。\n[跳转到首楼](%s)",
		a.ChannelID, th.ID, p.Title, messageLink(a.GuildID, th.ID, th.ID)) + mentionNote(a, p, th.ID, botCanEveryone(rt, a.ChannelID)), nil
}

func execEdit(ctx context.Context, rt *core.Runtime, a *core.Action, p payload) (string, error) {
	msgID := a.Messages[0]
	why := fmt.Sprintf("编辑机器人消息 操作编号 %s 发起人 %s", a.ID, a.ActorID)
	// 消息在已归档的帖子里：先临时解除归档，改完归档回去
	was, err := unarchive(ctx, rt, a.ChannelID, why)
	if err != nil {
		return "", err
	}
	restore := func() {
		switch {
		case p.Rearchive:
			rearchiveLater(rt, a.ChannelID) // 回执要发在这个帖子里，等它发完
		case was:
			if err := setArchived(ctx, rt, a.ChannelID, true, "机器人消息编辑完成，恢复归档"); err != nil {
				rt.Log.Warn("恢复子区归档失败", "channel", a.ChannelID, "err", core.ExplainError(err))
			}
		}
	}
	defer restore()

	msg, err := rt.S.ChannelMessage(a.ChannelID, msgID, discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("找不到这条消息：%w", err)
	}
	if rt.S.State == nil || rt.S.State.User == nil || msg.Author == nil || msg.Author.ID != rt.S.State.User.ID {
		return "", errors.New("这条消息不是由本机器人发出的，无法编辑（Discord 只允许机器人编辑自己发出的消息）")
	}
	before := snapshotOf(msg)
	after := before
	edit := &discordgo.MessageEdit{Channel: a.ChannelID, ID: msgID, AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}}
	if p.HasContent {
		c := p.Content
		edit.Content, after.Content = &c, c
	}
	if p.HasEmbeds {
		e := p.Embeds
		if e == nil {
			e = []*discordgo.MessageEmbed{}
		}
		edit.Embeds, after.Embeds = &e, e
	}
	if after.empty() && len(msg.Attachments) == 0 {
		return "", errors.New("不能把消息改成完全空白（Discord 不允许既无正文、又无嵌入卡片和附件的消息）")
	}
	// 编辑已发出的消息一律不触发提及：改个错别字不应该把 @everyone 再推送一遍
	if _, err := rt.S.ChannelMessageEditComplex(edit, discordgo.WithContext(ctx)); err != nil {
		return "", fmt.Errorf("编辑失败：%w", err)
	}
	record1(ctx, rt, a, msgID, a.ChannelID, p.Act, &before, after, p.Note)

	link := messageLink(a.GuildID, a.ChannelID, msgID)
	var res string
	switch p.Act {
	case actEditContent:
		res = fmt.Sprintf("已更新消息正文。[点击查看](%s)", link)
	case actAddEmbed:
		res = fmt.Sprintf("已新增嵌入卡片。[点击查看](%s)", link)
	case actDeleteEmbed:
		res = fmt.Sprintf("🗑️ 已删除嵌入卡片。[点击查看](%s)", link)
	case actReplace:
		res = fmt.Sprintf("已用来源消息的内容整体替换目标消息。[点击查看](%s)", link)
	case actUndo:
		res = fmt.Sprintf("↩️ 已回退到上一版本。[点击查看](%s)\n💡 再次执行「撤销」会回退本次撤销（相当于重做）。", link)
	default:
		res = fmt.Sprintf("已更新嵌入卡片。[点击查看](%s)", link)
	}
	if p.Act != actUndo {
		res += "\n如果改错了，可以用 `/管理 机器人消息 撤销` 回退到上一版。"
	}
	if was || p.Rearchive {
		res += "\n🗄️ 该消息所在子区处于归档状态，已临时解除归档完成编辑，随后恢复原状。"
	}
	return res, nil
}

// logKey 日志发到哪个频道：配了 botmsg_log 就用它，否则发 BOT监控室（bot_monitor）；都没配才用 log。
// 以 bot 名义发言不是处罚，不进处罚留痕频道。
func logKey(rt *core.Runtime, guildID string) string {
	if g := rt.Cfg.Guild(guildID); g != nil && g.Channels["botmsg_log"] != "" {
		return "botmsg_log"
	}
	if g := rt.Cfg.Guild(guildID); g != nil && g.Channels[core.MonitorKey] != "" {
		return core.MonitorKey
	}
	return core.LogKey
}

// record1 记一条改动历史，并在日志频道留一条记录：谁让 bot 发了（改了）什么。
func record1(ctx context.Context, rt *core.Runtime, a *core.Action, messageID, channelID, act string, before *snapshot, after snapshot, note string) {
	r := record{GuildID: a.GuildID, ChannelID: channelID, MessageID: messageID, EditorID: a.ActorID, Action: act,
		After: after, ActionID: a.ID}
	if before != nil {
		r.HasBefore, r.Before = true, *before
	}
	if err := storeOf(rt).insert(ctx, r); err != nil {
		rt.Log.Warn("写机器人消息历史失败", "err", err)
	}
	rt.Announce(a.GuildID, logKey(rt, a.GuildID), logEmbed(a, messageID, channelID, act, before, after, note))
}

func codeBlock(s string) string {
	if s == "" {
		s = "（空）"
	}
	return "```\n" + strings.ReplaceAll(truncate(s, 900), "```", "ˋˋˋ") + "\n```"
}

func logEmbed(a *core.Action, messageID, channelID, act string, before *snapshot, after snapshot, note string) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{
		Title: "📝 机器人消息操作：" + actLabel(act),
		Color: 0x5865F2,
		Fields: []*discordgo.MessageEmbedField{
			{Name: "操作人", Value: fmt.Sprintf("<@%s> (`%s`)", a.ActorID, a.ActorID), Inline: true},
			{Name: "所在频道", Value: fmt.Sprintf("<#%s>", channelID), Inline: true},
			{Name: "目标消息", Value: fmt.Sprintf("[点击跳转](%s)", messageLink(a.GuildID, channelID, messageID)), Inline: true},
		},
		Footer: &discordgo.MessageEmbedFooter{Text: "操作编号 " + a.ID},
	}
	if a.Kind == kindSendPing {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "允许提及", Value: "是（正文里的 @ 会提醒到人）", Inline: true})
	}
	if approver := a.Extra["approver"]; approver != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "批准人", Value: fmt.Sprintf("<@%s>", approver), Inline: true})
	}
	if before != nil {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "变更前", Value: codeBlock(before.text())})
	}
	e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "变更后", Value: codeBlock(after.text())})
	if note != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "备注", Value: truncate(note, 900)})
	}
	if before != nil && utf8.RuneCountInString(before.text()) > 900 {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "完整内容", Value: "变更前的内容较长，这里只显示开头；完整版本在 bot 的数据库里，可以用 `/管理 机器人消息 撤销` 回退。"})
	}
	return e
}
