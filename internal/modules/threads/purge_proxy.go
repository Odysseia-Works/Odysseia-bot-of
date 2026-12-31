package threads

// 给别的模块用的冲水：在它自己的面板上确认过，这里照冲水面板的后台任务做，多了两条规矩：
//
//   - 先备份再删：每一页要删的消息连同附件先写进备份目录、落了盘，才去删。没备份全的消息不删；备份写不进去就整个停下。
//   - 可以设一次最多删几条，也可以只删点名的那几条消息。
//
// 备份目录：<dir>/<编号>/messages.jsonl，一行一条消息（Discord 原样的 JSON），附件在同一个目录，名字是 消息ID-附件ID-原名。
// 只在 bot 服务器上，没有接口、没有指令能拿出来；PruneBackups 过期就删。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	extraProxy    = "proxy"    // 这次冲水要先备份；进程里找不到对应的设置就不做
	extraMessages = "messages" // 只删点名的消息：频道ID/消息ID，逗号分隔

	backupMaxFile  = 100 << 20 // 单个附件最多备份多大，超过的那条不删
	backupMaxTotal = 2 << 30   // 备份目录一共最多占多少
	backupRetry    = 2
)

// ProxyPurge 一次冲水。能存成 JSON，点确认时原样拿来执行。
type ProxyPurge struct {
	GuildID   string    `json:"guild_id"`
	ChannelID string    `json:"channel_id"` // 在哪发起的
	Users     []string  `json:"users"`
	Bots      []string  `json:"bots,omitempty"` // Users 里哪些是 bot、webhook（不比职务）
	Channels  []string  `json:"channels,omitempty"`
	AllGuild  bool      `json:"all_guild,omitempty"`
	After     time.Time `json:"after"`
	Before    time.Time `json:"before"`
	Messages  []string  `json:"messages,omitempty"` // 频道ID/消息ID
	Max       int       `json:"max,omitempty"`      // 最多删几条，0＝不限
	Reason    string    `json:"reason"`
	// MoreGuilds 全服务器时一起扫的其他服务器（封禁同步到的）。
	MoreGuilds []string `json:"more_guilds,omitempty"`
}

// PurgeOutcome 冲水的结果。
type PurgeOutcome struct {
	OK       bool // 从头到尾做完了
	Deleted  int
	Text     string
	Warnings []string
}

type proxyRun struct {
	id       string
	dir      string
	max      int
	guilds   []string
	messages []string
	client   *http.Client
	done     func(PurgeOutcome)
	deleted  int
	capped   bool
}

// proxyRuns 操作编号 → 设置。只在内存里。
var proxyRuns sync.Map

// Action 换成某个人来点的操作。
func (p ProxyPurge) Action(actorID, detail string) *core.Action {
	a := &core.Action{ID: core.NewID(), Kind: "purge", GuildID: p.GuildID, ChannelID: p.ChannelID, ActorID: actorID, Reason: p.Reason,
		Extra: map[string]string{extraProxy: "1"}}
	if len(p.Channels) > 0 {
		a.ChannelID = p.Channels[0]
	}
	for _, u := range p.Users {
		if u != actorID && !slices.Contains(p.Bots, u) {
			a.Targets = append(a.Targets, u)
		}
	}
	params := purgeParams{Channels: p.Channels, Users: p.Users, Threads: true, AllGuild: p.AllGuild, After: p.After, Before: p.Before}
	params.toExtra(a.Extra)
	if len(p.Messages) > 0 {
		a.Extra[extraMessages] = strings.Join(p.Messages, ",")
	} else if widePurge(params, time.Now()) {
		a.Extra[core.ExtraWidePurge] = "1"
	}
	if detail != "" {
		a.Extra["detail"] = detail
	}
	return a
}

// Problem 这个人现在能不能点确认，不能时返回原因。others 是这张面板一共还有几位别的管理会点。
func (p ProxyPurge) Problem(ctx context.Context, rt *core.Runtime, userID string, others int) (string, error) {
	d, err := rt.CheckAction(ctx, p.Action(userID, ""))
	if err != nil {
		return "", err
	}
	if !d.Allowed {
		return d.Reason, nil
	}
	if need := max(1, d.Rule.Approvals); d.Approval == policy.Second && need > others {
		return fmt.Sprintf("这次冲水现在要%d位别的管理同意，这张面板办不了，请用 /管理 冲水。", need), nil
	}
	return "", nil
}

// Start 开始冲水，马上返回。started 为 false 表示没动手；started 之后结果一律走 done（只叫一次）。
// id 是备份目录的名字，approver 是第二位确认的人（可空）。
func (p ProxyPurge) Start(ctx context.Context, rt *core.Runtime, actorID, approver, detail, dir, id string, done func(PurgeOutcome)) (started bool, result string) {
	if dir == "" || !backupIDRe.MatchString(id) {
		return false, "没有配置备份目录，不能删"
	}
	a := p.Action(actorID, detail)
	if approver != "" {
		a.Extra["approver"] = approver
	}
	r := &proxyRun{id: id, dir: filepath.Join(dir, id), max: p.Max, guilds: append([]string{p.GuildID}, p.MoreGuilds...), messages: p.Messages,
		client: &http.Client{Timeout: 5 * time.Minute, Transport: rt.S.Client.Transport}}
	if err := r.open(dir); err != nil {
		rt.Log.Error("冲水备份目录用不了", "dir", r.dir, "err", err)
		return false, "备份目录写不进去，一条都没删"
	}
	var once sync.Once // 只报一次结果
	r.done = func(o PurgeOutcome) { once.Do(func() { done(o) }) }
	proxyRuns.Store(a.ID, r)
	defer proxyRuns.Delete(a.ID)
	return rt.RunApproved(ctx, a, approver)
}

var backupIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// open 建好目录，并确认写得进去、没超总量。
func (r *proxyRun) open(root string) error {
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	if n := dirSize(root); n > backupMaxTotal {
		return fmt.Errorf("备份一共占了 %d 字节，超过上限", n)
	}
	return r.append(nil)
}

func dirSize(root string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// append 往 messages.jsonl 后面写，落盘了才算。
func (r *proxyRun) append(b []byte) error {
	f, err := os.OpenFile(filepath.Join(r.dir, "messages.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Sync(), f.Close())
}

// save 备份这些消息，返回备份全了、可以删的 ID，和没备份全的说明。err 不为空时一条都不能删。
func (r *proxyRun) save(ctx context.Context, msgs []*discordgo.Message) (ok, bad []string, err error) {
	var buf []byte
	for _, m := range msgs {
		why := ""
		for _, at := range attachmentsOf(m) {
			if why = r.saveFile(ctx, m.ID, at); why != "" {
				break
			}
		}
		if ctx.Err() != nil {
			return nil, bad, ctx.Err()
		}
		if why != "" {
			bad = append(bad, fmt.Sprintf("消息 %s %s，没有删", m.ID, why))
			continue
		}
		b, err := json.Marshal(m)
		if err != nil {
			return nil, bad, err
		}
		buf = append(append(buf, b...), '\n')
		ok = append(ok, m.ID)
	}
	if len(ok) == 0 {
		return nil, bad, nil
	}
	if err := r.append(buf); err != nil {
		return nil, bad, err
	}
	return ok, bad, nil
}

// attachmentsOf 消息自己的附件，加上转发来的附件。
func attachmentsOf(m *discordgo.Message) []*discordgo.MessageAttachment {
	out := slices.Clone(m.Attachments)
	for _, s := range m.MessageSnapshots {
		if s.Message != nil {
			out = append(out, s.Message.Attachments...)
		}
	}
	return out
}

var fileNameBad = regexp.MustCompile(`[^\p{L}\p{N}._-]+`)

// saveFile 下载一个附件存下来，不成时返回原因。
func (r *proxyRun) saveFile(ctx context.Context, msgID string, at *discordgo.MessageAttachment) string {
	if at.Size > backupMaxFile {
		return fmt.Sprintf("的附件超过 %dMB，备份不了", backupMaxFile>>20)
	}
	u, err := url.Parse(at.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Host != "cdn.discordapp.com" && u.Host != "media.discordapp.net") {
		return "的附件地址不对，备份不了"
	}
	name := fileNameBad.ReplaceAllString(filepath.Base(at.Filename), "_")
	if rs := []rune(name); len(rs) > 60 {
		name = string(rs[len(rs)-60:]) // 留着后缀
	}
	path := filepath.Join(r.dir, msgID+"-"+at.ID+"-"+name)
	for try := 0; try < backupRetry; try++ {
		if err = r.download(ctx, u.String(), path, int64(at.Size)); err == nil {
			return ""
		}
	}
	return "的附件没下载成"
}

func (r *proxyRun) download(ctx context.Context, from, path string, size int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, size+1))
	if err == nil && n != size {
		err = fmt.Errorf("大小对不上：%d / %d", n, size)
	}
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(path)
	}
	return err
}

// room 还能删几条，-1＝不限。
func (r *proxyRun) room() int {
	if r.max <= 0 {
		return -1
	}
	return max(0, r.max-r.deleted)
}

// backup 删之前叫。返回可以删的 ID。没有备份要求的任务原样放行；备份写不进去时停掉整个任务。
func (j *purgeJob) backup(ctx context.Context, msgs []*discordgo.Message, del []string) ([]string, error) {
	r := j.proxy
	if r == nil {
		return del, nil
	}
	if n := r.room(); n >= 0 && len(del) > n {
		del, r.capped = del[:n], true
	}
	var keep []*discordgo.Message
	for _, m := range msgs {
		if m != nil && slices.Contains(del, m.ID) {
			keep = append(keep, m)
		}
	}
	ok, bad, err := r.save(ctx, keep)
	for _, w := range bad {
		j.warn(w)
	}
	j.bump(func(st *purgeStats) { st.Skipped += len(bad) })
	if err != nil {
		return nil, err
	}
	r.deleted += len(ok)
	return ok, nil
}

// runMessages 只删点名的那几条。
func (j *purgeJob) runMessages(ctx context.Context, rt *core.Runtime) {
	byCh := map[string][]string{}
	var order []string
	for _, x := range j.proxy.messages {
		ch, id, _ := strings.Cut(x, "/")
		if byCh[ch] == nil {
			order = append(order, ch)
		}
		byCh[ch] = append(byCh[ch], id)
	}
	j.bump(func(st *purgeStats) { st.Total = len(order) })
	for _, chID := range order {
		var msgs []*discordgo.Message
		for _, id := range byCh[chID] {
			if !j.waitRunning(ctx) {
				return
			}
			m, err := rt.S.ChannelMessage(chID, id, discordgo.WithContext(ctx))
			switch {
			case err != nil && core.IsNotFound(err):
				j.bump(func(st *purgeStats) { st.Gone++ })
			case err != nil:
				j.warn(fmt.Sprintf("读消息 %s 失败：%s，没有删", id, friendly(err)))
				j.bump(func(st *purgeStats) { st.Failed++ })
			default:
				msgs = append(msgs, m)
			}
		}
		// 作者在面板上写明了，对不上的不删
		del, scanned, matched, skipped, _ := pickTargets(msgs, chID, j.users, time.Time{})
		j.bump(func(st *purgeStats) { st.Scanned += scanned; st.Matched += matched; st.Skipped += skipped })
		if len(del) > 0 {
			ch, err := rt.Channel(ctx, chID)
			if err != nil {
				j.warn(fmt.Sprintf("查 <#%s> 失败：%s，没有删", chID, friendly(err)))
				j.bump(func(st *purgeStats) { st.Failed += len(del) })
				continue
			}
			if !j.deletePage(ctx, rt, ch, msgs, del) {
				return
			}
		}
		j.bump(func(st *purgeStats) { st.Finished++ })
	}
}

// deletePage 点名删的一批：先备份，归档的子区临时打开，删完归档回去。返回 false 表示整个任务要停。
func (j *purgeJob) deletePage(ctx context.Context, rt *core.Runtime, ch *discordgo.Channel, msgs []*discordgo.Message, del []string) bool {
	del, err := j.backup(ctx, msgs, del)
	if err != nil {
		j.backupFailed(rt, err)
		return false
	}
	if len(del) == 0 {
		return true
	}
	if ch.ThreadMetadata != nil && ch.ThreadMetadata.Archived {
		if _, err := rt.S.ChannelEdit(ch.ID, &discordgo.ChannelEdit{Archived: boolp(false)}, writeOpts(ctx, j.a)...); err != nil {
			j.warn(fmt.Sprintf("<#%s> 已归档，临时打开失败：%s，已跳过", ch.ID, friendly(err)))
			j.bump(func(st *purgeStats) { st.Failed += len(del) })
			return true
		}
		defer func() {
			if _, err := rt.S.ChannelEdit(ch.ID, &discordgo.ChannelEdit{Archived: boolp(true)}, writeOpts(context.Background(), j.a)...); err != nil {
				j.warn(fmt.Sprintf("<#%s> 重新归档失败：%s", ch.ID, friendly(err)))
			}
		}()
	}
	if err := j.deleteIDs(ctx, rt, ch.ID, del); err != nil {
		j.warn(fmt.Sprintf("<#%s>：%s，已跳过", ch.ID, err))
	}
	return true
}

// backupFailed 备份写不进去：停掉，剩下的不删。
func (j *purgeJob) backupFailed(rt *core.Runtime, err error) {
	rt.Log.Error("冲水备份没写成，停下", "action", j.a.ID, "err", err)
	j.mu.Lock()
	if j.state == jobRunning {
		j.state = jobFailed
	}
	j.version++
	j.mu.Unlock()
	j.warn("备份没写成，已停下，剩下的都没删")
}

// stopScan 到了条数上限，后面的频道不用再扫。
func (j *purgeJob) stopScan() bool { return j.proxy != nil && j.proxy.capped }

// PruneBackups 删掉 before 以前的备份。只认自己建的目录（里面有 messages.jsonl）。
func PruneBackups(dir string, before time.Time) (n int, err error) {
	list, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	for _, d := range list {
		p := filepath.Join(dir, d.Name())
		fi, e := os.Lstat(filepath.Join(p, "messages.jsonl"))
		if !d.IsDir() || !backupIDRe.MatchString(d.Name()) || e != nil || !fi.ModTime().Before(before) {
			continue
		}
		if e := os.RemoveAll(p); e != nil {
			err = errors.Join(err, e)
			continue
		}
		n++
	}
	return n, err
}
