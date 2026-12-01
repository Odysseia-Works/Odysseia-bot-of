package core

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

// Discord 发来的新式表单提交（Label 里放下拉和输入框）discordgo 解析不了，改写后要能照旧读值。
func TestNormalizeLabelModal(t *testing.T) {
	raw := []byte(`{"id":"1","type":5,"guild_id":"9","channel_id":"8","token":"t","member":{"user":{"id":"7"}},
	"data":{"custom_id":"pn:F:123:-:-","components":[
	 {"type":18,"id":1,"component":{"type":3,"id":2,"custom_id":"kind","values":["timeout"]}},
	 {"type":18,"id":3,"component":{"type":4,"id":4,"custom_id":"duration","value":"1h"}},
	 {"type":18,"id":5,"component":{"type":3,"id":6,"custom_id":"preset","values":[]}},
	 {"type":10,"id":7,"content":"说明"},
	 {"type":1,"components":[{"type":4,"custom_id":"reason","value":"刷屏"}]}]}}`)
	if !HasLabelModal(raw) {
		t.Fatal("应认出是带 Label 的表单")
	}
	var plain discordgo.InteractionCreate
	if err := json.Unmarshal(raw, &plain); err == nil && plain.Data != nil {
		t.Log("discordgo 已经能直接解析 Label 了，可以去掉这层改写")
	}
	i, err := NormalizeLabelModal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if i.Type != discordgo.InteractionModalSubmit || i.GuildID != "9" || i.Member.User.ID != "7" {
		t.Fatalf("基本字段丢了：%+v", i.Interaction)
	}
	d := i.ModalSubmitData()
	got := map[string]string{}
	for _, row := range d.Components {
		for _, c := range row.(*discordgo.ActionsRow).Components {
			ti := c.(*discordgo.TextInput)
			got[ti.CustomID] = ti.Value
		}
	}
	if d.CustomID != "pn:F:123:-:-" || got["kind"] != "timeout" || got["duration"] != "1h" || got["preset"] != "" || got["reason"] != "刷屏" || len(got) != 4 {
		t.Fatalf("值不对：%v", got)
	}
	if HasLabelModal([]byte(`{"type":5,"data":{"components":[{"type":1,"components":[]}]}}`)) || HasLabelModal([]byte(`{"type":3}`)) {
		t.Fatal("旧式表单、按钮不该算")
	}
}

func TestModalJSON(t *testing.T) {
	b, err := json.Marshal(ModalLabel{Label: "种类", Component: ModalSelect{CustomID: "k", Options: []discordgo.SelectMenuOption{{Label: "a", Value: "a"}}}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"type":18`, `"label":"种类"`, `"type":3`, `"required":false`, `"min_values":0`, `"max_values":1`} {
		if !strings.Contains(s, want) {
			t.Errorf("缺 %s：%s", want, s)
		}
	}
	b, _ = json.Marshal(ModalText{CustomID: "r", Style: discordgo.TextInputShort, Required: true})
	if s := string(b); !strings.Contains(s, `"type":4`) || strings.Contains(s, `"label"`) || !strings.Contains(s, `"required":true`) {
		t.Errorf("输入框不对：%s", s)
	}
}
