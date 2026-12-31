package core

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// Runtime 是各模块共用的东西。
type Runtime struct {
	S      *discordgo.Session
	Cfg    *config.Config
	Store  *store.Store
	Policy *policy.Engine
	Log    *slog.Logger

	mu      sync.Mutex
	members map[string]memberCacheEntry

	approvalMoved sync.Map // 服务器 ID → 审批频道换到哪了，见 MoveApproval

	deferred sync.Map // 已经回过「处理中」的交互 ID

	denied *deniedGate // 拒绝日志合并（同一人同一种操作 5 分钟一条）
}

type memberCacheEntry struct {
	m  *discordgo.Member
	at time.Time
}

func NewRuntime(s *discordgo.Session, cfg *config.Config, st *store.Store, log *slog.Logger) *Runtime {
	return &Runtime{S: s, Cfg: cfg, Store: st, Policy: policy.New(cfg), Log: log, members: map[string]memberCacheEntry{}, denied: newDeniedGate(5 * time.Minute)}
}

// Member 实时查一个成员（权限判断用，不走缓存）。不在服务器里返回 nil, nil。
func (rt *Runtime) Member(ctx context.Context, guildID, userID string) (*discordgo.Member, error) {
	m, err := rt.S.GuildMember(guildID, userID, discordgo.WithContext(ctx))
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return m, nil
}

// Subject 把成员转成权限检查用的对象。userID 不在服务器里时只有 ID，没有身份组。
func (rt *Runtime) Subject(ctx context.Context, guildID, userID string) (policy.Subject, error) {
	m, err := rt.Member(ctx, guildID, userID)
	if err != nil {
		return policy.Subject{}, err
	}
	if m == nil {
		return policy.Subject{UserID: userID}, nil
	}
	return SubjectOf(m), nil
}

func SubjectOf(m *discordgo.Member) policy.Subject {
	s := policy.Subject{RoleIDs: m.Roles}
	if m.User != nil {
		s.UserID = m.User.ID
		s.IsBot = m.User.Bot
	}
	return s
}

// Channel 先查网关缓存，没有再走接口。
func (rt *Runtime) Channel(ctx context.Context, id string) (*discordgo.Channel, error) {
	if c, err := rt.S.State.Channel(id); err == nil && c != nil {
		return c, nil
	}
	return rt.S.Channel(id, discordgo.WithContext(ctx))
}

// ChannelChain 返回频道本身和它的上级：帖子 → 论坛/文字频道 → 类别。用于判断「只限某区」。
func (rt *Runtime) ChannelChain(ctx context.Context, id string) ([]string, *discordgo.Channel, error) {
	var chain []string
	var first *discordgo.Channel
	cur := id
	for i := 0; i < 3 && cur != ""; i++ {
		c, err := rt.Channel(ctx, cur)
		if err != nil {
			return chain, first, err
		}
		if first == nil {
			first = c
		}
		chain = append(chain, c.ID)
		cur = c.ParentID
	}
	return chain, first, nil
}

// Paused 紧急开关：暂停时除超管外所有写操作都拒绝。
func (rt *Runtime) Paused(ctx context.Context) bool {
	v, _ := rt.Store.Get(ctx, "paused")
	return v == "1"
}

// OtherGuilds 返回除 guildID 以外、配置里的其他服务器（跨服同步用）。
func (rt *Runtime) OtherGuilds(guildID string) []*config.Guild {
	var out []*config.Guild
	for i := range rt.Cfg.Guilds {
		if rt.Cfg.Guilds[i].ID != guildID {
			out = append(out, &rt.Cfg.Guilds[i])
		}
	}
	return out
}

func isNotFound(err error) bool {
	if re, ok := err.(*discordgo.RESTError); ok && re.Response != nil {
		return re.Response.StatusCode == 404
	}
	return strings.Contains(err.Error(), "Unknown Member") || strings.Contains(err.Error(), "404")
}

// IsNotFound 供模块判断 Discord 返回的「找不到」。
func IsNotFound(err error) bool { return err != nil && isNotFound(err) }
