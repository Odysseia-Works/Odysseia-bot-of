package contest

import (
	"context"
	"fmt"
	"slices"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 审批论坛的状态标签（TPB forumTagManager.js，名字一样，旧帖子上的标签就是这些）。
var statusTags = []struct{ Key, Name, Emoji string }{
	{"PENDING", "🔵 待审核", "🔵"},
	{"MODIFICATION_REQUIRED", "🟡 待修改", "🟡"},
	{"PENDING_RECHECK", "🟠 待再审", "🟠"},
	{"APPROVED", "🟢 已通过", "🟢"},
	{"REJECTED", "🔴 未通过", "🔴"},
	{"CANCELLED", "⚫ 已撤销", "⚫"},
	{"CHANNEL_CREATED", "🎉 已开启", "🎉"},
}

// tagStatusOf 申请状态 → 标签（TPB getTagStatusFromApplicationStatus）。
func tagStatusOf(status string) string {
	switch status {
	case statusModification:
		return "MODIFICATION_REQUIRED"
	case statusApproved:
		return "APPROVED"
	case statusRejected:
		return "REJECTED"
	case statusCancelled:
		return "CANCELLED"
	case "pending_recheck":
		return "PENDING_RECHECK"
	case "channel_created":
		return "CHANNEL_CREATED"
	}
	return "PENDING"
}

// missingTags 论坛里还缺哪些状态标签（按名字找）。
func missingTags(have []discordgo.ForumTag) []discordgo.ForumTag {
	var out []discordgo.ForumTag
	for _, t := range statusTags {
		if !slices.ContainsFunc(have, func(f discordgo.ForumTag) bool { return f.Name == t.Name }) {
			out = append(out, discordgo.ForumTag{Name: t.Name, EmojiName: t.Emoji})
		}
	}
	return out
}

// ensureTags 确保审批论坛有 7 个状态标签，返回 状态 → 标签 ID（TPB ensureContestStatusTags）。
func ensureTags(ctx context.Context, rt *core.Runtime, forumID string) (map[string]string, error) {
	f, err := rt.S.Channel(forumID, discordgo.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	if f.Type != discordgo.ChannelTypeGuildForum {
		return nil, fmt.Errorf("频道不是论坛类型")
	}
	if add := missingTags(f.AvailableTags); len(add) > 0 {
		if len(f.AvailableTags)+len(add) > 20 {
			return nil, fmt.Errorf("论坛标签不够用（Discord 最多 20 个，还要加 %d 个）", len(add))
		}
		tags := append(append([]discordgo.ForumTag{}, f.AvailableTags...), add...)
		f, err = rt.S.ChannelEditComplex(forumID, &discordgo.ChannelEdit{AvailableTags: &tags}, discordgo.WithContext(ctx))
		if err != nil {
			return nil, err
		}
	}
	out := map[string]string{}
	for _, t := range statusTags {
		for _, ft := range f.AvailableTags {
			if ft.Name == t.Name {
				out[t.Key] = ft.ID
			}
		}
		if out[t.Key] == "" {
			return nil, fmt.Errorf("创建标签 %s 失败", t.Name)
		}
	}
	return out, nil
}

// withStatusTag 去掉帖子上所有状态标签，加上新的（TPB updateThreadStatusTag）。
func withStatusTag(applied []string, tagMap map[string]string, status string) []string {
	var out []string
	for _, id := range applied {
		isStatus := false
		for _, v := range tagMap {
			if v == id {
				isStatus = true
			}
		}
		if !isStatus {
			out = append(out, id)
		}
	}
	if id := tagMap[status]; id != "" {
		out = append(out, id)
	}
	return out
}

// setThreadStatus 换审核帖的状态标签。
func setThreadStatus(ctx context.Context, rt *core.Runtime, thread *discordgo.Channel, status string) error {
	tagMap, err := ensureTags(ctx, rt, thread.ParentID)
	if err != nil {
		return err
	}
	tags := withStatusTag(thread.AppliedTags, tagMap, status)
	_, err = rt.S.ChannelEditComplex(thread.ID, &discordgo.ChannelEdit{AppliedTags: &tags}, discordgo.WithContext(ctx))
	return err
}
