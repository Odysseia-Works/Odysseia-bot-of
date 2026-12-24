package core

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestExplainError(t *testing.T) {
	re := &discordgo.RESTError{Message: &discordgo.APIErrorMessage{Code: 50001, Message: "Missing Access"}}
	got := ExplainError(fmt.Errorf("加身份组失败：%w", re))
	if !strings.Contains(got, "两步验证") || !strings.Contains(got, "50001") {
		t.Fatal(got)
	}
	if ExplainError(errors.New("别的错")) != "别的错" {
		t.Fatal("普通错误应原样返回")
	}
}
