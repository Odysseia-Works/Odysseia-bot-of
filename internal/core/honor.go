package core

import (
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// 荣誉身份组：名单存在 kv 表里，没存过就用配置文件 honor_roles 当初始值。
// 荣誉组成员不能自己退出；管理组不能用 bot 给、摘，也不能改它的领取规则，只有能力表里有 honor_manage 的人（admin）可以。
// 走正常申请、投票拿到荣誉组不受影响。

// HonorKey 荣誉组名单在 kv 表里的键。
const HonorKey = "honor_roles"

// ActHonor 能力表里管理荣誉组的动作名。
const ActHonor = "honor_manage"

var honorCache struct {
	sync.RWMutex
	loaded bool
	ids    []string
}

// HonorRoles 现在的荣誉组名单。
func (rt *Runtime) HonorRoles(ctx context.Context) []string {
	honorCache.RLock()
	if honorCache.loaded {
		out := slices.Clone(honorCache.ids)
		honorCache.RUnlock()
		return out
	}
	honorCache.RUnlock()
	ids := rt.Cfg.HonorRoles
	if rt.Store != nil {
		if v, err := rt.Store.Get(ctx, HonorKey); err == nil && v != "" {
			var got []string
			if json.Unmarshal([]byte(v), &got) == nil {
				ids = got
			}
		} else if err != nil {
			return slices.Clone(ids) // 读库失败：先用配置的，下次再读
		}
	}
	honorCache.Lock()
	honorCache.loaded, honorCache.ids = true, slices.Clone(ids)
	honorCache.Unlock()
	return slices.Clone(ids)
}

// IsHonor 这个组是不是荣誉组。
func (rt *Runtime) IsHonor(ctx context.Context, roleID string) bool {
	return roleID != "" && slices.Contains(rt.HonorRoles(ctx), roleID)
}

// SetHonorRoles 改荣誉组名单（存库、更新缓存）。
func (rt *Runtime) SetHonorRoles(ctx context.Context, ids []string) error {
	b, _ := json.Marshal(ids)
	if err := rt.Store.Set(ctx, HonorKey, string(b)); err != nil {
		return err
	}
	honorCache.Lock()
	honorCache.loaded, honorCache.ids = true, slices.Clone(ids)
	honorCache.Unlock()
	return nil
}

// HonorAdmin 这个人能不能动荣誉组（能力表里有 honor_manage，或超管）。
func (rt *Runtime) HonorAdmin(actor policy.Subject) bool {
	return rt.Policy.Can(actor, ActHonor) || rt.Cfg.IsSuper(actor.UserID)
}

// HonorDenied 动荣誉组被拒时给人看的话；能动返回空串。
func (rt *Runtime) HonorDenied(ctx context.Context, actor policy.Subject, roleID string) string {
	if !rt.IsHonor(ctx, roleID) || rt.HonorAdmin(actor) {
		return ""
	}
	return "<@&" + roleID + "> 是荣誉身份组，只有 admin 能用 bot 给、摘或修改它的设置。"
}

// resetHonorCache 测试用。
func resetHonorCache() {
	honorCache.Lock()
	honorCache.loaded, honorCache.ids = false, nil
	honorCache.Unlock()
}
