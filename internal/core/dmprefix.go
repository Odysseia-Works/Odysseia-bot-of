package core

import "sync"

var (
	dmMu       sync.RWMutex
	dmPrefixes []string
)

// AllowDMComponent 登记一个会发到私信里的按钮前缀（custom_id 开头）。
// 私信里点的按钮没有 GuildID、没有 Member，处理它的模块要自己用 i.User 认人；没登记的按钮在私信里一律不理。
// 在 init 或模块创建时调用。
func AllowDMComponent(prefix string) {
	dmMu.Lock()
	defer dmMu.Unlock()
	dmPrefixes = append(dmPrefixes, prefix)
}

// DMComponentPrefixes 已登记的私信按钮前缀。
func DMComponentPrefixes() []string {
	dmMu.RLock()
	defer dmMu.RUnlock()
	return append([]string(nil), dmPrefixes...)
}
