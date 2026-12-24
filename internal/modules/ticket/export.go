package ticket

// 归档导出：把工单频道的全部消息写成一个离线能看的网页（样子接近 Discord 的聊天记录）。
//
//   - 消息文字、时间、发言人（名字和 ID）、嵌入内容；图片附件和头像下载下来一起保存，Discord 的链接过期了也能看；
//     不是图片的附件、嵌入里的外链图片只留链接。
//   - 图片先直接嵌在网页里（一个 .html 文件）；太大就改成 ZIP（index.html + assets/）；再大就只留图片链接。
//   - 离线保存的图片、头像有总预算（media_budget_mb）和单张上限（single_image_max_mb），超出的只留链接。
//
// 网页里所有来自消息的内容（文字、名字、文件名、网址）都先转义；没有脚本，并用 CSP 禁掉脚本。

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/bwmarrin/discordgo"
)

var imageExts = []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp"}

func isImageName(name string) bool {
	name = strings.ToLower(name)
	for _, e := range imageExts {
		if strings.HasSuffix(name, e) {
			return true
		}
	}
	return false
}

func isImage(a *discordgo.MessageAttachment) bool {
	if strings.HasPrefix(strings.ToLower(a.ContentType), "image/") {
		return true
	}
	return isImageName(a.Filename)
}

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// sanitizeFilename 只留字母、数字、点、下划线、横线（用作 ZIP 里的文件名，不会出现路径）。
func sanitizeFilename(name string) string {
	name = strings.Trim(unsafeName.ReplaceAllString(strings.TrimSpace(name), "_"), "._")
	if name == "" {
		return "file"
	}
	if len(name) > 80 {
		name = name[len(name)-80:]
	}
	return name
}

func imageKey(messageID string, a *discordgo.MessageAttachment) string {
	return sanitizeFilename(messageID) + "_" + sanitizeFilename(a.ID) + "_" + sanitizeFilename(a.Filename)
}

func avatarKey(userID string) string { return "av_" + sanitizeFilename(userID) }

// sniffImage 看文件内容是不是常见的图片格式（不信文件名和上传时声明的类型：
// 有人可以把网页、SVG 脚本伪装成图片，离线保存下来再打开就会执行）。不是图片的不保存。
func sniffImage(data []byte) (mime, ext string, ok bool) {
	switch ct := http.DetectContentType(data); ct {
	case "image/png":
		return ct, ".png", true
	case "image/jpeg":
		return ct, ".jpg", true
	case "image/gif":
		return ct, ".gif", true
	case "image/webp":
		return ct, ".webp", true
	case "image/bmp":
		return ct, ".bmp", true
	}
	return "", "", false
}

// asset 一个离线保存的图片或头像。File 是 ZIP 里的文件名（扩展名按实际格式写）。
type asset struct {
	Key  string
	File string
	Mime string
	Data []byte
}

func newAsset(key string, data []byte) (asset, bool) {
	mime, ext, ok := sniffImage(data)
	if !ok {
		return asset{}, false
	}
	return asset{Key: key, File: key + ext, Mime: mime, Data: data}, true
}

// userStat 归档里每个人发了多少条。
type userStat struct {
	ID, Name, Username string
	Count              int
}

func displayName(u *discordgo.User, m *discordgo.Member) string {
	if m != nil && m.Nick != "" {
		return m.Nick
	}
	if u == nil {
		return "未知用户"
	}
	if u.GlobalName != "" {
		return u.GlobalName
	}
	return u.Username
}

func userStats(msgs []*discordgo.Message) []userStat {
	by := map[string]*userStat{}
	var order []string
	for _, m := range msgs {
		if m.Author == nil {
			continue
		}
		s := by[m.Author.ID]
		if s == nil {
			s = &userStat{ID: m.Author.ID, Name: displayName(m.Author, m.Member), Username: m.Author.Username}
			by[m.Author.ID] = s
			order = append(order, m.Author.ID)
		}
		s.Count++
	}
	out := make([]userStat, 0, len(order))
	for _, id := range order {
		out = append(out, *by[id])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}

const exportCSS = `:root{--bg:#313338;--panel:#2b2d31;--text:#dbdee1;--muted:#949ba4;--link:#00a8fc}
body{margin:0;background:var(--bg);color:var(--text);font-family:system-ui,-apple-system,"Segoe UI",Roboto,"PingFang SC","Microsoft YaHei",Arial,sans-serif}
a{color:var(--link);text-decoration:none}a:hover{text-decoration:underline}
.wrap{max-width:1100px;margin:0 auto;padding:24px}
.header{background:var(--panel);border-radius:10px;padding:18px 20px;margin-bottom:18px}
.header h1{margin:0 0 10px 0;font-size:18px}
.header .meta{color:var(--muted);font-size:13px;line-height:1.5;white-space:pre-wrap}
.msg{display:flex;gap:14px;padding:10px 8px;border-radius:8px}
.msg:hover{background:rgba(255,255,255,.03)}
.avatar{width:40px;height:40px;border-radius:50%;flex:0 0 auto;background:#1f2328;object-fit:cover}
.content{flex:1 1 auto;min-width:0}
.line1{display:flex;align-items:baseline;gap:10px;flex-wrap:wrap}
.author{color:#f2f3f5;font-weight:700}.bot{background:#5865f2;color:#fff;border-radius:3px;font-size:10px;padding:1px 4px}
.ts{color:var(--muted);font-size:12px}
.reply,.system{color:var(--muted);font-size:12px}
.text{margin-top:3px;font-size:14px;line-height:1.35;overflow-wrap:anywhere}
.attachments{margin-top:6px;display:flex;flex-direction:column;gap:8px}
.img{max-width:600px;max-height:800px;border-radius:6px;border:1px solid rgba(255,255,255,.08)}
.file{color:var(--muted);font-size:13px}
.embeds{margin-top:8px;display:flex;flex-direction:column;gap:8px}
.embed{max-width:520px;background:rgba(0,0,0,.22);border-left:4px solid rgba(255,255,255,.12);border-radius:6px;padding:10px 12px}
.embed-title{font-weight:700;margin-bottom:6px}
.embed-desc,.embed-field .value{font-size:13px;line-height:1.35;overflow-wrap:anywhere}
.embed-fields{margin-top:8px;display:flex;flex-direction:column;gap:6px}
.embed-field .name{color:var(--muted);font-size:12px;font-weight:700}
.embed-image{margin-top:8px}.embed-image img{max-width:100%;border-radius:6px;border:1px solid rgba(255,255,255,.08)}
.embed-footer{margin-top:8px;color:var(--muted);font-size:12px}
.mention{background:rgba(88,101,242,.3);border-radius:3px;padding:0 2px}
.spoiler{background:#1e1f22;border-radius:3px;padding:0 2px}
.heading{font-weight:700;font-size:16px;margin:6px 0 2px}
code.inline{background:rgba(0,0,0,.35);padding:2px 4px;border-radius:4px}
pre.codeblock{background:rgba(0,0,0,.35);padding:10px;border-radius:8px;overflow-x:auto}
blockquote{margin:4px 0;padding:4px 10px;border-left:4px solid rgba(255,255,255,.15);background:rgba(0,0,0,.2);border-radius:4px}`

// exportDoc 渲染网页要的东西。ImageSrc、AvatarSrc：资源的 key → 网页里的地址（data: 或 assets/…）；没有的用原链接。
type exportDoc struct {
	Title       string
	HeaderLines []string
	Messages    []*discordgo.Message
	ImageSrc    map[string]string
	AvatarSrc   map[string]string
	Roles       map[string]string // 身份组 ID → 名字
}

func (d *exportDoc) names() *names {
	nm := &names{Users: map[string]string{}, Roles: d.Roles}
	for _, m := range d.Messages {
		if m.Author != nil {
			nm.Users[m.Author.ID] = displayName(m.Author, m.Member)
		}
		for _, u := range m.Mentions {
			if _, ok := nm.Users[u.ID]; !ok {
				nm.Users[u.ID] = displayName(u, nil)
			}
		}
	}
	return nm
}

func systemText(m *discordgo.Message) string {
	switch m.Type {
	case discordgo.MessageTypeDefault, discordgo.MessageTypeReply, discordgo.MessageTypeChatInputCommand, discordgo.MessageTypeContextMenuCommand:
		return ""
	case discordgo.MessageTypeChannelPinnedMessage:
		return "标注了一条消息"
	case discordgo.MessageTypeThreadCreated:
		return "开了一个子区：" + m.Content
	case discordgo.MessageTypeGuildMemberJoin:
		return "加入了服务器"
	}
	return "系统消息"
}

func renderEmbed(e *discordgo.MessageEmbed, nm *names) string {
	var b strings.Builder
	border := "rgba(255,255,255,.12)"
	if e.Color != 0 {
		border = colorHex(e.Color)
	}
	b.WriteString(`<div class="embed" style="border-left-color:` + border + `">`)
	n := b.Len()
	if e.Author != nil && e.Author.Name != "" {
		b.WriteString(`<div class="embed-footer">` + esc(e.Author.Name) + `</div>`)
	}
	if t := strings.TrimSpace(e.Title); t != "" {
		if u := safeURL(e.URL); u != "" {
			b.WriteString(`<div class="embed-title"><a href="` + esc(u) + `" target="_blank" rel="noreferrer noopener">` + esc(t) + `</a></div>`)
		} else {
			b.WriteString(`<div class="embed-title">` + esc(t) + `</div>`)
		}
	}
	if d := strings.TrimSpace(e.Description); d != "" {
		b.WriteString(`<div class="embed-desc">` + renderMarkdown(d, nm) + `</div>`)
	}
	if len(e.Fields) > 0 {
		b.WriteString(`<div class="embed-fields">`)
		for _, f := range e.Fields {
			b.WriteString(`<div class="embed-field"><div class="name">` + esc(f.Name) + `</div><div class="value">` + renderMarkdown(f.Value, nm) + `</div></div>`)
		}
		b.WriteString(`</div>`)
	}
	media := ""
	if e.Image != nil {
		media = safeURL(e.Image.URL)
	}
	if media == "" && e.Thumbnail != nil {
		media = safeURL(e.Thumbnail.URL)
	}
	if media != "" {
		b.WriteString(`<div class="embed-image"><img src="` + esc(media) + `" alt="" loading="lazy" referrerpolicy="no-referrer"></div>`)
	}
	var foot []string
	if e.Footer != nil && e.Footer.Text != "" {
		foot = append(foot, e.Footer.Text)
	}
	if e.Timestamp != "" {
		foot = append(foot, e.Timestamp)
	}
	if len(foot) > 0 {
		b.WriteString(`<div class="embed-footer">` + esc(strings.Join(foot, "｜")) + `</div>`)
	}
	if b.Len() == n {
		b.WriteString(`<div class="embed-desc">（空的嵌入内容）</div>`)
	}
	b.WriteString(`</div>`)
	return b.String()
}

func (d *exportDoc) renderMessage(b *strings.Builder, m *discordgo.Message, nm *names) {
	author, authorID, avatarURL, isBot := "未知用户", "", "", false
	if m.Author != nil {
		author, authorID, isBot = displayName(m.Author, m.Member), m.Author.ID, m.Author.Bot
		avatarURL = safeURL(m.Author.AvatarURL("128"))
	}
	b.WriteString(`<div class="msg">`)
	if src := d.AvatarSrc[avatarKey(authorID)]; src != "" {
		b.WriteString(`<img class="avatar" src="` + esc(src) + `" alt="">`)
	} else if avatarURL != "" {
		b.WriteString(`<img class="avatar" src="` + esc(avatarURL) + `" alt="" loading="lazy" referrerpolicy="no-referrer">`)
	} else {
		b.WriteString(`<div class="avatar"></div>`)
	}
	b.WriteString(`<div class="content"><div class="line1"><span class="author">` + esc(author))
	if authorID != "" {
		b.WriteString(`（` + esc(authorID) + `）`)
	}
	b.WriteString(`</span>`)
	if isBot {
		b.WriteString(`<span class="bot">BOT</span>`)
	}
	b.WriteString(`<span class="ts">` + esc(fmtTime(m.Timestamp)))
	if m.EditedTimestamp != nil {
		b.WriteString(`（编辑于 ` + esc(fmtTime(*m.EditedTimestamp)) + `）`)
	}
	b.WriteString(`</span></div>`)
	if m.ReferencedMessage != nil && m.ReferencedMessage.Author != nil {
		b.WriteString(`<div class="reply">↪ 回复 ` + esc(displayName(m.ReferencedMessage.Author, nil)) + `：` + esc(cut(m.ReferencedMessage.Content, 80)) + `</div>`)
	}
	if sys := systemText(m); sys != "" {
		b.WriteString(`<div class="system">` + esc(sys) + `</div>`)
	} else if m.Content != "" {
		b.WriteString(`<div class="text">` + renderMarkdown(m.Content, nm) + `</div>`)
	}
	for _, s := range m.StickerItems {
		b.WriteString(`<div class="file">贴纸：` + esc(s.Name) + `</div>`)
	}
	if len(m.Embeds) > 0 {
		b.WriteString(`<div class="embeds">`)
		for _, e := range m.Embeds {
			b.WriteString(renderEmbed(e, nm))
		}
		b.WriteString(`</div>`)
	}
	if len(m.Attachments) > 0 {
		b.WriteString(`<div class="attachments">`)
		for _, a := range m.Attachments {
			origin := safeURL(a.URL)
			name := a.Filename
			if name == "" {
				name = "附件"
			}
			if isImage(a) {
				src := d.ImageSrc[imageKey(m.ID, a)]
				remote := src == ""
				if remote {
					src = origin
				}
				if src == "" {
					b.WriteString(`<div class="file">🖼️ ` + esc(name) + `</div>`)
					continue
				}
				b.WriteString(`<div class="att">`)
				img := `<img class="img" src="` + esc(src) + `" alt="` + esc(name) + `"`
				if remote {
					img += ` loading="lazy" referrerpolicy="no-referrer"`
				}
				img += `>`
				if origin != "" {
					b.WriteString(`<a href="` + esc(origin) + `" target="_blank" rel="noreferrer noopener">` + img + `</a>` +
						`<div class="file">🔗 <a href="` + esc(origin) + `" target="_blank" rel="noreferrer noopener">原图链接</a>（` + esc(name) + `）</div>`)
				} else {
					b.WriteString(img)
				}
				b.WriteString(`</div>`)
				continue
			}
			if origin != "" {
				b.WriteString(`<div class="file">📎 <a href="` + esc(origin) + `" target="_blank" rel="noreferrer noopener">` + esc(name) + `</a></div>`)
			} else {
				b.WriteString(`<div class="file">📎 ` + esc(name) + `</div>`)
			}
		}
		b.WriteString(`</div>`)
	}
	b.WriteString("</div></div>\n")
}

// HTML 渲染整个网页。
func (d *exportDoc) HTML() []byte {
	var b strings.Builder
	b.Grow(4096 + 600*len(d.Messages))
	b.WriteString("<!doctype html>\n<html lang=\"zh-CN\">\n<head>\n<meta charset=\"utf-8\">\n")
	b.WriteString(`<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src * data:; style-src 'unsafe-inline'">` + "\n")
	b.WriteString(`<meta name="viewport" content="width=device-width, initial-scale=1">` + "\n")
	b.WriteString("<title>" + esc(d.Title) + "</title>\n<style>" + exportCSS + "</style>\n</head>\n<body>\n<div class=\"wrap\">\n")
	b.WriteString(`<div class="header"><h1>📌 ` + esc(d.Title) + `</h1><div class="meta">` + esc(strings.Join(d.HeaderLines, "\n")) + "</div></div>\n<div class=\"messages\">\n")
	nm := d.names()
	for _, m := range d.Messages {
		d.renderMessage(&b, m, nm)
	}
	b.WriteString("</div>\n</div>\n</body>\n</html>\n")
	return []byte(b.String())
}

func dataURL(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// archiveFile 导出的结果。
type archiveFile struct {
	Mode     string // html / zip
	Data     []byte
	Warnings []string
	Stats    []userStat
}

// buildArchive 按大小选一种形式：单个网页（图片嵌在里面）→ ZIP → 只留图片链接的网页。limit 是能上传的最大字节数。
func buildArchive(doc *exportDoc, images, avatars []asset, limit int64, warnings []string) (*archiveFile, error) {
	out := &archiveFile{Warnings: warnings, Stats: userStats(doc.Messages)}
	var media int64
	for _, a := range images {
		media += int64(len(a.Data))
	}
	for _, a := range avatars {
		media += int64(len(a.Data))
	}
	has := len(images)+len(avatars) > 0
	urlsOnly := func() (*archiveFile, error) {
		doc.ImageSrc, doc.AvatarSrc = nil, nil
		out.Mode, out.Data = "html", doc.HTML()
		if int64(len(out.Data)) > limit {
			return nil, fmt.Errorf("归档网页有 %d MB，超过了能上传的 %d MB（消息太多）。请把 upload_limit_mb 调大，或联系维护者", len(out.Data)>>20, limit>>20)
		}
		return out, nil
	}
	// 1. 单个网页：图片转成 base64 嵌进去（会大三分之一），估下来放得下才做
	if !has || media*4/3+512*int64(len(images)+len(avatars)) <= limit {
		doc.ImageSrc, doc.AvatarSrc = map[string]string{}, map[string]string{}
		for _, a := range images {
			doc.ImageSrc[a.Key] = dataURL(a.Mime, a.Data)
		}
		for _, a := range avatars {
			doc.AvatarSrc[a.Key] = dataURL(a.Mime, a.Data)
		}
		if page := doc.HTML(); int64(len(page)) <= limit {
			out.Mode, out.Data = "html", page
			return out, nil
		}
	} else {
		out.Warnings = append(out.Warnings, "离线资源较多：没有嵌进单个网页，改用 ZIP 或只留链接。")
	}
	if !has {
		return urlsOnly()
	}
	if media > limit {
		out.Warnings = append(out.Warnings, "离线资源体积超过上传限制：没有打包图片，只保留了原始链接。")
		return urlsOnly()
	}
	// 2. ZIP：index.html + assets/
	doc.ImageSrc, doc.AvatarSrc = map[string]string{}, map[string]string{}
	for _, a := range images {
		doc.ImageSrc[a.Key] = "assets/" + a.File
	}
	for _, a := range avatars {
		doc.AvatarSrc[a.Key] = "assets/avatars/" + a.File
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name string, data []byte) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	if err := write("index.html", doc.HTML()); err != nil {
		return nil, err
	}
	for _, a := range images {
		if err := write("assets/"+a.File, a.Data); err != nil {
			return nil, err
		}
	}
	for _, a := range avatars {
		if err := write("assets/avatars/"+a.File, a.Data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if int64(buf.Len()) <= limit {
		out.Mode, out.Data = "zip", buf.Bytes()
		return out, nil
	}
	// 3. 还是太大：不保存图片，只留链接
	out.Warnings = append(out.Warnings, "归档文件过大：已降级为只记录图片链接（没有离线保存）。")
	return urlsOnly()
}

// fetchFunc 下载一个资源，最多读 max 字节（0＝用默认上限）。超了返回 errTooBig。
type fetchFunc func(url string, max int64) (data []byte, err error)

var errTooBig = fmt.Errorf("文件太大")

// collectAssets 下载要离线保存的头像和图片附件。budget 是总预算（0＝不限），single 是单张图片上限（0＝不限）。
// 下载失败、超预算的都只是不保存（网页里留原链接），不算归档失败。
func collectAssets(msgs []*discordgo.Message, budget, single int64, fetch fetchFunc) (images, avatars []asset, warnings []string) {
	var used int64
	var overBudget, overSize, failed int
	room := func(size int64) bool { return budget <= 0 || used+size <= budget }
	left := func() int64 {
		if budget <= 0 {
			return 0
		}
		return budget - used
	}
	seen := map[string]bool{}
	for _, m := range msgs {
		if u := m.Author; u != nil && !seen[u.ID] {
			seen[u.ID] = true
			if url := safeURL(u.AvatarURL("128")); url != "" {
				if budget > 0 && used >= budget {
					overBudget++
				} else if data, err := fetch(url, left()); err == errTooBig {
					overBudget++
				} else if err == nil {
					if as, ok := newAsset(avatarKey(u.ID), data); ok {
						used += int64(len(data))
						avatars = append(avatars, as)
					}
				}
			}
		}
		for _, a := range m.Attachments {
			url := safeURL(a.URL)
			if !isImage(a) || url == "" {
				continue
			}
			size := int64(a.Size)
			if single > 0 && size > single {
				overSize++
				continue
			}
			if !room(size) || (budget > 0 && used >= budget) {
				overBudget++
				continue
			}
			max := left()
			if single > 0 && (max == 0 || single < max) {
				max = single
			}
			data, err := fetch(url, max)
			switch {
			case err == errTooBig && single > 0 && (budget <= 0 || single <= left()):
				overSize++
				continue
			case err == errTooBig:
				overBudget++
				continue
			case err != nil:
				failed++
				continue
			}
			as, ok := newAsset(imageKey(m.ID, a), data)
			if !ok {
				failed++
				continue
			}
			used += int64(len(data))
			images = append(images, as)
		}
	}
	if overSize > 0 {
		warnings = append(warnings, fmt.Sprintf("%d 张图片超过单张离线上限，只保留了原始链接。", overSize))
	}
	if overBudget > 0 {
		warnings = append(warnings, fmt.Sprintf("%d 个图片或头像超过离线保存预算，只保留了原始链接。", overBudget))
	}
	if failed > 0 {
		warnings = append(warnings, fmt.Sprintf("%d 张图片下载失败或不是常见的图片格式，只保留了原始链接。", failed))
	}
	return images, avatars, warnings
}
