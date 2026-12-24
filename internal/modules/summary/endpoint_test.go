package summary

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

var testSecret = bytes.Repeat([]byte{7}, 32)

func TestSealOpen(t *testing.T) {
	box, err := seal(testSecret, "sk-abcdefghijklmn")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(box, []byte("sk-abc")) {
		t.Fatal("密文里不能有明文")
	}
	got, err := open(testSecret, box)
	if err != nil || got != "sk-abcdefghijklmn" {
		t.Fatal(got, err)
	}
	if _, err := open(bytes.Repeat([]byte{8}, 32), box); err == nil {
		t.Fatal("换了钥匙应该解不开")
	}
	if _, err := open(testSecret, box[:5]); err == nil {
		t.Fatal("截断的密文应该报错")
	}
}

func TestCheckUserURL(t *testing.T) {
	pub := net.IPv4(8, 8, 8, 8).String()
	ip := func(a, b, c, d byte) string { return "https://" + net.IPv4(a, b, c, d).String() + "/v1" }
	ok := map[string]string{
		"https://api.example.com/v1":   "https://api.example.com/v1",
		" https://api.example.com/v1/": "https://api.example.com/v1",
		"https://" + pub + "/v1":       "https://" + pub + "/v1",
		// 端口：不写、443、8443 可以
		"https://api.example.com:443/v1":  "https://api.example.com:443/v1",
		"https://api.example.com:8443/v1": "https://api.example.com:8443/v1",
		"https://" + pub + ":8443/v1":     "https://" + pub + ":8443/v1",
		"https://[2606:4700::1111]/v1":    "https://[2606:4700::1111]/v1",
	}
	for in, want := range ok {
		if got, err := checkUserURL(in); err != nil || got != want {
			t.Errorf("%q → %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"http://api.example.com/v1", "https://u:p@api.example.com/v1", "https://api.example.com/v1?key=1",
		"https://localhost/v1", "https://127.0.0.1/v1", ip(10, 0, 0, 5), ip(192, 168, 1, 1), ip(169, 254, 169, 254),
		"https://[::1]/v1", ip(100, 64, 1, 1), "https://x.internal/v1", "api.example.com", "",
		// 别的端口一律不行（否则 bot 会替人去连任意端口）
		"https://api.example.com:22/v1", "https://api.example.com:80/v1", "https://api.example.com:3000/v1",
		"https://api.example.com:0/v1", "https://api.example.com:0443/v1", "https://api.example.com:/v1",
		"https://" + pub + ":6379/v1", "https://[2606:4700::1111]:25/v1"} {
		if _, err := checkUserURL(bad); err == nil {
			t.Errorf("%q 应该被拒绝", bad)
		}
	}
}

func TestPublicClientBlocksPrivate(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, err = publicClient.Get("http://" + ln.Addr().String() + "/")
	if err == nil || !strings.Contains(err.Error(), "内网") {
		t.Fatalf("应该拒绝连本机：%v", err)
	}
	if publicClient.CheckRedirect(&http.Request{}, nil) != http.ErrUseLastResponse {
		t.Fatal("不应该跟随跳转")
	}
}

func TestSplitModelsAndHint(t *testing.T) {
	got := splitModels(" a, b，c、a\n d ,, ")
	if strings.Join(got, "|") != "a|b|c|d" {
		t.Fatal(got)
	}
	if hint("sk-1234567890abcd") != "abcd" || hint("short") != "****" {
		t.Fatal(hint("sk-1234567890abcd"), hint("short"))
	}
}

// DC 里设置过就优先用库里的，清掉以后退回配置；没有钥匙时给提示。
func TestResolve(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ps := storeFor(st.DB())
	if err := ps.init(); err != nil {
		t.Fatal(err)
	}
	rt := &core.Runtime{Store: st, Cfg: &config.Config{Summary: config.Summary{BaseURL: "https://cfg.example/v1", Model: "cfg-m"}}}
	m := &Module{key: fakeKey, secret: testSecret}

	ep, why := m.resolve(ctx, rt, "g", "")
	if why != "" || ep.FromDB || ep.BaseURL != "https://cfg.example/v1" || ep.Key != fakeKey {
		t.Fatal(ep, why)
	}
	box, _ := seal(testSecret, "sk-proposal-000011112222")
	if err := ps.putEndpoint(ctx, "g", endpointRow{BaseURL: "https://p.example/v1", Model: "pm", Models: []string{"pm", "pm2"},
		KeyEnc: box, KeyHint: "2222", UpdatedBy: "u", UpdatedAt: "2026-12-03T00:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	ep, why = m.resolve(ctx, rt, "g", "")
	if why != "" || !ep.FromDB || ep.Key != "sk-proposal-000011112222" || ep.Model != "pm" || len(ep.Models) != 2 {
		t.Fatal(ep, why)
	}
	if precheck(ep, why, "other") == "" || precheck(ep, why, "pm2") != "" {
		t.Fatal("模型列表检查不对")
	}
	// 别的服务器不受影响
	if ep, _ := m.resolve(ctx, rt, "g2", ""); ep.FromDB {
		t.Fatal("别的服务器不该用到")
	}
	// 没有钥匙：解不开，给提示
	m2 := &Module{key: fakeKey}
	if _, why := m2.resolve(ctx, rt, "g", ""); !strings.Contains(why, "set-summary-secret.sh") {
		t.Fatal(why)
	}
	if ok, err := ps.deleteEndpoint(ctx, "g"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ep, _ := m.resolve(ctx, rt, "g", ""); ep.FromDB {
		t.Fatal("清除后应该退回配置")
	}
	// 配置也没有、DC 也没设置
	rt.Cfg.Summary = config.Summary{}
	if _, why := m.resolve(ctx, rt, "g", ""); why != notConfiguredText {
		t.Fatal(why)
	}
}

func TestResolveUserEndpoint(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ps := storeFor(st.DB())
	if err := ps.init(); err != nil {
		t.Fatal(err)
	}
	rt := &core.Runtime{Store: st, Cfg: &config.Config{Summary: config.Summary{BaseURL: "https://cfg.example/v1", Model: "cfg-m"}}}
	m := &Module{key: fakeKey, secret: testSecret, now: func() time.Time { return time.Unix(0, 0) }}

	// 本服务器共用的
	gbox, _ := seal(testSecret, "sk-guild-000011112222")
	if err := ps.putEndpoint(ctx, "g", endpointRow{BaseURL: "https://g.example/v1", Model: "gm", KeyEnc: gbox, KeyHint: "2222",
		UpdatedBy: "x", UpdatedAt: "2026-12-14T00:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	// u1 自己填了
	r, msg := m.buildUserRow(ctx, ps, "u1", map[string]string{fURL: "https://mine.example/v1/", fKey: "Bearer sk-mine-aaaabbbbcccc", fDefModel: "mm", fModels: "mm, mm2"})
	if msg != "" || !r.keyChanged || r.KeyHint != "cccc" {
		t.Fatal(msg, r)
	}
	if bytes.Contains(r.KeyEnc, []byte("sk-mine")) {
		t.Fatal("密文里不能有明文")
	}
	if err := ps.putUserEndpoint(ctx, "u1", r.endpointRow); err != nil {
		t.Fatal(err)
	}
	ep, why := m.resolve(ctx, rt, "g", "u1")
	if why != "" || ep.Source != srcUser || !ep.FromDB || ep.Key != "sk-mine-aaaabbbbcccc" || ep.BaseURL != "https://mine.example/v1" || ep.Model != "mm" {
		t.Fatal(ep, why)
	}
	// 跟着人走：别的服务器也用自己的
	if ep, _ := m.resolve(ctx, rt, "g2", "u1"); ep.Source != srcUser {
		t.Fatal("换服务器也该用自己的", ep.Source)
	}
	// 别人还是用本服务器共用的
	ep, why = m.resolve(ctx, rt, "g", "u2")
	if why != "" || ep.Source != srcGuild || ep.Key != "sk-guild-000011112222" {
		t.Fatal(ep, why)
	}
	// 留空密钥＝不改
	r2, msg := m.buildUserRow(ctx, ps, "u1", map[string]string{fURL: "https://mine2.example/v1", fKey: "", fDefModel: "mm3"})
	if msg != "" || r2.keyChanged || !bytes.Equal(r2.KeyEnc, r.KeyEnc) {
		t.Fatal(msg)
	}
	// 第一次必须填密钥、地址要过检查
	if _, msg := m.buildUserRow(ctx, ps, "u3", map[string]string{fURL: "https://a.example/v1", fDefModel: "m"}); msg == "" {
		t.Fatal("第一次没填密钥应该拒绝")
	}
	if _, msg := m.buildUserRow(ctx, ps, "u3", map[string]string{fURL: "https://127.0.0.1/v1", fKey: "sk-xxxxxxxxxxxxxx", fDefModel: "m"}); msg == "" {
		t.Fatal("内网地址应该拒绝")
	}
	// 别人的密文挪过来解不开（用户 ID 绑在加密里）
	if err := ps.putUserEndpoint(ctx, "u2", r.endpointRow); err != nil {
		t.Fatal(err)
	}
	if _, why := m.resolve(ctx, rt, "g", "u2"); !strings.Contains(why, "重新填") {
		t.Fatal("挪来的密文应该解不开", why)
	}
	// 共用接口的密文也不能当个人的用
	if _, err := openAAD(testSecret, gbox, userAAD("u1")); err == nil {
		t.Fatal("共用密文不该能当个人密文解开")
	}
	// 清除后退回共用
	if ok, err := ps.deleteUserEndpoint(ctx, "u1"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ep, _ := m.resolve(ctx, rt, "g", "u1"); ep.Source != srcGuild {
		t.Fatal("清除后应该用共用的", ep.Source)
	}
}

func TestSameHost(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"https://api.example.com/v1", "https://api.example.com/v2", true},
		{"https://api.example.com/v1", "https://API.example.com/v1", true},
		{"https://api.example.com/v1", "https://api.example.com:8443/v1", false},
		{"https://api.example.com/v1", "https://api.example.com.evil.test/v1", false},
		{"https://api.example.com/v1", "https://evil.test/api.example.com/v1", false},
		{"", "https://api.example.com/v1", false},
	} {
		if got := sameHost(c.a, c.b); got != c.want {
			t.Errorf("sameHost(%q, %q) = %v，应为 %v", c.a, c.b, got, c.want)
		}
	}
}

func TestBlockedIPReserved(t *testing.T) {
	v4 := func(a, b, c, d byte) net.IP { return net.IPv4(a, b, c, d) }
	for _, ip := range []net.IP{v4(192, 0, 0, 8), v4(198, 18, 0, 1), v4(198, 19, 255, 255), v4(240, 0, 0, 1),
		net.ParseIP("64:ff9b::a00:1"), net.ParseIP("64:ff9b:1::1"), v4(127, 0, 0, 1), v4(10, 0, 0, 1), v4(100, 64, 0, 1)} {
		if !blockedIP(ip) {
			t.Errorf("%s 应该被拦", ip)
		}
	}
	for _, ip := range []net.IP{v4(1, 1, 1, 1), v4(198, 17, 255, 255), v4(198, 20, 0, 1), net.ParseIP("2606:4700::1111")} {
		if blockedIP(ip) {
			t.Errorf("%s 不该被拦", ip)
		}
	}
}
