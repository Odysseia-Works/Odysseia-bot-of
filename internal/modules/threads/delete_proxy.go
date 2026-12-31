package threads

// 给别的模块用的删帖、删子区：在它自己的面板上凑够人确认过，这里先备份整个帖子再删。
// 备份和冲水的放在一起（见 purge_proxy.go）：消息连同附件全存下来了才删，差一条都不删。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	ProxyDeleteMax   = 5    // 一张面板最多删几个帖子
	deleteMaxMsgs    = 5000 // 一个帖子超过这么多条就不在面板里删，备份要太久
	deleteBackupTime = 30 * time.Minute
)

// ProxyDelete 一次删帖。能存成 JSON，点够人时原样拿来执行。
type ProxyDelete struct {
	GuildID string        `json:"guild_id"`
	Threads []ProxyThread `json:"threads"`
	Reason  string        `json:"reason"`
}

// ProxyThread 要删的一个帖子或子区。名字在出面板时记下，删了以后还写得出来。
type ProxyThread struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// BuildProxyDelete 查这些帖子，组出面板上写的内容。返回的错误是给人看的。
func BuildProxyDelete(ctx context.Context, rt *core.Runtime, guildID string, ids []string, reason string) (*ProxyDelete, []string, error) {
	p := &ProxyDelete{GuildID: guildID, Reason: reason}
	lines := []string{fmt.Sprintf("删掉这%d个帖子（子区），里面的消息全部删掉，不能恢复：", len(ids))}
	for _, id := range ids {
		chain, ch, err := rt.ChannelChain(ctx, id)
		if err != nil {
			return nil, nil, fmt.Errorf("查 %s 失败：%w", id, friendly(err))
		}
		if ch.GuildID != guildID || !ch.IsThread() {
			return nil, nil, fmt.Errorf("%s 不是这个服务器里的帖子或子区。频道、整个论坛不能这样删", id)
		}
		if slices.ContainsFunc(chain, func(c string) bool { return slices.Contains(rt.Cfg.NoDelete, c) }) {
			return nil, nil, fmt.Errorf("「%s」所在的区要留档，bot 不能删帖", ch.Name)
		}
		if ch.MessageCount > deleteMaxMsgs {
			return nil, nil, fmt.Errorf("「%s」超过%d条消息，备份要太久，请到帖子里用 /帖子 删除", ch.Name, deleteMaxMsgs)
		}
		p.Threads = append(p.Threads, ProxyThread{ID: ch.ID, Name: ch.Name})
		line := fmt.Sprintf("· 「%s」 https://discord.com/channels/%s/%s 在 <#%s>，<@%s> 开的，约%d条消息", ch.Name, guildID, ch.ID, ch.ParentID, ch.OwnerID, ch.MessageCount)
		if at, err := discordgo.SnowflakeTimestamp(ch.ID); err == nil {
			line += fmt.Sprintf("，<t:%d:d> 开的帖", at.Unix())
		}
		lines = append(lines, line)
	}
	return p, append(lines, "理由："+reason, "删之前先备份，有一条没备份全，那个帖子就不删"), nil
}

func (p ProxyDelete) action(t ProxyThread, actorID string) *core.Action {
	return &core.Action{ID: core.NewID(), Kind: "thread_delete", GuildID: p.GuildID, ChannelID: t.ID, ActorID: actorID, Reason: p.Reason, Extra: map[string]string{}}
}

// Problem 这个人现在能不能点确认，不能时返回原因。others 是这张面板除他以外还有几位别的管理会点。
func (p ProxyDelete) Problem(ctx context.Context, rt *core.Runtime, userID string, others int) (string, error) {
	for _, t := range p.Threads {
		d, err := rt.CheckAction(ctx, p.action(t, userID))
		if err != nil {
			return "", fmt.Errorf("「%s」：%w", t.Name, friendly(err))
		}
		if !d.Allowed {
			return "「" + t.Name + "」：" + d.Reason, nil
		}
		if d.Approval == policy.Second && d.Rule.Approvals > others {
			return fmt.Sprintf("删帖现在要%d位管理同意，这张面板办不了，请到帖子里用 /帖子 删除。", d.Rule.Approvals), nil
		}
	}
	return "", nil
}

// Run 逐个备份、删除，做完才返回。approvers 是点了确认的人，第一位算执行人。id 是备份目录的名字。
func (p ProxyDelete) Run(ctx context.Context, rt *core.Runtime, approvers []string, detail, dir, id string) (ok bool, deleted int, text string) {
	if dir == "" || !backupIDRe.MatchString(id) || len(approvers) == 0 {
		return false, 0, "没有配置备份目录，一个都没删"
	}
	r := &proxyRun{id: id, dir: filepath.Join(dir, id), client: &http.Client{Timeout: 5 * time.Minute, Transport: rt.S.Client.Transport}}
	if err := r.open(dir); err != nil {
		rt.Log.Error("删帖备份目录用不了", "dir", r.dir, "err", err)
		return false, 0, "备份目录写不进去或满了，一个都没删"
	}
	var out []string
	for _, t := range p.Threads {
		n, err := p.save(ctx, rt, r, dir, t)
		if err != nil {
			rt.Log.Warn("删帖前没备份成", "thread", t.ID, "err", err)
			out = append(out, "「"+t.Name+"」没有删："+err.Error())
			continue
		}
		a := p.action(t, approvers[0])
		a.Extra["approver"] = approvers[len(approvers)-1]
		a.Extra["approvers"] = strings.Join(approvers, ",")
		a.Extra["detail"] = "「" + t.Name + "」，" + detail
		done, res := rt.RunApproved(ctx, a, approvers[len(approvers)-1])
		if !done {
			out = append(out, "「"+t.Name+"」没有删："+res)
			continue
		}
		deleted++
		out = append(out, fmt.Sprintf("「%s」删掉了，备份了%d条消息", t.Name, n))
	}
	return deleted == len(p.Threads), deleted, strings.Join(out, "\n")
}

// save 把整个帖子存下来，返回存了几条。返回错误就不能删。
func (p ProxyDelete) save(ctx context.Context, rt *core.Runtime, r *proxyRun, root string, t ProxyThread) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, deleteBackupTime)
	defer cancel()
	ch, err := rt.S.Channel(t.ID, discordgo.WithContext(ctx))
	if err != nil {
		return 0, friendly(err)
	}
	info, err := json.Marshal(ch)
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(filepath.Join(r.dir, "thread-"+t.ID+".json"), info, 0o600); err != nil {
		return 0, errors.New("备份写不进去")
	}
	n, after := 0, "0"
	for { // 从最早的往后翻，翻到最新一条为止，备份期间新发的也存得到
		page, err := rt.S.ChannelMessages(t.ID, 100, "", after, "", discordgo.WithContext(ctx))
		if err != nil {
			return n, fmt.Errorf("读消息失败：%w", friendly(err))
		}
		if len(page) == 0 {
			return n, nil
		}
		if n+len(page) > deleteMaxMsgs {
			return n, fmt.Errorf("超过%d条消息，请到帖子里用 /帖子 删除", deleteMaxMsgs)
		}
		size := dirSize(root)
		for _, m := range page {
			for _, at := range attachmentsOf(m) {
				size += int64(at.Size)
			}
		}
		if size > backupMaxTotal {
			return n, errors.New("附件太多，备份放不下")
		}
		_, bad, err := r.save(ctx, page)
		if err != nil {
			return n, errors.New("备份没写成")
		}
		if len(bad) > 0 {
			return n, errors.New("有内容备份不了（" + strings.TrimSuffix(bad[0], "，没有删") + "）")
		}
		n += len(page)
		for _, m := range page {
			if len(m.ID) > len(after) || len(m.ID) == len(after) && m.ID > after {
				after = m.ID
			}
		}
	}
}
