package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var verifyBase = strings.Replace(applyBase, "guilds:", `  已验证: "100000000000000011"
  缓冲区: "100000000000000012"
guilds:`, 1)

const verifyQs = `
  questions:
    - {type: single_choice, answer: b, zh_cn: {question: 问1, choices: ["A. 甲", "B. 乙"]}}
    - {answer: A, zh_cn: {question: 问2, choices: ["A. 甲", "B. 乙"]}, en_us: {question: Q2, choices: ["A. x", "B. y"]}}
    - {type: multiple_choice, answer: CA, zh_cn: {question: 问3, choices: ["A. 甲", "B. 乙", "C. 丙"]}}
    - {type: fill_in_blank, answer: 同意, zh_cn: {question: 问4}}
`

func TestVerifyParse(t *testing.T) {
	c, err := Parse([]byte(verifyBase + `
verify:
  verified_role: 已验证
  buffer_role: 缓冲区
  questions_per_quiz: 4
` + verifyQs))
	if err != nil {
		t.Fatal(err)
	}
	v := c.VerifySettings("100000000000000001")
	if v == nil {
		t.Fatal("应该在主服务器开着")
	}
	if v.VerifiedRole != "100000000000000011" || v.BufferRole != "100000000000000012" || !v.Buffer() {
		t.Fatalf("身份组不对：%+v", v)
	}
	if v.MaxAttempts != 3 || v.AttemptReset.D() != 24*time.Hour || len(v.FailCooldown) != 2 || v.FailCooldown[1].D() != time.Hour ||
		v.BufferUpgradeAfter.D() != 8*24*time.Hour || v.UpperBufferUpgradeAfter.D() != 72*time.Hour || v.UpgradeInterval.D() != time.Hour {
		t.Fatalf("默认值不对：%+v", v)
	}
	if c.VerifySettings("100000000000000002") != nil {
		t.Fatal("别的服务器不该开")
	}
	if v.Questions[1].Text(LangEN).Question != "Q2" || v.Questions[0].Text(LangEN).Question != "问1" {
		t.Fatal("英文没写应该用中文")
	}
	if !strings.Contains(v.Message("buffer_success", LangZH), "缓冲区") || v.Message("verified_success", LangEN) != "\n✅ Verified role added" {
		t.Fatal("默认文案不对")
	}
}

func TestVerifyErrors(t *testing.T) {
	cases := map[string]string{
		"题不够":       "verify:\n  verified_role: 已验证\n" + verifyQs,
		"答案不在选项里":   "verify:\n  verified_role: 已验证\n  questions_per_quiz: 1\n  questions:\n    - {answer: C, zh_cn: {question: 问, choices: [\"A. 甲\", \"B. 乙\"]}}\n",
		"选项格式":      "verify:\n  verified_role: 已验证\n  questions_per_quiz: 1\n  questions:\n    - {answer: A, zh_cn: {question: 问, choices: [\"A. 甲\", \". 乙\"]}}\n",
		"题型":        "verify:\n  verified_role: 已验证\n  questions_per_quiz: 1\n  questions:\n    - {type: essay, answer: A, zh_cn: {question: 问}}\n",
		"同一个组":      "verify:\n  verified_role: 已验证\n  buffer_role: 已验证\n  questions_per_quiz: 4\n" + verifyQs,
		"缓冲模式没缓冲区":  "verify:\n  verified_role: 已验证\n  buffer_mode: true\n  questions_per_quiz: 4\n" + verifyQs,
		"没写已验证":     "verify:\n  buffer_role: 缓冲区\n",
		"不认识的字段":    "verify:\n  verified_role: 已验证\n  foo: 1\n",
		"未知别名":      "verify:\n  verified_role: 不存在\n  questions_per_quiz: 4\n" + verifyQs,
		"文件和题目只能一个": "verify:\n  verified_role: 已验证\n  questions_file: a.yaml\n  questions_per_quiz: 4\n" + verifyQs,
	}
	for name, body := range cases {
		if _, err := Parse([]byte(verifyBase + body)); err == nil {
			t.Errorf("%s：应该报错", name)
		}
	}
}

// Main 的 questions.json（顶层直接是列表）可以直接当题库文件用。
func TestVerifyQuestionsFile(t *testing.T) {
	dir := t.TempDir()
	js := `[{"type": "single_choice", "answer": "A", "zh_cn": {"question": "问", "choices": ["A. 甲", "B. 乙"]}, "en_us": {"question": "Q", "choices": ["A. x", "B. y"]}},
{"type": "fill_in_blank", "answer": "ok", "zh_cn": {"question": "填", "choices": []}, "en_us": {"question": "fill", "choices": []}}]`
	if err := os.WriteFile(filepath.Join(dir, "questions.json"), []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := verifyBase + "verify:\n  verified_role: 已验证\n  questions_per_quiz: 2\n  questions_file: questions.json\n"
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(c.Verify.Questions); n != 2 || c.Verify.Questions[1].QType() != QFill {
		t.Fatalf("题库没读对：%+v", c.Verify.Questions)
	}
	// 题不够抽
	if err := os.WriteFile(p, []byte(strings.Replace(cfg, "questions_per_quiz: 2", "questions_per_quiz: 3", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("题不够应该报错")
	}
	// {questions: [...]} 的写法，KnownFields
	if _, err := ParseQuestions([]byte("questions:\n  - {answer: A, bogus: 1}\n")); err == nil {
		t.Fatal("不认识的字段应该报错")
	}
	qs, err := ParseQuestions([]byte("questions:\n  - {answer: A, zh_cn: {question: 问, choices: [\"A. 甲\", \"B. 乙\"]}}\n"))
	if err != nil || len(qs) != 1 || ChoiceID(qs[0].ZhCN.Choices[1]) != "B" {
		t.Fatalf("解析不对：%v %+v", err, qs)
	}
}
