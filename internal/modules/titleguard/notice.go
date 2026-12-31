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
		return base + "（标题中的写法：" + strings.Join(words, "、") + "）"
	}
	for _, v := range in.Violations {
		switch v.Rule {
		case engine.RuleB:
			for _, h := range v.Hits {
				w := sourceWords([]StoredHit{h})[0]
				if h.ReplaceTo != "" {
					add(fmt.Sprintf("标题含禁用写法「%s」，应改为「%s」", w, h.ReplaceTo))
				} else {
					add(fmt.Sprintf("标题含禁用写法「%s」，应予删除", w))
				}
			}
		case engine.RuleW:
			add(withWording("标题中同时出现互斥分类 "+quoteList(v.Groups), v.Hits, v.Groups))
		case engine.RuleX:
			if len(v.Groups) >= 2 {
				add(withWording(fmt.Sprintf("标题所示分类「%s」与所挂 TAG「%s」不得并存", v.Groups[0], v.Groups[1]), v.Hits, v.Groups[:1]))
			}
		case engine.RuleG:
			add("帖子同时挂载互斥 TAG " + quoteList(v.Groups))
		}
	}
	return lines
}

var keepBasis = map[string]string{
	engine.KeepAuthor:   "由作者指定",
	engine.KeepTag:      "依据帖子所挂 TAG",
	engine.KeepPriority: "依据社区分类优先顺序",
	engine.KeepRule:     "依据分类规则之既定方向",
	engine.KeepLLM:      "依据标题语义判定",
	engine.KeepNone:     "",
}

func aiTouched(in noticeInput) bool { return in.LLMReason != "" || in.Review != nil }

func aiFooterLine(in noticeInput) string {
	if !aiTouched(in) {
		return ""
	}
	if in.Review != nil {
		return "本帖的整改方案经过 AI 语义判定，并已复核过一次。"
	}
	return "本帖的整改方案经过 AI 语义判定。"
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
	c := noticeContent{Title: "帖子分类规范 · 已结束", Description: "本帖分类信息已符合规范，本次检查结束。"}
	if released {
		c.Title = "帖子分类规范 · 已撤销"
		c.Description = "本帖经复核后**不作整改**，先前的整改通知作废。"
	}
	note := r.Note
	if note == "" {
		note = "—"
	}
	c.Fields = []noticeField{{"结论", note}}
	c.Footer = "如有疑问，请联系管理组。"
	if line != "" {
		c.Footer = line + "\n如有疑问，请联系管理组。"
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
	fields = append(fields, noticeField{"一、不符合规范之处", v})

	// 2. 怎么改
	var actions []string
	if in.TitleChanged {
		actions = append(actions, "标题变更为：\n`"+in.NewTitle+"`")
	}
	if len(in.RemoveTagNames) > 0 {
		actions = append(actions, "移除 TAG："+strings.Join(in.RemoveTagNames, "、"))
	}
	if len(in.AddTagNames) > 0 {
		actions = append(actions, "添加 TAG："+strings.Join(in.AddTagNames, "、"))
	}
	keepLine := ""
	if in.KeepGroup != "" {
		keepLine = "保留 **" + in.KeepGroup + "** 为主分类"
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
		fields = append(fields, noticeField{"二、逾期后机器人的处理方式", p})
	} else {
		val := "本帖情况机器人不会自动修改，将于期限届满后**转交管理组人工处理**。"
		if in.BlockedReason != "" {
			val += "\n（原因：" + in.BlockedReason + "）"
		}
		if len(actions) > 0 {
			val += "\n\n建议的修改方向：\n" + plan()
		}
		fields = append(fields, noticeField{"二、处理方式", val})
	}

	// 3. 期限
	if in.Deadline > 0 {
		ts := in.Deadline / 1000
		tail := "请在此之前自行修改。逾期未修改的，将转交管理组处理。"
		if in.AutoFixable {
			tail = "请在此之前自行修改。逾期未修改的，机器人将按上述方式自动执行。"
		}
		fields = append(fields, noticeField{"三、处理期限", fmt.Sprintf("**<t:%d:f>**（<t:%d:R>）\n%s", ts, ts, tail)})
	} else {
		fields = append(fields, noticeField{"三、处理期限", "倒计时已暂停，等待管理组复核。"})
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
		basis = append(basis, "同一作品不得声明互斥分类：标题内不可，TAG 内亦不可。",
			"作品确有多条互斥路线的，应择主要路线作为主分类，另行加挂「多路线」。")
	}
	if has(engine.RuleX) {
		basis = append(basis, "部分分类与特定 TAG 不得并存。二者相遇时，按社区既定顺序保留其一。")
	}
	if has(engine.RuleB) {
		basis = append(basis, "部分写法已有规范的替代表述，应统一使用规范写法。")
	}
	if len(basis) == 0 {
		basis = append(basis, "同一作品不得声明互斥分类：标题内不可，TAG 内不可，标题与 TAG 之间亦不可矛盾。")
	}
	fields = append(fields, noticeField{"四、规范依据", strings.Join(basis, "\n")})

	desc := "本帖分类信息不符合社区规范，请按下列说明处理。"
	if in.IsOldPost {
		desc += "\n本帖为旧帖，已相应延长处理期限。"
	}
	if canRequestAIReview(in) {
		desc += "\n\n> 如果认为判定有误，可以点击复核按钮调用 LLM 再次复核。"
	}

	var foot []string
	if l := aiFooterLine(in); l != "" {
		foot = append(foot, l)
	}
	switch {
	case in.AwaitingHuman:
		foot = append(foot, "本帖已提请人工复核，倒计时保持暂停，请等待管理组处理。")
	case aiReviewState(in) == "running":
		foot = append(foot, "AI 复核正在处理中，倒计时已暂停，请等待复核完成。")
	case canRequestAIReview(in):
		foot = append(foot, "提交复核后，倒计时将即时暂停。")
	default:
		foot = append(foot, "如仍有异议，可点击下方按钮提请人工复核。")
	}

	c := noticeContent{
		Title:       "帖子分类规范 · 整改通知",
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
		parts = append(parts, "标题变更为：`"+newTitle+"`")
	}
	if len(removeTagNames) > 0 {
		parts = append(parts, "移除 TAG："+strings.Join(removeTagNames, "、"))
	}
	if len(addTagNames) > 0 {
		parts = append(parts, "添加 TAG："+strings.Join(addTagNames, "、"))
	}
	for i, p := range parts {
		parts[i] = "· " + p
	}
	return "**帖子分类规范 · 整改完成**\n" +
		"处理期限已届满，机器人已按规范完成下列整改：\n" +
		strings.Join(parts, "\n") +
		"\n如对整改结果有异议，请联系管理组，可予还原。"
}

// buildResolvedMessage 复查发现已合规时回的那条
func buildResolvedMessage() string {
	return "**帖子分类规范 · 检查结束**\n本帖分类信息已符合规范，本次检查结束。"
}

// resolutionOf 案子结了没有，结果是什么
func resolutionOf(c *Case) *noticeResolution {
	if c.ClosedAt == 0 {
		return nil
	}
	switch c.State {
	case stateExempt:
		if c.AIReviewUpheld != nil && !*c.AIReviewUpheld {
			return &noticeResolution{"released", "复核认定申诉成立，本帖不作整改。"}
		}
		return &noticeResolution{"released", "管理组已人工放行本帖。"}
	case stateResolved:
		return &noticeResolution{"resolved", "本帖分类信息已符合规范。"}
	}
	return &noticeResolution{"resolved", "本次检查已结束。"}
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
