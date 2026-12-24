package manage

// /管理 频道授权：一次给多个人在某个频道加（或收回）「查看频道、发送消息、附加文件、阅读消息历史」。
// 配合 /管理 数据统计 活跃帖子 统计出来的楼主名单使用。
//
// 做法：在频道上给每个人加一条「成员权限覆盖」。已有的覆盖不整条覆盖掉，只把这四项改成允许
// （收回时只去掉这四项的允许；去掉后什么都不剩就删掉这条覆盖）。
// 流程和别的管理操作一样：发起 → 确认卡（能力表 channel_grant）→ 执行，结果记日志频道。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/punish"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	kindChanGrant = "channel_grant"
	grantPace     = 300 * time.Millisecond

	// grantPerms 授予的四项
	grantPerms = discordgo.PermissionViewChannel | discordgo.PermissionSendMessages |
		discordgo.PermissionAttachFiles | discordgo.PermissionReadMessageHistory
)

func init() { core.Register(kindChanGrant, chanGrantHandler{}) }

func chanGrantSub() *discordgo.ApplicationCommandOption {
	return sub("频道授权", "一次给多人在频道加（或收回）查看频道、发送消息、附加文件、阅读消息历史",
		strOpt("用户id列表", fmt.Sprintf("用户 ID，逗号、空格、换行隔开都行，也认 <@提及>；最多 %d 人", maxBulkIDs), true, maxInputLen),
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: "频道", Description: "不填＝当前频道（在帖子里用＝帖子所在的论坛）",
			ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews, discordgo.ChannelTypeGuildForum,
				discordgo.ChannelTypeGuildMedia, discordgo.ChannelTypeGuildVoice, discordgo.ChannelTypeGuildStageVoice, discordgo.ChannelTypeGuildCategory}},
		&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "操作", Description: "默认添加",
			Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "添加", Value: opAdd}, {Name: "收回", Value: opRemove}}},
	)
}

func grantOpLabel(op string) string {
	if op == opRemove {
		return "收回"
	}
	return "添加"
}

// grantChannel 要改的是哪个频道：帖子、子区改它所在的频道（权限覆盖只能设在频道上）。
func grantChannel(ctx context.Context, rt *core.Runtime, guildID, id string) (*discordgo.Channel, error) {
	c, err := rt.S.Channel(id, discordgo.WithContext(ctx)) // 不走缓存：要最新的权限覆盖
	if err != nil {
		return nil, fmt.Errorf("查频道失败：%s", core.ExplainError(err))
	}
	if c.IsThread() {
		if c, err = rt.S.Channel(c.ParentID, discordgo.WithContext(ctx)); err != nil {
			return nil, fmt.Errorf("查帖子所在的频道失败：%s", core.ExplainError(err))
		}
	}
	if c.GuildID != guildID {
		return nil, errors.New("这个频道不在本服务器。")
	}
	return c, nil
}

// grantedOverwrite 算出某人改完以后的覆盖。changed=false 表示本来就是目标状态。
// remove=true（allow、deny 都空了）表示这条覆盖可以整条删掉。
func grantedOverwrite(cur *discordgo.PermissionOverwrite, op string) (allow, deny int64, changed, remove bool) {
	if cur != nil {
		allow, deny = cur.Allow, cur.Deny
	}
	if op == opRemove {
		if allow&grantPerms == 0 {
			return allow, deny, false, false
		}
		allow &^= grantPerms
		return allow, deny, true, allow == 0 && deny == 0
	}
	if allow&grantPerms == grantPerms && deny&grantPerms == 0 {
		return allow, deny, false, false
	}
	return allow | grantPerms, deny &^ grantPerms, true, false
}

func memberOverwrite(c *discordgo.Channel, userID string) *discordgo.PermissionOverwrite {
	for _, o := range c.PermissionOverwrites {
		if o.Type == discordgo.PermissionOverwriteTypeMember && o.ID == userID {
			return o
		}
	}
	return nil
}

func onChanGrant(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, input, channelID, op string) {
	if op == "" {
		op = opAdd
	}
	ids := punish.ParseIDList(input)
	switch {
	case len(ids) == 0:
		rt.ReplyEphemeral(i, "❌ 没找到用户 ID。用户 ID 是一串 17 到 20 位的数字。")
		return
	case len(ids) > maxBulkIDs:
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 去重后 %d 人，一次最多 %d 人，请分几次。", len(ids), maxBulkIDs))
		return
	}
	actor := core.SubjectOf(i.Member)
	if !rt.Policy.Can(actor, kindChanGrant) {
		rt.ReplyEphemeral(i, "❌ 你没有「"+config.ActionLabel(kindChanGrant)+"」的权限")
		return
	}
	if channelID == "" {
		channelID = i.ChannelID
	}
	rt.Defer(i)
	c, err := grantChannel(ctx, rt, i.GuildID, channelID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	// 预览：只看频道上现有的覆盖，不逐个查成员（执行时再查）
	already := 0
	for _, id := range ids {
		if _, _, changed, _ := grantedOverwrite(memberOverwrite(c, id), op); !changed {
			already++
		}
	}
	a := &core.Action{Kind: kindChanGrant, Targets: ids, Extra: map[string]string{
		"op": op, "channel": c.ID, "already": strconv.Itoa(already),
	}}
	rt.Propose(ctx, i, a)
}

type chanGrantHandler struct{}

func (chanGrantHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	op := a.Extra["op"]
	if (op != opAdd && op != opRemove) || a.Extra["channel"] == "" || len(a.Targets) == 0 {
		return policy.Request{}, errors.New("要指定频道和成员")
	}
	if len(a.Targets) > maxBulkIDs {
		return policy.Request{}, fmt.Errorf("单次最多 %d 人。", maxBulkIDs)
	}
	chain, _, err := rt.ChannelChain(ctx, a.Extra["channel"])
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	// 不把名单当「对象」交给能力表：给人开频道不是处罚，不比职务高低，名单里有自己也没关系。
	// 「只限某区」（scope）按要改的那个频道判断。
	return policy.Request{Channels: chain, Reason: a.Reason}, nil
}

func (chanGrantHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	x := a.Extra
	lines := []string{
		fmt.Sprintf("**频道授权（%s）**", grantOpLabel(x["op"])),
		fmt.Sprintf("频道：<#%s>", x["channel"]),
		"权限：查看频道、发送消息、附加文件、阅读消息历史",
		fmt.Sprintf("人数：%d（其中 %s 人已经是目标状态，会跳过）", len(a.Targets), x["already"]),
	}
	if x["op"] == opRemove {
		lines = append(lines, "收回只去掉这四项的单独允许，不改这个人身份组本来就有的权限。")
	} else {
		lines = append(lines, "在频道上给每个人加单独的权限覆盖；已有的覆盖保留，只把这四项改成允许。")
	}
	lines = append(lines, "不在服务器的人、bot 会跳过。")
	return lines
}

// grantResult 执行结果。
type grantResult struct {
	ok, already, absent, bots int
	failed                    map[string]string
}

func (r grantResult) summary(op string) string {
	s := fmt.Sprintf("%s成功 %d 人，已是目标状态 %d，不在服务器 %d", grantOpLabel(op), r.ok, r.already, r.absent)
	if r.bots > 0 {
		s += fmt.Sprintf("，bot %d", r.bots)
	}
	if len(r.failed) > 0 {
		var ids []string
		for id := range r.failed {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		s += fmt.Sprintf("，失败 %d：%s（%s）", len(ids), strings.Join(ids, ","), r.failed[ids[0]])
	}
	return s
}

func (chanGrantHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	// 200 人逐个查、逐个改会超过一般操作的 2 分钟时限：单独给 10 分钟
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	op := a.Extra["op"]
	c, err := grantChannel(ctx, rt, a.GuildID, a.Extra["channel"])
	if err != nil {
		return "", err
	}
	reason := core.AuditReason(fmt.Sprintf("频道授权 %s 操作 %s 发起人 %s", grantOpLabel(op), a.ID, a.ActorID))
	r := grantResult{failed: map[string]string{}}
	for n, uid := range a.Targets {
		if n > 0 {
			select {
			case <-ctx.Done():
				r.failed[uid] = "超时，没做完"
				continue
			case <-time.After(grantPace):
			}
		}
		allow, deny, changed, remove := grantedOverwrite(memberOverwrite(c, uid), op)
		if !changed {
			r.already++
			continue
		}
		if op == opAdd {
			m, err := rt.Member(ctx, a.GuildID, uid)
			if err != nil {
				r.failed[uid] = core.ExplainError(err)
				continue
			}
			if m == nil {
				r.absent++
				continue
			}
			if m.User != nil && m.User.Bot {
				r.bots++
				continue
			}
		}
		if remove {
			err = rt.S.ChannelPermissionDelete(c.ID, uid, discordgo.WithContext(ctx), reason)
		} else {
			err = rt.S.ChannelPermissionSet(c.ID, uid, discordgo.PermissionOverwriteTypeMember, allow, deny, discordgo.WithContext(ctx), reason)
		}
		if err != nil {
			r.failed[uid] = core.ExplainError(err)
			if classify(err) == "forbidden" && r.ok == 0 {
				// 第一个就被拒绝：bot 在这个频道没有「管理权限」，后面的也不会成功
				return "", fmt.Errorf("Discord 拒绝修改 <#%s> 的权限（bot 要在这个频道有「管理权限」，并且自己有这四项权限）：%s", c.ID, core.ExplainError(err))
			}
			continue
		}
		r.ok++
	}
	res := fmt.Sprintf("<#%s>：%s", c.ID, r.summary(op))
	if len(r.failed) > 0 && r.ok == 0 && r.already == 0 {
		return "", errors.New(res)
	}
	return res, nil
}
