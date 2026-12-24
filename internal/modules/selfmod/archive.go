package selfmod

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 归档：删消息之前，把内容和附件发到归档频道。
// 附件只在内存里转一手，不落盘，所以不用定时清理硬盘。
const (
	fieldMax      = 300              // 内容超过 300 字：卡片里只放前 300 字，全文放 txt 附件
	maxFileBytes  = 25 << 20         // 单个附件最大 25MB（bot 上传上限）
	maxTotalBytes = 25 << 20         // 一条归档消息附件合计 25MB
	fetchTimeout  = 30 * time.Second // 下载超时
	archiveColorD = 0xFF6B6B         // 删除投票
	archiveColorM = 0xFF8C00         // 禁言投票
	allowedExts   = ".jpg .jpeg .png .gif .webp .mp4 .mov .avi .pdf .txt .doc .docx .zip .rar"
	mediaExts     = ".jpg .jpeg .png .gif .webp .mp4 .mov .avi .webm .mkv .flv .wmv"
)

// httpClient 不跟随重定向：只收 Discord CDN 本身的回应
var httpClient = &http.Client{
	Timeout:       fetchTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func hasExt(list, name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext != "" && strings.Contains(" "+list+" ", " "+ext+" ")
}

// cdnURL 只从 Discord 的附件服务器下载。
func cdnURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return false
	}
	return u.Host == "cdn.discordapp.com" || u.Host == "media.discordapp.net"
}

func download(ctx context.Context, raw string, limit int64) ([]byte, error) {
	if !cdnURL(raw) {
		return nil, fmt.Errorf("不是 Discord 附件地址")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上附件服务器")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("附件服务器返回 %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("读取附件出错")
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("文件太大")
	}
	return b, nil
}

func fileSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.2f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.2f MB", float64(n)/(1<<20))
	}
}

func truncRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// longField 超过 300 字时截断，并把全文做成 txt 附件。
func longField(content, messageID, kind string, files *[]*discordgo.File) string {
	if content == "" {
		return "*（空）*"
	}
	if utf8.RuneCountInString(content) <= fieldMax {
		return content
	}
	name := fmt.Sprintf("%s_%d_%s.txt", messageID, time.Now().UnixMilli(), kind)
	full := strings.Join([]string{"# " + kind, "消息 ID：" + messageID, "归档于：" + time.Now().In(beijing).Format("2006/1/2 15:04:05"),
		fmt.Sprintf("共 %d 字", utf8.RuneCountInString(content)), "", "## 全文", "", content}, "\n")
	*files = append(*files, &discordgo.File{Name: name, ContentType: "text/plain; charset=utf-8", Reader: strings.NewReader(full)})
	return truncRunes(content, fieldMax) + "\n\n……（太长，只显示前 300 字）\n\n📄 全文见附件：" + name
}

// archive 把消息发到归档频道。没配归档频道、或发送失败，返回 false（归档失败也继续删）。
func archive(ctx context.Context, rt *core.Runtime, msg *discordgo.Message, v *Vote) bool {
	chID := rt.Cfg.SelfMod.ArchiveChannel
	if chID == "" {
		return false
	}
	actionType, icon, why, color := "禁言投票", "🔇", "禁言投票票数够了，这条消息已删除", archiveColorM
	if v.Type == typeDelete {
		actionType, icon, why, color = "删除投票", "🗑️", "⚠️ 反应数够了，搬石公投把这条消息删了", archiveColorD
	}
	var files []*discordgo.File
	author := ""
	if msg.Author != nil {
		author = msg.Author.Username
	}
	e := &discordgo.MessageEmbed{
		Title:       "📁 已删消息存档 " + icon,
		Description: why,
		Color:       color,
		Timestamp:   time.Now().Format(time.RFC3339),
		Fields: []*discordgo.MessageEmbedField{
			{Name: "📝 内容", Value: longField(msg.Content, msg.ID, "消息内容", &files)},
			{Name: "👤 发送人", Value: fmt.Sprintf("<@%s> (%s)", v.TargetUserID, author), Inline: true},
			{Name: "📍 原位置", Value: fmt.Sprintf("[点这里跳过去](%s)", v.URL()), Inline: true},
			{Name: "⚠️ 票数", Value: fmt.Sprintf("%d（同一人只算一次）", v.Count), Inline: true},
			{Name: "🙋 发起人", Value: fmt.Sprintf("<@%s>", v.InitiatorID), Inline: true},
			{Name: "🕐 删除于", Value: fmt.Sprintf("<t:%d:f>", time.Now().Unix()), Inline: true},
			{Name: "📋 投票", Value: actionType, Inline: true},
			{Name: "🔗 消息 ID", Value: "`" + msg.ID + "`"},
		},
	}
	if len(msg.Attachments) > 0 {
		var lines []string
		media := false
		var total int64
		for _, att := range msg.Attachments {
			if !hasExt(allowedExts, att.Filename) {
				lines = append(lines, fmt.Sprintf("❌ [%s](%s)（%s）没存：不收 %s 类型的文件", att.Filename, att.URL, fileSize(att.Size), path.Ext(att.Filename)))
				continue
			}
			b, err := download(ctx, att.URL, min(int64(maxFileBytes), maxTotalBytes-total))
			if err != nil {
				lines = append(lines, fmt.Sprintf("❌ [%s](%s)（%s）没存：%s", att.Filename, att.URL, fileSize(att.Size), err.Error()))
				continue
			}
			total += int64(len(b))
			name := fmt.Sprintf("%s_%d_%s", msg.ID, time.Now().UnixMilli(), att.Filename)
			display := att.Filename
			if hasExt(mediaExts, att.Filename) {
				media = true
				display = "🔞 " + att.Filename + "（已遮挡）"
				name = "SPOILER_" + name
			}
			files = append(files, &discordgo.File{Name: name, ContentType: att.ContentType, Reader: bytes.NewReader(b)})
			lines = append(lines, fmt.Sprintf("✅ %s（%s）已存", display, fileSize(att.Size)))
		}
		val := strings.Join(lines, "\n")
		if media {
			val += "\n\n图片、视频已加剧透遮挡。"
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "📎 附件", Value: longField(val, msg.ID, "附件详情", &files)})
	}
	if len(msg.Embeds) > 0 {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "🎴 卡片", Value: fmt.Sprintf("原消息带 %d 张卡片（embed）", len(msg.Embeds))})
	}
	for _, f := range e.Fields {
		f.Value = truncRunes(f.Value, 1024)
	}
	if _, err := rt.S.ChannelMessageSendComplex(chID, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{e}, Files: files, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("搬石公投归档失败", "err", core.ExplainError(err))
		return false
	}
	return true
}
