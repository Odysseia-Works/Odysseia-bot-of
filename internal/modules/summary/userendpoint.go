package summary

// 「我的接口」：每个人自己的 AI 接口，按 DC 用户 ID 记。
//
//   - 能用 /总结 的人（summary_run）都能设，只对自己生效；谁发起 /总结，就按谁的 ID 找他自己的那套，
//     没有就用本服务器共用的（/总结 接口 设置），再没有就用配置文件那一套。
//   - 跟着人走，不分服务器：在一个服务器设了，另一个服务器也用它（前提是那边也能用 /总结）。
//   - 密钥和共用接口一样用 SUMMARY_SECRET_KEY 加密存库，加密时把用户 ID 绑进去（别人的行挪过来也解不开）；
//     不回显（只给末 4 位），不写日志、不进审计记录；审计只记「谁改了自己的接口、接口域名、模型」。
//   - 地址检查和连接限制跟共用接口一样：只收 https，不收内网/本机，连接时再查实际 IP，不跟随跳转。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const userEndpointSchema = `
CREATE TABLE IF NOT EXISTS summary_user_endpoint (
  user_id    TEXT PRIMARY KEY,
  base_url   TEXT NOT NULL,
  model      TEXT NOT NULL,
  models     TEXT NOT NULL DEFAULT '',
  key_enc    BLOB NOT NULL,
  key_hint   TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);
`

const (
	grpMyAPI     = "我的接口"
	myAPIModalID = idPrefix + "myapi"
)

func userAAD(userID string) string { return "summary-endpoint/user/v1:" + userID }

func (s *presetStore) getUserEndpoint(ctx context.Context, userID string) (*endpointRow, error) {
	var r endpointRow
	var models string
	err := s.db.QueryRowContext(ctx, `SELECT base_url, model, models, key_enc, key_hint, updated_at FROM summary_user_endpoint WHERE user_id = ?`, userID).
		Scan(&r.BaseURL, &r.Model, &models, &r.KeyEnc, &r.KeyHint, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.Models = splitModels(models)
	r.UpdatedBy = userID
	return &r, nil
}

func (s *presetStore) putUserEndpoint(ctx context.Context, userID string, r endpointRow) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO summary_user_endpoint (user_id, base_url, model, models, key_enc, key_hint, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(user_id) DO UPDATE SET base_url = excluded.base_url, model = excluded.model, models = excluded.models,
  key_enc = excluded.key_enc, key_hint = excluded.key_hint, updated_at = excluded.updated_at`,
		userID, r.BaseURL, r.Model, strings.Join(r.Models, "\n"), r.KeyEnc, r.KeyHint, r.UpdatedAt)
	return err
}

func (s *presetStore) deleteUserEndpoint(ctx context.Context, userID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM summary_user_endpoint WHERE user_id = ?`, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// myAPIDecide 能用 /总结 的人才能设自己的接口；暂停时不能改（查看可以）。不算每小时次数、不看频道范围。
func (m *Module) myAPIDecide(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, readOnly bool) string {
	actor := core.SubjectOf(i.Member)
	if !rt.Policy.Can(actor, kindRun) {
		return permDenied
	}
	if !readOnly && rt.Paused(ctx) && !rt.Cfg.IsSuper(actor.UserID) {
		return "❌ " + pausedReason
	}
	return ""
}

func (m *Module) myAPISet(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if why := m.myAPIDecide(ctx, rt, i, false); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	if m.secret == nil {
		rt.ReplyEphemeral(i, "❌ 服务器上还没有生成加密钥匙，密钥没法安全保存。请联系服主运行 `deploy/set-summary-secret.sh`（只要跑一次）。")
		return
	}
	row, _ := storeFor(rt.Store.DB()).getUserEndpoint(ctx, i.Member.User.ID)
	base, model, models, keyLabel, keyReq := "", "", "", "API 密钥", true
	if row != nil {
		base, model, models = row.BaseURL, row.Model, strings.Join(row.Models, ", ")
		keyLabel, keyReq = "API 密钥（留空＝不改，现在末 4 位 "+row.KeyHint+"）", false
	}
	_ = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: myAPIModalID,
			Title:    "频道总结：我自己的 AI 接口",
			Components: []discordgo.MessageComponent{
				textInput(fURL, "接口地址（OpenAI 兼容，到 /v1 为止）", base, discordgo.TextInputShort, true, 300),
				textInput(fKey, truncRunes(keyLabel, 45), "", discordgo.TextInputShort, keyReq, 500),
				textInput(fDefModel, "默认模型", model, discordgo.TextInputShort, true, 200),
				textInput(fModels, "可选模型（逗号分隔，留空＝不限）", models, discordgo.TextInputParagraph, false, 2000),
			},
		}})
}

func (m *Module) myAPISubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if why := m.myAPIDecide(ctx, rt, i, false); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	if m.secret == nil {
		rt.ReplyEphemeral(i, "❌ 服务器上还没有生成加密钥匙，没有保存。")
		return
	}
	uid := i.Member.User.ID
	row, msg := m.buildUserRow(ctx, storeFor(rt.Store.DB()), uid, modalValues(i.ModalSubmitData()))
	if msg != "" {
		rt.ReplyEphemeral(i, msg)
		return
	}
	if err := storeFor(rt.Store.DB()).putUserEndpoint(ctx, uid, row.endpointRow); err != nil {
		rt.ReplyEphemeral(i, "❌ 保存失败："+err.Error())
		return
	}
	detail := fmt.Sprintf("地址 %s，默认模型 %s", row.BaseURL, row.Model)
	if len(row.Models) > 0 {
		detail += "，可选模型 " + strings.Join(row.Models, "、")
	}
	if row.keyChanged {
		detail += "，换了密钥（末 4 位 " + row.KeyHint + "）"
	} else {
		detail += "，密钥没改"
	}
	// 审计只记域名和模型，不记完整地址和密钥
	m.logAPI(rt, i, fmt.Sprintf("设置了自己的频道总结 AI 接口：接口域名 %s，默认模型 %s", hostOf(row.BaseURL), row.Model))
	rt.ReplyEphemeral(i, "✅ 已保存你自己的接口。"+detail+"。\n之后你发起的 `/总结` 都用这个接口（两个服务器通用），别人不受影响；可以先在一个帖子里试一次。")
}

type userRow struct {
	endpointRow
	keyChanged bool
}

// buildUserRow 检查弹窗里填的东西，组出要存的行。msg 非空时是给成员看的错误（没有保存）。
func (m *Module) buildUserRow(ctx context.Context, st *presetStore, uid string, v map[string]string) (userRow, string) {
	base, err := checkUserURL(v[fURL])
	if err != nil {
		return userRow{}, "❌ " + err.Error() + "。没有保存。"
	}
	model := strings.TrimSpace(v[fDefModel])
	models := splitModels(v[fModels])
	if model == "" {
		return userRow{}, "❌ 默认模型不能空。没有保存。"
	}
	if len(models) > maxModels {
		return userRow{}, fmt.Sprintf("❌ 可选模型最多 %d 个。没有保存。", maxModels)
	}
	key := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v[fKey]), "Bearer "))
	old, err := st.getUserEndpoint(ctx, uid)
	if err != nil {
		return userRow{}, "❌ 出错了：" + err.Error()
	}
	r := userRow{endpointRow: endpointRow{BaseURL: base, Model: model, Models: models, UpdatedBy: uid, UpdatedAt: isoNow(m.now())}}
	switch {
	case key != "":
		if strings.ContainsAny(key, " \t\r\n") {
			return userRow{}, "❌ 密钥里不能有空格或换行。没有保存。"
		}
		box, err := sealAAD(m.secret, key, userAAD(uid))
		if err != nil {
			return userRow{}, "❌ 加密失败：" + err.Error()
		}
		r.KeyEnc, r.KeyHint, r.keyChanged = box, hint(key), true
	case old != nil:
		r.KeyEnc, r.KeyHint = old.KeyEnc, old.KeyHint
	default:
		return userRow{}, "❌ 第一次设置要填密钥。没有保存。"
	}
	return r, ""
}

func (m *Module) myAPIView(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if why := m.myAPIDecide(ctx, rt, i, true); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	row, err := storeFor(rt.Store.DB()).getUserEndpoint(ctx, i.Member.User.ID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 出错了："+err.Error())
		return
	}
	if row == nil {
		rt.ReplyEphemeral(i, "你还没有设置自己的接口，`/总结` 现在用本服务器共用的（可以用 `/总结 接口 查看` 看）。\n想用自己的 key，用 `/总结 我的接口 设置`。")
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
	rt.ReplyEphemeral(i, fmt.Sprintf("**你自己的频道总结 AI 接口**（你发起 `/总结` 时用它）\n地址：%s\n默认模型：%s\n可选模型：%s\n密钥：末 4 位 %s\n最后修改：%s",
		row.BaseURL, row.Model, models, row.KeyHint, at))
}

func (m *Module) myAPIClear(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if why := m.myAPIDecide(ctx, rt, i, false); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	ok, err := storeFor(rt.Store.DB()).deleteUserEndpoint(ctx, i.Member.User.ID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 出错了："+err.Error())
		return
	}
	if !ok {
		rt.ReplyEphemeral(i, "你本来就没有设置自己的接口。")
		return
	}
	m.logAPI(rt, i, "清除了自己的频道总结 AI 接口（密钥一起删掉）")
	rt.ReplyEphemeral(i, "✅ 已清除，你的密钥已从数据库删掉。之后你发起的 `/总结` 用本服务器共用的接口。")
}

// hostOf 地址里的域名（审计用）。
func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return "?"
}
