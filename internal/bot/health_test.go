package bot

import (
	"testing"
	"time"
)

func TestGatewayWatch(t *testing.T) {
	var g gatewayWatch
	now := time.Unix(1000, 0)
	if d := g.downFor(now); d != 0 {
		t.Fatalf("连着时 downFor=%v", d)
	}
	g.down(now)
	g.down(now.Add(time.Minute)) // 再次断开不刷新起点
	if d := g.downFor(now.Add(11 * time.Minute)); d != 11*time.Minute {
		t.Fatalf("downFor=%v，想要 11m", d)
	}
	g.up()
	if d := g.downFor(now.Add(time.Hour)); d != 0 {
		t.Fatalf("重连后 downFor=%v", d)
	}
}

func TestVersionNotEmpty(t *testing.T) {
	if Version() == "" {
		t.Fatal("Version 为空")
	}
}
