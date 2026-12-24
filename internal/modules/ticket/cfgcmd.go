package ticket

// 工单配置的四个命令：下载、查看哈希、上传、重载。
//
// 生效的设置＝上传过的版本（存在库里），没有就用配置文件 ticket 段。
// 模块开关（enabled）和平台收件的两项（intake_*）只认配置文件，上传改不了：
// 一个决定 bot 启动时注册什么，一个决定 bot 信谁的消息，都不该在聊天里就能改。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	kvOverride = "ticket:config_override" // 上传的配置（YAML）；空＝用配置文件
	kvMeta     = "ticket:config_meta"     // 谁在什么时候传的

	maxConfigBytes = 512 << 10
	minHashPrefix  = 12
)

// pendingUpload 传上来、等确认的配置。
type pendingUpload struct {
	At   time.Time
	YAML []byte
	Cfg  *config.Ticket
	Name string
}

type overrideMeta struct {
	By   string `json:"by"`
	At   int64  `json:"at"`
	Hash string `json:"hash"`
}

// pin 把只认配置文件的几项按配置文件的来。
func (m *Module) pin(t *config.Ticket) *config.Ticket {
	f := m.fileTicket()
	t.Enabled, t.IntakeChannelID, t.IntakeSenderID = f.Enabled, f.IntakeChannelID, f.IntakeSenderID
	return t
}

func (m *Module) fileTicket() *config.Ticket {
	if m.file == nil {
		return &config.Ticket{}
	}
	return &m.file.Ticket
}

func (m *Module) aliases() map[string]string {
	if m.file == nil {
		return nil
	}
	return m.file.Aliases
}

// loadOverride 启动时读上传过的配置。读不出来、校验不过就用配置文件的，并记一条日志。
func (m *Module) loadOverride(ctx context.Context, rt *core.Runtime) {
	raw, err := rt.Store.Get(ctx, kvOverride)
	if err != nil || strings.TrimSpace(raw) == "" {
		if err != nil {
			rt.Log.Error("工单：读上传的配置失败，用配置文件的", "err", err)
		}
		return
	}
	t, err := config.ParseTicketYAML([]byte(raw), m.aliases(), m.fileTicket())
	if err != nil {
		rt.Log.Error("工单：上传的配置现在校验不过，用配置文件的", "err", err)
		return
	}
	m.cur.Store(t)
	rt.Log.Info("工单：用的是上传的配置", "hash", t.Hash()[:minHashPrefix])
}

// sourceLine 现在生效的是哪一份。
func (m *Module) sourceLine(ctx context.Context, rt *core.Runtime) string {
	raw, _ := rt.Store.Get(ctx, kvOverride)
	if strings.TrimSpace(raw) == "" {
		return "来源：配置文件"
	}
	var meta overrideMeta
	if s, _ := rt.Store.Get(ctx, kvMeta); s != "" {
		_ = json.Unmarshal([]byte(s), &meta)
	}
	if meta.By == "" {
		return "来源：上传的版本"
	}
	return fmt.Sprintf("来源：<@%s> 在 <t:%d:f> 上传的版本", meta.By, meta.At)
}

func (m *Module) onHash(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if !rt.CheckOnly(ctx, i, &core.Action{Kind: kindConfig, Extra: map[string]string{"op": "hash"}}) {
		return
	}
	cfg := m.cfg()
	rt.ReplyEphemeral(i, fmt.Sprintf("现在生效的工单配置 SHA-256：\n`%s`\n%s\n类型 %d 个，身份组 %d 组。",
		cfg.Hash(), m.sourceLine(ctx, rt), len(cfg.Types), len(cfg.RoleGroups)))
}

func (m *Module) onDownload(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if !rt.CheckOnly(ctx, i, &core.Action{Kind: kindConfig, Extra: map[string]string{"op": "download"}}) {
		return
	}
	cfg := m.cfg()
	b, err := cfg.YAML()
	if err != nil {
		rt.ReplyEphemeral(i, "出错了："+err.Error())
		return
	}
	text := fmt.Sprintf("现在生效的工单配置。SHA-256：\n`%s`\n%s\n改好后用「上传配置」传回来，哈希填上面这串（前 %d 位就够）。\n"+
		"模块开关和平台收件（enabled、intake_*）只认服务器上的配置文件，在这里改了不算。", cfg.Hash(), m.sourceLine(ctx, rt), minHashPrefix)
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text,
		Files:           []*discordgo.File{{Name: "ticket-" + cfg.Hash()[:8] + ".yaml", ContentType: "application/yaml", Reader: bytes.NewReader(b)}},
		AllowedMentions: noMentions()}); err != nil {
		rt.ReplyEphemeral(i, "发送配置文件失败："+core.ExplainError(err))
	}
}

// hashMatches 填的哈希是不是现在生效那份的（至少前 12 位，只能是十六进制）。
func hashMatches(given, current string) bool {
	given = strings.ToLower(strings.TrimSpace(given))
	if len(given) < minHashPrefix || len(given) > len(current) {
		return false
	}
	for _, c := range given {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return strings.HasPrefix(current, given)
}

func (m *Module) onUpload(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, attachmentID, hash string) {
	// 先按能力表查一遍（下载附件之前），真正换配置时 Propose 还会再查
	if !rt.CheckOnly(ctx, i, &core.Action{Kind: kindConfig, Extra: map[string]string{"op": "upload_check"}}) {
		return
	}
	var att *discordgo.MessageAttachment
	if r := i.ApplicationCommandData().Resolved; r != nil {
		att = r.Attachments[attachmentID]
	}
	if att == nil {
		rt.ReplyEphemeral(i, "没有收到配置文件。")
		return
	}
	if att.Size > maxConfigBytes {
		rt.ReplyEphemeral(i, fmt.Sprintf("配置文件太大（%d KB），最多 %d KB。", att.Size>>10, maxConfigBytes>>10))
		return
	}
	if !hashMatches(hash, m.cfg().Hash()) {
		rt.ReplyEphemeral(i, fmt.Sprintf("哈希对不上：要填现在生效那份配置的 SHA-256（至少前 %d 位）。\n"+
			"可能是别人刚改过配置。请重新「下载配置」，在新的那份上改，再上传。", minHashPrefix))
		return
	}
	// fetchAsset 只从 Discord 自己的地址下载（附件地址不对会报错，不会去别处下）
	b, err := m.fetchAsset(ctx)(att.URL, maxConfigBytes)
	if errors.Is(err, errTooBig) {
		rt.ReplyEphemeral(i, fmt.Sprintf("配置文件太大，最多 %d KB。", maxConfigBytes>>10))
		return
	}
	if err != nil {
		rt.ReplyEphemeral(i, "下载配置文件失败："+err.Error())
		return
	}
	t, err := config.ParseTicketYAML(b, m.aliases(), m.fileTicket())
	if err != nil {
		rt.ReplyEphemeral(i, cut("这份配置有问题，没有生效：\n```\n"+strings.ReplaceAll(err.Error(), "```", "'''")+"\n```", 1900))
		return
	}
	a := &core.Action{ID: core.NewID(), Kind: kindConfig, Extra: map[string]string{"op": "upload", "old": m.cfg().Hash(), "new": t.Hash(),
		"types": fmt.Sprint(len(t.Types)), "groups": fmt.Sprint(len(t.RoleGroups)), "file": cut(att.Filename, 80)}}
	m.uploads.Store(a.ID, &pendingUpload{At: time.Now(), YAML: b, Cfg: t, Name: att.Filename})
	rt.Propose(ctx, i, a)
}

func (m *Module) describeConfig(a *core.Action) []string {
	switch a.Extra["op"] {
	case "upload":
		return []string{
			"换成上传的工单配置，马上生效（重启后也用这一份）",
			fmt.Sprintf("文件：%s（类型 %s 个，身份组 %s 组）", a.Extra["file"], a.Extra["types"], a.Extra["groups"]),
			"原来的哈希：`" + cut(a.Extra["old"], minHashPrefix) + "`　新的哈希：`" + cut(a.Extra["new"], minHashPrefix) + "`",
			"模块开关和平台收件（enabled、intake_*）不变，只认服务器上的配置文件",
		}
	case "reload":
		if a.Extra["drop"] == "1" {
			return []string{"重新读服务器上的配置文件，并丢掉上传的版本：工单设置改回配置文件里写的"}
		}
		return []string{"重新读服务器上的配置文件里的工单设置", "要是有上传的版本，还是以上传的为准（想改回配置文件，勾上「丢弃上传版本」）"}
	}
	return []string{"查看工单配置"}
}

// configPath 配置文件在哪（和启动时一样看 BOT_CONFIG）。
func configPath() string {
	if p := os.Getenv("BOT_CONFIG"); p != "" {
		return p
	}
	return "config/config.yaml"
}

func (m *Module) execConfig(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	switch a.Extra["op"] {
	case "upload":
		v, ok := m.uploads.LoadAndDelete(a.ID)
		if !ok {
			return "", errors.New("这次上传已经过期了（或者 bot 重启过），请重新上传")
		}
		up := v.(*pendingUpload)
		if cur := m.cfg().Hash(); cur != a.Extra["old"] {
			return "", errors.New("在你确认之前，配置已经被别人改过了。请重新下载、修改、上传")
		}
		if err := rt.Store.Set(ctx, kvOverride, string(up.YAML)); err != nil {
			return "", err
		}
		meta, _ := json.Marshal(overrideMeta{By: a.ActorID, At: time.Now().Unix(), Hash: up.Cfg.Hash()})
		_ = rt.Store.Set(ctx, kvMeta, string(meta))
		m.cur.Store(m.pin(up.Cfg))
		return fmt.Sprintf("工单配置已更新，马上生效。新的 SHA-256：`%s`", up.Cfg.Hash()), nil
	case "reload":
		c, err := config.Load(configPath())
		if err != nil {
			return "", fmt.Errorf("配置文件读不了，工单设置没有变：%w", err)
		}
		fresh := c.Ticket
		m.pin(&fresh) // 开关和收件要重启才换
		note := ""
		if c.Ticket.Enabled != m.fileTicket().Enabled || c.Ticket.IntakeChannelID != m.fileTicket().IntakeChannelID || c.Ticket.IntakeSenderID != m.fileTicket().IntakeSenderID {
			note = "\n注意：配置文件里的模块开关或平台收件设置变了，这几项要重启 bot 才生效。"
		}
		if a.Extra["drop"] == "1" {
			if err := rt.Store.Set(ctx, kvOverride, ""); err != nil {
				return "", err
			}
			_ = rt.Store.Set(ctx, kvMeta, "")
		} else if raw, _ := rt.Store.Get(ctx, kvOverride); strings.TrimSpace(raw) != "" {
			t, err := config.ParseTicketYAML([]byte(raw), c.Aliases, m.fileTicket())
			if err != nil {
				return "", fmt.Errorf("上传的那份配置按新的配置文件校验不过，工单设置没有变（可以勾上「丢弃上传版本」改回配置文件）：%w", err)
			}
			m.cur.Store(t)
			return fmt.Sprintf("已重新读取。现在生效的还是上传的版本，SHA-256：`%s`%s", t.Hash(), note), nil
		}
		m.cur.Store(&fresh)
		return fmt.Sprintf("已重新读取配置文件里的工单设置，SHA-256：`%s`%s", fresh.Hash(), note), nil
	}
	return "", errors.New("不认识的配置操作")
}

// readLimited 最多读 max 字节，超了报 errTooBig。
func readLimited(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errTooBig
	}
	return b, nil
}
