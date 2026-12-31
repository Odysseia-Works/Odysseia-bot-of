package rotation

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// 动作（名字在 internal/config/actions.go）。谁能用只看能力表 grants：
//
//	rotation_config  /分管轮替 创建、删除、设置规则、添加/移除频道、添加/移除冲突、设置/清除蛙人、设置蛙人冷却
//	rotation_run     /分管轮替 立即问询、立即招募、立即结算、结束招募
//	rotation_view    /分管轮替 查看、审计、查看蛙人设置（只读）
//	rotation_apply   招募面板「申请担任」（确认卡就是二次确认）
//	frog_call        /呼唤蛙人
const (
	kindConfig = "rotation_config"
	kindRun    = "rotation_run"
	kindView   = "rotation_view"
	kindApply  = "rotation_apply"
	kindFrog   = "frog_call"
)

func init() {
	core.Register(kindConfig, configHandler{})
	core.Register(kindRun, runHandler{})
	core.Register(kindView, viewHandler{})
	core.Register(kindApply, applyHandler{})
	core.Register(kindFrog, frogHandler{})
}

// channelRequest 这些动作只看发起人和频道（被轮替的组不是对人的任免，不套排位和职务组白名单）。
func channelRequest(ctx context.Context, rt *core.Runtime, a *core.Action) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain, Reason: a.Reason}, nil
}

func extra(a *core.Action, k string) string {
	if a.Extra == nil {
		return ""
	}
	return a.Extra[k]
}

func extraInt(a *core.Action, k string) int {
	n, _ := strconv.Atoi(extra(a, k))
	return n
}

// ---- rotation_config ----

type configHandler struct{}

func (configHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return channelRequest(ctx, rt, a)
}

func (configHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	sub := extra(a, "sub")
	role := "<@&" + a.RoleID + ">"
	switch sub {
	case subCreate:
		return []string{fmt.Sprintf("为 %s 创建轮替配置，人数上限 %s 人", role, extra(a, optCapacity))}
	case subDelete:
		return []string{"删除 " + role + " 的轮替配置"}
	case subRules:
		return []string{"修改 " + role + " 的轮替规则：" + rulesSummary(a)}
	case subAddChannel, subRemoveChannel:
		verb := "添加"
		if sub == subRemoveChannel {
			verb = "移除"
		}
		return []string{fmt.Sprintf("%s %s 的%s：<#%s>", verb, role, channelKindLabel(extra(a, "kind")), extra(a, "channel"))}
	case subAddConflict, subRemoveConflict:
		verb := "加入"
		if sub == subRemoveConflict {
			verb = "移出"
		}
		return []string{fmt.Sprintf("把 <@&%s> %s %s 的冲突身份组", extra(a, "conflict"), verb, role)}
	case subSetFrog:
		return []string{"把 " + role + " 设置为蛙人身份组（/呼唤蛙人 呼叫的组）"}
	case subClearFrog:
		return []string{"关闭呼唤蛙人功能"}
	case subFrogCooldown:
		return []string{"把每位成员的蛙人呼唤冷却设置为 " + extra(a, optCooldown) + " 秒"}
	}
	return []string{sub}
}

func rulesSummary(a *core.Action) string {
	var parts []string
	for _, k := range []string{optCapacity, optTenure, optDay, optClock, optZone, optHours, optEnabled} {
		if v, ok := a.Extra["set:"+k]; ok {
			parts = append(parts, k+"="+v)
		}
	}
	if len(parts) == 0 {
		return "（没有改动）"
	}
	return strings.Join(parts, "，")
}

func (configHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	return svc.ensure(rt).execConfig(ctx, a)
}

// ---- rotation_run ----

type runHandler struct{}

func (runHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return channelRequest(ctx, rt, a)
}

func (runHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	role := "<@&" + a.RoleID + ">"
	switch extra(a, "sub") {
	case subInquireNow:
		return []string{"立即为 " + role + " 发起一轮留任问询（在所有通知频道发面板并 @here，不改变下次月度时间）"}
	case subRecruitNow:
		return []string{"跳过问询，按实时空位立即为 " + role + " 发布招募（在所有招募频道发面板并 @here）"}
	case subSettleNow:
		return []string{"提前结算 " + role + " 当前的问询：选择不再担任和没有回答的人会被立即卸任（公示、私信本人），有空位就开始招募"}
	case subCloseRecruit:
		return []string{"结束 " + role + " 当前的招募并关闭所有频道的按钮"}
	}
	return nil
}

func (runHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	s := svc.ensure(rt)
	cfgID := int64(extraInt(a, "config"))
	switch extra(a, "sub") {
	case subInquireNow:
		msg, _, err := s.startInquiry(ctx, cfgID, a.ActorID, "")
		return msg, err
	case subRecruitNow:
		return s.startRecruitNow(ctx, cfgID, a.ActorID)
	case subSettleNow:
		c, err := s.st.configByID(ctx, cfgID)
		if err != nil {
			return "", errors.New("该身份组没有轮替配置。")
		}
		r, err := s.st.activeRound(ctx, c.ID)
		if err != nil {
			return "", err
		}
		if r == nil || r.Status != statusInquiry {
			return "", errors.New("当前没有进行中的问询。")
		}
		return s.settleBounded(ctx, r.ID, c)
	case subCloseRecruit:
		return s.closeRecruitment(ctx, cfgID, "管理员手动结束")
	}
	return "", errors.New("不认识的子指令")
}

// settleBounded 结算要逐个查人、摘组，人多时会超过一次操作的时限，所以放到后台跑：
// waitSettle 内跑完就直接返回结果，没跑完先回「还在进行」，结果照样写到 bot 监控频道、更新到问询面板。
func (s *service) settleBounded(ctx context.Context, roundID int64, c *Config) (string, error) {
	type res struct {
		msg string
		err error
	}
	done := make(chan res, 1)
	s.rt.Go("rotation:settle", func() {
		bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), backgroundLimit)
		defer cancel()
		msg, err := s.settle(bctx, roundID)
		if err != nil {
			s.rt.Audit(c.GuildID, fmt.Sprintf("⚠️ **分管轮替结算失败** · <@&%s> · 场次 #%d · %s", c.RoleID, roundID, err.Error()))
		}
		done <- res{msg, err}
	})
	t := time.NewTimer(s.waitSettle)
	defer t.Stop()
	select {
	case r := <-done:
		return r.msg, r.err
	case <-t.C:
		return fmt.Sprintf("结算还在进行（场次 #%d），完成后结果会更新到问询面板并写到 bot 监控频道。", roundID), nil
	}
}

// ---- rotation_view ----

type viewHandler struct{}

func (viewHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return channelRequest(ctx, rt, a)
}
func (viewHandler) Describe(*core.Runtime, *core.Action) []string {
	return []string{"查看分管轮替配置和记录"}
}
func (viewHandler) Execute(context.Context, *core.Runtime, *core.Action) (string, error) {
	return "", errors.New("只读操作不执行")
}

// ---- rotation_apply ----

type applyHandler struct{}

func (applyHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	return channelRequest(ctx, rt, a)
}

func (applyHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	return []string{
		fmt.Sprintf("请确认申请 <@&%s>（公开招募场次 #%s）。", a.RoleID, extra(a, "round")),
		"确认时会再次检查入服时间、冲突身份组和实时剩余名额。",
	}
}

func (applyHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	s := svc.ensure(rt)
	msg, err := s.confirmApply(ctx, a, int64(extraInt(a, "round")), a.ActorID)
	if err != nil {
		s.dmCopy(a.GuildID, a.ChannelID, a.ActorID, "⚠️ "+err.Error())
	}
	return msg, err
}
