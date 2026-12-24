package cmdperm

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// Syncer 把 Build 算出来的可见范围写到 Discord。
type Syncer struct {
	Bot   *discordgo.Session // 用 bot 自己查身份组
	OAuth *OAuth
	Cfg   *config.Config
	Log   *slog.Logger
	AppID string
}

// Sync 同步一个服务器。和上次一样就跳过。
func (s *Syncer) Sync(ctx context.Context, guildID string, cmds []*discordgo.ApplicationCommand) error {
	roles, err := s.Bot.GuildRoles(guildID, discordgo.WithContext(ctx))
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, r := range roles {
		have[r.ID] = true
	}
	plans := Build(s.Cfg, guildID, have, cmds)
	h := Hash(plans)
	hashKey := "cmdperm.hash." + guildID
	if old, _ := s.OAuth.KV.Get(ctx, hashKey); old == h {
		s.Log.Info("指令可见范围没变，跳过", "guild", guildID)
		return nil
	}
	tok, err := s.OAuth.AccessToken(ctx)
	if err != nil {
		return err
	}
	us, err := discordgo.New("Bearer " + tok)
	if err != nil {
		return err
	}
	us.Client = s.Bot.Client
	for _, p := range plans {
		perms := p.Perms
		if p.Public {
			perms = []*discordgo.ApplicationCommandPermissions{} // 清空 = 全员可见
		}
		err := us.ApplicationCommandPermissionsEdit(s.AppID, guildID, p.CommandID,
			&discordgo.ApplicationCommandPermissionsList{Permissions: perms}, discordgo.WithContext(ctx))
		if err != nil {
			var re *discordgo.RESTError
			if errors.As(err, &re) && re.Response != nil {
				switch re.Response.StatusCode {
				case http.StatusUnauthorized:
					_ = s.OAuth.Forget(ctx)
					return fmt.Errorf("授权失效了，请用服主账号重新授权（sudo /opt/odysseia-bot/src/deploy/auth.sh）：%w", err)
				case http.StatusForbidden:
					return fmt.Errorf("授权的账号在这个服务器里没有「管理服务器」和「管理身份组」权限，请用服主账号重新授权（sudo /opt/odysseia-bot/src/deploy/auth.sh）：%w", err)
				}
			}
			return err
		}
		s.Log.Info("指令可见范围已设置", "guild", guildID, "command", p.Name, "note", p.Note)
	}
	return s.OAuth.KV.Set(ctx, hashKey, h)
}

// AppIDFromToken 从 bot token 的第一段解出应用 ID（不联网）。
func AppIDFromToken(token string) string {
	first, _, _ := strings.Cut(strings.TrimPrefix(token, "Bot "), ".")
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.StdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(first); err == nil {
			return string(b)
		}
	}
	return ""
}
