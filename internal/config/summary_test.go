package config

import (
	"strings"
	"testing"
	"time"
)

func TestSummaryParse(t *testing.T) {
	c, err := Parse([]byte(applyBase + `
grants:
  - name: 总结
    roles: [闲聊]
    actions:
      summary_run: {}
      summary_admin: {}
      summary_discussion: {}
summary:
  base_url: "https://ai.example.com/v1"
  model: m1
  models: [m1, m2]
`))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Summary
	if !s.Enabled() || s.MaxMessagesOr() != 3000 || s.DefaultDaysOr() != 30 || s.MaxDaysOr() != 30 ||
		s.MaxPrivateOr() != 5 || s.MaxPublicOr() != 5 || s.TimeoutOr() != 10*time.Minute {
		t.Fatalf("默认值不对：%+v", s)
	}
	if !s.ModelAllowed("") || !s.ModelAllowed("m2") || s.ModelAllowed("m3") {
		t.Fatal("模型白名单不对")
	}
	if (Summary{BaseURL: "x", Model: "a"}).ModelAllowed("随便") != true {
		t.Fatal("没写 models 时应该不限")
	}

	// 不写 summary＝没配置，不报错
	c, err = Parse([]byte(applyBase))
	if err != nil || c.Summary.Enabled() {
		t.Fatalf("不写 summary 应该是没配置：%v", err)
	}
}

func TestSummaryRejects(t *testing.T) {
	for name, body := range map[string]string{
		"密钥字段":    "summary:\n  base_url: https://a.example/v1\n  model: m\n  api_key: sk-xxx\n",
		"地址不对":    "summary:\n  base_url: ftp://a.example\n  model: m\n",
		"地址带密码":   "summary:\n  base_url: https://u:p@a.example/v1\n  model: m\n",
		"没有模型":    "summary:\n  base_url: https://a.example/v1\n",
		"模型重复":    "summary:\n  base_url: https://a.example/v1\n  model: m\n  models: [a, a]\n",
		"默认天数太大":  "summary:\n  base_url: https://a.example/v1\n  model: m\n  default_days: 40\n  max_days: 30\n",
		"负数":      "summary:\n  base_url: https://a.example/v1\n  model: m\n  max_messages: -1\n",
		"只写了模型":   "summary:\n  model: m\n",
		"不认识的动作名": "grants:\n  - name: x\n    roles: [闲聊]\n    actions:\n      summary_xxx: {}\n",
	} {
		if _, err := Parse([]byte(applyBase + body)); err == nil {
			t.Errorf("%s：应该报错", name)
		} else if name == "密钥字段" && !strings.Contains(err.Error(), "api_key") {
			t.Errorf("密钥字段：报错里应该指出 api_key：%v", err)
		}
	}
}
