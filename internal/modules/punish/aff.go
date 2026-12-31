package punish

// aff 阶梯处罚：
// 发推广、返利链接（aff）的人，按他以前的有效 aff 次数自动定处罚，档位在配置文件的 aff.tiers
// （默认第 1 次警告 3 天，第 2 次起禁言 3 天并警告 30 天）。
//
// 入口是处罚面板「种类」里的「aff 处罚」「aff 补录」：管理组在 /管理 处罚，反商业化委员会在 /中层。
//   - aff 处罚：确认卡上写着他以前有几次、这次第几次、按哪一档。确认时次数变了（别人刚处罚过）就不执行。
//     执行时交给普通的禁言（带附加警告）或警告去做，所以公示、私信、同步到其他服务器、处罚记录都和 /管理 处罚 一样；
//     另外写一条 kind=aff 的「aff 记次」记录，次数就数这些记录（所有服务器合计，撤销的不算）。
//   - aff 补录：只写一条「aff 记次」（以前漏记的），不禁言、不警告、不公示。
//   - 查询：/查记录 选这个人，种类选「aff 记次」。
//   - 撤销：/查记录 里撤销 aff 处罚的禁言、警告、记次任何一条，同一次 aff 处罚的几条会一起撤销
//     （禁言解除、警告身份组摘掉、次数减一）；补录的记次单独撤销。

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

const (
	KindAffPunish   = "aff_punish"
	KindAffBackfill = "aff_backfill"
	// kindAffMark 处罚记录里的「aff 记次」。
	kindAffMark = "aff"

	extraAff          = "aff"       // 执行时交给禁言、警告的操作上：这是第几次 aff（私信由这里发）
	extraAffPrior     = "aff_prior" // 发起时他以前有几次，确认时次数变了就不执行
	affBackfillSource = "补录"
)

func init() {
	core.Register(KindAffPunish, affAction{})
	core.Register(KindAffBackfill, affAction{backfill: true})
}

// AffAction 组一个 aff 处罚（backfill=false）或 aff 补录。
func AffAction(backfill bool, userID, reason, ref, detail string) *core.Action {
	a := &core.Action{Kind: KindAffPunish, Targets: []string{userID}, Reason: strings.TrimSpace(reason), Ref: strings.TrimSpace(ref), Extra: map[string]string{}}
	if backfill {
		a.Kind = KindAffBackfill
	}
	if d := strings.TrimSpace(detail); d != "" {
		a.Extra["detail"] = d
	}
	return a
}

type affAction struct{ backfill bool }

func affCount(ctx context.Context, rt *core.Runtime, uid string) (int, error) {
	return rt.Store.CountActiveKind(ctx, uid, kindAffMark)
}

func (h affAction) reason(rt *core.Runtime, a *core.Action) string {
	if a.Reason != "" {
		return a.Reason
	}
	return rt.Cfg.Aff.Reason()
}

func (h affAction) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	if len(a.Targets) != 1 || a.Targets[0] == "" {
		return policy.Request{}, errors.New("要选一个成员")
	}
	if a.Extra == nil {
		a.Extra = map[string]string{}
	}
	uid := a.Targets[0]
	n, err := affCount(ctx, rt, uid)
	if err != nil {
		return policy.Request{}, err
	}
	// 发起时记下次数；之后每次查权限（点确认时）次数变了就不执行，免得重复处罚或定错档
	if prev, ok := a.Extra[extraAffPrior]; ok && prev != strconv.Itoa(n) {
		return policy.Request{}, fmt.Errorf("<@%s> 的有效 aff 次数刚刚变了（现在 %d 次），为免重复或定错档，这次不执行，请重新发起", uid, n)
	}
	a.Extra[extraAffPrior] = strconv.Itoa(n)

	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, err
	}
	req := policy.Request{Channels: chain, Reason: a.Reason, Ref: a.Ref}
	if h.backfill {
		t, err := rt.Subject(ctx, a.GuildID, uid)
		if err != nil {
			return req, err
		}
		req.Targets = []policy.Subject{t}
		return req, nil
	}
	tier := rt.Cfg.Aff.Tier(n)
	req.Duration = tier.Mute.D()
	mem, err := rt.Member(ctx, a.GuildID, uid)
	if err != nil {
		return req, err
	}
	if mem == nil {
		return req, fmt.Errorf("<@%s> 不在服务器里，aff 处罚只能对还在服务器里的人（以前漏记的可以用「aff 补录」）", uid)
	}
	if tier.Warn > 0 {
		if g := rt.Cfg.Guild(a.GuildID); g == nil || g.Roles["warned"] == "" {
			return req, errors.New("这个服务器没配被警告者身份组（guilds.roles.warned），不能做带警告的 aff 处罚")
		}
	}
	req.Targets = []policy.Subject{core.SubjectOf(mem)}
	return req, nil
}

func (h affAction) prior(a *core.Action) int {
	n, _ := strconv.Atoi(a.Extra[extraAffPrior])
	return n
}

func (h affAction) Describe(rt *core.Runtime, a *core.Action) []string {
	n := h.prior(a)
	lines := []string{"对象：" + mentions(a.Targets)}
	if p := a.Extra[extraPreset]; p != "" {
		lines = append(lines, "违规类型："+p)
	}
	lines = append(lines, fmt.Sprintf("以前的有效 aff 记录：%d 次（所有服务器合计，撤销的不算）", n))
	if h.backfill {
		lines = append(lines, fmt.Sprintf("操作：aff 补录，只记 1 次（补录后 %d 次），不禁言、不警告、不公示", n+1))
	} else {
		lines = append(lines, fmt.Sprintf("处罚：第 %d 次 aff → %s", n+1, rt.Cfg.Aff.Tier(n).Summary()))
	}
	lines = append(lines, "理由："+h.reason(rt, a))
	if a.Ref != "" {
		lines = append(lines, "依据："+a.Ref)
	}
	if d := a.Extra["detail"]; d != "" {
		lines = append(lines, "额外说明："+d)
	}
	if !h.backfill && len(rt.OtherGuilds(a.GuildID)) > 0 {
		lines = append(lines, "禁言、警告按设置同步到其他服务器")
	}
	return lines
}

// affRunning 同一个人同一时间只处理一个 aff 操作。
var affRunning sync.Map

func (h affAction) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	uid := a.Targets[0]
	if _, busy := affRunning.LoadOrStore(uid, true); busy {
		return "", errors.New("这个人的 aff 操作正在处理中，请稍后再试")
	}
	defer affRunning.Delete(uid)

	n, err := affCount(ctx, rt, uid)
	if err != nil {
		return "", err
	}
	if n != h.prior(a) {
		return "", fmt.Errorf("<@%s> 的有效 aff 次数刚刚变了（现在 %d 次），为免重复或定错档，这次没有执行，请重新发起", uid, n)
	}
	no := n + 1
	mark := store.Punishment{ActionID: a.ID, GuildID: a.GuildID, UserID: uid, Kind: kindAffMark, Ref: a.Ref, ActorID: a.ActorID}
	if byMid(a) {
		mark.Source = midSource
	}

	if h.backfill {
		mark.Reason = "[aff 补录] " + h.reason(rt, a)
		mark.Source = affBackfillSource
		id, err := rt.Store.InsertPunishment(ctx, mark)
		if err != nil {
			return "", fmt.Errorf("写记录失败：%w", err)
		}
		_ = rt.Store.Log(ctx, a.ID, a.ActorID, "aff_backfill", a)
		return fmt.Sprintf("已为 <@%s> 补录 1 次 aff（记录编号 %d），现在有效 %d 次", uid, id, no), nil
	}

	tier := rt.Cfg.Aff.Tier(n)
	reason := truncate(fmt.Sprintf("[第%d次aff] %s", no, h.reason(rt, a)), 300)
	in := &core.Action{ID: a.ID, GuildID: a.GuildID, ChannelID: a.ChannelID, ActorID: a.ActorID, Targets: []string{uid},
		Reason: reason, Ref: a.Ref, Extra: map[string]string{extraAff: strconv.Itoa(no)}}
	for _, k := range []string{"detail", "approver", extraMid, core.ExtraNoNotice} {
		if v := a.Extra[k]; v != "" {
			in.Extra[k] = v
		}
	}
	if tier.Mute > 0 {
		in.Kind, in.Duration = "timeout", tier.Mute.D()
		setAttachedWarn(in, tier.Warn.D())
	} else {
		in.Kind, in.Duration = "warn", tier.Warn.D()
	}
	res, err := memberAction{}.Execute(ctx, rt, in)
	if err != nil {
		return "", err
	}
	mark.Reason = reason
	mid, err := rt.Store.InsertPunishment(ctx, mark)
	if err != nil {
		rt.Log.Error("写 aff 记次失败", "err", err, "user", uid)
		res += "；⚠️ aff 记次没写进去，下次定档会少算一次，请用「aff 补录」补上"
	} else {
		res += fmt.Sprintf("；第 %d 次 aff（记次编号 %d）", no, mid)
	}
	return res, nil
}

// affDMNote aff 处罚的私信在普通处罚通知后面加的一段：第几次、aff 说明、累犯提示。no 是这是第几次。
func affDMNote(f config.Aff, no int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n这是你第 %d 次因 aff 被处罚（所有服务器合计）。", no)
	note := f.DMNote
	if note == "" {
		note = "社区允许正常交流合规平台和工具，但不能附带个人邀请码、返利后缀（如 aff、ref）变相获利。以后分享时请去掉推广参数，只发纯净链接。"
	}
	b.WriteString("\n\n📌 " + note)
	if no < len(f.TierList()) {
		tip := f.NextTip
		if tip == "" {
			tip = "如果再次发布带 aff、返利性质的内容，处罚会升级为：{next}。"
		}
		b.WriteString("\n⚠️ " + strings.ReplaceAll(tip, "{next}", f.Tier(no).Summary()))
	} else {
		tip := f.RepeatTip
		if tip == "" {
			tip = "你已经多次因 aff 被处罚，如果继续违规，管理组会从重处理。"
		}
		b.WriteString("\n⚠️ " + tip)
	}
	return b.String()
}

// affGroup 撤销时一起撤的记录：同一次 aff 处罚写下的禁言、附加警告、记次。不是 aff 处罚的返回 nil。
func affGroup(ctx context.Context, rt *core.Runtime, p *store.Punishment) []*store.Punishment {
	if p.ActionID == "" || p.Source == affBackfillSource || store.IsHistorySource(p.Source) {
		return nil
	}
	list, err := rt.Store.PunishmentsByAction(ctx, p.ActionID)
	if err != nil {
		rt.Log.Warn("查同一操作的处罚记录失败", "err", err)
		return nil
	}
	isAff := false
	for _, q := range list {
		if q.Kind == kindAffMark {
			isAff = true
		}
	}
	if !isAff {
		return nil
	}
	var out []*store.Punishment
	for _, q := range list {
		if q.ID != p.ID && q.RevokedAt.IsZero() && q.UserID == p.UserID {
			out = append(out, q)
		}
	}
	return out
}
