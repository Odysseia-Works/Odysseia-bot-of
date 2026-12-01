package roles

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

// 这个文件里都是不碰 Discord、不碰数据库的纯逻辑，方便写单元测试。

// noticeKind 公示的种类。
type noticeKind int

const (
	noticeAppoint noticeKind = iota // 任命（/职务 加）
	noticeClaim                     // 自助领取（/领取）
	noticeDismiss                   // 卸任（/职务 减）
	noticeAuto                      // 前置身份组失效，自动收回
	noticeUnclaim                   // 自助退出（领取面板）
	noticeApplied                   // 申请通过社区审核
	noticeExpire                    // 有效期到了，自动收回
	noticeTermEnd                   // 任期满了，自动卸任
	noticeResign                    // 任期中本人点了「卸任」
)

const autoRevokeNote = "前置身份组失效，自动收回"

// notice 是一条任命 / 卸任公示需要的全部信息。
type notice struct {
	Kind       noticeKind
	UserID     string
	RoleID     string
	RoleName   string // 私信里用（私信里 <@&id> 显示不出组名）
	GuildName  string // 私信里用
	ActorID    string // 发起人；自动收回时为空
	ApproverID string // 第二确认人，没有就空
	Reason     string
	ActionID   string
	Prereqs    []string // 自动收回时：失效的前置组
	// Plain 不是职务（比如创作者、答疑区志愿者）：标题用「身份组领取/卸下」，不叫「任命/卸任公示」。
	Plain bool
}

const (
	colorAppoint = 0x40A040
	colorDismiss = 0x808080
)

// embed 生成发到任命公示频道的 embed。
func (n notice) embed() *discordgo.MessageEmbed {
	e := n.rawEmbed()
	if t, ok := plainTitles[e.Title]; ok && n.Plain {
		e.Title = t
	}
	return e
}

func (n notice) rawEmbed() *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{Footer: &discordgo.MessageEmbedFooter{Text: "操作编号 " + n.ActionID}}
	switch n.Kind {
	case noticeAppoint:
		e.Title = "任命公示"
		e.Description = fmt.Sprintf("<@%s> 被任命为 <@&%s>", n.UserID, n.RoleID)
		e.Color = colorAppoint
	case noticeClaim:
		e.Title = "任命公示"
		e.Description = fmt.Sprintf("<@%s> 自助领取了 <@&%s>", n.UserID, n.RoleID)
		e.Color = colorAppoint
	case noticeDismiss:
		e.Title = "卸任公示"
		e.Description = fmt.Sprintf("<@%s> 卸任 <@&%s>", n.UserID, n.RoleID)
		e.Color = colorDismiss
	case noticeUnclaim:
		e.Title = "卸任公示"
		e.Description = fmt.Sprintf("<@%s> 自助退出了 <@&%s>", n.UserID, n.RoleID)
		e.Color = colorDismiss
	case noticeApplied:
		e.Title = "任命公示"
		e.Description = fmt.Sprintf("<@%s> 申请的 <@&%s> 已通过社区审核", n.UserID, n.RoleID)
		e.Color = colorAppoint
	case noticeAuto:
		e.Title = "卸任公示"
		e.Description = fmt.Sprintf("<@%s> 卸任 <@&%s>", n.UserID, n.RoleID)
		e.Color = colorDismiss
	case noticeExpire:
		e.Title = "到期收回"
		e.Description = fmt.Sprintf("<@%s> 的 <@&%s> 已到期，自动收回", n.UserID, n.RoleID)
		e.Color = colorDismiss
	case noticeTermEnd:
		e.Title = "卸任公示"
		e.Description = fmt.Sprintf("<@%s> 任期已满，卸任 <@&%s>（可以重新申请）", n.UserID, n.RoleID)
		e.Color = colorDismiss
	case noticeResign:
		e.Title = "卸任公示"
		e.Description = fmt.Sprintf("<@%s> 主动卸任 <@&%s>", n.UserID, n.RoleID)
		e.Color = colorDismiss
	}
	if n.Kind == noticeExpire || n.Kind == noticeTermEnd || n.Kind == noticeResign {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "操作人", Value: "系统自动", Inline: true})
		if n.Reason != "" {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "说明", Value: truncate(n.Reason, 1000)})
		}
		return e
	}
	if n.Kind == noticeAuto {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "操作人", Value: "系统自动", Inline: true})
		why := autoRevokeNote
		if len(n.Prereqs) > 0 {
			why += "（前置组：" + mentionRoles(n.Prereqs) + "）"
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "原因", Value: why})
		return e
	}
	if n.ActorID != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "操作人", Value: "<@" + n.ActorID + ">", Inline: true})
	}
	if n.ApproverID != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "批准人", Value: "<@" + n.ApproverID + ">", Inline: true})
	}
	if n.Reason != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "理由", Value: truncate(n.Reason, 1000)})
	}
	return e
}

// plainTitles 非职务身份组的公示标题。
var plainTitles = map[string]string{"任命公示": "身份组领取", "卸任公示": "身份组卸下"}

// dm 生成私信本人的文字。
func (n notice) dm() string {
	role := n.RoleName
	if role == "" {
		role = n.RoleID
	}
	where := ""
	if n.GuildName != "" {
		where = "在「" + n.GuildName + "」"
	}
	var s string
	switch n.Kind {
	case noticeAppoint:
		s = fmt.Sprintf("你%s被任命为「%s」。", where, role)
	case noticeClaim:
		s = fmt.Sprintf("你%s领取了「%s」。", where, role)
	case noticeDismiss:
		s = fmt.Sprintf("你%s已卸任「%s」。", where, role)
	case noticeUnclaim:
		s = fmt.Sprintf("你%s退出了「%s」。", where, role)
	case noticeApplied:
		s = fmt.Sprintf("🎉 恭喜！你%s申请的身份组「%s」已通过社区审核。", where, role)
	case noticeAuto:
		s = fmt.Sprintf("你%s的「%s」已被收回：%s。", where, role, autoRevokeNote)
	case noticeExpire:
		s = fmt.Sprintf("你%s的「%s」已到期，自动收回了。需要的话可以重新申请。", where, role)
	case noticeTermEnd:
		s = fmt.Sprintf("你%s担任「%s」的任期已满，已自动卸任。感谢你的付出！想继续的话可以重新申请。", where, role)
	case noticeResign:
		s = fmt.Sprintf("你%s已卸任「%s」。感谢你的付出！以后想回来可以重新申请。", where, role)
	}
	if n.Reason != "" && n.Kind != noticeAuto && n.Kind != noticeExpire && n.Kind != noticeTermEnd && n.Kind != noticeResign {
		s += "理由：" + truncate(n.Reason, 500) + "。"
	}
	return s + "操作编号 " + n.ActionID + "。"
}

// auditReason 生成写进 Discord 审计日志的理由。
// Discord 要求这个请求头是 URL 编码的 UTF-8，最多 512 个字符，所以先截断再编码。
func auditReason(actionID, actor, reason string) string {
	s := fmt.Sprintf("操作编号 %s 发起人 %s", actionID, actor)
	if reason != "" {
		s += " 理由：" + reason
	}
	return url.PathEscape(truncate(s, 512))
}

// truncate 按字符（不是字节）截断。
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func mentionRoles(ids []string) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = "<@&" + id + ">"
	}
	return strings.Join(parts, " 或 ")
}

// without 返回去掉 id 后的新切片，不改原切片。
func without(list []string, id string) []string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		if v != id {
			out = append(out, v)
		}
	}
	return out
}

// cascadeAfterRemove 预估摘掉 removed 之后，哪些职务组会因为前置组没了被自动连带收回。
// orphaned 传 rt.Policy.Orphaned。
func cascadeAfterRemove(orphaned func([]string) []string, current []string, removed string) []string {
	after := without(current, removed)
	before := orphaned(current)
	var out []string
	for _, r := range orphaned(after) {
		// 本来就已经是孤儿的组不算「连带」，自动收回会单独处理
		if !slices.Contains(before, r) {
			out = append(out, r)
		}
	}
	return out
}

// inflight 防止同一个人的同一个组被并发的多个成员更新事件重复收回、重复公示。
type inflight struct {
	mu   sync.Mutex
	keys map[string]struct{}
}

func newInflight() *inflight { return &inflight{keys: map[string]struct{}{}} }

func inflightKey(guildID, userID, roleID string) string {
	return guildID + ":" + userID + ":" + roleID
}

// start 返回 true 表示拿到了处理权；已在处理中返回 false。
func (f *inflight) start(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.keys[key]; ok {
		return false
	}
	f.keys[key] = struct{}{}
	return true
}

func (f *inflight) done(key string) {
	f.mu.Lock()
	delete(f.keys, key)
	f.mu.Unlock()
}
