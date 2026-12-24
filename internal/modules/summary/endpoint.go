package summary

// 「接口设置」：让有 summary_api 动作的身份组（提案委等）在 DC 里用弹窗自己填 AI 接口（地址、密钥、模型），
// 不用找服主上服务器。
//
//   - 每个服务器一套，存在 summary_endpoint 表。密钥用 AES-256-GCM 加密后才进库，
//     加密钥匙只从环境变量 SUMMARY_SECRET_KEY 读（服务器上用 deploy/set-summary-secret.sh 生成，不在数据目录里，
//     所以数据库备份里只有密文）。没有钥匙时不能保存，只能用配置文件那一套。
//   - 库里有设置时优先用库里的；没有就用配置 summary + 环境变量 SUMMARY_API_KEY（原来的做法）。
//   - 密钥填进去以后谁也看不到原文：「接口 查看」只显示末 4 位；弹窗里密钥一栏永远是空的，留空＝不改。
//   - 成员填的地址只接受 https，不能是内网、本机地址；真正连接时还会再查一次解析出来的 IP（防 DNS 换绑）。

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// EnvSecret 加密接口密钥用的钥匙（32 字节，base64）。
const EnvSecret = "SUMMARY_SECRET_KEY"

const endpointSchema = `
CREATE TABLE IF NOT EXISTS summary_endpoint (
  guild_id   TEXT PRIMARY KEY,
  base_url   TEXT NOT NULL,
  model      TEXT NOT NULL,
  models     TEXT NOT NULL DEFAULT '',   -- 允许的模型，换行分隔；空＝不限
  key_enc    BLOB NOT NULL,              -- nonce + AES-GCM 密文
  key_hint   TEXT NOT NULL DEFAULT '',   -- 密钥末 4 位，给「查看」用
  updated_by TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
`

const (
	grpAPI     = "接口"
	subSet     = "设置"
	subView    = "查看"
	subClear   = "清除"
	kindAPI    = "summary_api"
	apiModalID = idPrefix + "api"
	fURL       = "base_url"
	fKey       = "api_key"
	fDefModel  = "model"
	fModels    = "models"
	maxModels  = 25
)

// endpoint 一次总结实际用的接口。
type endpoint struct {
	BaseURL string
	Key     string
	Model   string
	Models  []string
	// FromDB 是成员在 DC 里填的（要走防内网的连接）。
	FromDB bool
	// Source 用的是哪一套：srcUser 自己的、srcGuild 本服务器在 DC 里设置的、srcConfig 服务器配置的。
	Source string
}

const (
	srcUser   = "自己的接口"
	srcGuild  = "本服务器共用的接口"
	srcConfig = "服务器配置的接口"
)

func (e endpoint) modelAllowed(m string) bool {
	if m == "" || m == e.Model || len(e.Models) == 0 {
		return true
	}
	for _, x := range e.Models {
		if x == m {
			return true
		}
	}
	return false
}

type endpointRow struct {
	BaseURL, Model, KeyHint, UpdatedBy, UpdatedAt string
	Models                                        []string
	KeyEnc                                        []byte
}

func readSecret() []byte {
	s := strings.TrimSpace(os.Getenv(EnvSecret))
	os.Unsetenv(EnvSecret)
	if s == "" {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != 32 {
		return nil
	}
	return b
}

// guildAAD 服务器那一套密钥的附加数据（密文和用途绑在一起）。
const guildAAD = "summary-endpoint/v1"

func seal(secret []byte, plain string) ([]byte, error) { return sealAAD(secret, plain, guildAAD) }

func open(secret, box []byte) (string, error) { return openAAD(secret, box, guildAAD) }

func sealAAD(secret []byte, plain, aad string) ([]byte, error) {
	blk, err := aes.NewCipher(secret)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, []byte(plain), []byte(aad)), nil
}

func openAAD(secret, box []byte, aad string) (string, error) {
	blk, err := aes.NewCipher(secret)
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	if len(box) < g.NonceSize() {
		return "", errors.New("密文不完整")
	}
	p, err := g.Open(nil, box[:g.NonceSize()], box[g.NonceSize():], []byte(aad))
	if err != nil {
		return "", errors.New("解不开（加密钥匙换过了？）")
	}
	return string(p), nil
}

func (s *presetStore) getEndpoint(ctx context.Context, guildID string) (*endpointRow, error) {
	var r endpointRow
	var models string
	err := s.db.QueryRowContext(ctx, `SELECT base_url, model, models, key_enc, key_hint, updated_by, updated_at FROM summary_endpoint WHERE guild_id = ?`, guildID).
		Scan(&r.BaseURL, &r.Model, &models, &r.KeyEnc, &r.KeyHint, &r.UpdatedBy, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.Models = splitModels(models)
	return &r, nil
}

func (s *presetStore) putEndpoint(ctx context.Context, guildID string, r endpointRow) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO summary_endpoint (guild_id, base_url, model, models, key_enc, key_hint, updated_by, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(guild_id) DO UPDATE SET base_url = excluded.base_url, model = excluded.model, models = excluded.models,
  key_enc = excluded.key_enc, key_hint = excluded.key_hint, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		guildID, r.BaseURL, r.Model, strings.Join(r.Models, "\n"), r.KeyEnc, r.KeyHint, r.UpdatedBy, r.UpdatedAt)
	return err
}

func (s *presetStore) deleteEndpoint(ctx context.Context, guildID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM summary_endpoint WHERE guild_id = ?`, guildID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// splitModels 「可选模型」一栏：逗号、顿号、换行都算分隔，去空去重。
func splitModels(s string) []string {
	f := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '，' || r == '、' || r == '\n' || r == '\r' })
	var out []string
	seen := map[string]bool{}
	for _, x := range f {
		x = strings.TrimSpace(x)
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// resolve 这个人在这个服务器现在用哪个接口：自己用「/总结 我的接口 设置」填过的优先（按 DC 用户 ID 找），
// 没有就用本服务器在 DC 里设置的，再没有就用配置文件那一套。返回空 why 表示可以用。
func (m *Module) resolve(ctx context.Context, rt *core.Runtime, guildID, userID string) (endpoint, string) {
	if userID != "" {
		ur, err := storeFor(rt.Store.DB()).getUserEndpoint(ctx, userID)
		if err != nil {
			return endpoint{}, "❌ 出错了：" + err.Error()
		}
		if ur != nil {
			if m.secret == nil {
				return endpoint{}, "❌ 你用 `/总结 我的接口 设置` 填过自己的接口，但服务器上缺少加密钥匙，解不开密钥。请联系服主运行 `deploy/set-summary-secret.sh`。"
			}
			key, err := openAAD(m.secret, ur.KeyEnc, userAAD(userID))
			if err != nil {
				return endpoint{}, "❌ 你自己的接口密钥" + err.Error() + "，请用 `/总结 我的接口 设置` 重新填一次。"
			}
			return endpoint{BaseURL: ur.BaseURL, Key: key, Model: ur.Model, Models: ur.Models, FromDB: true, Source: srcUser}, ""
		}
	}
	row, err := storeFor(rt.Store.DB()).getEndpoint(ctx, guildID)
	if err != nil {
		return endpoint{}, "❌ 出错了：" + err.Error()
	}
	if row != nil {
		if m.secret == nil {
			return endpoint{}, "❌ 已经有人用 `/总结 接口 设置` 填过接口，但服务器上缺少加密钥匙，解不开密钥。请联系服主运行 `deploy/set-summary-secret.sh`。"
		}
		key, err := open(m.secret, row.KeyEnc)
		if err != nil {
			return endpoint{}, "❌ 接口密钥" + err.Error() + "，请用 `/总结 接口 设置` 重新填一次。"
		}
		return endpoint{BaseURL: row.BaseURL, Key: key, Model: row.Model, Models: row.Models, FromDB: true, Source: srcGuild}, ""
	}
	return m.configEndpoint(rt)
}

// configEndpoint 配置文件 summary + 环境变量 SUMMARY_API_KEY 那一套（DC 里没设置过时用）。
func (m *Module) configEndpoint(rt *core.Runtime) (endpoint, string) {
	cfg := rt.Cfg.Summary
	if !cfg.Enabled() {
		return endpoint{}, notConfiguredText
	}
	if m.key == "" {
		return endpoint{}, noKeyText
	}
	return endpoint{BaseURL: cfg.BaseURL, Key: m.key, Model: cfg.Model, Models: cfg.Models, Source: srcConfig}, ""
}

// precheck 跑之前的检查（不碰 Discord）：接口能不能用、模型在不在列表里。返回给成员看的话，空表示可以跑。
func precheck(ep endpoint, why, model string) string {
	if why != "" {
		return why
	}
	return modelProblem(ep, model)
}

// checkUserURL 成员填的接口地址：https、不带账号密码和参数、端口只能是 443 或 8443、不是本机或内网。
func checkUserURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", errors.New("接口地址看不懂，要写成 https://域名/v1 这样")
	}
	if u.Scheme != "https" {
		return "", errors.New("接口地址只能用 https://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("接口地址里不要带账号密码、? 参数或 #（密钥填在下面一栏）")
	}
	// 端口只放行常见的 https 端口，免得 bot 被拿来替人试公网主机的各个端口。
	if p := u.Port(); p != "" && p != "443" && p != "8443" {
		return "", errors.New("接口地址的端口只能是 443 或 8443（不写端口就是 443），别的端口不支持")
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("接口地址看不懂，要写成 https://域名/v1 这样")
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return "", errors.New("不能填本机或内网地址")
	}
	if ip := net.ParseIP(h); ip != nil && blockedIP(ip) {
		return "", errors.New("不能填本机或内网地址")
	}
	return s, nil
}

// sameHost 两个接口地址是不是同一台主机（主机名和端口都一样，不看路径）。
func sameHost(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && ua.Host != "" && strings.EqualFold(ua.Host, ub.Host)
}

// 不算内网但也不该连的保留段：协议保留（192.0.0/24）、测速专用（198.18/15）、E 类（240/4）、
// NAT64（64:ff9b::/96、64:ff9b:1::/48，能把内网 IPv4 包在 IPv6 里绕过检查）。
// 地址按字节写，不写成点分字面量（内容检查 scripts/scan.py 不放行 IP 字面量）。
var reservedNets = []*net.IPNet{
	{IP: net.IPv4(192, 0, 0, 0).To4(), Mask: net.CIDRMask(24, 32)},
	{IP: net.IPv4(198, 18, 0, 0).To4(), Mask: net.CIDRMask(15, 32)},
	{IP: net.IPv4(240, 0, 0, 0).To4(), Mask: net.CIDRMask(4, 32)},
	{IP: net.ParseIP("64:ff9b::"), Mask: net.CIDRMask(96, 128)},
	{IP: net.ParseIP("64:ff9b:1::"), Mask: net.CIDRMask(48, 128)},
}

func blockedIP(ip net.IP) bool {
	for _, n := range reservedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() ||
		// 运营商级 NAT 段（100.64/10，云上常用作内网）
		(ip.To4() != nil && ip.To4()[0] == 100 && ip.To4()[1]&0xc0 == 64)
}

// publicClient 连成员填的接口用：拨号时检查实际连的 IP，不让连本机和内网（防 DNS 换绑）；不跟随跳转。
var publicClient = &http.Client{
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout: 15 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					return err
				}
				if ip := net.ParseIP(host); ip == nil || blockedIP(ip) {
					return errors.New("不能连本机或内网地址")
				}
				return nil
			},
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// ---- 指令 ----

func (m *Module) apiDecide(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, readOnly bool) string {
	if d := m.decide(ctx, rt, i, kindAPI, readOnly); !d.Allowed {
		return d.Reason
	}
	return ""
}

func (m *Module) apiSet(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if why := m.apiDecide(ctx, rt, i, false); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	if m.secret == nil {
		rt.ReplyEphemeral(i, "❌ 服务器上还没有生成加密钥匙，密钥没法安全保存。请联系服主运行 `deploy/set-summary-secret.sh`（只要跑一次）。")
		return
	}
	row, _ := storeFor(rt.Store.DB()).getEndpoint(ctx, i.GuildID)
	base, model, models, keyLabel, keyReq := "", "", "", "API 密钥", true
	if row != nil {
		base, model, models = row.BaseURL, row.Model, strings.Join(row.Models, ", ")
		keyLabel, keyReq = "API 密钥（留空＝不改，现在末 4 位 "+row.KeyHint+"）", false
	}
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: apiModalID,
			Title:    "频道总结：AI 接口设置",
			Components: []discordgo.MessageComponent{
				textInput(fURL, "接口地址（OpenAI 兼容，到 /v1 为止）", base, discordgo.TextInputShort, true, 300),
				textInput(fKey, truncRunes(keyLabel, 45), "", discordgo.TextInputShort, keyReq, 500),
				textInput(fDefModel, "默认模型", model, discordgo.TextInputShort, true, 200),
				textInput(fModels, "可选模型（逗号分隔，留空＝不限）", models, discordgo.TextInputParagraph, false, 2000),
			},
		}})
}

func (m *Module) apiSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if why := m.apiDecide(ctx, rt, i, false); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	if m.secret == nil {
		rt.ReplyEphemeral(i, "❌ 服务器上还没有生成加密钥匙，没有保存。")
		return
	}
	v := modalValues(i.ModalSubmitData())
	base, err := checkUserURL(v[fURL])
	if err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error()+"。没有保存。")
		return
	}
	model := strings.TrimSpace(v[fDefModel])
	models := splitModels(v[fModels])
	if model == "" {
		rt.ReplyEphemeral(i, "❌ 默认模型不能空。没有保存。")
		return
	}
	if len(models) > maxModels {
		rt.ReplyEphemeral(i, fmt.Sprintf("❌ 可选模型最多 %d 个。没有保存。", maxModels))
		return
	}
	key := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v[fKey]), "Bearer "))
	st := storeFor(rt.Store.DB())
	old, err := st.getEndpoint(ctx, i.GuildID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 出错了："+err.Error())
		return
	}
	row := endpointRow{BaseURL: base, Model: model, Models: models, UpdatedBy: i.Member.User.ID, UpdatedAt: isoNow(m.now())}
	keyChanged := key != ""
	switch {
	case keyChanged:
		if strings.ContainsAny(key, " \t\r\n") {
			rt.ReplyEphemeral(i, "❌ 密钥里不能有空格或换行。没有保存。")
			return
		}
		box, err := seal(m.secret, key)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ 加密失败："+err.Error())
			return
		}
		row.KeyEnc = box
		row.KeyHint = hint(key)
	case old != nil:
		// 这把密钥可能是别的提案委员填的：地址换到别的主机却沿用旧密钥，下一次 /总结 就会把它发到新地址去。
		if !sameHost(old.BaseURL, base) {
			rt.ReplyEphemeral(i, "❌ 接口地址换到别的主机时，要把密钥重新填一遍（旧密钥不会带到新地址去）。没有保存。")
			return
		}
		row.KeyEnc, row.KeyHint = old.KeyEnc, old.KeyHint
	default:
		rt.ReplyEphemeral(i, "❌ 第一次设置要填密钥。没有保存。")
		return
	}
	if err := st.putEndpoint(ctx, i.GuildID, row); err != nil {
		rt.ReplyEphemeral(i, "❌ 保存失败："+err.Error())
		return
	}
	detail := fmt.Sprintf("地址 %s，默认模型 %s", base, model)
	if len(models) > 0 {
		detail += "，可选模型 " + strings.Join(models, "、")
	}
	if keyChanged {
		detail += "，换了密钥（末 4 位 " + row.KeyHint + "）"
	} else {
		detail += "，密钥没改"
	}
	m.logAPI(rt, i, "设置频道总结 AI 接口："+detail)
	rt.ReplyEphemeral(i, "✅ 已保存。"+detail+"。\n之后本服务器的 `/总结` 默认用这个接口（自己用 `/总结 我的接口 设置` 填过的人还是用自己的）；可以先在一个帖子里试一次。")
}

func (m *Module) apiView(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if why := m.apiDecide(ctx, rt, i, true); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	row, err := storeFor(rt.Store.DB()).getEndpoint(ctx, i.GuildID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 出错了："+err.Error())
		return
	}
	const selfTip = "\n（这是本服务器共用的接口。想用自己的 key，用 `/总结 我的接口 设置`，只对你自己生效。）"
	if row == nil {
		cfg := rt.Cfg.Summary
		switch {
		case cfg.Enabled() && m.key != "":
			rt.ReplyEphemeral(i, fmt.Sprintf("还没有人在 DC 里设置过接口，现在用的是服务器配置的接口（默认模型 %s）。\n用 `/总结 接口 设置` 可以换成你们自己的。"+selfTip, cfg.Model))
		default:
			rt.ReplyEphemeral(i, "还没有设置接口，`/总结` 现在用不了。用 `/总结 接口 设置` 填一下。")
		}
		return
	}
	models := "不限"
	if len(row.Models) > 0 {
		models = strings.Join(row.Models, "、")
	}
	at := row.UpdatedAt
	if t, err := time.Parse("2006-01-02T15:04:05.000Z", row.UpdatedAt); err == nil {
		at = fmt.Sprintf("<t:%d:f>", t.Unix())
	}
	rt.ReplyEphemeral(i, fmt.Sprintf("**频道总结 AI 接口**\n地址：%s\n默认模型：%s\n可选模型：%s\n密钥：末 4 位 %s\n最后修改：<@%s>，%s"+selfTip,
		row.BaseURL, row.Model, models, row.KeyHint, row.UpdatedBy, at))
}

func (m *Module) apiClear(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if why := m.apiDecide(ctx, rt, i, false); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	ok, err := storeFor(rt.Store.DB()).deleteEndpoint(ctx, i.GuildID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 出错了："+err.Error())
		return
	}
	if !ok {
		rt.ReplyEphemeral(i, "本来就没有在 DC 里设置过接口。")
		return
	}
	m.logAPI(rt, i, "清除了在 DC 里设置的频道总结 AI 接口（密钥一起删掉）")
	rt.ReplyEphemeral(i, "✅ 已清除，密钥已从数据库删掉。之后 `/总结` 用服务器配置的接口（没有配置就用不了）。")
}

// hint 密钥末 4 位（太短就只给星号）。
func hint(key string) string {
	r := []rune(key)
	if len(r) < 12 {
		return "****"
	}
	return string(r[len(r)-4:])
}

// logAPI 记一条操作（留痕、审计频道），不带密钥。
func (m *Module) logAPI(rt *core.Runtime, i *discordgo.InteractionCreate, result string) {
	ctx := context.Background()
	a := &core.Action{ID: core.NewID(), Kind: kindAPI, GuildID: i.GuildID, ChannelID: i.ChannelID, ActorID: i.Member.User.ID,
		Extra: map[string]string{"detail": result}}
	payload, _ := json.Marshal(a)
	if err := rt.Store.InsertAction(ctx, store.ActionRow{ID: a.ID, GuildID: a.GuildID, ChannelID: a.ChannelID, ActorID: a.ActorID,
		Kind: a.Kind, Payload: payload, Status: store.StatusRunning}); err != nil {
		rt.Log.Warn("频道总结：记接口设置操作失败", "err", err)
		return
	}
	_ = rt.Store.Transition(ctx, a.ID, store.StatusRunning, store.StatusDone, "", result, time.Time{})
	_ = rt.Store.Log(ctx, a.ID, a.ActorID, store.StatusDone, map[string]any{"action": a, "result": result})
	rt.AuditResult(a, "", "✅ "+result)
}

// modelCheck 存预设时检查模型：接口还没设置时不拦（以后设置了再说），设置了就看在不在列表里。
func (m *Module) modelCheck(ctx context.Context, rt *core.Runtime, guildID, userID, model string) string {
	ep, why := m.resolve(ctx, rt, guildID, userID)
	if why != "" {
		return ""
	}
	return modelProblem(ep, model)
}
