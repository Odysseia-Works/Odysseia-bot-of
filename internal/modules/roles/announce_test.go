package roles

import (
	"testing"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

func TestPlainTitles(t *testing.T) {
	n := notice{Kind: noticeClaim, UserID: "1", RoleID: "2"}
	if n.embed().Title != "任命公示" {
		t.Fatal("职务组应叫任命公示")
	}
	n.Plain = true
	if n.embed().Title != "身份组领取" {
		t.Fatalf("非职务组标题不对：%s", n.embed().Title)
	}
	n.Kind = noticeUnclaim
	if n.embed().Title != "身份组卸下" {
		t.Fatalf("非职务组退出标题不对：%s", n.embed().Title)
	}
	n.Kind = noticeExpire
	if n.embed().Title != "到期收回" {
		t.Fatal("到期收回标题不该变")
	}
}

func TestAnnounceSection(t *testing.T) {
	r := config.RoleApply{}
	if err := applySection("dm", &r, map[string]string{"announce": "关"}, nil, nil); err != nil || r.Announce != config.AnnounceOff {
		t.Fatalf("关：%v %q", err, r.Announce)
	}
	if err := applySection("dm", &r, map[string]string{"announce": "100000000000000001"}, nil, nil); err != nil || r.Announce != "100000000000000001" {
		t.Fatalf("频道：%v %q", err, r.Announce)
	}
	if err := applySection("dm", &r, map[string]string{"announce": ""}, nil, nil); err != nil || r.Announce != "" {
		t.Fatalf("清空：%v %q", err, r.Announce)
	}
	if announceTarget(nil) != "" || announceText(config.AnnounceOff) != "不公示" {
		t.Fatal("默认值不对")
	}
}
