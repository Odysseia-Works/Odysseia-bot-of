// Package worksource 是「作品条件」的来源：申请身份组时填作品链接，由来源判断作品是不是本人的、达没达标。
//
// 现在只有 Discord 论坛帖子（discord_forum，实现在 internal/modules/creator），以后要加别的平台
// （比如作品站），实现 Source 并在 init 里 Register 就行，领取流程不用改。
package worksource

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// Work 是检查过的一份作品。
type Work struct {
	Link      string
	Title     string
	Place     string // 作品在哪（服务器名 / 平台名）
	CreatedAt time.Time
	Reactions int // 现在的不重复反应（或点赞）数
	Required  int
	// 下面三项是 Discord 论坛帖子才有的，写进创作者审核记录
	SourceGuildID string
	ForumID       string
	ThreadID      string
	// Passed 达标时给申请人看的说明（不含发身份组的结果）
	Passed string
}

// Source 是一种作品来源。
type Source interface {
	// Check 检查 userID 提交的作品链接。达标返回 deny 为空；否则 deny 是给申请人看的原因。
	Check(ctx context.Context, rt *core.Runtime, userID, link string, spec *config.ApplyCreator, now time.Time) (w Work, deny string)
	// Verify 发身份组前再实时确认一次作品还在、还是本人的。没问题返回空串。
	Verify(ctx context.Context, rt *core.Runtime, userID string, w Work) string
}

var (
	mu      sync.RWMutex
	sources = map[string]Source{}
)

// Register 登记一种来源（在 init 里调用）。
func Register(name string, s Source) {
	mu.Lock()
	defer mu.Unlock()
	sources[name] = s
}

// Get 按名字取来源。
func Get(name string) (Source, bool) {
	mu.RLock()
	defer mu.RUnlock()
	s, ok := sources[name]
	return s, ok
}

// Names 已登记的来源名。
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(sources))
	for k := range sources {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
