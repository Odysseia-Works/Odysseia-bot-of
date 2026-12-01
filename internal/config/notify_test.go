package config

import (
	"strings"
	"testing"
)

func TestNotifyRolesParse(t *testing.T) {
	c, err := Parse([]byte(applyBase + `
notify_roles:
  - role: 闲聊
    description: 闲聊通知
  - role: "100000000000000077"
    description: 直接写 ID
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.NotifyRoles) != 2 || c.NotifyRoles[0].Role != "100000000000000005" || c.NotifyRoles[1].Role != "100000000000000077" {
		t.Fatalf("%+v", c.NotifyRoles)
	}

	_, err = Parse([]byte(applyBase + `
ranks:
  - name: 管理
    roles: [管理组]
notify_roles:
  - role: 闲聊
    description: a
  - role: 闲聊
    description: b
  - role: 不存在的组
    description: c
  - role: 管理组
    description: d
  - role: "100000000000000078"
`))
	if err == nil {
		t.Fatal("应该报错")
	}
	for _, want := range []string{"notify_roles[1]：同一个身份组写了两次", "notify_roles[2].role", "notify_roles[3]：职务组", "notify_roles[4]：要写 description"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误里没有 %q：%v", want, err)
		}
	}
}
