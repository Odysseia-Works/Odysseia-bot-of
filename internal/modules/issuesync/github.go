package issuesync

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHub 用 GitHub App 登录：App 私钥签一个 10 分钟的 JWT，换各个安装（组织）的 1 小时令牌。
// 只用 REST（建 issue、评论、改正文、查关掉的、上传图片）和一个 GraphQL（把 issue 搬到另一个仓库）。

// 两个 App：主 App 只有 Issues 读写（装在 targets 的仓库上）；存图 App 只有 Contents 读写，只装在图片仓库。
// App 的权限对它装的每个仓库都一样，要是一个 App 同时有 Contents 写，它就能往 web 推代码（web 合进 main 就上线），所以分开。
type appCreds struct {
	EnvID, EnvKeyFile, Cred string
}

var (
	mainApp   = appCreds{EnvID: "GITHUB_APP_ID", EnvKeyFile: "GITHUB_APP_KEY_FILE", Cred: "github_app_key"}
	assetsApp = appCreds{EnvID: "GITHUB_ASSETS_APP_ID", EnvKeyFile: "GITHUB_ASSETS_APP_KEY_FILE", Cred: "github_assets_app_key"}
)

const (
	EnvAppID = "GITHUB_APP_ID"

	apiBase = "https://api.github.com"
)

// loadAppCreds 读 App ID 和私钥（systemd 凭据优先，其次环境变量指的文件）。没配返回空。
func loadAppCreds(c appCreds) (appID string, key *rsa.PrivateKey, err error) {
	appID = strings.TrimSpace(os.Getenv(c.EnvID))
	var pemBytes []byte
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" {
		if b, e := os.ReadFile(filepath.Join(dir, c.Cred)); e == nil {
			pemBytes = b
		}
	}
	if pemBytes == nil {
		if f := strings.TrimSpace(os.Getenv(c.EnvKeyFile)); f != "" {
			b, e := os.ReadFile(f)
			if e != nil {
				return appID, nil, fmt.Errorf("读 %s 失败：%w", c.EnvKeyFile, e)
			}
			pemBytes = b
		}
	}
	if appID == "" || pemBytes == nil {
		return appID, nil, nil
	}
	key, err = parseRSAKey(pemBytes)
	return appID, key, err
}

func parseRSAKey(b []byte) (*rsa.PrivateKey, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("私钥不是 PEM 格式")
	}
	if k, err := x509.ParsePKCS1PrivateKey(blk.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("私钥解析失败：%w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("私钥不是 RSA")
	}
	return rk, nil
}

// appJWT 签 App 的 JWT（RS256）。
func appJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(), // 允许时钟差
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": appID,
	})
	signing := head + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// ghClient 是 GitHub 接口。owner 不同（组织）用不同的安装令牌。
type ghClient struct {
	appID string
	key   *rsa.PrivateKey
	http  *http.Client
	base  string
	now   func() time.Time

	mu     sync.Mutex
	inst   map[string]int64 // owner（小写）→ 安装 ID
	tokens map[int64]instToken
}

type instToken struct {
	token string
	exp   time.Time
}

func newGH(appID string, key *rsa.PrivateKey) *ghClient {
	return &ghClient{appID: appID, key: key, http: &http.Client{Timeout: 60 * time.Second}, base: apiBase, now: time.Now,
		inst: map[string]int64{}, tokens: map[int64]instToken{}}
}

// ghError 是 GitHub 返回的非 2xx。
type ghError struct {
	Status int
	Body   string
}

func (e *ghError) Error() string {
	b := e.Body
	if len(b) > 300 {
		b = b[:300]
	}
	return fmt.Sprintf("GitHub %d：%s", e.Status, b)
}

func isStatus(err error, code int) bool {
	var ge *ghError
	return errors.As(err, &ge) && ge.Status == code
}

func (g *ghClient) do(ctx context.Context, method, path, auth string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "odysseia-bot-issuesync")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", auth)
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		return &ghError{Status: resp.StatusCode, Body: string(data)}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// token 拿 owner 这个组织的安装令牌（缓存到过期前 5 分钟）。
func (g *ghClient) token(ctx context.Context, owner, repo string) (string, error) {
	lo := strings.ToLower(owner)
	g.mu.Lock()
	id, ok := g.inst[lo]
	if ok {
		if t, ok := g.tokens[id]; ok && g.now().Before(t.exp.Add(-5*time.Minute)) {
			g.mu.Unlock()
			return t.token, nil
		}
	}
	g.mu.Unlock()
	jwt, err := appJWT(g.appID, g.key, g.now())
	if err != nil {
		return "", err
	}
	if !ok {
		var inst struct {
			ID int64 `json:"id"`
		}
		if err := g.do(ctx, "GET", "/repos/"+owner+"/"+repo+"/installation", "Bearer "+jwt, nil, &inst); err != nil {
			return "", fmt.Errorf("找 App 安装失败（App 装到 %s 了吗）：%w", owner, err)
		}
		id = inst.ID
	}
	var tok struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := g.do(ctx, "POST", "/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", "Bearer "+jwt, map[string]any{}, &tok); err != nil {
		return "", fmt.Errorf("换安装令牌失败：%w", err)
	}
	g.mu.Lock()
	g.inst[lo] = id
	g.tokens[id] = instToken{token: tok.Token, exp: tok.ExpiresAt}
	g.mu.Unlock()
	return tok.Token, nil
}

// repoCall 用 repo（owner/name）所属组织的令牌调接口。
func (g *ghClient) repoCall(ctx context.Context, repo, method, path string, in, out any) error {
	owner, name, _ := strings.Cut(repo, "/")
	tok, err := g.token(ctx, owner, name)
	if err != nil {
		return err
	}
	return g.do(ctx, method, path, "token "+tok, in, out)
}

type ghIssue struct {
	Number      int       `json:"number"`
	NodeID      string    `json:"node_id"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	StateReason string    `json:"state_reason"`
	HTMLURL     string    `json:"html_url"`
	ClosedAt    time.Time `json:"closed_at"`
	PullRequest *struct{} `json:"pull_request"`
}

func (g *ghClient) createIssue(ctx context.Context, repo, title, body string, labels []string) (ghIssue, error) {
	var out ghIssue
	err := g.repoCall(ctx, repo, "POST", "/repos/"+repo+"/issues", map[string]any{"title": title, "body": body, "labels": labels}, &out)
	return out, err
}

func (g *ghClient) getIssue(ctx context.Context, repo string, n int) (ghIssue, error) {
	var out ghIssue
	err := g.repoCall(ctx, repo, "GET", fmt.Sprintf("/repos/%s/issues/%d", repo, n), nil, &out)
	return out, err
}

func (g *ghClient) updateIssue(ctx context.Context, repo string, n int, fields map[string]any) error {
	return g.repoCall(ctx, repo, "PATCH", fmt.Sprintf("/repos/%s/issues/%d", repo, n), fields, nil)
}

func (g *ghClient) comment(ctx context.Context, repo string, n int, body string) error {
	return g.repoCall(ctx, repo, "POST", fmt.Sprintf("/repos/%s/issues/%d/comments", repo, n), map[string]any{"body": body}, nil)
}

type ghComment struct {
	Body string `json:"body"`
	User struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
}

// lastHumanComment 最后一条不是 bot 写的评论（关成「不做」时当理由）。
func (g *ghClient) lastHumanComment(ctx context.Context, repo string, n int) (string, error) {
	var list []ghComment
	if err := g.repoCall(ctx, repo, "GET", fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", repo, n), nil, &list); err != nil {
		return "", err
	}
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].User.Type != "Bot" && !strings.Contains(list[i].Body, syncMarker) {
			return list[i].Body, nil
		}
	}
	return "", nil
}

// issuesSince 带标签、since 以后有更新的 issue（不含 PR）。state 是 open / closed。
func (g *ghClient) issuesSince(ctx context.Context, repo, label, state string, since time.Time) ([]ghIssue, error) {
	var all []ghIssue
	for page := 1; page <= 10; page++ {
		q := url.Values{}
		q.Set("state", state)
		q.Set("labels", label)
		q.Set("since", since.UTC().Format(time.RFC3339))
		q.Set("per_page", "100")
		q.Set("page", strconv.Itoa(page))
		var list []ghIssue
		if err := g.repoCall(ctx, repo, "GET", "/repos/"+repo+"/issues?"+q.Encode(), nil, &list); err != nil {
			return all, err
		}
		for _, it := range list {
			if it.PullRequest == nil {
				all = append(all, it)
			}
		}
		if len(list) < 100 {
			break
		}
	}
	return all, nil
}

// fixPRs 引用过这个 issue、已经合并的 PR（「仓库#号」形式，同仓库的只写「#号」）。
func (g *ghClient) fixPRs(ctx context.Context, repo string, n int) ([]string, error) {
	var events []struct {
		Event  string `json:"event"`
		Source struct {
			Issue struct {
				Number      int `json:"number"`
				PullRequest *struct {
					MergedAt *time.Time `json:"merged_at"`
				} `json:"pull_request"`
				Repository struct {
					FullName string `json:"full_name"`
				} `json:"repository"`
			} `json:"issue"`
		} `json:"source"`
	}
	if err := g.repoCall(ctx, repo, "GET", fmt.Sprintf("/repos/%s/issues/%d/timeline?per_page=100", repo, n), nil, &events); err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range events {
		if e.Event != "cross-referenced" {
			continue
		}
		is := e.Source.Issue
		if is.PullRequest == nil || is.PullRequest.MergedAt == nil {
			continue
		}
		ref := shortRepo(is.Repository.FullName) + " PR #" + strconv.Itoa(is.Number)
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out, nil
}

func shortRepo(full string) string {
	_, name, ok := strings.Cut(full, "/")
	if !ok {
		return full
	}
	return name
}

// putFile 往仓库写一个文件（已存在就当成功）。返回能在 issue 里显示的地址。
func (g *ghClient) putFile(ctx context.Context, repo, path string, data []byte, msg string) (string, error) {
	esc := escapePath(path)
	err := g.repoCall(ctx, repo, "PUT", "/repos/"+repo+"/contents/"+esc, map[string]any{
		"message": msg,
		"content": base64.StdEncoding.EncodeToString(data),
	}, nil)
	if err != nil && !isStatus(err, 422) { // 422＝同名文件已经有了（重试时会碰到）
		return "", err
	}
	return "https://github.com/" + repo + "/blob/HEAD/" + esc + "?raw=true", nil
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// repoNodeID 仓库的 GraphQL ID（搬 issue 用）。
func (g *ghClient) repoNodeID(ctx context.Context, repo string) (string, error) {
	var out struct {
		NodeID string `json:"node_id"`
	}
	err := g.repoCall(ctx, repo, "GET", "/repos/"+repo, nil, &out)
	return out.NodeID, err
}

// transfer 把 issue 搬到另一个仓库（同一个组织），返回新编号。
func (g *ghClient) transfer(ctx context.Context, fromRepo, issueNodeID, toRepo string) (int, string, error) {
	toID, err := g.repoNodeID(ctx, toRepo)
	if err != nil {
		return 0, "", err
	}
	q := map[string]any{
		"query":     `mutation($i:ID!,$r:ID!){transferIssue(input:{issueId:$i,repositoryId:$r,createLabelsIfMissing:true}){issue{number id url}}}`,
		"variables": map[string]any{"i": issueNodeID, "r": toID},
	}
	var out struct {
		Data struct {
			TransferIssue struct {
				Issue struct {
					Number int    `json:"number"`
					ID     string `json:"id"`
				} `json:"issue"`
			} `json:"transferIssue"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := g.repoCall(ctx, fromRepo, "POST", "/graphql", q, &out); err != nil {
		return 0, "", err
	}
	if len(out.Errors) > 0 {
		return 0, "", errors.New("GitHub：" + out.Errors[0].Message)
	}
	is := out.Data.TransferIssue.Issue
	if is.Number == 0 {
		return 0, "", errors.New("GitHub 没返回新编号")
	}
	return is.Number, is.ID, nil
}
