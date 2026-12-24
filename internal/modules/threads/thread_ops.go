package threads

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// 帖子管理的动作都作用于当前帖子（Action.ChannelID 就是帖子 ID）。
var threadKinds = []string{
	"thread_lock", "thread_unlock", "thread_archive", "thread_pin", "thread_delete",
	"slowmode", "thread_rename", "thread_kick", "thread_mute",
}

func init() {
	for _, k := range threadKinds {
		core.Register(k, threadHandler{kind: k})
	}
}

// 慢速模式上限（Discord 规定最多 6 小时）。
const maxSlowmode = 21600

type threadHandler struct{ kind string }

func (h threadHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	req, ch, err := baseRequest(ctx, rt, a, a.ChannelID)
	if err != nil {
		return req, err
	}
	if ch == nil || !ch.IsThread() {
		return req, errors.New("这个操作只能对帖子做")
	}
	if isModLock(a) {
		// /管理 锁帖 是按帖子 ID 指定目标的，目标不一定是当前频道，要多查几样
		if err := checkModLockTarget(ctx, rt, a, ch, actor.UserID); err != nil {
			return req, err
		}
	}
	return req, nil
}

func (h threadHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	return describeThreadOp(a)
}

func isLift(a *core.Action) bool { return a.Extra["lift"] == "1" }

func describeThreadOp(a *core.Action) []string {
	lines := []string{fmt.Sprintf("帖子：<#%s>", a.ChannelID)}
	switch a.Kind {
	case "thread_lock":
		if isModLock(a) {
			lines = append(lines, "操作：在帖子里公示原因，然后锁定并归档（普通成员无法继续回复）")
		} else if a.Extra["archive"] == "1" {
			lines = append(lines, "操作：锁定并归档（之后只有管理能在帖子里发言）")
		} else {
			lines = append(lines, "操作：锁定（之后只有管理能在帖子里发言）")
		}
	case "thread_unlock":
		if isModLock(a) {
			lines = append(lines, "操作：解锁并解除归档，然后在帖子里公示")
		} else {
			lines = append(lines, "操作：解锁（如果已归档，也会重新打开）")
		}
	case "thread_archive":
		lines = append(lines, "操作：归档（帖子会从列表里收起）")
	case "thread_pin":
		if a.Extra["pin"] == "1" {
			lines = append(lines, "操作：在论坛里置顶")
		} else {
			lines = append(lines, "操作：取消置顶")
		}
	case "thread_delete":
		lines = append(lines, "操作：删除整个帖子（不能恢复）")
		if a.Extra["step"] != "" {
			lines = append(lines, "⚠️ 这是第 "+a.Extra["step"]+" 次确认，确认后立即删除，所有消息和历史记录都会消失！")
		}
	case "slowmode":
		n, _ := strconv.Atoi(a.Extra["seconds"])
		if n <= 0 {
			lines = append(lines, "慢速：关闭")
		} else {
			lines = append(lines, fmt.Sprintf("慢速：每人每 %s只能发一条", slowmodeText(n)))
		}
	case "thread_rename":
		if old := a.Extra["old"]; old != "" {
			lines = append(lines, "原名称："+old)
		}
		lines = append(lines, "新名称："+a.Extra["name"])
	case "thread_kick":
		lines = append(lines, "对象："+mentions(a.Targets, 10), "操作：移出帖子")
	case "thread_mute":
		lines = append(lines, "对象："+mentions(a.Targets, 10))
		if isLift(a) {
			lines = append(lines, "操作：解除帖内禁言")
		} else {
			lines = append(lines, "时长："+config.HumanDuration(a.Duration),
				"说明：期间他在这个帖子里发的消息会被 bot 自动删除")
		}
	}
	return append(lines, reasonLine(a)...)
}

func slowmodeText(sec int) string {
	switch {
	case sec >= 3600 && sec%3600 == 0:
		return fmt.Sprintf("%d 小时", sec/3600)
	case sec >= 60 && sec%60 == 0:
		return fmt.Sprintf("%d 分钟", sec/60)
	default:
		return fmt.Sprintf("%d 秒", sec)
	}
}

func boolp(b bool) *bool { return &b }

// isSelf 是不是从帖主自助菜单发起的（结果用帖主看得懂的说法）。
func isSelf(a *core.Action) bool { return a.Extra["selfmanage"] == "1" }

// postNotice 帖主自助操作后在帖子里发一条公告。只有自助菜单发起的才发；失败不影响结果。
func postNotice(rt *core.Runtime, a *core.Action, text string) {
	if !isSelf(a) || rt == nil || rt.S == nil {
		return
	}
	if _, err := rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{
		Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}); err != nil {
		rt.Log.Warn("发帖内公告失败", "channel", a.ChannelID, "err", err)
	}
}

// 慢速模式选项（Discord 自带的那几档）。
var slowmodeOptions = []struct {
	Label string
	Sec   int
}{
	{"关闭", 0}, {"5秒", 5}, {"10秒", 10}, {"15秒", 15}, {"30秒", 30}, {"1分钟", 60}, {"2分钟", 120},
	{"5分钟", 300}, {"10分钟", 600}, {"15分钟", 900}, {"30分钟", 1800}, {"1小时", 3600}, {"2小时", 7200}, {"6小时", 21600},
}

// slowmodeLabel 秒数对应的选项名，不在选项里就用 slowmodeText。
func slowmodeLabel(sec int) string {
	for _, o := range slowmodeOptions {
		if o.Sec == sec {
			return o.Label
		}
	}
	return slowmodeText(sec)
}

func (h threadHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	id := a.ChannelID
	if isModLock(a) {
		return execModLock(ctx, rt, a)
	}
	switch a.Kind {
	case "thread_lock":
		edit := &discordgo.ChannelEdit{Locked: boolp(true)}
		archive := a.Extra["archive"] == "1"
		if archive {
			edit.Archived = boolp(true)
		}
		// 公告要在归档前发，归档后再发消息会把帖子重新打开
		postNotice(rt, a, fmt.Sprintf("🔒 **帖子锁上了**\n\n<@%s> · <t:%d:f>", a.ActorID, time.Now().Unix()))
		// /帖子 锁定：在帖子里公示理由和是谁锁的（帖主自助菜单走上面的 postNotice）
		noticeErr := postThreadOpNotice(ctx, rt, a, id)
		if _, err := editChannel(ctx, rt, a, id, edit); err != nil {
			return "", friendly(err)
		}
		res := "帖子已锁定"
		if archive {
			res = "帖子锁上并归档了"
		}
		if noticeErr != nil {
			res += "，但帖子里的公示没发出去：" + friendly(noticeErr).Error()
		}
		return res, nil
	case "thread_unlock":
		if _, err := editChannel(ctx, rt, a, id, &discordgo.ChannelEdit{Locked: boolp(false), Archived: boolp(false)}); err != nil {
			return "", friendly(err)
		}
		if err := postThreadOpNotice(ctx, rt, a, id); err != nil {
			return "帖子已解锁，但帖子里的公示没发出去：" + friendly(err).Error(), nil
		}
		return "帖子已解锁", nil
	case "thread_archive":
		if _, err := editChannel(ctx, rt, a, id, &discordgo.ChannelEdit{Archived: boolp(true)}); err != nil {
			return "", friendly(err)
		}
		return "帖子已归档", nil
	case "thread_pin":
		return execThreadPin(ctx, rt, a)
	case "thread_delete":
		if bucketWait(rt, discordgo.EndpointChannel(id)) > maxLocalWait {
			return "", &waitError{wait: bucketWait(rt, discordgo.EndpointChannel(id))}
		}
		opts := append(writeOpts(ctx, a), discordgo.WithRetryOnRatelimit(false))
		if _, err := rt.S.ChannelDelete(id, opts...); err != nil {
			return "", friendly(err)
		}
		if isSelf(a) {
			return "帖子删掉了", nil
		}
		return "帖子已删除", nil
	case "slowmode":
		n, err := strconv.Atoi(a.Extra["seconds"])
		if err != nil || n < 0 || n > maxSlowmode {
			return "", errors.New("慢速秒数不对")
		}
		if _, err := editChannel(ctx, rt, a, id, &discordgo.ChannelEdit{RateLimitPerUser: &n}); err != nil {
			return "", friendly(err)
		}
		now := time.Now().Unix()
		if n == 0 {
			postNotice(rt, a, fmt.Sprintf("⏱️ **慢速模式关了**\n\n<@%s> · <t:%d:f>", a.ActorID, now))
			return "已关闭慢速模式", nil
		}
		postNotice(rt, a, fmt.Sprintf("⏱️ **慢速模式：%s**\n\n<@%s> · <t:%d:f>", slowmodeLabel(n), a.ActorID, now))
		if isSelf(a) {
			return fmt.Sprintf("慢速模式改成了 %s", slowmodeLabel(n)), nil
		}
		return fmt.Sprintf("已开启慢速：每人每 %s一条", slowmodeText(n)), nil
	case "thread_rename":
		name := a.Extra["name"]
		if name == "" {
			return "", errors.New("新名称是空的")
		}
		if err := renameChannel(ctx, rt, a, id, name); err != nil {
			return "", err
		}
		postNotice(rt, a, fmt.Sprintf("📝 **帖子改了标题**\n\n**原来：** %s\n**现在：** %s\n\n<@%s> · <t:%d:f>",
			a.Extra["old"], name, a.ActorID, time.Now().Unix()))
		if isSelf(a) {
			return fmt.Sprintf("标题改成了 **%s**", name), nil
		}
		return fmt.Sprintf("帖子已改名为「%s」", name), nil
	case "thread_kick":
		if len(a.Targets) == 0 {
			return "", errors.New("没有对象")
		}
		if err := rt.S.ThreadMemberRemove(id, a.Targets[0], writeOpts(ctx, a)...); err != nil {
			return "", friendly(err)
		}
		return fmt.Sprintf("已把 <@%s> 移出帖子", a.Targets[0]), nil
	case "thread_mute":
		return execThreadMute(ctx, rt, a)
	}
	return "", fmt.Errorf("不认识的动作 %s", a.Kind)
}

func execThreadPin(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	// 执行时实时查一次帖子的标记，只改「置顶」这一位，别的标记保持不变
	ch, err := rt.S.Channel(a.ChannelID, discordgo.WithContext(ctx))
	if err != nil {
		return "", friendly(err)
	}
	pin := a.Extra["pin"] == "1"
	flags := pinFlags(ch.Flags, pin)
	if flags == ch.Flags {
		if pin {
			return "帖子本来就是置顶的", nil
		}
		return "帖子本来就没有置顶", nil
	}
	if _, err := editChannel(ctx, rt, a, a.ChannelID, &discordgo.ChannelEdit{Flags: &flags}); err != nil {
		return "", friendly(err)
	}
	if pin {
		return "帖子已置顶", nil
	}
	return "已取消置顶", nil
}

// pinFlags 设置或清除置顶标记。
func pinFlags(cur discordgo.ChannelFlags, pin bool) discordgo.ChannelFlags {
	if pin {
		return cur | discordgo.ChannelFlagPinned
	}
	return cur &^ discordgo.ChannelFlagPinned
}

func execThreadMute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if len(a.Targets) == 0 {
		return "", errors.New("没有对象")
	}
	uid, th := a.Targets[0], a.ChannelID
	db := rt.Store.DB()
	now := time.Now()
	if isLift(a) {
		had, err := deleteMute(ctx, db, th, uid, now)
		if err != nil {
			return "", err
		}
		mutes.remove(th, uid)
		if !had {
			return fmt.Sprintf("<@%s> 在这个帖子里本来就没有被禁言（该成员未被禁言）", uid), nil
		}
		rt.DM(uid, fmt.Sprintf("你在 <#%s> 的帖内禁言已解除。操作编号 %s。", th, a.ID))
		return fmt.Sprintf("已解除 <@%s> 的子区禁言", uid), nil
	}
	if a.Duration <= 0 {
		return "", errors.New("时长不对")
	}
	until := now.Add(a.Duration)
	if err := saveMute(ctx, db, muteRow{
		GuildID: a.GuildID, ThreadID: th, UserID: uid, Until: until,
		ActorID: a.ActorID, ActionID: a.ID, Reason: a.Reason,
	}); err != nil {
		return "", err
	}
	mutes.set(th, uid, muteEntry{Until: until, ActionID: a.ID})
	rt.DM(uid, fmt.Sprintf("你在 <#%s> 被帖内禁言 %s（到 <t:%d:f>），期间你在这个帖子里发的消息会被自动删除。操作编号 %s。",
		th, config.HumanDuration(a.Duration), until.Unix(), a.ID))
	return fmt.Sprintf("已在子区禁言 <@%s> 持续 %s（到 <t:%d:f>）", uid, config.HumanDuration(a.Duration), until.Unix()), nil
}

// ======== /帖子 子命令 ========

// 子命令名 → 动作名
var threadSubKinds = map[string]string{
	"锁定": "thread_lock",
	"解锁": "thread_unlock",
	"归档": "thread_archive",
	"置顶": "thread_pin",
	"删除": "thread_delete",
	"慢速": "slowmode",
	"改名": "thread_rename",
	"移出": "thread_kick",
}

func (m *Module) onThread(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	sub, o := core.Options(i)
	kind, ok := threadSubKinds[sub]
	if !ok {
		rt.ReplyEphemeral(i, "不认识的子命令。")
		return
	}
	ch, err := rt.Channel(ctx, i.ChannelID)
	if err != nil {
		rt.ReplyEphemeral(i, "查帖子失败："+friendly(err).Error())
		return
	}
	if !ch.IsThread() {
		rt.ReplyEphemeral(i, "这个命令只能在帖子里用。")
		return
	}
	a := &core.Action{Kind: kind, ChannelID: ch.ID, Reason: strings.TrimSpace(o.String("理由"))}
	ex := extra(a)
	switch sub {
	case "置顶":
		parent, err := rt.Channel(ctx, ch.ParentID)
		if err != nil {
			rt.ReplyEphemeral(i, "查论坛失败："+friendly(err).Error())
			return
		}
		if parent.Type != discordgo.ChannelTypeGuildForum && parent.Type != discordgo.ChannelTypeGuildMedia {
			rt.ReplyEphemeral(i, "只有论坛里的帖子才能置顶。")
			return
		}
		if ch.Flags&discordgo.ChannelFlagPinned != 0 {
			ex["pin"] = "0"
		} else {
			ex["pin"] = "1"
		}
	case "慢速":
		n := int(o.Int("秒数"))
		if n < 0 || n > maxSlowmode {
			rt.ReplyEphemeral(i, fmt.Sprintf("秒数要在 0～%d 之间（0 表示关闭）。", maxSlowmode))
			return
		}
		ex["seconds"] = strconv.Itoa(n)
	case "改名":
		name := strings.TrimSpace(o.String("名称"))
		if name == "" {
			rt.ReplyEphemeral(i, "名称不能为空。")
			return
		}
		if name == ch.Name {
			rt.ReplyEphemeral(i, "名字没有变化。")
			return
		}
		if w := renameWaitNow(rt, ch.ID); w > maxLocalWait {
			rt.ReplyEphemeral(i, "⏳ "+renameWaitMessage(w))
			return
		}
		ex["old"] = ch.Name
		ex["name"] = name
	case "移出":
		uid := o.ID("成员")
		if uid == "" {
			rt.ReplyEphemeral(i, "要选一个成员。")
			return
		}
		a.Targets = []string{uid}
	}
	rt.Propose(ctx, i, a)
}
