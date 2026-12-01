package cmdperm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Scope 只要这一项：改指令的可见范围。
const Scope = "applications.commands.permissions.update"

// RedirectURI 默认的授权回跳地址。VPS 不开端口，这个地址打不开没关系，
// 只要把浏览器地址栏里的整个网址复制回来就行。要在开发者后台 OAuth2 → Redirects 里加上它。
// 应用不在自己名下、加不了时，用环境变量 DISCORD_OAUTH_REDIRECT_URI 改成后台已登记的地址
// （见 OAuth.Redirect）。
const RedirectURI = "http://localhost:53682/callback"

const tokenURL = "https://discord.com/api/v10/oauth2/token"

// KV 是存授权的地方（数据库的 kv 表）。
type KV interface {
	Get(ctx context.Context, k string) (string, error)
	Set(ctx context.Context, k, v string) error
}

const kvToken = "cmdperm.oauth"

// Token 存在数据库里的授权。
type Token struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh,omitempty"`
	Expires time.Time `json:"expires"`
	Source  string    `json:"source"` // code
}

// OAuth 管授权的获取和续期。
type OAuth struct {
	ClientID, Secret string
	Redirect         string // 空=RedirectURI；授权链接和换授权码必须用同一个
	KV               KV
	HTTP             *http.Client
}

func (o *OAuth) redirect() string {
	if o.Redirect != "" {
		return o.Redirect
	}
	return RedirectURI
}

var ErrNoAuth = errors.New("还没有授权")

// AuthURL 给服务器所有者点的授权链接。
func (o *OAuth) AuthURL(guildID string) string {
	q := url.Values{}
	q.Set("client_id", o.ClientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", o.redirect())
	q.Set("scope", Scope)
	q.Set("prompt", "consent")
	if guildID != "" {
		q.Set("guild_id", guildID)
	}
	return "https://discord.com/oauth2/authorize?" + q.Encode()
}

// ParseCode 接受整个回跳网址或者单独的 code。
func ParseCode(s string) string {
	s = strings.TrimSpace(s)
	if u, err := url.Parse(s); err == nil && u.Query().Get("code") != "" {
		return u.Query().Get("code")
	}
	return s
}

// Exchange 用授权码换授权并存起来。
func (o *OAuth) Exchange(ctx context.Context, code string) error {
	v := url.Values{}
	v.Set("grant_type", "authorization_code")
	v.Set("code", ParseCode(code))
	v.Set("redirect_uri", o.redirect())
	t, err := o.request(ctx, v)
	if err != nil {
		return err
	}
	t.Source = "code"
	return o.save(ctx, t)
}

// AccessToken 返回能用的授权，快过期就续期。
func (o *OAuth) AccessToken(ctx context.Context) (string, error) {
	if o.Secret == "" {
		return "", fmt.Errorf("%w：没有设置 DISCORD_CLIENT_SECRET", ErrNoAuth)
	}
	raw, err := o.KV.Get(ctx, kvToken)
	if err != nil {
		return "", err
	}
	var t Token
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &t)
	}
	if t.Source != "code" {
		t = Token{} // 旧版存过 client_credentials 的授权，不能用
	}
	if t.Access != "" && time.Until(t.Expires) > time.Hour {
		return t.Access, nil
	}
	if t.Refresh != "" {
		v := url.Values{}
		v.Set("grant_type", "refresh_token")
		v.Set("refresh_token", t.Refresh)
		nt, err := o.request(ctx, v)
		if err != nil {
			return "", fmt.Errorf("续期授权失败（可能被取消了，要重新授权）：%w", err)
		}
		nt.Source = "code"
		if nt.Refresh == "" {
			nt.Refresh = t.Refresh
		}
		return nt.Access, o.save(ctx, nt)
	}
	// 不用 client_credentials：那样拿到的授权代表「应用的创建者」，他不一定是服务器管理员，
	// 会得到 403。一律要服主（或有管理服务器、管理身份组权限的人）点授权链接。
	return "", fmt.Errorf("%w：请用服主账号授权一次（在服务器上运行 sudo /opt/odysseia-bot/src/deploy/auth.sh）", ErrNoAuth)
}

func (o *OAuth) save(ctx context.Context, t *Token) error {
	b, _ := json.Marshal(t)
	return o.KV.Set(ctx, kvToken, string(b))
}

// Forget 删掉存着的授权（比如同步时 Discord 说授权无效）。
func (o *OAuth) Forget(ctx context.Context) error { return o.KV.Set(ctx, kvToken, "") }

func (o *OAuth) request(ctx context.Context, v url.Values) (*Token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(v.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(o.ClientID, o.Secret)
	c := o.HTTP
	if c == nil {
		c = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		// 错误内容里不会有密钥，只有 error / error_description
		return nil, fmt.Errorf("Discord 返回 %d：%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var r struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, err
	}
	if r.AccessToken == "" {
		return nil, errors.New("Discord 没给授权")
	}
	if !strings.Contains(r.Scope, Scope) {
		return nil, fmt.Errorf("授权里没有 %s（拿到的是 %q）", Scope, r.Scope)
	}
	return &Token{Access: r.AccessToken, Refresh: r.RefreshToken, Expires: time.Now().Add(time.Duration(r.ExpiresIn) * time.Second)}, nil
}
