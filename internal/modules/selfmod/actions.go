package selfmod

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// 能力表里的动作。
const (
	kindDelete      = "selfmod_delete"       // 发起删除投票；投票通过后删消息
	kindMute        = "selfmod_mute"         // 发起禁言、极端不适禁言投票；通过后在频道里禁言（并删消息）
	kindArchiveView = "selfmod_archive_view" // 自助领取、退出归档查看身份组
	kindConfig      = "selfmod_config"       // 查看配置、管理黑名单（管理组）
)

// Action.Extra["op"]
const (
	opCheck  = "check"  // 只查权限（发起投票时），不会执行
	opDelete = "delete" // 归档并删除目标消息
	opMute   = "mute"   // 在频道里禁言目标用户到 Extra["until"]
	opAdd    = "add"    // 归档查看：领取
	opRemove = "remove" // 归档查看：退出
)

// muteBits 频道禁言拿掉的权限（发消息、加反应、开帖子、在帖子里发言）。
const muteBits = discordgo.PermissionSendMessages | discordgo.PermissionAddReactions | discordgo.PermissionCreatePublicThreads |
	discordgo.PermissionCreatePrivateThreads | discordgo.PermissionSendMessagesInThreads

func init() {
	core.Register(kindDelete, handler{kind: kindDelete})
	core.Register(kindMute, handler{kind: kindMute})
	core.Register(kindArchiveView, handler{kind: kindArchiveView})
	core.Register(kindConfig, handler{kind: kindConfig})
	// 搬石公投不是处罚，日志发到 bot 监控日志频道（服务器配置的 bot_monitor），不进处罚留痕频道
	for _, k := range []string{kindDelete, kindMute, kindArchiveView, kindConfig} {
		core.LogChannelOf[k] = logKey
	}
}

// logKey 搬石公投的日志频道键；服务器没配就退回 log。
const logKey = "bot_monitor"

var stores sync.Map

func storeOf(rt *core.Runtime) *db {
	d := rt.Store.DB()
	if s, ok := stores.Load(d); ok {
		return s.(*db)
	}
	s, _ := stores.LoadOrStore(d, &db{db: d})
	return s.(*db)
}

type handler struct{ kind string }

func (h handler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	req := policy.Request{Channels: chain, Duration: a.Duration, Reason: a.Reason}
	if h.kind == kindArchiveView || h.kind == kindConfig {
		return req, nil // 对自己的操作，不比排位
	}
	// 实时查对象现在的身份组
	for _, uid := range a.Targets {
		t, err := rt.Subject(ctx, a.GuildID, uid)
		if err != nil {
			return policy.Request{}, fmt.Errorf("查成员失败：%w", err)
		}
		req.Targets = append(req.Targets, t)
	}
	return req, nil
}

func (h handler) Describe(rt *core.Runtime, a *core.Action) []string {
	target := ""
	if len(a.Targets) > 0 {
		target = a.Targets[0]
	}
	switch a.Extra["op"] {
	case opDelete:
		return []string{fmt.Sprintf("搬石公投通过：删除 <@%s> 的消息 %s", target, a.Ref)}
	case opMute:
		return []string{fmt.Sprintf("搬石公投通过：在 <#%s> 禁言 <@%s>，总时长 %s", a.ChannelID, target, formatMinutes(int(a.Duration/time.Minute)))}
	case opAdd:
		return []string{fmt.Sprintf("领取归档查看身份组 <@&%s>", a.RoleID)}
	case opRemove:
		return []string{fmt.Sprintf("退出归档查看身份组 <@&%s>", a.RoleID)}
	case opSettings:
		return []string{"修改搬石公投设置（改前 → 改后）：\n• " + strings.ReplaceAll(a.Extra["diff"], "\n", "\n• ")}
	}
	return []string{"发起搬石公投"}
}

func (h handler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	switch a.Extra["op"] {
	case opDelete:
		return execDelete(ctx, rt, a)
	case opMute:
		return execMute(ctx, rt, a)
	case opAdd, opRemove:
		return execArchiveView(ctx, rt, a)
	case opSettings:
		if h.kind != kindConfig {
			break
		}
		return execSettings(ctx, rt, a)
	}
	return "", errors.New("这个操作不能直接执行")
}

// ---- 删除消息 ----

// protected 帖子首楼（起始消息）受保护，不能当投票目标。
func protected(msg *discordgo.Message, ch *discordgo.Channel) bool {
	if msg.Type == discordgo.MessageTypeThreadStarterMessage || msg.Thread != nil || msg.Flags&discordgo.MessageFlagsHasThread != 0 {
		return true
	}
	return ch != nil && ch.IsThread() && msg.ID == ch.ID
}

const protectedText = "帖子首楼（起始消息）受保护，不能作为这类投票的目标。请选择其他楼层的消息。"

// execDelete 归档并删除投票的目标消息。结果写回 a.Extra：deleted / already / archived / protected。
func execDelete(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	v, err := storeOf(rt).vote(ctx, a.Extra["vote"])
	if err != nil || v == nil {
		return "", fmt.Errorf("找不到投票记录：%v", err)
	}
	msg, err := rt.S.ChannelMessage(v.TargetChannelID, v.TargetMessageID, discordgo.WithContext(ctx))
	if err != nil {
		if core.IsNotFound(err) {
			a.Extra["already"] = "1"
			return "目标消息已经不存在", nil
		}
		return "", fmt.Errorf("读取目标消息失败：%w", err)
	}
	msg.GuildID = v.GuildID
	ch, _ := rt.Channel(ctx, v.TargetChannelID)
	if protected(msg, ch) {
		a.Extra["protected"] = "1"
		return "", errors.New(protectedText)
	}
	if archive(ctx, rt, msg, v) {
		a.Extra["archived"] = "1"
	}
	if err := rt.S.ChannelMessageDelete(v.TargetChannelID, v.TargetMessageID, discordgo.WithContext(ctx), core.ActionAuditReason(a)); err != nil {
		if core.IsNotFound(err) {
			a.Extra["already"] = "1"
			return "目标消息已经不存在", nil
		}
		return "", fmt.Errorf("删除消息失败：%w", err)
	}
	a.Extra["deleted"] = "1"
	s := fmt.Sprintf("已删除 <@%s> 的消息（%d 票）", v.TargetUserID, v.Count)
	if a.Extra["archived"] == "1" {
		s += "，已归档"
	}
	return s, nil
}

// ---- 频道禁言 ----

// permChannel 能改权限的频道：帖子用它的上级。
func permChannel(ctx context.Context, rt *core.Runtime, channelID string) (*discordgo.Channel, error) {
	ch, err := rt.Channel(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if ch.IsThread() && ch.ParentID != "" {
		return rt.Channel(ctx, ch.ParentID)
	}
	return ch, nil
}

// execMute 在目标消息所在频道（帖子按论坛）禁言到 Extra["until"]。第一次禁言时记下这个人原来的单独权限，解禁时还原。
func execMute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	st := storeOf(rt)
	voteID := a.Extra["vote"]
	until, _ := strconv.ParseInt(a.Extra["until"], 10, 64)
	if until == 0 || len(a.Targets) != 1 {
		return "", errors.New("禁言参数不对")
	}
	uid := a.Targets[0]
	ch, err := permChannel(ctx, rt, a.ChannelID)
	if err != nil {
		return "", fmt.Errorf("查频道失败：%w", err)
	}
	mem, err := rt.Member(ctx, a.GuildID, uid)
	if err != nil {
		return "", fmt.Errorf("查成员失败：%w", err)
	}
	if mem == nil {
		return "", errors.New("对方已经不在服务器里了")
	}
	row, err := st.mute(ctx, voteID)
	if err != nil {
		return "", err
	}
	if row == nil || row.Status != statusActive {
		row = &muteRow{VoteID: voteID, GuildID: a.GuildID, UserID: uid, ChannelID: ch.ID, Status: statusActive}
		if other, _ := st.otherActiveMute(ctx, a.GuildID, uid, ch.ID, voteID); other != nil {
			row.HadPrev, row.PrevAllow, row.PrevDeny = other.HadPrev, other.PrevAllow, other.PrevDeny
		} else {
			for _, o := range ch.PermissionOverwrites {
				if o.Type == discordgo.PermissionOverwriteTypeMember && o.ID == uid {
					row.HadPrev, row.PrevAllow, row.PrevDeny = true, o.Allow, o.Deny
				}
			}
		}
	}
	allow, deny := row.PrevAllow&^muteBits, row.PrevDeny|muteBits
	if err := rt.S.ChannelPermissionSet(ch.ID, uid, discordgo.PermissionOverwriteTypeMember, allow, deny,
		discordgo.WithContext(ctx), core.ActionAuditReason(a)); err != nil {
		return "", fmt.Errorf("设置频道权限失败：%w", err)
	}
	row.EndAt = time.Unix(until, 0)
	if err := st.saveMute(ctx, row); err != nil {
		return "", err
	}
	a.Extra["perm_channel"] = ch.ID
	return fmt.Sprintf("已在 <#%s> 禁言 <@%s>，解禁时间 <t:%d:f>", ch.ID, uid, until), nil
}

// liftMute 解除一条到期的禁言：同一个人在同一频道还有别的没到期的禁言就只标记，不动权限。
func liftMute(ctx context.Context, rt *core.Runtime, m *muteRow, now time.Time) error {
	st := storeOf(rt)
	if other, _ := st.otherActiveMute(ctx, m.GuildID, m.UserID, m.ChannelID, m.VoteID); other != nil && other.EndAt.After(now) {
		return st.finishMute(ctx, m.VoteID, "lifted", "", m.Attempts)
	}
	why := core.AuditReason("搬石公投禁言到期，自动解除")
	var err error
	if m.HadPrev {
		err = rt.S.ChannelPermissionSet(m.ChannelID, m.UserID, discordgo.PermissionOverwriteTypeMember, m.PrevAllow, m.PrevDeny, discordgo.WithContext(ctx), why)
	} else {
		err = rt.S.ChannelPermissionDelete(m.ChannelID, m.UserID, discordgo.WithContext(ctx), why)
	}
	if err != nil && !core.IsNotFound(err) {
		tries := m.Attempts + 1
		status := statusActive
		if tries >= maxUnmuteTries {
			status = statusFailed
			rt.AuditIn(m.GuildID, logKey, fmt.Sprintf("❌ **搬石公投解禁失败**（已试 %d 次）· <@%s> · <#%s> · %s · 请手动去掉这个人在该频道的单独权限",
				tries, m.UserID, m.ChannelID, core.ExplainError(err)))
		}
		_ = st.finishMute(ctx, m.VoteID, status, core.ExplainError(err), tries)
		return err
	}
	return st.finishMute(ctx, m.VoteID, "lifted", "", m.Attempts)
}

// ---- 归档查看身份组 ----

func execArchiveView(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	mem, err := rt.Member(ctx, a.GuildID, a.ActorID)
	if err != nil || mem == nil {
		return "", fmt.Errorf("查成员失败：%v", err)
	}
	has := false
	for _, r := range mem.Roles {
		if r == a.RoleID {
			has = true
		}
	}
	opts := []discordgo.RequestOption{discordgo.WithContext(ctx), core.ActionAuditReason(a)}
	if a.Extra["op"] == opAdd {
		if has {
			return fmt.Sprintf("您已经拥有 <@&%s> 身份组", a.RoleID), nil
		}
		if err := rt.S.GuildMemberRoleAdd(a.GuildID, a.ActorID, a.RoleID, opts...); err != nil {
			return "", err
		}
		return fmt.Sprintf("已获得 <@&%s> 身份组", a.RoleID), nil
	}
	if !has {
		return fmt.Sprintf("您没有 <@&%s> 身份组，无需移除", a.RoleID), nil
	}
	if err := rt.S.GuildMemberRoleRemove(a.GuildID, a.ActorID, a.RoleID, opts...); err != nil {
		return "", err
	}
	return fmt.Sprintf("已移除 <@&%s> 身份组", a.RoleID), nil
}
