package core

import (
	"sync"
	"time"
)

// Throttle 按键的令牌桶：每个键最多攒 burst 个，每 refill 补一个。进程内，重启清零。
// 给「谁都能点、点了就有成本」的入口挡连点和脚本。
type Throttle struct {
	mu     sync.Mutex
	burst  float64
	refill time.Duration
	m      map[string]*throttleEntry
	now    func() time.Time
}

type throttleEntry struct {
	tokens float64
	at     time.Time
}

func NewThrottle(burst int, refill time.Duration) *Throttle {
	return &Throttle{burst: float64(burst), refill: refill, m: map[string]*throttleEntry{}, now: time.Now}
}

// Allow 取一个令牌；没有了返回 false。
func (t *Throttle) Allow(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	e := t.m[key]
	if e == nil {
		if len(t.m) >= 20000 {
			t.sweep(now)
		}
		e = &throttleEntry{tokens: t.burst, at: now}
		t.m[key] = e
	} else {
		e.tokens += float64(now.Sub(e.at)) / float64(t.refill)
		if e.tokens > t.burst {
			e.tokens = t.burst
		}
		e.at = now
	}
	if e.tokens < 1 {
		return false
	}
	e.tokens--
	return true
}

// sweep 丢掉已经攒满的键（等于没记）。调用方持锁。
func (t *Throttle) sweep(now time.Time) {
	full := time.Duration(t.burst * float64(t.refill))
	for k, e := range t.m {
		if now.Sub(e.at) >= full {
			delete(t.m, k)
		}
	}
}

// deniedGate 同一个人同一种操作被拒，一段时间里只往监控室发一条，其余的攒着数，下一条一起报。
type deniedGate struct {
	mu   sync.Mutex
	m    map[string]*deniedEntry
	hold time.Duration
	now  func() time.Time
}

type deniedEntry struct {
	at      time.Time
	skipped int
}

func newDeniedGate(hold time.Duration) *deniedGate {
	return &deniedGate{m: map[string]*deniedEntry{}, hold: hold, now: time.Now}
}

// pass 这次发不发；发的话 skipped 是上次发完以后压下没发的次数。
func (g *deniedGate) pass(key string) (emit bool, skipped int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	e := g.m[key]
	if e == nil {
		if len(g.m) >= 20000 {
			for k, x := range g.m {
				if now.Sub(x.at) >= g.hold {
					delete(g.m, k)
				}
			}
		}
		g.m[key] = &deniedEntry{at: now}
		return true, 0
	}
	if now.Sub(e.at) < g.hold {
		e.skipped++
		return false, 0
	}
	skipped = e.skipped
	e.at, e.skipped = now, 0
	return true, skipped
}
