package manage

// /管理 论坛换标签：把一个论坛里所有带「旧标签」的帖子换成「新标签」。
// 比如活动论坛每期结束时，把「当期作品」全部换成「往期作品」。Discord 自己没有批量改标签的入口。
//
// 做法：列出论坛的全部帖子（活动的 + 已归档的），带旧标签的逐个改：旧标签的位置换成新标签，其他标签不动；
// 帖子本来就带新标签时只去掉旧标签。已归档的帖子 Discord 不让直接改，先打开、改完再归档回去；锁定状态不动。
// 流程和别的管理操作一样：发起 → 确认卡（能力表 forum_retag）→ 执行，结果记 bot 监控频道。
// 执行时重新列一遍帖子，不用确认卡上的旧名单；中途断了再跑一次就行（已经换过的不会再动）。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/forumtitle"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	kindForumRetag = "forum_retag"
	subRetag       = "论坛换标签"
	optRetagFrom   = "旧标签"
	optRetagTo     = "新标签"
	optRetagForum  = "论坛"

	retagPace     = 300 * time.Millisecond
	retagScanTime = 2 * time.Minute
	// 逐个改帖子会超过一般操作的 2 分钟时限：单独给 10 分钟。没做完的再跑一次。
	retagRunTime = 10 * time.Minute
)

func init() { core.Register(kindForumRetag, forumRetagHandler{}) }

func forumRetagSub() *discordgo.ApplicationCommandOption {
	return sub(subRetag, "把论坛里所有带旧标签的帖子换成新标签（已归档的也换，其他标签不动）",
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optRetagFrom,
			Description: "要换掉的标签：从列表里选，或者输入标签名", Required: true, Autocomplete: true, MaxLength: 40},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: optRetagTo,
			Description: "换成哪个标签：从列表里选，或者输入标签名", Required: true, Autocomplete: true, MaxLength: 40},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: optRetagForum,
			Description:  "不填＝当前论坛（在帖子里用＝帖子所在的论坛）",
			ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildForum, discordgo.ChannelTypeGuildMedia}},
	)
}

// retagForum 要改的是哪个论坛：在帖子里用就是帖子所在的论坛。fresh=true 不走缓存（要最新的标签列表）。
func retagForum(ctx context.Context, rt *core.Runtime, guildID, id string, fresh bool) (*discordgo.Channel, error) {
	get := func(id string) (*discordgo.Channel, error) {
		if fresh {
			return rt.S.Channel(id, discordgo.WithContext(ctx))
		}
		return rt.Channel(ctx, id)
	}
	c, err := get(id)
	if err != nil {
		return nil, fmt.Errorf("查频道失败：%s", core.ExplainError(err))
	}
	if c.IsThread() {
		if c, err = get(c.ParentID); err != nil {
			return nil, fmt.Errorf("查帖子所在的论坛失败：%s", core.ExplainError(err))
		}
	}
	if c.GuildID != guildID {
		return nil, errors.New("这个频道不在本服务器。")
	}
	if c.Type != discordgo.ChannelTypeGuildForum && c.Type != discordgo.ChannelTypeGuildMedia {
		return nil, fmt.Errorf("<#%s> 不是论坛。请在论坛（或论坛的帖子）里用，或者用「论坛」选项指定。", c.ID)
	}
	return c, nil
}

// findTag 按 ID 或名字找论坛的标签。名字先找完全一样的，再找不分大小写、去掉首尾空格后一样的。
func findTag(tags []discordgo.ForumTag, input string) (discordgo.ForumTag, bool) {
	input = strings.TrimSpace(input)
	if input == "" {
		return discordgo.ForumTag{}, false
	}
	for _, t := range tags {
		if t.ID == input {
			return t, true
		}
	}
	for _, t := range tags {
		if t.Name == input {
			return t, true
		}
	}
	for _, t := range tags {
		if strings.EqualFold(strings.TrimSpace(t.Name), input) {
			return t, true
		}
	}
	return discordgo.ForumTag{}, false
}

func tagNames(tags []discordgo.ForumTag) string {
	if len(tags) == 0 {
		return "（这个论坛没有标签）"
	}
	names := make([]string, len(tags))
	for n, t := range tags {
		names[n] = "「" + t.Name + "」"
	}
	return strings.Join(names, "")
}

// retagChoices 自动补全的候选：名字里带输入内容的标签（不分大小写），值是标签 ID。
func retagChoices(tags []discordgo.ForumTag, typed string) []*discordgo.ApplicationCommandOptionChoice {
	typed = strings.ToLower(strings.TrimSpace(typed))
	out := []*discordgo.ApplicationCommandOptionChoice{}
	for _, t := range tags {
		if len(out) == 25 {
			break
		}
		if typed != "" && t.ID != typed && !strings.Contains(strings.ToLower(t.Name), typed) {
			continue
		}
		name := t.Name
		if t.Moderated {
			name += "（仅管理可用）"
		}
		out = append(out, &discordgo.ApplicationCommandOptionChoice{Name: name, Value: t.ID})
	}
	return out
}

// retagAutocomplete 「旧标签」「新标签」的自动补全：列出论坛现有的标签。只读缓存里的频道，查不到就给空列表。
func retagAutocomplete(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	choices := retagAutocompleteChoices(ctx, rt, i)
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices}}); err != nil {
		rt.Log.Warn("回应论坛标签补全失败", "err", core.ExplainError(err))
	}
}

// retagAutocompleteChoices 算补全的候选。没有「论坛换标签」权限的人一律给空列表：
// 不然谁都能靠补全列出任意论坛的标签（包括自己看不到的论坛）。
func retagAutocompleteChoices(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) []*discordgo.ApplicationCommandOptionChoice {
	choices := []*discordgo.ApplicationCommandOptionChoice{}
	if i.Member == nil || i.Member.User == nil || !rt.Policy.Can(core.SubjectOf(i.Member), kindForumRetag) {
		return choices
	}
	_, o := core.Options(i)
	typed := ""
	for _, k := range []string{optRetagFrom, optRetagTo} {
		if v, ok := o[k]; ok && v.Focused {
			typed, _ = v.Value.(string)
		}
	}
	forumID := i.ChannelID
	if v, ok := o[optRetagForum]; ok {
		if s, ok := v.Value.(string); ok && s != "" {
			forumID = s
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if forum, err := retagForum(ctx, rt, i.GuildID, forumID, false); err == nil {
		choices = retagChoices(forum.AvailableTags, typed)
	}
	return choices
}

// retagged 算一个帖子换完以后的标签。帖子不带旧标签时 changed=false。
// 旧标签的位置换成新标签，其他标签原样、顺序不变；本来就带新标签时只去掉旧标签。
func retagged(cur []string, from, to string) (next []string, changed bool) {
	if !slices.Contains(cur, from) {
		return nil, false
	}
	hasTo := slices.Contains(cur, to)
	next = make([]string, 0, len(cur))
	for _, id := range cur {
		switch {
		case id != from:
			next = append(next, id)
		case !hasTo:
			next = append(next, to)
			hasTo = true
		}
	}
	return next, true
}

func isArchived(th *discordgo.Channel) bool {
	return th.ThreadMetadata != nil && th.ThreadMetadata.Archived
}

// retagTargets 论坛里带旧标签的帖子。
func retagTargets(ctx context.Context, rt *core.Runtime, forum *discordgo.Channel, from string) ([]*discordgo.Channel, error) {
	all, err := forumtitle.ForumThreads(ctx, rt, forum)
	if err != nil {
		return nil, err
	}
	var out []*discordgo.Channel
	for _, th := range all {
		if slices.Contains(th.AppliedTags, from) {
			out = append(out, th)
		}
	}
	return out, nil
}

func countArchived(list []*discordgo.Channel) int {
	n := 0
	for _, th := range list {
		if isArchived(th) {
			n++
		}
	}
	return n
}

func onForumRetag(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, fromIn, toIn, forumID string) {
	actor := core.SubjectOf(i.Member)
	if !rt.Policy.Can(actor, kindForumRetag) {
		rt.ReplyEphemeral(i, "❌ 你没有「"+config.ActionLabel(kindForumRetag)+"」的权限")
		return
	}
	if forumID == "" {
		forumID = i.ChannelID
	}
	rt.Defer(i)
	forum, err := retagForum(ctx, rt, i.GuildID, forumID, true)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	from, ok := findTag(forum.AvailableTags, fromIn)
	if !ok {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ <#%s> 里没有叫「%s」的标签。现有标签：%s", forum.ID, fromIn, tagNames(forum.AvailableTags)))
		return
	}
	to, ok := findTag(forum.AvailableTags, toIn)
	if !ok {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ <#%s> 里没有叫「%s」的标签。现有标签：%s", forum.ID, toIn, tagNames(forum.AvailableTags)))
		return
	}
	if from.ID == to.ID {
		rt.ReplyEphemeral(i, "❌ 旧标签和新标签是同一个。")
		return
	}
	sctx, cancel := context.WithTimeout(ctx, retagScanTime)
	defer cancel()
	list, err := retagTargets(sctx, rt, forum, from.ID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 列帖子失败："+core.ExplainError(err))
		return
	}
	if len(list) == 0 {
		rt.ReplyEphemeral(i, fmt.Sprintf("<#%s> 里没有带「%s」标签的帖子，不用换。", forum.ID, from.Name))
		return
	}
	a := &core.Action{Kind: kindForumRetag, Extra: map[string]string{
		"forum": forum.ID, "from": from.ID, "to": to.ID, "from_name": from.Name, "to_name": to.Name,
		"count": strconv.Itoa(len(list)), "archived": strconv.Itoa(countArchived(list)),
	}}
	rt.Propose(ctx, i, a)
}

type forumRetagHandler struct{}

func (forumRetagHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	x := a.Extra
	if x["forum"] == "" || x["from"] == "" || x["to"] == "" || x["from"] == x["to"] {
		return policy.Request{}, errors.New("要指定论坛、旧标签和新标签")
	}
	// 「只限某区」（scope）按要改的那个论坛判断。
	chain, _, err := rt.ChannelChain(ctx, x["forum"])
	if err != nil {
		return policy.Request{}, fmt.Errorf("查论坛失败：%w", err)
	}
	return policy.Request{Channels: chain, Reason: a.Reason}, nil
}

func (forumRetagHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	x := a.Extra
	return []string{
		"**论坛换标签**",
		fmt.Sprintf("论坛：<#%s>", x["forum"]),
		fmt.Sprintf("标签：「%s」→「%s」", x["from_name"], x["to_name"]),
		fmt.Sprintf("带「%s」的帖子：%s 个（其中已归档 %s 个）", x["from_name"], x["count"], x["archived"]),
		"每个帖子只把这一个标签换掉，其他标签不动；本来就带新标签的只去掉旧标签。",
		"已归档的帖子会先打开、换完马上归档回去（锁定状态不变）。执行时按当时的帖子重新算，数量可能和上面略有出入。",
	}
}

// retagEdit 改一个帖子。测试里换成假的。
type retagEdit func(threadID string, edit *discordgo.ChannelEdit) error

// retagResult 执行结果。
type retagResult struct {
	ok, archived, left int
	failed             map[string]string
}

func (r retagResult) summary(from, to string) string {
	s := fmt.Sprintf("「%s」→「%s」换了 %d 个帖子", from, to, r.ok)
	if r.archived > 0 {
		s += fmt.Sprintf("（其中已归档 %d 个，换完已归档回去）", r.archived)
	}
	if len(r.failed) > 0 {
		ids := make([]string, 0, len(r.failed))
		for id := range r.failed {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		show := ids
		if len(show) > 10 {
			show = show[:10]
		}
		links := make([]string, len(show))
		for n, id := range show {
			links[n] = "<#" + id + ">"
		}
		s += fmt.Sprintf("，失败 %d 个：%s（%s）", len(ids), strings.Join(links, " "), r.failed[ids[0]])
	}
	if r.left > 0 {
		s += fmt.Sprintf("，时间到了还剩 %d 个没换，再用一次同样的指令就行", r.left)
	}
	return s
}

// errRetagForbidden 第一个帖子就被 Discord 拒绝：后面的也不会成功，直接停。
var errRetagForbidden = errors.New("forbidden")

// retagOne 改一个帖子的标签。已归档的先打开，改标签的同时归档回去；改标签失败时也把它归档回去。
func retagOne(th *discordgo.Channel, from, to string, edit retagEdit) error {
	next, changed := retagged(th.AppliedTags, from, to)
	if !changed {
		return nil
	}
	e := &discordgo.ChannelEdit{AppliedTags: &next}
	if !isArchived(th) {
		return edit(th.ID, e)
	}
	yes, no := true, false
	if err := edit(th.ID, &discordgo.ChannelEdit{Archived: &no}); err != nil {
		return err
	}
	e.Archived = &yes
	if err := edit(th.ID, e); err != nil {
		_ = edit(th.ID, &discordgo.ChannelEdit{Archived: &yes})
		return err
	}
	return nil
}

// retagAll 逐个改。ctx 到时间后剩下的记在 left 里。
func retagAll(ctx context.Context, list []*discordgo.Channel, from, to string, pace time.Duration, edit retagEdit) (retagResult, error) {
	r := retagResult{failed: map[string]string{}}
	for n, th := range list {
		if n > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(pace):
			}
		}
		if ctx.Err() != nil {
			r.left = len(list) - n
			break
		}
		if err := retagOne(th, from, to, edit); err != nil {
			r.failed[th.ID] = core.ExplainError(err)
			if classify(err) == "forbidden" && r.ok == 0 {
				return r, fmt.Errorf("%w：%s", errRetagForbidden, core.ExplainError(err))
			}
			continue
		}
		r.ok++
		if isArchived(th) {
			r.archived++
		}
	}
	return r, nil
}

func (forumRetagHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), retagRunTime)
	defer cancel()
	x := a.Extra
	forum, err := retagForum(ctx, rt, a.GuildID, x["forum"], true)
	if err != nil {
		return "", err
	}
	// 确认期间标签可能被删、被改名：按 ID 重新找一遍，名字用现在的
	from, ok := findTag(forum.AvailableTags, x["from"])
	if !ok {
		return "", fmt.Errorf("<#%s> 里已经没有「%s」这个标签了", forum.ID, x["from_name"])
	}
	to, ok := findTag(forum.AvailableTags, x["to"])
	if !ok {
		return "", fmt.Errorf("<#%s> 里已经没有「%s」这个标签了", forum.ID, x["to_name"])
	}
	list, err := retagTargets(ctx, rt, forum, from.ID)
	if err != nil {
		return "", fmt.Errorf("列帖子失败：%s", core.ExplainError(err))
	}
	if len(list) == 0 {
		return fmt.Sprintf("<#%s>：已经没有带「%s」的帖子了，什么都没改", forum.ID, from.Name), nil
	}
	reason := core.AuditReason(fmt.Sprintf("论坛换标签 %s→%s 操作 %s 发起人 %s", from.Name, to.Name, a.ID, a.ActorID))
	// 改帖子用不会被上面的时限掐断的 ctx：打开了的归档帖一定要能归档回去
	wctx := context.WithoutCancel(ctx)
	r, err := retagAll(ctx, list, from.ID, to.ID, retagPace, func(id string, e *discordgo.ChannelEdit) error {
		_, err := rt.S.ChannelEditComplex(id, e, discordgo.WithContext(wctx), reason)
		return err
	})
	if errors.Is(err, errRetagForbidden) {
		return "", fmt.Errorf("Discord 拒绝修改 <#%s> 里的帖子（bot 要在这个论坛有「查看频道」和「管理帖子」）：%s", forum.ID, strings.TrimPrefix(err.Error(), errRetagForbidden.Error()+"："))
	}
	res := fmt.Sprintf("<#%s>：%s", forum.ID, r.summary(from.Name, to.Name))
	if r.ok == 0 {
		return "", errors.New(res)
	}
	return res, nil
}
