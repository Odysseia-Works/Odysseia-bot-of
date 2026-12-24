package core

import (
	"fmt"
	"net/url"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

// AuditReason 生成 Discord 审计日志理由。Discord 要求这个请求头做 URL 编码（不然中文会乱码），
// discordgo 自己不编码，所以统一在这里处理，并截到 512 字。
func AuditReason(text string) discordgo.RequestOption {
	if utf8.RuneCountInString(text) > 500 {
		text = string([]rune(text)[:500]) + "…"
	}
	return discordgo.WithAuditLogReason(url.PathEscape(text))
}

// ActionAuditReason 操作类的审计理由：「操作编号 xxx 发起人 yyy 理由：zzz」。
func ActionAuditReason(a *Action) discordgo.RequestOption {
	s := fmt.Sprintf("操作编号 %s 发起人 %s", a.ID, a.ActorID)
	if a.Reason != "" {
		s += " 理由：" + a.Reason
	}
	return AuditReason(s)
}
