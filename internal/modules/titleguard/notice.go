package titleguard

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
)

// 发给作者的整改通知文案。纯逻辑：不碰 Discord、不碰数据库。
//
// 文案规范：简洁友好，称呼作者用「你」；处理方式和处理期限最醒目；不出现规则编号和内部术语；
// 展示给作者的词一律用标题原文的写法。
//
// AI 的原话一个字都不进公开消息：公开消息只说「这次经过了 AI 判定」，
// 完整理由走通知上的「AI 判定依据」按钮，只有作者本人和接警的管理组看得到。

type noticeButton struct {
	Label    string
	Style    string // primary / secondary / danger
	Who      string
	Disabled bool
}

type noticeField struct{ Name, Value string }

type noticeContent struct {
	Mention     string
	Title       string
	Description string
	Fields      []noticeField
	Footer      string
	Buttons     []noticeButton
}

type noticeReview struct {
	Upheld bool
	Reason string
}

type noticeResolution struct {
	Kind string // released / resolved
	Note string
}

type noticeInput struct {
	AuthorID       string
	OriginalTitle  string
	NewTitle       string
	TitleChanged   bool
	Violations     []StoredViolation
	RemoveTagNames []string
	AddTagNames    []string
	KeepGroup      string
	KeepSource     string
	AutoFixable    bool
	BlockedReason  string
	Deadline       int64 // 毫秒；0 = 倒计时已暂停
	IsOldPost      bool
	LLMReason      string
	Review         *noticeReview
	// nil 时按「已有复核结论就算用过」处理
	AIReviewUsed  *bool
	AwaitingHuman bool
	Resolution    *noticeResolution
}

func quoteList(items []string) string {
	out := make([]string, len(items))
	for i, x := range items {
		out[i] = "「" + x + "」"
	}
	return strings.Join(out, "、")
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func sourceWords(hits []StoredHit) []string {
	ws := make([]string, 0, len(hits))
	for _, h := range hits {
		w := h.Text
		if w == "" {
			w = h.Word
		}
		ws = append(ws, w)
	}
	return uniq(ws)
}

func describeViolations(in noticeInput) []string {
	var lines []string
	seen := map[string]bool{}
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			lines = append(lines, s)
		}
	}
	withWording := func(base string, hits []StoredHit, groups []string) string {
		words := sourceWords(hits)
		same := len(words) == len(groups)
		if same {
			for _, w := range words {
				found := false
				for _, g := range groups {
					if strings.EqualFold(g, w) {
						found = true
						break
					}
				}
				if !found {
					same = false
					break
				}
			}
		}
		if same {
			return base
		}
		return base + "（标题里写的是：" + strings.Join(words, "、") + "）"
	}
	for _, v := range in.Violations {
		switch v.Rule {
		case engine.RuleB:
			for _, h := range v.Hits {
				w := sourceWords([]StoredHit{h})[0]
				if h.ReplaceTo != "" {
					add(fmt.Sprintf("标题里的「%s」不能这么写，要改成「%s」", w, h.ReplaceTo))
				} else {
					add(fmt.Sprintf("标题里的「%s」不能这么写，要删掉", w))
				}
			}
		case engine.RuleW:
			add(withWording("标题里同时写了互相冲突的分类 "+quoteList(v.Groups), v.Hits, v.Groups))
		case engine.RuleX:
			if len(v.Groups) >= 2 {
				add(withWording(fmt.Sprintf("标题里的分类「%s」和帖子挂的 TAG「%s」不能同时出现", v.Groups[0], v.Groups[1]), v.Hits, v.Groups[:1]))
			}
		case engine.RuleG:
			add("帖子同时挂了互相冲突的 TAG " + quoteList(v.Groups))
		}
	}
	return lines
}

var keepBasis = map[string]string{
	engine.KeepAuthor:   "你自己选的",
	engine.KeepTag:      "按帖子挂的 TAG",
	engine.KeepPriority: "按社区分类的优先顺序",
	engine.KeepRule:     "按分类规则定好的方向",
	engine.KeepLLM:      "按标题的意思判断",
	engine.KeepNone:     "",
}

func aiTouched(in noticeInput) bool { return in.LLMReason != "" || in.Review != nil }

func aiFooterLine(in noticeInput) string {
	if !aiTouched(in) {
		return ""
	}
	if in.Review != nil {
		return "这次的修改方案用到了 AI 判断，也已经复核过一次。"
	}
	return "这次的修改方案用到了 AI 判断。"
}

func aiReviewState(in noticeInput) string {
	used := in.Review != nil
	if in.AIReviewUsed != nil {
		used = *in.AIReviewUsed
	}
	if !used {
		return "available"
	}
	if in.Review != nil {
		return "complete"
	}
	return "running"
}

func canRequestAIReview(in noticeInput) bool {
	return !in.AwaitingHuman && aiReviewState(in) == "available"
}

func buildClosedContent(in noticeInput, r *noticeResolution) noticeContent {
	released := r.Kind == "released"
	line := aiFooterLine(in)
	c := noticeContent{Title: "帖子分类检查 · 已结束", Description: "这个帖子的分类已经没问题了，检查结束。"}
	if released {
		c.Title = "帖子分类检查 · 已撤销"
		c.Description = "复核后决定**不用改了**，之前的修改通知作废。"
	}
	note := r.Note
	if note == "" {
		note = "—"
	}
	c.Fields = []noticeField{{"结论", note}}
	c.Footer = "有疑问可以找管理组。"
	if line != "" {
		c.Footer = line + "\n有疑问可以找管理组。"
	}
	if aiTouched(in) {
		c.Buttons = []noticeButton{{Label: "AI 判定依据", Style: "secondary", Who: "帖主 / 有「接警」权限的身份组"}}
	}
	return c
}

func buildNoticeContent(in noticeInput) noticeContent {
	if in.Resolution != nil {
		return buildClosedContent(in, in.Resolution)
	}
	var fields []noticeField

	// 1. 哪里有问题
	problems := describeViolations(in)
	var pl []string
	for i, p := range problems {
		pl = append(pl, fmt.Sprintf("%d. %s", i+1, p))
	}
	v := strings.Join(pl, "\n")
	if v == "" {
		v = "—"
	}
	fields = append(fields, noticeField{"一、哪里有问题", v})

	// 2. 怎么改
	var actions []string
	if in.TitleChanged {
		actions = append(actions, "标题改成：\n`"+in.NewTitle+"`")
	}
	if len(in.RemoveTagNames) > 0 {
		actions = append(actions, "去掉 TAG："+strings.Join(in.RemoveTagNames, "、"))
	}
	if len(in.AddTagNames) > 0 {
		actions = append(actions, "加上 TAG："+strings.Join(in.AddTagNames, "、"))
	}
	keepLine := ""
	if in.KeepGroup != "" {
		keepLine = "主分类保留 **" + in.KeepGroup + "**"
		if b := keepBasis[in.KeepSource]; b != "" {
			keepLine += "（" + b + "）"
		}
	}
	plan := func() string {
		var ls []string
		if keepLine != "" {
			ls = append(ls, keepLine)
		}
		for _, a := range actions {
			ls = append(ls, "· "+a)
		}
		return strings.Join(ls, "\n")
	}
	if in.AutoFixable {
		p := plan()
		if p == "" {
			p = "—"
		}
		fields = append(fields, noticeField{"二、到期没改的话，bot 会这样改", p})
	} else {
		val := "这个帖子 bot 没法自动改，到期后会**交给管理组手动处理**。"
		if in.BlockedReason != "" {
			val += "\n（因为：" + in.BlockedReason + "）"
		}
		if len(actions) > 0 {
			val += "\n\n建议这样改：\n" + plan()
		}
		fields = append(fields, noticeField{"二、怎么处理", val})
	}

	// 3. 期限
	if in.Deadline > 0 {
		ts := in.Deadline / 1000
		tail := "请在这之前自己改好。到期还没改的话，会交给管理组处理。"
		if in.AutoFixable {
			tail = "请在这之前自己改好。到期还没改的话，bot 会按上面的方式帮你改。"
		}
		fields = append(fields, noticeField{"三、期限", fmt.Sprintf("**<t:%d:f>**（<t:%d:R>）\n%s", ts, ts, tail)})
	} else {
		fields = append(fields, noticeField{"三、期限", "倒计时暂停了，正在等管理组复核。"})
	}

	// 4. 为什么
	has := func(rules ...string) bool {
		for _, v := range in.Violations {
			for _, r := range rules {
				if v.Rule == r {
					return true
				}
			}
		}
		return false
	}
	var basis []string
	if has(engine.RuleW, engine.RuleG) {
		basis = append(basis, "一部作品不能同时标互相冲突的分类，标题里不行，TAG 里也不行。",
			"如果作品真的有几条互相冲突的路线，请选主要的那条作为主分类，再加挂「多路线」。")
	}
	if has(engine.RuleX) {
		basis = append(basis, "有些分类和某些 TAG 不能一起出现，碰到时按社区定好的顺序只留一个。")
	}
	if has(engine.RuleB) {
		basis = append(basis, "有些写法有统一的标准说法，请改用标准写法。")
	}
	if len(basis) == 0 {
		basis = append(basis, "一部作品不能同时标互相冲突的分类：标题里不行，TAG 里不行，标题和 TAG 之间也不能矛盾。")
	}
	fields = append(fields, noticeField{"四、为什么", strings.Join(basis, "\n")})

	desc := "你这个帖子的分类和社区规范对不上，麻烦照下面的说明改一下。"
	if in.IsOldPost {
		desc += "\n这是旧帖，所以期限给得长一些。"
	}
	if canRequestAIReview(in) {
		desc += "\n\n> 觉得判断错了的话，可以点「申请复核」，让 AI 再看一遍。"
	}

	var foot []string
	if l := aiFooterLine(in); l != "" {
		foot = append(foot, l)
	}
	switch {
	case in.AwaitingHuman:
		foot = append(foot, "已经申请人工复核，倒计时会一直暂停，请等管理组处理。")
	case aiReviewState(in) == "running":
		foot = append(foot, "AI 正在复核，倒计时暂停中，请等复核结果。")
	case canRequestAIReview(in):
		foot = append(foot, "申请复核后，倒计时会马上暂停。")
	default:
		foot = append(foot, "还有异议的话，可以点下面的按钮申请人工复核。")
	}

	c := noticeContent{
		Title:       "帖子分类检查 · 需要修改",
		Description: desc,
		Fields:      fields,
		Footer:      strings.Join(foot, "\n"),
		Buttons:     buildButtonList(in),
	}
	if in.AuthorID != "" {
		c.Mention = "<@" + in.AuthorID + ">"
	}
	return c
}

func buildButtonList(in noticeInput) []noticeButton {
	bs := []noticeButton{{Label: "我要修改", Style: "primary", Who: "帖主 / 管理组"}}
	if in.AwaitingHuman {
		bs = append(bs, noticeButton{Label: "驳回申诉", Style: "secondary", Who: "有「复核」权限的身份组"})
	} else {
		st := aiReviewState(in)
		label := "申请人工复核"
		switch st {
		case "available":
			label = "申请复核"
		case "running":
			label = "AI 复核进行中"
		}
		bs = append(bs, noticeButton{Label: label, Style: "secondary", Who: "帖主 / 管理组", Disabled: st == "running"})
	}
	if aiTouched(in) {
		bs = append(bs, noticeButton{Label: "AI 判定依据", Style: "secondary", Who: "帖主 / 有「接警」权限的身份组"})
	}
	return append(bs, noticeButton{Label: "人工覆盖", Style: "danger", Who: "有「覆盖」权限的身份组"})
}

// buildDoneMessage 整改完成后在帖子里回的那条
func buildDoneMessage(titleChanged bool, newTitle string, removeTagNames, addTagNames []string) string {
	var parts []string
	if titleChanged {
		parts = append(parts, "标题改成：`"+newTitle+"`")
	}
	if len(removeTagNames) > 0 {
		parts = append(parts, "去掉 TAG："+strings.Join(removeTagNames, "、"))
	}
	if len(addTagNames) > 0 {
		parts = append(parts, "加上 TAG："+strings.Join(addTagNames, "、"))
	}
	for i, p := range parts {
		parts[i] = "· " + p
	}
	return "**帖子分类检查 · 已修改**\n" +
		"期限到了，bot 已经帮你做了这些修改：\n" +
		strings.Join(parts, "\n") +
		"\n对修改结果有意见的话，可以找管理组还原。"
}

// buildResolvedMessage 复查发现已合规时回的那条
func buildResolvedMessage() string {
	return "**帖子分类检查 · 已结束**\n这个帖子的分类已经没问题了，检查结束。"
}

// resolutionOf 案子结了没有，结果是什么
func resolutionOf(c *Case) *noticeResolution {
	if c.ClosedAt == 0 {
		return nil
	}
	switch c.State {
	case stateExempt:
		if c.AIReviewUpheld != nil && !*c.AIReviewUpheld {
			return &noticeResolution{"released", "复核认为你的申诉有道理，这个帖子不用改了。"}
		}
		return &noticeResolution{"released", "管理组已经手动放行这个帖子。"}
	case stateResolved:
		return &noticeResolution{"resolved", "这个帖子的分类已经没问题了。"}
	}
	return &noticeResolution{"resolved", "这次检查结束了。"}
}

// noticeInputOf 从案件和论坛 TAG 名拼出通知输入
func noticeInputOf(c *Case, tagNames map[string]string) noticeInput {
	in := noticeInput{
		AuthorID: c.AuthorID, OriginalTitle: c.OriginalTitle, NewTitle: c.OriginalTitle,
		Violations: c.Violations, Deadline: c.Deadline, IsOldPost: c.IsOldPost,
		LLMReason: c.LLMReason, AwaitingHuman: c.State == statePendingAdmin,
		Resolution: resolutionOf(c), KeepSource: engine.KeepNone,
	}
	used := c.AIReviewUsed
	in.AIReviewUsed = &used
	if c.AIReviewUpheld != nil {
		in.Review = &noticeReview{Upheld: *c.AIReviewUpheld, Reason: c.LLMReviewReason}
	}
	if p := c.Plan; p != nil {
		in.NewTitle = p.NewTitle
		in.TitleChanged = p.NewTitle != p.OriginalTitle
		for _, id := range p.RemoveTagIDs {
			in.RemoveTagNames = append(in.RemoveTagNames, nameOr(tagNames, id, id))
		}
		for _, id := range p.AddTagIDs {
			in.AddTagNames = append(in.AddTagNames, nameOr(tagNames, id, "多路线"))
		}
		in.KeepGroup, in.KeepSource = p.KeepGroup, p.KeepSource
		in.AutoFixable, in.BlockedReason = p.AutoFixable, p.BlockedReason
	}
	return in
}

func nameOr(m map[string]string, id, def string) string {
	if n, ok := m[id]; ok && n != "" {
		return n
	}
	return def
}

var (
	reEveryone = regexp.MustCompile(`@(everyone|here)`)
	reMention  = regexp.MustCompile(`<@[!&]?(\d+)>`)
)

// defuse 显示用户原话时把 @ 提及打断，免得一条申诉理由把全服 ping 一遍
func defuse(text string) string {
	s := reEveryone.ReplaceAllString(text, "@​$1")
	s = reMention.ReplaceAllString(s, "@$1")
	return clipRunes(s, engine.AppealMaxLength)
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
