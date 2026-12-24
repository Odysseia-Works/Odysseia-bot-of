package core

import (
	"testing"
	"time"
)

func TestThrottle(t *testing.T) {
	now := time.Unix(1000, 0)
	th := NewThrottle(3, time.Second)
	th.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if !th.Allow("a") {
			t.Fatalf("第 %d 次应该放行", i+1)
		}
	}
	if th.Allow("a") {
		t.Fatal("用完了应该拦")
	}
	if !th.Allow("b") {
		t.Fatal("别人不受影响")
	}
	now = now.Add(2 * time.Second)
	if !th.Allow("a") || !th.Allow("a") || th.Allow("a") {
		t.Fatal("过 2 秒应该正好补 2 个")
	}
	now = now.Add(time.Hour)
	for i := 0; i < 3; i++ {
		if !th.Allow("a") {
			t.Fatal("攒满不超过 burst")
		}
	}
	if th.Allow("a") {
		t.Fatal("攒满不超过 burst")
	}
}

func TestDeniedGate(t *testing.T) {
	now := time.Unix(1000, 0)
	g := newDeniedGate(5 * time.Minute)
	g.now = func() time.Time { return now }
	if emit, n := g.pass("u:k"); !emit || n != 0 {
		t.Fatal("第一次要发")
	}
	for i := 0; i < 4; i++ {
		if emit, _ := g.pass("u:k"); emit {
			t.Fatal("5 分钟内不再发")
		}
	}
	if emit, _ := g.pass("u:other"); !emit {
		t.Fatal("别的操作不受影响")
	}
	now = now.Add(6 * time.Minute)
	if emit, n := g.pass("u:k"); !emit || n != 4 {
		t.Fatalf("过了 5 分钟要发，并带上压下的 4 次，得到 %v %d", emit, n)
	}
}
