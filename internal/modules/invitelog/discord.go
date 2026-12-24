package invitelog

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// discordAPI 是 discordSide 的真实实现。
type discordAPI struct {
	s   *discordgo.Session
	log *slog.Logger

	mu sync.Mutex
	// noVanityUntil 这个服务器的专属链接读不到（没有专属链接或没权限）时，过一阵再试，不用每次进人都撞一次。
	noVanityUntil map[string]time.Time
}

const (
	apiTimeout    = 20 * time.Second
	vanityBackoff = time.Hour
)

// displayName 邀请人显示的名字：有显示名用显示名，没有用用户名。
func displayName(u *discordgo.User) string {
	if u == nil {
		return ""
	}
	if u.GlobalName != "" {
		return u.GlobalName
	}
	return u.Username
}

func toInfo(inv *discordgo.Invite) inviteInfo {
	out := inviteInfo{Code: inv.Code, Uses: inv.Uses, MaxUses: inv.MaxUses, InviterName: displayName(inv.Inviter)}
	if inv.Inviter != nil {
		out.InviterID = inv.Inviter.ID
	}
	switch {
	case inv.ExpiresAt != nil:
		out.ExpiresAt = *inv.ExpiresAt
	case inv.MaxAge > 0 && !inv.CreatedAt.IsZero():
		out.ExpiresAt = inv.CreatedAt.Add(time.Duration(inv.MaxAge) * time.Second)
	}
	return out
}

func (d *discordAPI) snapshot(ctx context.Context, guildID string) (snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	list, err := d.s.GuildInvites(guildID, discordgo.WithContext(ctx))
	if err != nil {
		return snapshot{}, err
	}
	snap := snapshot{Invites: make(map[string]inviteInfo, len(list))}
	for _, inv := range list {
		if inv != nil && inv.Code != "" {
			snap.Invites[inv.Code] = toInfo(inv)
		}
	}
	snap.VanityCode, snap.VanityUses = d.vanity(ctx, guildID)
	return snap, nil
}

// vanity 读服务器专属链接和它的使用次数。没有专属链接、没权限或者出错都返回空，不算失败。
func (d *discordAPI) vanity(ctx context.Context, guildID string) (string, int) {
	d.mu.Lock()
	wait := d.noVanityUntil[guildID]
	d.mu.Unlock()
	if time.Now().Before(wait) {
		return "", 0
	}
	ep := discordgo.EndpointGuild(guildID) + "/vanity-url"
	b, err := d.s.RequestWithBucketID("GET", ep, nil, ep, discordgo.WithContext(ctx))
	var v struct {
		Code *string `json:"code"`
		Uses int     `json:"uses"`
	}
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	if err != nil || v.Code == nil || *v.Code == "" {
		// 没有专属链接的服务器这里是 403 或空：记一下，过一小时再试
		if err == nil || isClientError(err) {
			d.mu.Lock()
			if d.noVanityUntil == nil {
				d.noVanityUntil = map[string]time.Time{}
			}
			d.noVanityUntil[guildID] = time.Now().Add(vanityBackoff)
			d.mu.Unlock()
		}
		if err != nil && d.log != nil {
			d.log.Debug("读服务器专属链接失败", "guild", guildID, "err", core.ExplainError(err))
		}
		return "", 0
	}
	return *v.Code, v.Uses
}

func isClientError(err error) bool {
	re, ok := err.(*discordgo.RESTError)
	return ok && re.Response != nil && re.Response.StatusCode >= 400 && re.Response.StatusCode < 500 && re.Response.StatusCode != 429
}

func (d *discordAPI) send(channelID, content string) error {
	_, err := d.s.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{Content: content, AllowedMentions: &discordgo.MessageAllowedMentions{}})
	return err
}
