package botmsg

// 给别的模块用：内容已经在它自己的面板上给管理看过、点过确认，这里照样走能力表、日志和历史，再发出去。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// Post 一条要以 bot 名义发的新消息，或论坛新帖（写了 Title 就是发帖）。
type Post struct {
	GuildID, ChannelID string
	ActorID            string // 点确认的人，按他现在的权限再查一次
	Content, Title     string
	Tags               []string // 标签 ID
	Ping               bool     // 正文里的 @ 真的提醒
	Note               string
	// FilesFrom 附件从 bot 自己的这条消息上拿（频道ID/消息ID），FileCount 应该有几个。确认的人看到的就是发出去的。
	FilesFrom string
	FileCount int
}

// MaxFiles 一次最多带多少字节的附件。
const MaxFiles = 25 << 20

// CanPost 这个人有没有以 bot 名义发消息的权限（粗查，发的时候还会带上频道再查一次）。
func CanPost(rt *core.Runtime, m *discordgo.Member, ping bool) bool {
	return m != nil && m.User != nil && rt.Policy.Can(core.SubjectOf(m), sendKind(ping))
}

// ResolveTags 标签名（逗号分隔）换成标签 ID；论坛必须选标签而没选时报错。
func ResolveTags(forum *discordgo.Channel, input string) ([]string, error) {
	return resolveTags(forum, input)
}

// SendPost 发出去。tried 为 false 表示还没动手（没权限、被限频、bot 暂停），可以换个人再确认。
func SendPost(ctx context.Context, rt *core.Runtime, p Post) (ok, tried bool, result string) {
	pl := payload{Op: opSend, Act: actSend, Content: p.Content, Title: p.Title, Tags: p.Tags, Note: p.Note, FilesFrom: p.FilesFrom, FileCount: p.FileCount}
	if p.Title != "" {
		pl.Op, pl.Act = opThread, actThread
	}
	a := &core.Action{ID: core.NewID(), Kind: sendKind(p.Ping), GuildID: p.GuildID, ChannelID: p.ChannelID, ActorID: p.ActorID, Extra: pl.extra()}
	ok, result = rt.RunApproved(ctx, a, "")
	_, err := rt.Store.GetAction(context.WithoutCancel(ctx), a.ID)
	return ok, ok || err == nil, result
}

var fileHosts = map[string]bool{"cdn.discordapp.com": true, "media.discordapp.net": true}

// files 重新下载 FilesFrom 那条消息上的附件。少一个都不发。
func (p payload) files(ctx context.Context, rt *core.Runtime) ([]*discordgo.File, error) {
	if p.FilesFrom == "" {
		return nil, nil
	}
	ch, id, _ := strings.Cut(p.FilesFrom, "/")
	msg, err := rt.S.ChannelMessage(ch, id, discordgo.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("读不到面板上的附件：%w", err)
	}
	if rt.S.State == nil || rt.S.State.User == nil || msg.Author == nil || msg.Author.ID != rt.S.State.User.ID || len(msg.Attachments) != p.FileCount {
		return nil, errors.New("面板上的附件和当初的对不上，没有发")
	}
	client := &http.Client{Timeout: time.Minute, Transport: rt.S.Client.Transport}
	var out []*discordgo.File
	left := int64(MaxFiles)
	for _, at := range msg.Attachments {
		u, err := url.Parse(at.URL)
		if err != nil || u.Scheme != "https" || !fileHosts[u.Hostname()] {
			return nil, errors.New("附件地址不对，没有发")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.New("附件没下载成，没有发")
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, left+1))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || int64(len(b)) > left || len(b) != at.Size {
			return nil, errors.New("附件没下载完整，没有发")
		}
		left -= int64(len(b))
		out = append(out, &discordgo.File{Name: at.Filename, ContentType: at.ContentType, Reader: bytes.NewReader(b)})
	}
	return out, nil
}
