package threads

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 「/管理 锁帖」「/管理 解锁」。
//
// 和 /帖子 锁定、/帖子 解锁 用的是同一对动作（thread_lock / thread_unlock，权限仍然看能力表：
// 能在哪些频道用看条目里的 scope，谁能用看条目的 roles），差别是：
//   - 目标按帖子 ID 填，不用进到帖子里；
//   - 锁帖必须写原因，先在帖子里发公示再锁定并归档；解锁后发解锁公示；
//   - 已经是目标状态时不重复操作、不重复公示。

const extraModLock = "modlock"

func isModLock(a *core.Action) bool { return a.Extra[extraModLock] == "1" }

var snowflakeRe = regexp.MustCompile(`^[1-9]\d{16,19}$`)

// ModLockReasonMax 锁帖原因的字数上限。
const ModLockReasonMax = 300

// ValidateModLock 检查 /管理 锁帖、解锁 的参数，返回给发起人看的错误（没问题返回空串）。
func ValidateModLock(threadID, reason string, unlock bool) string {
	if !snowflakeRe.MatchString(threadID) {
		return "ID 必须是有效的 Discord 数字 ID（17～20 位）。"
	}
	if !unlock {
		if n := utf8.RuneCountInString(reason); n < 1 || n > ModLockReasonMax {
			return fmt.Sprintf("锁帖原因必须是 1～%d 字。", ModLockReasonMax)
		}
	}
	return ""
}

// ProposeModLock 是 /管理 锁帖、/管理 解锁 的入口，由 manage 模块调用。
func ProposeModLock(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, threadID, reason string, unlock bool) {
	threadID, reason = strings.TrimSpace(threadID), strings.TrimSpace(reason)
	if why := ValidateModLock(threadID, reason, unlock); why != "" {
		rt.ReplyEphemeral(i, "❌ "+why)
		return
	}
	a := &core.Action{Kind: "thread_lock", ChannelID: threadID, Reason: reason,
		Extra: map[string]string{extraModLock: "1", "archive": "1"}}
	if unlock {
		a.Kind, a.Reason = "thread_unlock", ""
		delete(a.Extra, "archive")
	}
	rt.Propose(ctx, i, a)
}

// checkModLockTarget 目标帖子必须在发起的服务器里，上级是普通文字频道或论坛，而且发起人看得到它。
func checkModLockTarget(ctx context.Context, rt *core.Runtime, a *core.Action, th *discordgo.Channel, actorID string) error {
	if th.GuildID != "" && a.GuildID != "" && th.GuildID != a.GuildID {
		return errors.New("目标帖子不存在或不属于当前服务器。")
	}
	parent, err := rt.Channel(ctx, th.ParentID)
	if err != nil {
		return fmt.Errorf("查帖子所在的频道失败：%w", friendly(err))
	}
	if parent.GuildID != a.GuildID || (parent.Type != discordgo.ChannelTypeGuildText && parent.Type != discordgo.ChannelTypeGuildForum) {
		return errors.New("真实父频道必须是本服务器的普通文字频道或论坛频道。")
	}
	// 用网关缓存算发起人在上级频道的权限；缓存里没有就不拦（能力表的 scope 仍然管着）
	if rt.S != nil && rt.S.State != nil && actorID != "" {
		if perm, err := rt.S.State.UserChannelPermissions(actorID, parent.ID); err == nil && perm&discordgo.PermissionViewChannel == 0 {
			return errors.New("您没有查看目标帖子的权限。")
		}
	}
	return nil
}

// modLockMarker 写在公示的页脚里，用来认出是哪次操作发的（thread-moderation: 前缀为了识别旧数据保留）。
func modLockMarker(a *core.Action) string { return "thread-moderation:" + a.ID }

// ModLockNotice 生成帖子里的公示。failure 不为空时是「操作未完成」的更正公示。
func ModLockNotice(a *core.Action, at time.Time, failure string) *discordgo.MessageEmbed {
	lock := a.Kind == "thread_lock"
	var lines []string
	if lock {
		lines = append(lines, "锁帖原因："+a.Reason)
	}
	lines = append(lines, fmt.Sprintf("操作人：<@%s>", a.ActorID), fmt.Sprintf("操作时间：<t:%d:F>", at.Unix()), "")
	e := &discordgo.MessageEmbed{Footer: &discordgo.MessageEmbedFooter{Text: modLockMarker(a)}}
	switch {
	case failure != "":
		e.Color, e.Title = 0xe6a23c, "⚠️ 子区操作未完成"
		lines = append(lines, failure)
	case lock:
		e.Color, e.Title = 0xe74c3c, "🔒 子区已锁定"
		lines = append(lines, "该子区已锁定并归档，普通成员无法继续回复。")
	default:
		e.Color, e.Title = 0x2ecc71, "🔓 子区已解锁"
		lines = append(lines, "该子区已解除锁定，可以继续正常交流。")
	}
	e.Description = strings.Join(lines, "\n")
	return e
}

// modLockNoop 已经是目标状态时返回说明；需要动手返回空串。
func modLockNoop(kind string, locked, archived bool) string {
	if kind == "thread_lock" && locked && archived {
		return "该帖子已经锁定且归档，无需重复执行。"
	}
	if kind == "thread_unlock" && !locked {
		return "该帖子并未锁定，无需解锁（仅归档不会解除归档）。"
	}
	return ""
}

func stateText(locked, archived bool) string {
	l, ar := "未锁定", "未归档"
	if locked {
		l = "锁定"
	}
	if archived {
		ar = "已归档"
	}
	return l + "、" + ar
}

func execModLock(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	id := a.ChannelID
	// 执行前实时查一次帖子现在的状态，不用缓存
	th, err := rt.S.Channel(id, discordgo.WithContext(ctx))
	if err != nil {
		return "", friendly(err)
	}
	if th.ThreadMetadata == nil {
		return "", errors.New("目标必须是 Discord 帖子或文字频道子区。")
	}
	locked, archived := th.ThreadMetadata.Locked, th.ThreadMetadata.Archived
	if msg := modLockNoop(a.Kind, locked, archived); msg != "" {
		return msg, nil
	}
	now := time.Now()
	send := func(e *discordgo.MessageEmbed) (*discordgo.Message, error) {
		return rt.S.ChannelMessageSendComplex(id, &discordgo.MessageSend{
			Embeds: []*discordgo.MessageEmbed{e}, AllowedMentions: &discordgo.MessageAllowedMentions{},
		}, discordgo.WithContext(ctx))
	}

	if a.Kind == "thread_unlock" {
		if _, err := editChannel(ctx, rt, a, id, &discordgo.ChannelEdit{Locked: boolp(false), Archived: boolp(false)}); err != nil {
			return "", friendly(err)
		}
		if _, err := send(ModLockNotice(a, now, "")); err != nil {
			return "帖子已解锁并解除归档，但解锁公示没发出去：" + friendly(err).Error(), nil
		}
		return "帖子已解锁并解除归档，解锁公示已发送。", nil
	}

	// 锁帖：归档着的帖子发不了消息，先打开；公示要在锁定归档之前发
	if archived {
		if _, err := editChannel(ctx, rt, a, id, &discordgo.ChannelEdit{Archived: boolp(false)}); err != nil {
			return "", friendly(err)
		}
	}
	restore := func() {
		if archived {
			_, _ = editChannel(ctx, rt, a, id, &discordgo.ChannelEdit{Archived: boolp(true)})
		}
	}
	msg, err := send(ModLockNotice(a, now, ""))
	if err != nil {
		restore()
		return "", fmt.Errorf("锁帖公示没发出去，帖子没有锁定：%w", friendly(err))
	}
	if _, err := editChannel(ctx, rt, a, id, &discordgo.ChannelEdit{Locked: boolp(true), Archived: boolp(true)}); err != nil {
		// 公示已经发了但没锁上：把公示改成「未完成」，改不了就删掉
		fail := ModLockNotice(a, now, fmt.Sprintf("本次操作未完成。核验时状态：%s。请以帖子当前实际状态为准。", stateText(locked, false)))
		embeds := []*discordgo.MessageEmbed{fail}
		if _, e2 := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{ID: msg.ID, Channel: id, Embeds: &embeds}, discordgo.WithContext(ctx)); e2 != nil {
			_ = rt.S.ChannelMessageDelete(id, msg.ID, discordgo.WithContext(ctx))
		}
		restore()
		return "", fmt.Errorf("公示已发但锁定失败（公示已改成「未完成」）：%w", friendly(err))
	}
	return "锁帖公示已发送，帖子已锁定并归档。", nil
}

// 公示里写的身份：帖主自己锁的写「帖主」，其他人（管理组、风纪委员等）写「管理组」。
const (
	byOwner = "帖主"
	byMod   = "管理组"
)

// ThreadOpNotice 生成 /帖子 锁定、解锁 在帖子里的公示：写清原因（有填的话）、是谁、以什么身份锁的。
func ThreadOpNotice(a *core.Action, at time.Time, by string) *discordgo.MessageEmbed {
	lock := a.Kind == "thread_lock"
	var lines []string
	if lock {
		reason := a.Reason
		if reason == "" {
			reason = "（未填写）"
		}
		lines = append(lines, "原因："+reason)
	}
	lines = append(lines, fmt.Sprintf("处理人：<@%s>（%s）", a.ActorID, by), fmt.Sprintf("时间：<t:%d:F>", at.Unix()), "")
	e := &discordgo.MessageEmbed{Footer: &discordgo.MessageEmbedFooter{Text: modLockMarker(a)}}
	switch {
	case lock:
		e.Color, e.Title = 0xe74c3c, "🔒 帖子已被"+by+"锁定"
		if a.Extra["archive"] == "1" {
			lines = append(lines, "这个帖子已经锁定并归档，大家暂时不能再回复了。")
		} else {
			lines = append(lines, "这个帖子已经锁定，之后只有管理能在这里发言。")
		}
	default:
		e.Color, e.Title = 0x2ecc71, "🔓 帖子已被"+by+"解锁"
		lines = append(lines, "这个帖子解锁了，可以继续聊了。")
	}
	e.Description = strings.Join(lines, "\n")
	return e
}

// postThreadOpNotice /帖子 锁定、解锁 后在帖子里发公示。帖主自助菜单和 /管理 锁帖 有自己的公示，这里跳过。
// 发不出去不拦操作，把错误交给调用方写进结果。
func postThreadOpNotice(ctx context.Context, rt *core.Runtime, a *core.Action, id string) error {
	if isSelf(a) || isModLock(a) || rt == nil || rt.S == nil {
		return nil
	}
	by := byMod
	if ch, err := rt.Channel(ctx, id); err == nil && ch.OwnerID != "" && ch.OwnerID == a.ActorID {
		by = byOwner
	}
	_, err := rt.S.ChannelMessageSendComplex(id, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{ThreadOpNotice(a, time.Now(), by)}, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx))
	if err != nil {
		rt.Log.Warn("发帖内锁帖公示失败", "channel", id, "err", err)
	}
	return err
}
