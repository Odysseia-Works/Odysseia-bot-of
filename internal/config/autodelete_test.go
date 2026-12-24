package config

import (
	"strings"
	"testing"
)

func TestAutoDeleteResolve(t *testing.T) {
	c, err := Parse([]byte(guildYAML + `
aliases:
  搜索: "111111111111111111"
  维护: "222222222222222222"
auto_delete:
  - channel: 搜索
    keep_roles: [维护, "333333333333333333"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.AutoDelete) != 1 || c.AutoDelete[0].Channel != "111111111111111111" || len(c.AutoDelete[0].KeepRoles) != 2 || c.AutoDelete[0].KeepRoles[0] != "222222222222222222" {
		t.Fatalf("%+v", c.AutoDelete)
	}
	_, err = Parse([]byte(guildYAML + `
auto_delete:
  - channel: "111111111111111111"
  - channel: "111111111111111111"
`))
	if err == nil || !strings.Contains(err.Error(), "写了两次") {
		t.Fatalf("重复频道要报错：%v", err)
	}
}

const guildYAML = `
guilds:
  - key: main
    id: "999999999999999999"
    primary: true
`
