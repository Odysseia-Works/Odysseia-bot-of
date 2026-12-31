package titleguard

import (
	"strings"
	"testing"
	"time"
)

// 通知文案测试。

func baseNotice() noticeInput {
	return noticeInput{AuthorID: "123", OriginalTitle: "测试标题", NewTitle: "测试标题", AutoFixable: true,
		KeepSource: "none", Deadline: time.Now().Add(time.Minute).UnixMilli()}
}

func findButton(c noticeContent, label string) *noticeButton {
	for i := range c.Buttons {
		if c.Buttons[i].Label == label {
			return &c.Buttons[i]
		}
	}
	return nil
}

func TestNoticeOffersAIReview(t *testing.T) {
	in := baseNotice()
	in.LLMReason = "建案时由 AI 定性"
	c := buildNoticeContent(in)
	if !strings.Contains(c.Description, "如果认为判定有误，可以点击复核按钮调用 LLM 再次复核。") {
		t.Errorf("应提示可调用 LLM 复核：%s", c.Description)
	}
	if findButton(c, "申请复核") == nil {
		t.Errorf("应有「申请复核」按钮：%+v", c.Buttons)
	}
}

func TestNoticeAIDetailForAuthor(t *testing.T) {
	in := baseNotice()
	in.LLMReason = "建案时由 AI 定性"
	b := findButton(buildNoticeContent(in), "AI 判定依据")
	if b == nil || !strings.Contains(b.Who, "帖主") {
		t.Errorf("AI 判定依据应允许帖主查看：%+v", b)
	}
}

func TestNoticeAfterAIReviewSwitchesToHuman(t *testing.T) {
	in := baseNotice()
	in.Review = &noticeReview{Upheld: true, Reason: "维持原判"}
	c := buildNoticeContent(in)
	if strings.Contains(c.Description, "调用 LLM 再次复核") {
		t.Error("复核用过后不该再提示 LLM 复核")
	}
	if !strings.Contains(c.Footer, "人工复核") || findButton(c, "申请人工复核") == nil {
		t.Errorf("应切换为人工复核：%s %+v", c.Footer, c.Buttons)
	}
}

func TestNoticeAIReviewRunning(t *testing.T) {
	in := baseNotice()
	used := true
	in.AIReviewUsed = &used
	c := buildNoticeContent(in)
	if strings.Contains(c.Description, "调用 LLM 再次复核") {
		t.Error("复核进行中不该再提示 LLM 复核")
	}
	if !strings.Contains(c.Footer, "AI 复核正在处理中") {
		t.Errorf("页脚不对：%s", c.Footer)
	}
	if b := findButton(c, "AI 复核进行中"); b == nil || !b.Disabled {
		t.Errorf("应有不可点击的进行中按钮：%+v", b)
	}
}

// 纯爱 / NTR 撞车的通知：展示标题原文的写法、给出新标题。
func TestNoticePureLoveNTR(t *testing.T) {
	h := newHarness(t, false, badTitle, "tag_ntr")
	c := h.openCase(t)
	embed, content := noticeEmbed(c, tagNamesOf(h.api.channels[tForum]))
	all := content.Description
	for _, f := range content.Fields {
		all += "\n" + f.Name + "：" + f.Value
	}
	if embed == nil || !strings.Contains(all, fixedTitle) {
		t.Fatalf("通知里应写出整改后的标题：%s", content.Description)
	}
	if !strings.Contains(all, "纯爱") || !strings.Contains(all, "NTR") {
		t.Errorf("通知里应点出撞车的两个词：%s", content.Description)
	}
	if findButton(content, "自助整改") == nil && len(noticeComponents(c)) == 0 {
		t.Error("通知应带按钮")
	}
}
