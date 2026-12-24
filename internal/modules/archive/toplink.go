package archive

import (
	"context"
	"fmt"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 归档前的「回到顶部」消息：
// 先删掉这个帖子里以前发过的回顶消息（按记录删一条，再扫最近 50 条），然后发一条新的。
// 帖子以后被人顶起来时，最后一条就是这个按钮，方便从帖子底部跳回第一楼。

// TopLinkMarker 写在回顶消息嵌入的页脚里，用来认出哪些是回顶消息（为了识别旧消息保留，原归档 bot 发的也是这个）。
const TopLinkMarker = "ARCHIVER_TOP_LINK"

// topLinkScan 扫最近多少条消息找旧的回顶消息。
const topLinkScan = 50

func topLinkKey(threadID string) string { return "archive.toplink." + threadID }

// TopLinkURL 帖子顶部链接（消息 ID 写 0 会跳到最早的消息）。
func TopLinkURL(guildID, threadID string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/0", guildID, threadID)
}

// IsTopLink 判断一条消息是不是回顶消息：作者是 bot 自己或 authors 里的账号（比如原归档 bot），
// 并且嵌入页脚（或正文）是 TopLinkMarker。
func IsTopLink(msg *discordgo.Message, self string, authors map[string]bool) bool {
	if msg == nil || msg.Author == nil {
		return false
	}
	if msg.Author.ID != self && !authors[msg.Author.ID] {
		return false
	}
	for _, e := range msg.Embeds {
		if e != nil && e.Footer != nil && e.Footer.Text == TopLinkMarker {
			return true
		}
	}
	return msg.Content == TopLinkMarker
}

// TopLinkMessage 新回顶消息的内容。
func TopLinkMessage(guildID, threadID string) *discordgo.MessageSend {
	return &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{
			Title:       "🚀 回到顶部",
			Description: "帖子太长翻不动？点下面的按钮直接跳到第一楼。",
			Color:       0x3498db,
			Footer:      &discordgo.MessageEmbedFooter{Text: TopLinkMarker},
		}},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Style: discordgo.LinkButton, Label: "跳到第一楼", URL: TopLinkURL(guildID, threadID)},
		}}},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
}

// prepareTopLink 删旧的、发新的。帖子已经不在了返回 NotFound 错误。
func (m *Module) prepareTopLink(ctx context.Context, rt *core.Runtime, guildID, threadID string) error {
	self := botID(rt)
	authors := toSet(rt.Cfg.Archive.TopLinkAuthors)
	deleted := map[string]bool{}

	if stored, _ := rt.Store.Get(ctx, topLinkKey(threadID)); stored != "" {
		if msg, err := rt.S.ChannelMessage(threadID, stored, discordgo.WithContext(ctx)); err == nil && IsTopLink(msg, self, authors) {
			if err := rt.S.ChannelMessageDelete(threadID, stored, discordgo.WithContext(ctx)); err == nil || core.IsNotFound(err) {
				deleted[stored] = true
			}
		}
	}
	msgs, err := rt.S.ChannelMessages(threadID, topLinkScan, "", "", "", discordgo.WithContext(ctx))
	if err != nil {
		if core.IsNotFound(err) {
			return err
		}
		rt.Log.Warn("扫旧回顶消息失败", "thread", threadID, "err", err)
	}
	for _, msg := range msgs {
		if deleted[msg.ID] || !IsTopLink(msg, self, authors) {
			continue
		}
		if err := rt.S.ChannelMessageDelete(threadID, msg.ID, discordgo.WithContext(ctx)); err != nil && !core.IsNotFound(err) {
			rt.Log.Warn("删旧回顶消息失败", "thread", threadID, "message", msg.ID, "err", err)
		}
	}

	sent, err := rt.S.ChannelMessageSendComplex(threadID, TopLinkMessage(guildID, threadID), discordgo.WithContext(ctx))
	if err != nil {
		return err
	}
	if err := rt.Store.Set(ctx, topLinkKey(threadID), sent.ID); err != nil {
		rt.Log.Warn("保存回顶消息记录失败", "thread", threadID, "err", err)
	}
	return nil
}
