package threads

// /嵌入恢复：消息上的链接预览、图片嵌入被点了 ×（Discord 给消息加了 SUPPRESS_EMBEDS）以后，
// 作者自己和管理在客户端里都恢复不了，只能由 bot 把这个标记去掉。
//
// 管理组能恢复任何消息；帖主只能恢复自己帖子的首楼（能力表里帖主条目是 own_thread，
// 这里再加一条「只能是首楼」）。能撤回、不动人，直接执行，记录发 BOT监控室。

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/botmsg"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	cmdEmbedRestore  = "嵌入恢复"
	optEmbedLink     = "链接"
	kindEmbedRestore = "embed_restore"

	msgEmbedOwnFirstOnly  = "你只能恢复自己开的帖子的首楼。别的消息请找管理组。"
	msgEmbedNoChannel     = "找不到这个频道或帖子，或者你看不到它。请确认链接是本服务器里你能看到的消息。"
	msgEmbedNotSuppressed = "这条消息的嵌入没有被隐藏，不用恢复。\n如果还是看不到预览，可能是链接本身没有预览，或者 Discord 还在生成。"
)

func init() {
	core.Register(kindEmbedRestore, embedRestoreHandler{})
}

func embedRestoreCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        cmdEmbedRestore,
		Description: "恢复被点 × 隐藏的链接预览、图片嵌入（帖主限自己帖子的首楼）",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionString, Name: optEmbedLink, Required: true, MaxLength: 200,
				Description: "消息链接（右键消息 → 复制消息链接）；帖子链接＝恢复首楼"},
		},
	}
}

var embedLinkRe = regexp.MustCompile(`discord(?:app)?\.com/channels/(\d+)/(\d+)(?:/(\d+))?`)

// parseEmbedLink 解析消息链接；只给了帖子（频道）链接时，消息就是首楼（首楼 ID 和帖子 ID 相同）。
func parseEmbedLink(s string) (guildID, channelID, messageID string, ok bool) {
	m := embedLinkRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", "", "", false
	}
	if m[3] == "" {
		return m[1], m[2], m[2], true
	}
	return m[1], m[2], m[3], true
}

func embedSuppressed(m *discordgo.Message) bool {
	return m != nil && m.Flags&discordgo.MessageFlagsSuppressEmbeds != 0
}

func (m *Module) onEmbedRestore(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	actor, ok := actorOf(i)
	if !ok {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	var raw string
	for _, o := range i.ApplicationCommandData().Options {
		if o.Name == optEmbedLink {
			raw = o.StringValue()
		}
	}
	guildID, chID, msgID, ok := parseEmbedLink(raw)
	if !ok {
		rt.ReplyEphemeral(i, "认不出这个链接。请右键消息 →「复制消息链接」，或者贴帖子链接（恢复首楼）。")
		return
	}
	if guildID != i.GuildID {
		rt.ReplyEphemeral(i, "只能恢复本服务器里的消息，请到消息所在的服务器里用。")
		return
	}
	// 先验权再读消息：读消息用的是 bot 的权限，顺序反了的话，没有这个能力的人、
	// 看不到那个频道的人都能靠回复的差别试出消息在不在、嵌入有没有被隐藏。
	if deny := embedRestoreDeny(ctx, rt, i.GuildID, actor, chID, msgID); deny != "" {
		rt.ReplyEphemeral(i, deny)
		return
	}
	msg, err := rt.S.ChannelMessage(chID, msgID, discordgo.WithContext(ctx))
	if err != nil {
		rt.ReplyEphemeral(i, "找不到这条消息："+friendly(err).Error())
		return
	}
	if !embedSuppressed(msg) {
		rt.ReplyEphemeral(i, msgEmbedNotSuppressed)
		return
	}
	a := &core.Action{Kind: kindEmbedRestore, ChannelID: chID, Messages: []string{msgID}}
	ex := extra(a)
	ex["preview"] = messageSummaryText(msg, 80)
	ex["detail"] = messageLink(guildID, chID, msgID)
	if msg.Author != nil {
		ex["author"] = fmt.Sprintf("<@%s>", msg.Author.ID)
	}
	rt.Propose(ctx, i, a)
}

// embedRestoreDeny 读消息之前的检查，不通过时返回给发起人看的话，通过返回空串：
// 有没有这个能力 → 频道在不在本服务器、发起人自己看不看得到 → 帖主只能动自己帖子的首楼。
// 频道不存在、在别的服务器、看不到，三种情况回同一句话，不让人分辨。
func embedRestoreDeny(ctx context.Context, rt *core.Runtime, guildID string, actor policy.Subject, chID, msgID string) string {
	if !rt.Policy.Can(actor, kindEmbedRestore) {
		return "❌ 你没有「" + config.ActionLabel(kindEmbedRestore) + "」的权限"
	}
	ch, err := rt.Channel(ctx, chID)
	if err != nil || ch == nil || ch.GuildID != guildID || !botmsg.VisibleTo(ctx, rt, ch, actor.UserID, actor.RoleIDs) {
		return msgEmbedNoChannel
	}
	if ownThreadOnly(rt.Cfg, actor, kindEmbedRestore) && (!ch.IsThread() || ch.OwnerID != actor.UserID || msgID != chID) {
		return msgEmbedOwnFirstOnly
	}
	return ""
}

type embedRestoreHandler struct{}

func (embedRestoreHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	if len(a.Messages) == 0 {
		return policy.Request{}, errors.New("没有消息")
	}
	// 帖主条目只到「自己的帖子」，这里再限到首楼（确认时也会再查一次）。
	if ownThreadOnly(rt.Cfg, actor, kindEmbedRestore) && a.Messages[0] != a.ChannelID {
		return policy.Request{}, errors.New(msgEmbedOwnFirstOnly)
	}
	req, _, err := baseRequest(ctx, rt, a, a.ChannelID)
	return req, err
}

func (embedRestoreHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	lines := []string{"操作：恢复被隐藏的嵌入（链接预览、图片）"}
	if len(a.Messages) > 0 {
		lines = append(lines, "消息："+messageLink(a.GuildID, a.ChannelID, a.Messages[0]))
		if a.Messages[0] == a.ChannelID {
			lines = append(lines, "这是帖子首楼")
		}
	}
	if s := a.Extra["author"]; s != "" {
		lines = append(lines, "作者："+s)
	}
	if p := a.Extra["preview"]; p != "" {
		lines = append(lines, "内容："+p)
	}
	return lines
}

func (embedRestoreHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if len(a.Messages) == 0 {
		return "", errors.New("没有消息")
	}
	ch, id := a.ChannelID, a.Messages[0]
	msg, err := rt.S.ChannelMessage(ch, id, discordgo.WithContext(ctx))
	if err != nil {
		return "", friendly(err)
	}
	if !embedSuppressed(msg) {
		return "这条消息的嵌入已经是显示的，没有改动", nil
	}
	// 只改 flags。MessageEdit 的 flags 是 omitempty，去掉标记后变 0 就发不出去，所以自己组请求体。
	// 别人的消息只能改 SUPPRESS_EMBEDS 这一位（要「管理消息」权限），其他位原样带回去。
	body := map[string]any{"flags": int(msg.Flags &^ discordgo.MessageFlagsSuppressEmbeds)}
	endpoint := discordgo.EndpointChannelMessage(ch, id)
	if _, err := rt.S.RequestWithBucketID("PATCH", endpoint, body, discordgo.EndpointChannelMessage(ch, ""), writeOpts(ctx, a)...); err != nil {
		return "", friendly(err)
	}
	after, err := rt.S.ChannelMessage(ch, id, discordgo.WithContext(ctx))
	if err != nil {
		return "已发出恢复请求，但重新读取消息失败，请到原消息看一眼：" + messageLink(a.GuildID, ch, id), nil
	}
	if embedSuppressed(after) {
		return "", errors.New("Discord 没有接受修改，嵌入仍是隐藏的（可能是 bot 在这里没有「管理消息」权限）")
	}
	return fmt.Sprintf("已恢复嵌入（重新读取确认：隐藏标记已去掉，现在有 %d 个嵌入；链接预览可能要几秒才出来）", len(after.Embeds)), nil
}
