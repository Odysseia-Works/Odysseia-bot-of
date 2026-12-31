package fourword

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	autoEvery = 5 * time.Minute
	// autoGiveUp 处罚结束后提醒卡一直发不出去，多久以后放弃，改在监控频道说一声。
	autoGiveUp = 24 * time.Hour
	// eventClosed 这次四字处罚已经收尾（提醒过管理了、早就恢复过、放弃了），不再看。
	eventClosed = "fourword_closed"
	// restorePrefix 提醒卡上的「恢复」按钮，后面是成员 ID。
	restorePrefix = "fourword:restore:"
)

// Start 每 5 分钟看一次：禁言和警告都结束了的四字处罚，在办公厅提醒管理。
func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if !rt.Cfg.FourWord.Enabled() {
		return
	}
	for {
		func() {
			defer rt.Recover("四字到期提醒")
			remindEnded(ctx, rt, time.Now())
		}()
		if !core.Sleep(ctx, autoEvery) {
			return
		}
	}
}

// endedAt 一次四字处罚的禁言和警告是不是都结束了（到期、提前解除或撤销），以及最后一条什么时候结束。
func endedAt(list []*store.Punishment, now time.Time) (time.Time, bool) {
	var end time.Time
	for _, p := range list {
		var at time.Time
		switch {
		case !p.RevokedAt.IsZero():
			at = p.RevokedAt
		case !p.LiftedAt.IsZero():
			at = p.LiftedAt
		case !p.ExpiresAt.IsZero() && !p.ExpiresAt.After(now):
			at = p.ExpiresAt
		default:
			return time.Time{}, false
		}
		if at.After(end) {
			end = at
		}
	}
	return end, len(list) > 0
}

type openCase struct{ id, guildID, userID string }

// openCases 还没收尾的四字处罚，旧的在前。
func openCases(ctx context.Context, rt *core.Runtime) ([]openCase, error) {
	rows, err := rt.Store.DB().QueryContext(ctx, `SELECT id,guild_id,payload FROM actions a WHERE kind=? AND status=?
AND NOT EXISTS (SELECT 1 FROM oplog o WHERE o.action_id=a.id AND o.event=?) ORDER BY created_at`, KindPunish, store.StatusDone, eventClosed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []openCase
	for rows.Next() {
		var c openCase
		var payload []byte
		if err := rows.Scan(&c.id, &c.guildID, &payload); err != nil {
			return nil, err
		}
		var a core.Action
		if err := json.Unmarshal(payload, &a); err != nil || len(a.Targets) != 1 {
			continue
		}
		c.userID = a.Targets[0]
		out = append(out, c)
	}
	return out, rows.Err()
}

// remindEnded 找出到期的四字处罚，每次处罚只提醒一回。
func remindEnded(ctx context.Context, rt *core.Runtime, now time.Time) {
	if rt.Paused(ctx) {
		return
	}
	cases, err := openCases(ctx, rt)
	if err != nil {
		rt.Log.Warn("查四字处罚失败", "err", err)
		return
	}
	// 同一个人又被罚了一次：以最近那次为准，前面的不管
	latest := map[string]string{}
	for _, c := range cases {
		latest[c.guildID+":"+c.userID] = c.id
	}
	for _, c := range cases {
		if ctx.Err() != nil {
			return
		}
		list, err := rt.Store.PunishmentsByAction(ctx, c.id)
		if err != nil {
			rt.Log.Warn("查四字处罚记录失败", "action", c.id, "err", err)
			continue
		}
		end, ok := endedAt(list, now)
		if !ok {
			continue
		}
		result := "以后面那次四字处罚为准"
		if latest[c.guildID+":"+c.userID] == c.id {
			if result, err = remindOne(ctx, rt, c, end); err != nil {
				rt.Log.Warn("四字到期提醒失败", "action", c.id, "user", c.userID, "err", err)
				if now.Sub(end) < autoGiveUp {
					continue // 下一轮再试
				}
				result = "失败，不再重试"
				rt.Audit(c.guildID, fmt.Sprintf("⚠️ <@%s> 的四字处罚已经到期，但提醒一直没发出去。请看TA的服务器标签改了没有，改了就用 /查记录 的「四字恢复」处理。%s", c.userID, err))
			}
		}
		_ = rt.Store.Log(ctx, c.id, "", eventClosed, map[string]any{"user": c.userID, "result": result})
	}
}

// remindOne 处罚组还在的，在办公厅发一张提醒卡。放不放人由管理看过标签再定，bot 不自己放
// （有的人标签一直不改）。
func remindOne(ctx context.Context, rt *core.Runtime, c openCase, end time.Time) (string, error) {
	f := rt.Cfg.FourWord
	mem, err := rt.Member(ctx, c.guildID, c.userID)
	if err != nil {
		return "", err
	}
	if mem == nil || !slices.Contains(mem.Roles, f.PenaltyRole) {
		return "已经没有处罚身份组", nil // 手动恢复过，或者退服了
	}
	ch := rt.ApprovalChannel(c.guildID)
	if ch == "" {
		return "", errors.New("没有配置办公厅频道（guilds.channels.approval）")
	}
	if _, err := rt.S.ChannelMessageSendComplex(ch, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{Title: "四字处罚到期，等管理确认恢复", Color: 0xF0A020,
			Description: fmt.Sprintf("对象：<@%s>（`%s`）\n到期：<t:%d:f>\n\n请先看TA的服务器标签改了没有。改了就点「恢复」，摘掉 <@&%s>、加回 <@&%s>；没改就先不点，这个按钮一直有效。",
				c.userID, c.userID, end.Unix(), f.PenaltyRole, f.NormalRole)}},
		Components:      restoreButton(c.userID),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx)); err != nil {
		return "", err
	}
	return "已提醒管理", nil
}

func restoreButton(userID string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "恢复", Style: discordgo.SuccessButton, CustomID: restorePrefix + userID},
	}}}
}

// HandleComponent 提醒卡上的「恢复」：和 /查记录 的「四字恢复」走同一套权限和执行。
func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionMessageComponent {
		return false
	}
	uid, ok := strings.CutPrefix(i.MessageComponentData().CustomID, restorePrefix)
	if !ok {
		return false
	}
	rt.DeferEphemeral(i)
	// 发提醒时那次已经收尾；还有没收尾的，说明后来又被罚了，不能用旧卡提前放出来
	cases, err := openCases(ctx, rt)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 查四字处罚失败，请稍后再试。")
		return true
	}
	if slices.ContainsFunc(cases, func(c openCase) bool { return c.guildID == i.GuildID && c.userID == uid }) {
		rt.ReplyEphemeral(i, "❌ TA后来又被四字处罚了，还没到期。到期后会再发一张新的提醒。")
		return true
	}
	rt.Propose(ctx, i, Action(false, uid, ""))
	finishCard(ctx, rt, i, uid)
	return true
}

// finishCard 处罚组已经不在了（刚恢复，或者早就用别的办法恢复了），把提醒卡改成处理完、去掉按钮。
func finishCard(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, uid string) {
	if i.Message == nil || len(i.Message.Embeds) == 0 || i.Member == nil || i.Member.User == nil {
		return
	}
	mem, err := rt.Member(ctx, i.GuildID, uid)
	if err != nil || (mem != nil && slices.Contains(mem.Roles, rt.Cfg.FourWord.PenaltyRole)) {
		return
	}
	e := *i.Message.Embeds[0]
	e.Title, e.Color = "四字处罚已处理", 0x57F287
	e.Description = fmt.Sprintf("对象：<@%s>（`%s`）\n现在已经没有处罚身份组，最后由 <@%s> 点的「恢复」。", uid, uid, i.Member.User.ID)
	embeds, comps := []*discordgo.MessageEmbed{&e}, []discordgo.MessageComponent{}
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: i.ChannelID, ID: i.Message.ID, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}, discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("改四字提醒卡失败", "user", uid, "err", err)
	}
}
