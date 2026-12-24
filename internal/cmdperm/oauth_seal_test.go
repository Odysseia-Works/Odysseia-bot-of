package cmdperm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type memKV map[string]string

func (m memKV) Get(_ context.Context, k string) (string, error) { return m[k], nil }
func (m memKV) Set(_ context.Context, k, v string) error        { m[k] = v; return nil }

func TestTokenStoredEncrypted(t *testing.T) {
	kv := memKV{}
	o := &OAuth{ClientID: "1", Secret: "app-secret", KV: kv}
	tok := &Token{Access: "ACCESS-VALUE", Refresh: "REFRESH-VALUE", Expires: time.Now().Add(48 * time.Hour), Source: "code"}
	if err := o.save(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	raw := kv[kvToken]
	if !strings.HasPrefix(raw, encPrefix) || strings.Contains(raw, "ACCESS-VALUE") || strings.Contains(raw, "REFRESH-VALUE") {
		t.Fatalf("库里不该有明文授权：%q", raw)
	}
	if got := o.decode(raw); got.Access != tok.Access || got.Refresh != tok.Refresh || got.Source != "code" {
		t.Fatalf("解出来不对：%+v", got)
	}
	// 应用密钥换过：解不开，当作没有授权
	other := &OAuth{ClientID: "1", Secret: "another-secret", KV: kv}
	if got := other.decode(raw); got.Access != "" || got.Refresh != "" {
		t.Fatalf("换了应用密钥不该解得开：%+v", got)
	}
	// 被改过的密文、乱七八糟的内容：当作没有授权，不报错
	for _, bad := range []string{encPrefix + "!!!", encPrefix + "AAAA", raw[:len(raw)-4] + "AAAA"} {
		if got := o.decode(bad); got.Access != "" {
			t.Fatalf("%q 不该解出授权", bad)
		}
	}
}

func TestLegacyPlainTokenStillReadAndConverted(t *testing.T) {
	old := Token{Access: "OLD-ACCESS", Refresh: "OLD-REFRESH", Expires: time.Now().Add(48 * time.Hour), Source: "code"}
	b, _ := json.Marshal(old)
	kv := memKV{kvToken: string(b)}
	o := &OAuth{ClientID: "1", Secret: "app-secret", KV: kv}
	got := o.decode(kv[kvToken])
	if got.Access != "OLD-ACCESS" || got.Refresh != "OLD-REFRESH" {
		t.Fatalf("旧明文要照常读：%+v", got)
	}
	if err := o.save(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(kv[kvToken], "OLD-ACCESS") {
		t.Fatal("再保存后应转成密文")
	}
}

func TestSaveWithoutSecretRefuses(t *testing.T) {
	o := &OAuth{ClientID: "1", KV: memKV{}}
	if err := o.save(context.Background(), &Token{Access: "x", Source: "code"}); err == nil {
		t.Fatal("没有应用密钥时不该明文保存")
	}
}
