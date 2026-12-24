package store

// 中层配置（/中层配置）：哪些身份组能用 /中层、禁言和警告的上限。按服务器存在 kv 表里，
// 键是 MidTierKey(服务器 ID)，值是 MidTier 的 JSON。配置文件的 mid_tier 只当第一次启动时的初始值；
// TPB 的 punishment_settings（discipline_allowed_roles、discipline_limits）由 -import-tpb-punish 导进来。

import (
	"context"
	"encoding/json"
	"time"
)

// 中层配置的来源。
const (
	MidTierFromConfig = "config" // 第一次启动时从配置文件写入
	MidTierFromTPB    = "tpb"    // 从 TPB 导入
	MidTierEdited     = "edited" // 管理在 /中层配置 里改过
)

// MidTier 是一个服务器的中层配置。
type MidTier struct {
	AllowedRoles []string `json:"allowed_roles"`
	MaxTimeoutS  int64    `json:"max_timeout_s"` // 禁言上限（秒）
	MaxWarnS     int64    `json:"max_warn_s"`    // 警告上限（秒）
	Source       string   `json:"source"`
	UpdatedBy    string   `json:"updated_by,omitempty"`
	UpdatedAt    int64    `json:"updated_at,omitempty"`
}

func (m MidTier) MaxTimeout() time.Duration { return time.Duration(m.MaxTimeoutS) * time.Second }
func (m MidTier) MaxWarn() time.Duration    { return time.Duration(m.MaxWarnS) * time.Second }

// MidTierKey 中层配置在 kv 表里的键。
func MidTierKey(guildID string) string { return "midtier:" + guildID }

// DecodeMidTier 解析 kv 里的值；空串返回 nil, nil。
func DecodeMidTier(raw string) (*MidTier, error) {
	if raw == "" {
		return nil, nil
	}
	var m MidTier
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	if m.AllowedRoles == nil {
		m.AllowedRoles = []string{}
	}
	return &m, nil
}

// EncodeMidTier 写进 kv 的值。
func EncodeMidTier(m MidTier) string {
	if m.AllowedRoles == nil {
		m.AllowedRoles = []string{}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// MidTier 读一个服务器的中层配置。没存过返回 nil, nil。
func (s *Store) MidTier(ctx context.Context, guildID string) (*MidTier, error) {
	raw, err := s.Get(ctx, MidTierKey(guildID))
	if err != nil {
		return nil, err
	}
	return DecodeMidTier(raw)
}

// SaveMidTier 存一个服务器的中层配置。
func (s *Store) SaveMidTier(ctx context.Context, guildID string, m MidTier) error {
	return s.Set(ctx, MidTierKey(guildID), EncodeMidTier(m))
}

// InitMidTier 没存过才写（第一次启动时写配置文件的初始值）。返回是否写了。
func (s *Store) InitMidTier(ctx context.Context, guildID string, m MidTier) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO NOTHING`, MidTierKey(guildID), EncodeMidTier(m))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
