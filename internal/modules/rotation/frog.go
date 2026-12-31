package rotation

// /呼唤蛙人：让 bot 在当前频道 @ 蛙人身份组。
// 谁能用看能力表的 frog_call（蛙人组成员和额外的呼叫身份组都写在 grants 里）；
// role_rotation.frog_blocked_channels 里的频道不能用。
// 冷却按「服务器 + 用户」记在数据库里，默认每人 60 秒只能成功呼唤一次；消息发送失败不消耗冷却。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// frog 现在的蛙人设置：数据库里设置过就用数据库的，否则用配置文件的初始值。
func (s *service) frog(ctx context.Context, guildID string) FrogSettings {
	f, err := s.st.frogSettings(ctx, guildID)
	if err != nil {
		s.rt.Log.Warn("分管轮替：读蛙人设置失败", "err", err)
	}
	if !f.RoleSet {
		f.RoleID = s.rt.Cfg.RoleRotation.FrogRole
	}
	if f.Cooldown <= 0 {
		f.Cooldown = s.rt.Cfg.RoleRotation.FrogCooldownOrDefault()
	}
	return f
}

func (s *service) frogCooldown(ctx context.Context, guildID string) time.Duration {
	return s.frog(ctx, guildID).Cooldown
}

// frogCallerRoles 能力表里有 frog_call 的身份组（查看蛙人设置时显示）。
func (s *service) frogCallerRoles() []string {
	var out []string
	for _, g := range s.rt.Cfg.Grants {
		if _, ok := g.Actions[kindFrog]; !ok {
			continue
		}
		for _, r := range g.Roles {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	return out
}

// frogBlocked 当前频道（或它的上级）在禁用名单里。
func frogBlocked(blocked, chain []string) bool {
	for _, c := range chain {
		if slices.Contains(blocked, c) {
			return true
		}
	}
	return false
}

func (s *service) handleFrog(ctx context.Context, i *discordgo.InteractionCreate) {
	rt := s.rt
	rt.Defer(i) // 下面可能要查频道、身份组
	if blocked := rt.Cfg.RoleRotation.FrogBlockedChannels; len(blocked) > 0 {
		chain, _, _ := rt.ChannelChain(ctx, i.ChannelID)
		if frogBlocked(blocked, append(chain, i.ChannelID)) {
			rt.ReplyEphemeral(i, "❌ 这个频道不能使用 /呼唤蛙人。")
			return
		}
	}
	f := s.frog(ctx, i.GuildID)
	if f.RoleID == "" {
		rt.ReplyEphemeral(i, "⚠️ 管理员尚未配置蛙人身份组。")
		return
	}
	// 冷却先看一眼（执行时会在数据库里原子地再占一次），免得冷却中也走一遍提交、记一条失败
	if at, err := s.st.frogRetryAt(ctx, i.GuildID, i.Member.User.ID, f.Cooldown); err == nil && at.After(s.now()) {
		rt.ReplyEphemeral(i, fmt.Sprintf("⏳ 呼唤冷却中，请等待 %d 秒后再试。", frogWait(at, s.now())))
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindFrog})
}

type frogHandler struct{}

func (frogHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return channelRequest(ctx, rt, a)
}

func (frogHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	return []string{fmt.Sprintf("在 <#%s> @ 蛙人身份组", a.ChannelID)}
}

func (frogHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	s := svc.ensure(rt)
	chain, _, _ := rt.ChannelChain(ctx, a.ChannelID)
	if frogBlocked(rt.Cfg.RoleRotation.FrogBlockedChannels, append(chain, a.ChannelID)) {
		return "", errors.New("这个频道不能使用 /呼唤蛙人")
	}
	f := s.frog(ctx, a.GuildID)
	if f.RoleID == "" {
		return "", errors.New("管理员尚未配置蛙人身份组")
	}
	if !s.roleExists(ctx, a.GuildID, f.RoleID) {
		return "", errors.New("已配置的蛙人身份组不存在，请管理员重新设置")
	}
	if !s.roleMentionable(a.GuildID, f.RoleID) && !s.mentionAllowed(a.ChannelID) {
		return "", errors.New("机器人缺少“提及 @everyone、@here 和所有身份组”权限，暂时无法呼叫蛙人")
	}
	now := s.now()
	ok, retryAt, err := s.st.claimFrogCall(ctx, a.GuildID, a.ActorID, f.Cooldown, now)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("⏳ 呼唤冷却中，请等待 %d 秒后再试", frogWait(retryAt, now))
	}
	if _, err := rt.S.ChannelMessageSendComplex(a.ChannelID, &discordgo.MessageSend{
		Content:         fmt.Sprintf("🐸 <@&%s> 集合！\n由 <@%s> 发起呼叫。", f.RoleID, a.ActorID),
		AllowedMentions: &discordgo.MessageAllowedMentions{Roles: []string{f.RoleID}},
	}, discordgo.WithContext(ctx)); err != nil {
		_ = s.st.releaseFrogCall(context.WithoutCancel(ctx), a.GuildID, a.ActorID, now)
		rt.Log.Warn("分管轮替：呼唤蛙人发送失败", "channel", a.ChannelID, "err", err)
		return "", errors.New("呼唤发送失败，请检查机器人在当前频道的发言和身份组提及权限")
	}
	s.audit(ctx, a.GuildID, AuditRow{ActorID: a.ActorID, UserID: a.ActorID, Event: "frog_called",
		Detail: fmt.Sprintf("role=%s; channel=%s; cooldown=%d", f.RoleID, a.ChannelID, int(f.Cooldown/time.Second))})
	return "已在当前频道呼唤蛙人。", nil
}
