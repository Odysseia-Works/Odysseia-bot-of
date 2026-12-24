package punish

import (
	"slices"
	"strings"
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

func TestBanQuietInForm(t *testing.T) {
	got := formKinds(panelView{kinds: []string{"timeout", "ban", "unban"}})
	if i := slices.Index(got, kindBanQuiet); i != slices.Index(got, "ban")+1 {
		t.Fatalf("封禁（不公示）要紧跟在封禁后面：%v", got)
	}
	if slices.Contains(formKinds(panelView{kinds: []string{"timeout", "warn"}}), kindBanQuiet) {
		t.Fatal("不能封禁的人不该看到封禁（不公示）")
	}
	if kindLabel(kindBanQuiet) != "封禁（不公示）" {
		t.Fatal(kindLabel(kindBanQuiet))
	}
}

func TestQuietLogEmbed(t *testing.T) {
	e := LogEmbed(Announcement{Kind: "ban", UserID: "1", ActorID: "2", Reason: "x", Quiet: true})
	found := false
	for _, f := range e.Fields {
		if f.Name == "公示" && strings.Contains(f.Value, "不公示") {
			found = true
		}
	}
	if !found {
		t.Fatal("留痕卡片要标出不公示")
	}
	a := &core.Action{Kind: "ban", Targets: []string{"1"}, Extra: map[string]string{ExtraQuiet: "1"}}
	if !quietOf(a) || quietOf(&core.Action{Extra: map[string]string{}}) {
		t.Fatal("quietOf")
	}
}
