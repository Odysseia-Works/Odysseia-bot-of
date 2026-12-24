package election

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// 候选池有两个来源：
//  1. 候选池 API（首选）：GET {base}/v1/continuous/approved?guild_id=&config_id=&field_name=&limit=，Bearer Token。
//  2. 回退：在旧募选 bot 发名单的频道里运行导入，解析最近 50 条消息里最新的一份名单 embed。

// 环境变量。Token 只从环境变量读。
const (
	envAPIToken = "ELECTION_APPROVED_API_TOKEN"
	envAPIBase  = "ELECTION_APPROVED_API_BASE"
	envAPIGuild = "ELECTION_APPROVED_API_GUILD_ID"
	// envAPIHosts 面板里「API 基址」允许填的主机（逗号分隔，完全匹配）。不填时只允许和 ELECTION_APPROVED_API_BASE 同一主机。
	envAPIHosts = "ELECTION_APPROVED_API_HOSTS"
)

// checkPanelAPIBase 防 SSRF：面板（Discord 里有配置权限的人就能改）填的基址只能指向运维在环境变量里认可的主机，
// 否则改成 127.0.0.1、内网、云元数据地址或自己的服务器，bot 会带着候选池 Token 去请求并回显结果。
// 规则：和环境变量里的基址完全一样直接放行；否则必须 https、不带账号密码、不指定端口（或 443），主机完全等于
// 环境变量基址的主机或 ELECTION_APPROVED_API_HOSTS 里的某一个。
func checkPanelAPIBase(raw string) error {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return nil
	}
	envBase := strings.TrimRight(strings.TrimSpace(os.Getenv(envAPIBase)), "/")
	if envBase != "" && raw == envBase {
		return nil
	}
	bad := errors.New("API 基址只能填 https://，且主机要在运维认可的名单里（环境变量 " + envAPIBase + " 的主机或 " + envAPIHosts + "）")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || (u.Port() != "" && u.Port() != "443") {
		return bad
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return bad
	}
	allowed := map[string]bool{}
	if eu, err := url.Parse(envBase); err == nil && eu.Hostname() != "" {
		allowed[strings.TrimSuffix(strings.ToLower(eu.Hostname()), ".")] = true
	}
	for _, h := range strings.Split(os.Getenv(envAPIHosts), ",") {
		if h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), "."); h != "" {
			allowed[h] = true
		}
	}
	if !allowed[host] {
		return bad
	}
	return nil
}

const apiTimeout = 15 * time.Second

func apiToken() string { return strings.TrimSpace(os.Getenv(envAPIToken)) }

// apiConfig 一次 API 请求用的参数。
type apiConfig struct {
	BaseURL   string
	Token     string
	GuildID   string
	ConfigID  string
	FieldName string
	Limit     int
}

// resolveAPI 取值顺序：配置面板 > 环境变量 > 兜底。configOverride 非 nil 时覆盖默认 config_id。
func resolveAPI(s Settings, guildID string, configOverride *string) (apiConfig, string) {
	tok := apiToken()
	if tok == "" {
		return apiConfig{}, "未配置候选池 API Token（环境变量 " + envAPIToken + "）。"
	}
	base := strings.TrimSpace(s.APIBaseURL)
	if err := checkPanelAPIBase(base); err != nil {
		return apiConfig{}, "配置面板里的" + err.Error() + "。"
	}
	if base == "" {
		base = strings.TrimSpace(os.Getenv(envAPIBase))
	}
	if base == "" {
		return apiConfig{}, "未配置候选池 API 地址（在环境变量 " + envAPIBase + " 或配置面板里填）。"
	}
	gid := strings.TrimSpace(s.APIGuildID)
	if gid == "" {
		gid = strings.TrimSpace(os.Getenv(envAPIGuild))
	}
	if gid == "" {
		gid = guildID
	}
	cid := s.PoolConfigID
	if configOverride != nil {
		cid = *configOverride
	}
	return apiConfig{BaseURL: base, Token: tok, GuildID: gid, ConfigID: cid, FieldName: s.APIFieldName, Limit: 100}, ""
}

type apiItem struct {
	UserID      string  `json:"user_id"`
	DisplayName *string `json:"display_name"`
	Username    *string `json:"username"`
	ApprovedAt  *string `json:"approved_at"`
}

type apiResponse struct {
	OK      *bool     `json:"ok"`
	Count   int       `json:"count"`
	Items   []apiItem `json:"items"`
	Error   string    `json:"error"`
	Message string    `json:"message"`
}

func approvedURL(cfg apiConfig) (string, error) {
	u, err := url.Parse(strings.TrimRight(cfg.BaseURL, "/") + "/v1/continuous/approved")
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", errors.New("候选池 API 地址不对（要 http(s):// 开头）")
	}
	q := u.Query()
	q.Set("guild_id", cfg.GuildID)
	if cfg.ConfigID != "" {
		q.Set("config_id", cfg.ConfigID)
	}
	if cfg.FieldName != "" {
		q.Set("field_name", cfg.FieldName)
	}
	limit := cfg.Limit
	if limit <= 0 {
		limit = 100
	}
	q.Set("limit", strconv.Itoa(limit))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// fetchApproved 拉通过名单。失败返回带可读原因的错误。
func fetchApproved(ctx context.Context, client *http.Client, cfg apiConfig) ([]PoolEntry, error) {
	target, err := approvedURL(cfg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		// 不回显底层错误（会带出目标地址、connection refused 等，可被当成端口扫描）
		return nil, errors.New("请求失败（网络/超时？）")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("鉴权失败（HTTP %d）：请检查 API Token 是否正确。", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("接口返回 HTTP %d。", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, errors.New("读接口返回失败")
	}
	return parseApproved(body)
}

// parseApproved 把接口返回规整成候选人列表（同一人只取一次）。
func parseApproved(body []byte) ([]PoolEntry, error) {
	var data apiResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, errors.New("接口返回的不是有效 JSON。")
	}
	if data.OK != nil && !*data.OK {
		why := data.Error
		if why == "" {
			why = data.Message
		}
		if why == "" {
			why = "未知错误"
		}
		return nil, fmt.Errorf("接口返回 ok=false：%s", cut(why, 200))
	}
	var out []PoolEntry
	seen := map[string]bool{}
	for _, it := range data.Items {
		if it.UserID == "" || seen[it.UserID] {
			continue
		}
		seen[it.UserID] = true
		e := PoolEntry{UserID: it.UserID}
		switch {
		case it.DisplayName != nil && *it.DisplayName != "":
			e.DisplayName = *it.DisplayName
		case it.Username != nil:
			e.DisplayName = *it.Username
		}
		if it.ApprovedAt != nil {
			if t, err := parseTime(*it.ApprovedAt); err == nil {
				e.PassedAt = t.Unix()
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func parseTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("时间格式不认识")
}

// ---- 解析旧 bot 的名单消息 ----

var (
	mentionRe   = regexp.MustCompile(`<@!?(\d+)>`)
	timestampRe = regexp.MustCompile(`<t:(\d+)(?::[tTdDfFR])?>`)
)

// 名单标题里出现的特征词，用来在多条消息里认出候选池名单。
var titleHints = []string{"通过名单", "候补", "常态申请"}

// parsePoolText 逐行解析：每行取第一个 <@id> 和第一个 <t:秒>。没有 mention 的行跳过。
func parsePoolText(text string) []PoolEntry {
	var out []PoolEntry
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		m := mentionRe.FindStringSubmatch(line)
		if m == nil || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		e := PoolEntry{UserID: m[1]}
		if t := timestampRe.FindStringSubmatch(line); t != nil {
			e.PassedAt, _ = strconv.ParseInt(t[1], 10, 64)
		}
		out = append(out, e)
	}
	return out
}

// messageText 一条消息里所有可能放名单的文字，以及最长的 embed 描述长度（判断截断用）。
func messageText(m *discordgo.Message) (string, int) {
	var parts []string
	maxDesc := 0
	for _, e := range m.Embeds {
		if e.Title != "" {
			parts = append(parts, e.Title)
		}
		if e.Description != "" {
			parts = append(parts, e.Description)
			maxDesc = max(maxDesc, len([]rune(e.Description)))
		}
		for _, f := range e.Fields {
			parts = append(parts, f.Name, f.Value)
		}
		if e.Footer != nil && e.Footer.Text != "" {
			parts = append(parts, e.Footer.Text)
		}
	}
	if m.Content != "" {
		parts = append(parts, m.Content)
	}
	return strings.Join(parts, "\n"), maxDesc
}

// looksLikePool 消息看起来是不是候选池名单：配了旧 bot 就只认它，没配至少要来自 bot 并命中标题特征词。
func looksLikePool(m *discordgo.Message, oldBotID string) bool {
	if m.Author == nil {
		return false
	}
	if oldBotID != "" && m.Author.ID != oldBotID {
		return false
	}
	if oldBotID == "" && !m.Author.Bot {
		return false
	}
	text, _ := messageText(m)
	if !mentionRe.MatchString(text) {
		return false
	}
	if oldBotID != "" {
		return true
	}
	for _, h := range titleHints {
		if strings.Contains(text, h) {
			return true
		}
	}
	return false
}

// findPoolMessage 在一组消息（新 → 旧）里找最新的一份名单。
func findPoolMessage(msgs []*discordgo.Message, oldBotID string) *discordgo.Message {
	for _, m := range msgs {
		if looksLikePool(m, oldBotID) {
			return m
		}
	}
	return nil
}

// parsePoolMessage 解析名单，并判断是不是可能被截断（embed 描述上限 4096，接近上限就提示）。
func parsePoolMessage(m *discordgo.Message) (entries []PoolEntry, truncated bool) {
	text, maxDesc := messageText(m)
	return parsePoolText(text), maxDesc >= 4000
}
