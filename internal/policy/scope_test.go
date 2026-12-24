package policy

import (
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

func TestSetScope(t *testing.T) {
	cfg, err := config.Parse([]byte(`
aliases: {服: "100000000000000001", 甲: "300000000000000001", 乙: "300000000000000002", 组: "200000000000000001", 管: "200000000000000002"}
guilds: [{key: m, id: 服, primary: true}]
grants:
  - name: 成员
    roles: [组]
    actions:
      selfmod_delete: {approval: direct, scope: [甲]}
  - name: 管理
    roles: [管]
    actions:
      selfmod_delete: {approval: direct}
`))
	if err != nil {
		t.Fatal(err)
	}
	e := New(cfg)
	member := Subject{UserID: "1", RoleIDs: []string{"200000000000000001"}}
	admin := Subject{UserID: "2", RoleIDs: []string{"200000000000000002"}}
	at := func(s Subject, ch string) bool {
		return e.Check(Request{Action: "selfmod_delete", Actor: s, Channels: []string{ch}}).Allowed
	}
	if !at(member, "300000000000000001") || at(member, "300000000000000002") {
		t.Fatal("没设名单时按配置文件的 scope")
	}
	list := []string{"300000000000000002"}
	e.SetScope("selfmod_delete", func() []string { return list })
	if at(member, "300000000000000001") || !at(member, "300000000000000002") {
		t.Error("设了名单以后按名单")
	}
	if ok, _ := e.Limit(member, "selfmod_delete", []string{"300000000000000002"}); !ok {
		t.Error("Limit 也按名单")
	}
	if !e.CanAt(member, "selfmod_delete", []string{"300000000000000002"}) || e.CanAt(member, "selfmod_delete", []string{"300000000000000001"}) {
		t.Error("CanAt 也按名单")
	}
	if !at(admin, "300000000000000001") {
		t.Error("没写 scope 的条目（全服）不受名单影响")
	}
	list = []string{}
	if at(member, "300000000000000002") || at(member, "300000000000000001") {
		t.Error("名单空了＝哪里都不行，不能变成全服")
	}
	e.SetScope("selfmod_delete", nil)
	if !at(member, "300000000000000001") {
		t.Error("取消以后回到配置文件")
	}
}
