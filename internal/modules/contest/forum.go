package contest

// 书单同步：与 TPB 的 forumApiService.js + tournamentSyncService.js 兼容，把赛事和投稿推到外部论坛索引页。
// 默认关（config contest.forum_api.enabled）。密钥只从环境变量 FORUM_API_KEY 读，请求头 X-API-Key，日志里不打印。
// 建赛事、投稿、拒稿、改标题时的同步在后台做，失败只记日志，和 TPB 一样不影响本来的操作。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// descriptionMax 索引页简介显示上限 600 字，TPB 留余量截到 580。
const descriptionMax = 580

var forumHTTP = &http.Client{}

type forumClient struct {
	base    string
	key     string
	timeout time.Duration
	hc      *http.Client
	ctx     context.Context // 后台同步用的（不跟着交互结束）
}

var errForumOff = errors.New("书单同步未开启（config 里 contest.forum_api.enabled）或没有设置环境变量 " + EnvForumKey)

var errForumNoBase = errors.New("书单同步没有配置索引页地址（config 里 contest.forum_api.base_url）")

// forum 返回客户端；没开或没有密钥时返回 errForumOff，没写地址时返回 errForumNoBase。
func (m *Module) forum(rt *core.Runtime) (*forumClient, error) {
	f := rt.Cfg.Contest.ForumAPI
	if !f.Enabled || m.forumKey == "" {
		return nil, errForumOff
	}
	if f.BaseURLOr() == "" {
		return nil, errForumNoBase
	}
	t := f.Timeout.D()
	if t <= 0 {
		t = 15 * time.Second
	}
	return &forumClient{base: f.BaseURLOr(), key: m.forumKey, timeout: t, hc: forumHTTP, ctx: context.Background()}, nil
}

// forumAsync 后台做一次同步（没开就什么也不做），失败记日志。
func (m *Module) forumAsync(rt *core.Runtime, fn func(*forumClient) error) {
	f, err := m.forum(rt)
	if err != nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				rt.Log.Error("赛事书单同步 panic", "panic", r)
			}
		}()
		if err := fn(f); err != nil {
			rt.Log.Warn("赛事书单同步失败", "err", err)
		}
	}()
}

func (f *forumClient) do(ctx context.Context, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, f.timeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", f.key)
	resp, err := f.hc.Do(req)
	if err != nil {
		return fmt.Errorf("书单接口 %s %s：%w", method, path, scrubErr(err, f.key))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("书单接口 %s %s → %d：%s", method, path, resp.StatusCode, cut(strings.ReplaceAll(string(raw), f.key, "***"), 200))
	}
	if out != nil && strings.Contains(resp.Header.Get("Content-Type"), "application/json") && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func scrubErr(err error, key string) error {
	if key == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), key, "***"))
}

// apiTime 索引页（Python fromisoformat）不收带 Z 的时间，转成不带时区的 UTC ISO（TPB toApiDateTime）。
func apiTime(v string) string {
	t := parseISO(v)
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000")
}

type forumItem struct {
	ThreadID       string `json:"thread_id"`
	ParticipatedAt string `json:"tournament_participated_at,omitempty"`
	Comment        string `json:"comment,omitempty"`
}

func itemOf(s *Submission) forumItem {
	return forumItem{ThreadID: s.ParsedInfo.ChannelID, ParticipatedAt: apiTime(s.SubmittedAt), Comment: s.SubmissionDescription}
}

// description 书单简介：频道记录里的主题，老赛事回查申请里的「主题和参赛要求」，截到 580 字。
func (m *Module) description(ctx context.Context, rt *core.Runtime, c *Channel) string {
	theme := c.ContestTheme
	if theme == "" && c.ApplicationID != 0 {
		if a, err := m.store(rt).Application(ctx, c.ApplicationID); err == nil && a != nil {
			theme = a.FormData.Theme
		}
	}
	return clipRunes(strings.TrimSpace(theme), descriptionMax)
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// createTournament 建书单（接口是幂等的）。
func (f *forumClient) createTournament(ctx context.Context, m *Module, rt *core.Runtime, c *Channel) error {
	body := map[string]string{"tournament_channel_id": c.ChannelID, "owner_id": c.ApplicantID, "title": c.ContestTitle}
	if d := m.description(ctx, rt, c); d != "" {
		body["description"] = d
	}
	return f.do(ctx, http.MethodPost, "/v1/tournament/create", body, nil)
}

func (f *forumClient) updateTournament(ctx context.Context, ch string, patch map[string]string) error {
	return f.do(ctx, http.MethodPatch, "/v1/tournament/"+ch, patch, nil)
}

func (f *forumClient) updateTitle(ch, title string) error {
	return f.updateTournament(f.ctx, ch, map[string]string{"title": title})
}

func (f *forumClient) addItems(ctx context.Context, ch string, items []forumItem) error {
	return f.do(ctx, http.MethodPost, "/v1/tournament/"+ch+"/items/add", map[string]any{"items": items}, nil)
}

func (f *forumClient) addSubmission(s *Submission) error {
	return f.addItems(f.ctx, s.ContestChannelID, []forumItem{itemOf(s)})
}

func (f *forumClient) removeSubmission(s *Submission) error {
	return f.do(f.ctx, http.MethodDelete, "/v1/tournament/"+s.ContestChannelID+"/items/delete",
		map[string]any{"thread_ids": []string{s.ParsedInfo.ChannelID}}, nil)
}

// flexID 接口返回的 ID 可能是字符串也可能是数字。
type flexID string

func (x *flexID) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" {
		s = ""
	}
	*x = flexID(s)
	return nil
}

func (f *forumClient) existingItems(ctx context.Context, ch string) (map[string]bool, error) {
	out := map[string]bool{}
	const size = 100
	for off := 0; ; off += size {
		var page struct {
			Results []struct {
				ThreadID flexID `json:"thread_id"`
			} `json:"results"`
		}
		if err := f.do(ctx, http.MethodGet, fmt.Sprintf("/v1/tournament/%s/items?limit=%d&offset=%d", ch, size, off), nil, &page); err != nil {
			return nil, err
		}
		for _, r := range page.Results {
			out[string(r.ThreadID)] = true
		}
		if len(page.Results) < size {
			return out, nil
		}
	}
}

func (f *forumClient) deleteTournament(ctx context.Context, ch string) error {
	return f.do(ctx, http.MethodDelete, "/v1/tournament/"+ch, nil, nil)
}

type booklist struct {
	ChannelID string
	Title     string
	ItemCount int
	Excluded  bool
}

// listGuildBooklists 索引页上本服的书单（按本地赛事频道过滤，免得动到别的服）。
func (f *forumClient) listGuildBooklists(ctx context.Context, m *Module, rt *core.Runtime, guildID string) ([]booklist, error) {
	st := m.store(rt)
	chans, err := st.Channels(ctx, guildID)
	if err != nil {
		return nil, err
	}
	local := map[string]*Channel{}
	for _, c := range chans {
		local[c.ChannelID] = c
	}
	exc, err := st.Exclusions(ctx, guildID)
	if err != nil {
		return nil, err
	}
	excl := map[string]bool{}
	for _, e := range exc {
		excl[e] = true
	}
	var out []booklist
	const size = 100
	for off := 0; ; off += size {
		var page struct {
			Results []struct {
				ChannelID flexID `json:"tournament_channel_id"`
				Title     string `json:"title"`
				ItemCount int    `json:"item_count"`
			} `json:"results"`
		}
		if err := f.do(ctx, http.MethodGet, fmt.Sprintf("/v1/tournament/list/page?limit=%d&offset=%d&sort_method=4&sort_order=desc", size, off), nil, &page); err != nil {
			return nil, err
		}
		for _, t := range page.Results {
			id := string(t.ChannelID)
			c := local[id]
			if c == nil {
				continue
			}
			title := t.Title
			if title == "" {
				title = c.ContestTitle
			}
			if title == "" {
				title = id
			}
			out = append(out, booklist{ChannelID: id, Title: title, ItemCount: t.ItemCount, Excluded: excl[id]})
		}
		if len(page.Results) < size {
			return out, nil
		}
	}
}

type syncError struct{ ChannelID, Title, Err string }

type syncStats struct {
	Total, Synced, Added, Skipped, Excluded int
	Errors                                  []syncError
}

// retroSync 补同步（TPB retroSync）：建书单、更新标题简介、补上索引页还没有的有效投稿。
// target 非空时只同步这一个（不看排除名单）；progress 每处理完一个赛事调一次。
func (f *forumClient) retroSync(ctx context.Context, m *Module, rt *core.Runtime, guildID, target string, progress func(syncStats, string)) (syncStats, error) {
	st := m.store(rt)
	chans, err := st.Channels(ctx, guildID)
	if err != nil {
		return syncStats{}, err
	}
	exc, err := st.Exclusions(ctx, guildID)
	if err != nil {
		return syncStats{}, err
	}
	excl := map[string]bool{}
	for _, e := range exc {
		excl[e] = true
	}
	var stats syncStats
	var todo []*Channel
	for _, c := range chans {
		switch {
		case target != "":
			if c.ChannelID == target {
				todo = append(todo, c)
			}
		case excl[c.ChannelID]:
			stats.Excluded++
		default:
			todo = append(todo, c)
		}
	}
	stats.Total = len(todo)
	if progress != nil {
		progress(stats, "")
	}
	for _, c := range todo {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		if err := f.syncOne(ctx, m, rt, c, &stats); err != nil {
			title := c.ContestTitle
			if title == "" {
				title = c.ChannelID
			}
			stats.Errors = append(stats.Errors, syncError{ChannelID: c.ChannelID, Title: title, Err: err.Error()})
		} else {
			stats.Synced++
		}
		if progress != nil {
			progress(stats, c.ContestTitle)
		}
	}
	return stats, nil
}

func (f *forumClient) syncOne(ctx context.Context, m *Module, rt *core.Runtime, c *Channel, stats *syncStats) error {
	if err := f.createTournament(ctx, m, rt, c); err != nil {
		return err
	}
	patch := map[string]string{}
	if c.ContestTitle != "" {
		patch["title"] = c.ContestTitle
	}
	if d := m.description(ctx, rt, c); d != "" {
		patch["description"] = d
	}
	if len(patch) > 0 {
		if err := f.updateTournament(ctx, c.ChannelID, patch); err != nil {
			rt.Log.Warn("赛事书单元信息同步失败", "channel", c.ChannelID, "err", err)
		}
	}
	have, err := f.existingItems(ctx, c.ChannelID)
	if err != nil {
		return err
	}
	subs, err := m.store(rt).Submissions(ctx, c.ChannelID)
	if err != nil {
		return err
	}
	for _, s := range subs {
		if !s.IsValid || s.ParsedInfo.ChannelID == "" || have[s.ParsedInfo.ChannelID] {
			continue
		}
		if err := f.addItems(ctx, c.ChannelID, []forumItem{itemOf(s)}); err != nil {
			stats.Skipped++
			rt.Log.Warn("赛事书单跳过帖子", "thread", s.ParsedInfo.ChannelID, "err", err)
			continue
		}
		stats.Added++
	}
	return nil
}
