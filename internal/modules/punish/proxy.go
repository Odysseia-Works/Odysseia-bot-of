package punish

// 给别的模块用：处罚内容在它自己的面板上给管理看过、点过确认，这里照处罚表单那一套组装、检查、执行。
//
// 和右键「处罚」的不同：
//   - 只给能直接禁言、封禁的人（管理组、admin）点，中层、反商业化委员会不行；
//   - 带删消息的几种不让 Discord 盲删：处罚照不删消息的做，ProxyPunish.DeleteDays 告诉调用方要删几天，由它先备份再删；
//   - 不在发起频道发那句公开提示。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// ProxyForm 处罚内容，和处罚表单的格子一样。Kind 是表单「处罚种类」的值，Preset 是违规类型的名称。
type ProxyForm struct{ Kind, Duration, Warn, Preset, Reason string }

// ProxyPunish 组好的处罚。能存成 JSON，点确认时原样拿来执行。
type ProxyPunish struct {
	Action     *core.Action `json:"action"`
	Form       string       `json:"form"` // 处罚种类的叫法
	DeleteDays int          `json:"delete_days,omitempty"`
	// Each 几个人逐个罚时每个人各自的处罚（见 proxy_many.go），这时 Action 只是合在一起的样子，不执行。
	Each []*ProxyPunish `json:"each,omitempty"`
	// 解封、解除禁言、撤销（见 proxy_undo.go）：Records 是面板上写明要动的处罚编号。
	Undo    bool    `json:"undo,omitempty"`
	Records []int64 `json:"records,omitempty"`
}

// ProxyManager 能不能点确认：要有普通的禁言和封禁权限（中层只有 mid_*，反商只有 aff、四字）。
func ProxyManager(rt *core.Runtime, s policy.Subject) bool {
	return rt.Policy.Can(s, "timeout") && rt.Policy.Can(s, "ban")
}

// proxyView 还不知道谁来点，先列全部种类；点的人能不能用、时长上限，点的时候再查。
func proxyView(rt *core.Runtime) panelView {
	v := buildView(func(string) (bool, time.Duration) { return true, 0 }, nil, nil)
	for _, p := range rt.Cfg.Punish.Presets {
		if p.Kind() != config.PresetFourWord || rt.Cfg.FourWord.Enabled() {
			v.presets = append(v.presets, p)
		}
	}
	return v
}

// ProxyChoices 能填的处罚种类和违规类型，填错时告诉对方。
func ProxyChoices(rt *core.Runtime) string {
	v := proxyView(rt)
	var kinds, presets []string
	for _, k := range formKinds(v) {
		kinds = append(kinds, k+"（"+formLabel(k)+"）")
	}
	for _, p := range v.presets {
		presets = append(presets, p.Name)
	}
	return "kind 能填：" + strings.Join(kinds, "、") + "；preset 能填：" + strings.Join(presets, "、")
}

// BuildProxy 组一个处罚。返回的错误都是给人看的话。
func BuildProxy(ctx context.Context, rt *core.Runtime, guildID, channelID string, target *discordgo.User, ref string, f ProxyForm) (*ProxyPunish, error) {
	if target.Bot {
		return nil, errors.New("不能处罚 bot。")
	}
	v := proxyView(rt)
	d, preset, why := applyPreset(formDraft{Kind: f.Kind, Dur: f.Duration, Warn: f.Warn, Preset: f.Preset, Reason: f.Reason}, v.presets)
	if why != "" {
		return nil, errors.New(why)
	}
	a, why := buildFormAction(rt, policy.Subject{}, v, d, preset, target.ID)
	if why != "" {
		return nil, errors.New(why)
	}
	if a.Kind == "timeout" && a.Duration > maxMute {
		return nil, errors.New(muteTooLong)
	}
	a.GuildID, a.ChannelID, a.Ref = guildID, channelID, ref
	if a.Extra == nil {
		a.Extra = map[string]string{}
	}
	p := &ProxyPunish{Action: a, Form: formLabel(d.Kind)}
	p.DeleteDays, _ = strconv.Atoi(a.Extra["delete_days"])
	delete(a.Extra, "delete_days")
	if d.Preset != "" {
		a.Extra[extraPreset] = d.Preset
	}
	a.Extra[core.ExtraNoNotice] = "1"
	if a.Kind == KindAffPunish || a.Kind == fourword.KindPunish {
		// 这两种的 Request 不看是谁点的：现在就查对象合不合适，aff 顺便记下以前几次（点的时候次数变了就不执行）
		p.Form = d.Preset
		h, _ := core.HandlerFor(a.Kind)
		if _, err := h.Request(ctx, rt, a, policy.Subject{}); err != nil {
			return nil, err
		}
	} else if a.Kind != "ban" {
		m, err := memberInScope(ctx, rt, a, target.ID)
		if err != nil {
			return nil, err
		}
		if m == nil {
			return nil, errors.New("对方现在不在服务器里，禁言、警告、踢出只能对还在服务器里的人。")
		}
	}
	return p, nil
}

// Lines 面板上写的处罚内容：对象、处罚、理由、依据、现在是不是已经在处罚中。
func (p *ProxyPunish) Lines(ctx context.Context, rt *core.Runtime) []string {
	a := p.Action
	h, _ := core.HandlerFor(a.Kind)
	lines := h.Describe(rt, a)
	if p.DeleteDays > 0 {
		lines = append(lines, fmt.Sprintf("同时删最近 %d 天的消息（先备份再删）", p.DeleteDays))
	}
	uid := a.Targets[0]
	if a.Kind != "timeout" && a.Kind != "warn" { // 这两种 Describe 里已经写了
		st := lookupPrior(ctx, rt, a.GuildID, uid, time.Now())
		if note := priorNote(st, "timeout", true); note != "" {
			note, _, _ = strings.Cut(note, "。")
			lines = append(lines, note)
		}
	}
	if _, err := rt.S.GuildBan(a.GuildID, uid, discordgo.WithContext(ctx)); err == nil {
		lines = append(lines, "⚠️ 对方现在已经被封禁")
	}
	return lines
}

// Guilds 处罚附带的删消息要在哪些服务器删：封禁是两边，踢出只删发起的那边（和 /管理 处罚 一样）。
func (p *ProxyPunish) Guilds(rt *core.Runtime) []string {
	a := *p.Action
	if a.Kind == "kick" {
		return []string{a.GuildID}
	}
	if a.Kind == KindBanBatch {
		a.Kind = "ban"
	}
	return guildsFor(rt, &a)
}

// by 换成某个人来点的操作。每次都复制一份，面板上存的不动。
func (p *ProxyPunish) by(actorID, detail string) *core.Action {
	a := *p.Action
	a.Extra = map[string]string{}
	for k, v := range p.Action.Extra {
		a.Extra[k] = v
	}
	a.ActorID = actorID
	if detail != "" {
		a.Extra["detail"] = detail
	}
	return &a
}

// Problem 这个人现在能不能点确认，不能时返回原因。
func (p *ProxyPunish) Problem(ctx context.Context, rt *core.Runtime, m *discordgo.Member) (string, error) {
	s := core.SubjectOf(m)
	if !ProxyManager(rt, s) {
		return "只有管理组和 admin 能点。", nil
	}
	if len(p.Each) > 0 {
		return p.manyProblem(ctx, rt, m)
	}
	if p.Undo {
		if why, err := p.undoChanged(ctx, rt); err != nil || why != "" {
			return why, err
		}
	} else if why := targetProblem(s.UserID, &discordgo.User{ID: p.Action.Targets[0]}); why != "" {
		return why, nil
	}
	if name := p.Action.Extra[extraPreset]; name != "" {
		i := slices.IndexFunc(rt.Cfg.Punish.Presets, func(x config.PunishPreset) bool { return strings.TrimSpace(x.Name) == name })
		if i < 0 || !rt.Cfg.Punish.Presets[i].VisibleTo(s.RoleIDs) {
			return "你不能用「" + name + "」这个违规类型。", nil
		}
	}
	if p.DeleteDays > 0 {
		key := map[string]string{"ban": "ban_delete_messages", "kick": "kick_delete_messages", KindBanBatch: "ban_batch_delete_messages"}[p.Action.Kind]
		if n, _ := rt.Cfg.Approval.EscalateNeed(key); n > 0 {
			return fmt.Sprintf("现在带删消息的处罚要%d位别的管理同意，这张面板办不了，请用 /管理 处罚。", n), nil
		}
	}
	a := p.by(s.UserID, "")
	d, err := rt.CheckAction(ctx, a)
	if err != nil {
		return "", err
	}
	if !d.Allowed {
		return d.Reason, nil
	}
	if why := skippedProblem(a); why != "" {
		return why, nil
	}
	if d.Approval == policy.Second && p.Undo {
		return p.Form + "现在还要别的管理批准，这张面板办不了，请用 /查记录。", nil
	}
	if d.Approval == policy.Second {
		return "这个处罚现在还要别的管理批准，这张面板办不了，请用 /管理 处罚。", nil
	}
	return "", nil
}
