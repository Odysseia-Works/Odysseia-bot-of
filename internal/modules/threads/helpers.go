package threads

// 帖主自己操作时的提前检查、表单输入框这些公用的小函数。

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	msgOnlyThread = "这个功能只能在你自己开的帖子里用。"
	msgNotOwnCmd  = "这个帖子不是你开的，不能在这里用这个功能。"
)

func actorOf(i *discordgo.InteractionCreate) (policy.Subject, bool) {
	if i.Member == nil || i.Member.User == nil {
		return policy.Subject{}, false
	}
	return core.SubjectOf(i.Member), true
}

func grantMatches(g config.Grant, s policy.Subject) bool {
	if slices.Contains(g.Users, s.UserID) {
		return true
	}
	for _, r := range s.RoleIDs {
		if slices.Contains(g.Roles, r) {
			return true
		}
	}
	return false
}

// ownThreadOnly 发起人做这个动作是不是只能靠「只限自己的帖子」的条目（没有别的条目能用）。
// 只用来决定提示语，真正的判断仍在能力表里。
func ownThreadOnly(cfg *config.Config, actor policy.Subject, kind string) bool {
	found := false
	for _, g := range cfg.Grants {
		r, ok := g.Actions[kind]
		if !ok || !grantMatches(g, actor) {
			continue
		}
		if !r.OwnThread {
			return false
		}
		found = true
	}
	return found
}

// ownThreadHint 帖主自助时的提示：不在子区、不是自己的子区。没问题返回空串。
func ownThreadHint(ch *discordgo.Channel, actorID string) string {
	if ch == nil || !ch.IsThread() {
		return msgOnlyThread
	}
	if ch.OwnerID != actorID {
		return msgNotOwnCmd
	}
	return ""
}

// selfPrecheck 只能在自己帖子里用这个动作的人，先给个好懂的提示。返回 false 表示已经回复过了。
func selfPrecheck(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, kind string) bool {
	actor, ok := actorOf(i)
	if !ok || !ownThreadOnly(rt.Cfg, actor, kind) {
		return true
	}
	ch, err := rt.Channel(ctx, i.ChannelID)
	if err != nil {
		return true // 查不到就交给能力表
	}
	if why := ownThreadHint(ch, actor.UserID); why != "" {
		rt.ReplyEphemeral(i, why)
		return false
	}
	return true
}

func textRow(id, label string, style discordgo.TextInputStyle, value, placeholder string, required bool, maxLen int) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
		CustomID: id, Label: label, Style: style, Value: value, Placeholder: placeholder, Required: required, MaxLength: maxLen,
	}}}
}

// modalFields 读出表单里每个输入框的值（去掉首尾空白）。
func modalFields(data discordgo.ModalSubmitInteractionData) map[string]string {
	out := map[string]string{}
	for _, row := range data.Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if ti, ok := c.(*discordgo.TextInput); ok {
				out[ti.CustomID] = strings.TrimSpace(ti.Value)
			}
		}
	}
	return out
}

// parseMuteDuration 子区禁言表单里的时长。
func parseMuteDuration(s string) (time.Duration, string) {
	if strings.TrimSpace(s) == "" {
		return 0, "❌ 请填写时长，如 10m、1h、1d"
	}
	d, err := config.ParseDuration(s)
	if err != nil {
		return 0, "❌ 无效时长，请使用 m/h/d 结尾（如 30m、2h、1d、7天）"
	}
	if d < time.Minute {
		return 0, "❌ 时长至少 1 分钟"
	}
	return d, ""
}
