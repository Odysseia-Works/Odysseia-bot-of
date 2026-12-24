package ticket

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

const evil = `<script>alert(1)</script><img src=x onerror=alert(2)>"'&`

func TestExportEscapes(t *testing.T) {
	ts := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	msgs := []*discordgo.Message{
		{ID: "100000000000000701", Timestamp: ts, Content: "内容 " + evil + " **粗**",
			Author: &discordgo.User{ID: "100000000000000702", Username: "u" + evil, GlobalName: "名字" + evil},
			Attachments: []*discordgo.MessageAttachment{
				{ID: "a1", Filename: "图" + evil + ".png", URL: "https://cdn.discordapp.com/x.png", ContentType: "image/png"},
				{ID: "a2", Filename: "文件" + evil + ".txt", URL: "javascript:alert(3)"},
			},
			Embeds: []*discordgo.MessageEmbed{{Title: "标题" + evil, URL: "javascript:alert(4)", Description: "描述" + evil,
				Fields:    []*discordgo.MessageEmbedField{{Name: "名" + evil, Value: "值" + evil}},
				Image:     &discordgo.MessageEmbedImage{URL: "javascript:alert(5)"},
				Footer:    &discordgo.MessageEmbedFooter{Text: "脚" + evil},
				Author:    &discordgo.MessageEmbedAuthor{Name: "作者" + evil},
				Timestamp: "2026-12-01T08:30:00Z"}},
			ReferencedMessage: &discordgo.Message{Content: "被回复" + evil, Author: &discordgo.User{Username: "回" + evil}},
			StickerItems:      []*discordgo.StickerItem{{Name: "贴纸" + evil}},
		},
	}
	doc := &exportDoc{Title: "投诉归档 " + evil, HeaderLines: []string{"投诉人：" + evil}, Messages: msgs}
	page := string(doc.HTML())
	for _, bad := range []string{"<script>", "<img src=x", "javascript:", `"'&<`} {
		if strings.Contains(page, bad) {
			t.Errorf("网页里不该出现 %q", bad)
		}
	}
	for _, want := range []string{
		"&lt;script&gt;alert(1)&lt;/script&gt;", // 文字转义后还在
		"名字&lt;script&gt;",                      // 用户名
		"图&lt;script&gt;",                       // 文件名
		"<strong>粗</strong>",
		"Content-Security-Policy", "default-src &#39;none&#39;", // 禁脚本
		"2026/12/01 08:30",
	} {
		if !strings.Contains(page, want) && !(want == "default-src &#39;none&#39;" && strings.Contains(page, "default-src 'none'")) {
			t.Errorf("网页里缺 %q", want)
		}
	}
	if strings.Count(page, "<script") != 0 {
		t.Error("网页里不能有脚本")
	}
}

func TestMarkdown(t *testing.T) {
	nm := &names{Users: map[string]string{"100000000000000801": "张三<b>"}, Roles: map[string]string{"100000000000000802": "管理组"}}
	cases := map[string]string{
		"**粗** *斜* __下__ ~~删~~ ||剧透||": "<strong>粗</strong> <em>斜</em> <u>下</u> <del>删</del> <span class=\"spoiler\">剧透</span>",
		"`a**b**<c>`":                          `<code class="inline">a**b**&lt;c&gt;</code>`,
		"```go\nx := <y>\n```":                 `<pre class="codeblock"><code>x := &lt;y&gt;</code></pre>`,
		"看 https://example.com/a_b_c?x=1&y=2。": `看 <a href="https://example.com/a_b_c?x=1&amp;y=2" target="_blank" rel="noreferrer noopener">https://example.com/a_b_c?x=1&amp;y=2</a>。`,
		"<@100000000000000801> <@&100000000000000802> <@&100000000000000803>": `<span class="mention">@张三&lt;b&gt;</span> <span class="mention">@管理组</span> <span class="mention">@身份组 100000000000000803</span>`,
		"<#100000000000000804> <:wave:100000000000000805>":                    `<span class="mention">#频道 100000000000000804</span> :wave:`,
		"> 引用\n# 标题\n普通":                                                      `<blockquote>引用</blockquote><div class="heading">标题</div>普通`,
		"<t:0:f>":                                                             "1970/01/01 00:00",
		"javascript:alert(1)":                                                 "javascript:alert(1)", // 不是链接，只是文字
		"\ue0000\ue001 占位":                                                    "0 占位",                // 用户写的占位字符被去掉，不会换成别的内容
	}
	for in, want := range cases {
		if got := renderMarkdown(in, nm); got != want {
			t.Errorf("%q\n得到 %q\n应为 %q", in, got, want)
		}
	}
	if renderMarkdown("", nil) != "" {
		t.Error("空的")
	}
	// 网址里带引号、尖括号的不能逃出 href
	got := renderMarkdown(`https://e.com/"onmouseover=alert(1)`, nil)
	if strings.Contains(got, `"onmouseover`) {
		t.Errorf("网址逃出了属性：%s", got)
	}
}

func TestSafeAndFilenames(t *testing.T) {
	if safeURL("javascript:x") != "" || safeURL(" data:text/html,x") != "" || safeURL("https://a.b/c") != "https://a.b/c" {
		t.Error("safeURL")
	}
	if got := sanitizeFilename("../../etc/passwd"); strings.Contains(got, "/") || strings.HasPrefix(got, ".") {
		t.Errorf("文件名不能带路径：%q", got)
	}
	if sanitizeFilename("中文.png") != "png" || sanitizeFilename("") != "file" {
		t.Errorf("%q %q", sanitizeFilename("中文.png"), sanitizeFilename(""))
	}
	if !discordHost("cdn.discordapp.com") || !discordHost("media.discordapp.net") || discordHost("discordapp.com.evil.com") || discordHost("evil.com") {
		t.Error("discordHost")
	}
}

var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 100)...)

func TestSniffImage(t *testing.T) {
	if _, ext, ok := sniffImage(pngBytes); !ok || ext != ".png" {
		t.Error("PNG")
	}
	for name, b := range map[string][]byte{"SVG": []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"网页": []byte("<html><script>alert(1)</script>"), "空": nil} {
		if _, _, ok := sniffImage(b); ok {
			t.Errorf("%s 伪装成图片的不能保存", name)
		}
	}
}

func imgMsg(id string, n int) *discordgo.Message {
	m := &discordgo.Message{ID: id, Author: &discordgo.User{ID: "100000000000000901", Username: "u"}}
	for i := 0; i < n; i++ {
		m.Attachments = append(m.Attachments, &discordgo.MessageAttachment{ID: id + string(rune('a'+i)), Filename: "p.png",
			URL: "https://cdn.discordapp.com/" + id + string(rune('a'+i)) + ".png", Size: len(pngBytes)})
	}
	return m
}

func TestCollectAssetsBudget(t *testing.T) {
	fetch := func(url string, max int64) ([]byte, error) {
		if strings.Contains(url, "fail") {
			return nil, errors.New("404")
		}
		if max > 0 && int64(len(pngBytes)) > max {
			return nil, errTooBig
		}
		return pngBytes, nil
	}
	msgs := []*discordgo.Message{imgMsg("100000000000000911", 3)}
	imgs, avs, warn := collectAssets(msgs, 0, 0, fetch)
	if len(imgs) != 3 || len(avs) != 1 || len(warn) != 0 { // 没设头像的也有默认头像
		t.Errorf("不限预算全下：%d 张、%d 头像，%v", len(imgs), len(avs), warn)
	}
	failing := imgMsg("100000000000000913", 1)
	failing.Attachments[0].URL = "https://cdn.discordapp.com/fail.png"
	if imgs, _, warn := collectAssets([]*discordgo.Message{failing}, 0, 0, fetch); len(imgs) != 0 || len(warn) != 1 {
		t.Errorf("下载失败只留链接：%v", warn)
	}
	budget := int64(len(pngBytes)) * 2
	imgs, avs, warn = collectAssets(msgs, budget, 0, fetch)
	if int64(len(imgs)+len(avs))*int64(len(pngBytes)) > budget || len(warn) == 0 {
		t.Errorf("超预算的只留链接：%d 张、%d 头像，%v", len(imgs), len(avs), warn)
	}
	big := imgMsg("100000000000000912", 1)
	big.Attachments[0].Size = 10 << 20
	imgs, _, warn = collectAssets([]*discordgo.Message{big}, 0, 1<<20, fetch)
	if len(imgs) != 0 || !strings.Contains(strings.Join(warn, ""), "单张") {
		t.Errorf("超单张上限：%v", warn)
	}
}

func TestBuildArchiveModes(t *testing.T) {
	msgs := []*discordgo.Message{imgMsg("100000000000000921", 2)}
	bigPNG := append(append([]byte{}, pngBytes...), make([]byte, 30000)...)
	var imgs []asset
	for _, a := range msgs[0].Attachments {
		as, ok := newAsset(imageKey(msgs[0].ID, a), bigPNG)
		if !ok {
			t.Fatal("PNG 应能保存")
		}
		imgs = append(imgs, as)
	}
	doc := func() *exportDoc { return &exportDoc{Title: "t", Messages: msgs} }
	// 放得下：单个网页，图片嵌进去
	f, err := buildArchive(doc(), imgs, nil, 1<<20, nil)
	if err != nil || f.Mode != "html" || !bytes.Contains(f.Data, []byte("data:image/png;base64,")) {
		t.Fatalf("单个网页：%v", err)
	}
	if len(f.Stats) != 1 || f.Stats[0].Count != 1 {
		t.Errorf("发言统计：%+v", f.Stats)
	}
	// 嵌进去放不下、打包放得下：ZIP
	page := len(doc().HTML())
	f, err = buildArchive(doc(), imgs, nil, int64(page+2*len(bigPNG)+2000), nil)
	if err != nil || f.Mode != "zip" {
		t.Fatalf("ZIP：%v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(f.Data), int64(len(f.Data)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, zf := range zr.File {
		names = append(names, zf.Name)
		if strings.Contains(zf.Name, "..") || strings.HasPrefix(zf.Name, "/") {
			t.Errorf("ZIP 里的路径不安全：%s", zf.Name)
		}
	}
	if len(names) != 3 || names[0] != "index.html" {
		t.Errorf("ZIP 内容：%v", names)
	}
	// 都放不下：只留链接
	f, err = buildArchive(doc(), imgs, nil, int64(page+100), nil)
	if err != nil || f.Mode != "html" || bytes.Contains(f.Data, []byte("data:image")) || len(f.Warnings) == 0 {
		t.Fatalf("只留链接：%v", err)
	}
	// 连网页本身都放不下：报错
	if _, err := buildArchive(doc(), nil, nil, 10, nil); err == nil {
		t.Error("网页本身超限应报错")
	}
}

func TestUploadLimit(t *testing.T) {
	cfg := testCfg()
	if uploadLimit(cfg, discordgo.PremiumTierNone) != (10<<20)*95/100 || uploadLimit(cfg, discordgo.PremiumTier3) != (100<<20)*95/100 {
		t.Error("按加成等级")
	}
	cfg.UploadLimitMB = 25
	if uploadLimit(cfg, discordgo.PremiumTierNone) != (25<<20)*95/100 {
		t.Error("配置写了用配置的")
	}
}
