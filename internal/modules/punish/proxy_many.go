package punish

// 代弹面板一次罚几个人：
//
//   - 逐个罚：点一次确认后一个个来，和分别罚一样，每人各有编号、公示、留痕和私信。
//   - 永封：5 个人以内逐个；6 个人起是动作 ban_batch（/管理 批量永封 那一套），公示一条汇总。批量没有「不公示」，要不公示就一次最多 5 个人。
//   - 禁言、警告、踢出、aff 这些不走批量，几个人都逐个罚；一张面板最多 10 个人，多的分成几张，每张单独点。
//   - 点确认时有一个人不能罚（职务、次数上限）就都不执行，说明是谁；真动手以后谁没罚成，照实写在结果里。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	// 永封几个人以内逐个罚。
	proxyBanEach = 5
	// 别的处罚一张面板最多几个人。
	proxyPanelMax = 10
	// ProxyMax 一次最多几个人：批量永封要把每个人都列在一张面板上，再多就写不下了。
	ProxyMax = 100
	// 超过这么多人就只列 ID 和用户名。
	proxyFull = 40
	// 面板正文最多多少字。
	proxyText = 3800
	// 结果里最多点名几个没封上的。
	proxyMiss = 30
)

// ProxyPart 一张面板：要做的处罚和面板上写的内容。
type ProxyPart struct {
	Punish *ProxyPunish
	Lines  []string
}

// BuildProxyMany 组处罚，几个人都行，人多时分成几张面板。返回的错误都是给人看的话。
func BuildProxyMany(ctx context.Context, rt *core.Runtime, guildID, channelID string, users []*discordgo.User, ref string, f ProxyForm) ([]ProxyPart, error) {
	size := max(1, len(users))
	if d, _, why := applyPreset(formDraft{Kind: f.Kind, Preset: f.Preset}, proxyView(rt).presets); why == "" && !banKind(d.Kind) {
		size = proxyPanelMax
	}
	var out []ProxyPart
	for part := range slices.Chunk(users, size) {
		p, lines, err := buildPart(ctx, rt, guildID, channelID, part, ref, f)
		if err != nil {
			return nil, err
		}
		out = append(out, ProxyPart{p, lines})
	}
	return out, nil
}

func buildPart(ctx context.Context, rt *core.Runtime, guildID, channelID string, users []*discordgo.User, ref string, f ProxyForm) (*ProxyPunish, []string, error) {
	if len(users) == 0 || len(users) > ProxyMax {
		return nil, nil, fmt.Errorf("一次要有1到%d个人，更多的请管理用 /管理 批量永封。", ProxyMax)
	}
	first, err := BuildProxy(ctx, rt, guildID, channelID, users[0], ref, f)
	if len(users) == 1 {
		if err != nil {
			return nil, nil, err
		}
		return first, append([]string{"用户名：" + userLabel(users[0])}, first.Lines(ctx, rt)...), nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("<@%s>：%w", users[0].ID, err)
	}
	all := *first.Action // 几个人合在一起的样子
	all.Targets = nil
	for _, u := range users {
		all.Targets = append(all.Targets, u.ID)
	}
	p := &ProxyPunish{Action: &all, Form: first.Form, DeleteDays: first.DeleteDays}
	var lines []string
	if all.Kind == "ban" && len(users) > proxyBanEach {
		if quietOf(&all) {
			return nil, nil, fmt.Errorf("%d个人以上的封禁走批量，一定会公示。先告诉来说的人，请他定：照常公示，还是每次最多%d个人。", proxyBanEach+1, proxyBanEach)
		}
		if i := slices.IndexFunc(users, func(u *discordgo.User) bool { return u.Bot }); i >= 0 {
			return nil, nil, fmt.Errorf("<@%s>：不能处罚 bot。", users[i].ID)
		}
		all.Kind = KindBanBatch
		lines = append(lines, fmt.Sprintf("**一共%d个人，批量永久封禁**，公示发一条汇总，每人各有编号", len(users)))
	} else {
		p.Each = []*ProxyPunish{first}
		for _, u := range users[1:] {
			one, err := BuildProxy(ctx, rt, guildID, channelID, u, ref, f)
			if err != nil {
				return nil, nil, fmt.Errorf("<@%s>：%w", u.ID, err)
			}
			p.Each = append(p.Each, one)
		}
		lines = append(lines, fmt.Sprintf("**一共%d个人，点一次后逐个处罚**，每人各有编号、公示和私信", len(users)))
	}
	for i, u := range users {
		if len(users) > proxyFull {
			lines = append(lines, u.ID+" "+truncate(strings.ReplaceAll(u.Username, "`", ""), 12))
			continue
		}
		lines = append(lines, fmt.Sprintf("%d. <@%s>（%s）%s", i+1, u.ID, u.ID, userLabel(u)))
	}
	if all.Kind == KindBanBatch || first.Action.Kind == "ban" || first.Action.Kind == "kick" || first.Action.Kind == "timeout" || first.Action.Kind == "warn" {
		same := all
		same.Kind = first.Action.Kind
		h, _ := core.HandlerFor(same.Kind)
		lines = append(lines, h.Describe(rt, &same)[1:]...) // 第一行是对象，上面列过了
	} else { // aff、四字：每个人的档位可能不一样
		for _, one := range p.Each {
			h, _ := core.HandlerFor(one.Action.Kind)
			lines = append(lines, h.Describe(rt, one.Action)...)
		}
	}
	if p.DeleteDays > 0 {
		lines = append(lines, fmt.Sprintf("同时删他们最近 %d 天的消息（先备份再删）", p.DeleteDays))
	}
	if len([]rune(strings.Join(lines, "\n"))) > proxyText {
		return nil, nil, errors.New("人太多，面板上写不下，请分几次。")
	}
	return p, lines, nil
}

// userLabel 显示名和用户名，太长的截断。
func userLabel(u *discordgo.User) string {
	clean := func(s string) string { return truncate(strings.NewReplacer("`", "", "\n", " ").Replace(s), 20) }
	s := "`" + clean(u.Username) + "`"
	if u.GlobalName != "" {
		s = "`" + clean(u.GlobalName) + "` " + s
	}
	return s
}

// ProxyResult 执行的结果。Tried 为 false 表示还没动手，可以换个人再点；Done 是罚成了的人。
type ProxyResult struct {
	OK, Tried bool
	Text      string
	Done      []string
	short     string // 几个人一起时每人写一小句，全文在留痕和日志里
}

// Run 执行。detail 只写进处罚留痕区和日志。
func (p *ProxyPunish) Run(ctx context.Context, rt *core.Runtime, actorID, detail string) ProxyResult {
	if len(p.Each) == 0 {
		return p.runOne(ctx, rt, actorID, detail)
	}
	out := ProxyResult{OK: true}
	var lines []string
	for _, one := range p.Each {
		r := one.runOne(ctx, rt, actorID, detail)
		if !r.Tried && !out.Tried {
			// 第一个还没动手就不行：多半是暂停、权限这类，后面的也一样，先不动
			r.Text = "<@" + one.Action.Targets[0] + ">：" + r.Text
			return r
		}
		out.Tried = true
		out.Done = append(out.Done, r.Done...)
		if r.OK {
			lines = append(lines, "✅ <@"+one.Action.Targets[0]+">"+r.short)
		} else {
			out.OK = false
			lines = append(lines, "❌ <@"+one.Action.Targets[0]+"> 没做成："+truncate(r.Text, 60))
		}
	}
	out.Text = fmt.Sprintf("%d个里做成了%d个\n", len(p.Each), len(out.Done)) + strings.Join(lines, "\n")
	return out
}

func (p *ProxyPunish) runOne(ctx context.Context, rt *core.Runtime, actorID, detail string) ProxyResult {
	a := p.by(actorID, detail)
	a.ID = core.NewID()
	var r ProxyResult
	r.OK, r.Text = rt.RunApproved(ctx, a, "")
	keep := context.WithoutCancel(ctx)
	_, err := rt.Store.GetAction(keep, a.ID)
	r.Tried = r.OK || err == nil
	if a.Kind != KindBanBatch {
		if r.OK {
			r.Done = p.Action.Targets
			r.short = shortResult(ctx, rt, a, p.Records, r.Text)
		}
		return r
	}
	// 批量：谁封上了看写下的处罚记录，没封上的全部列出来
	list, err := rt.Store.PunishmentsByAction(keep, a.ID)
	if err != nil {
		rt.Log.Error("查批量封禁的结果失败", "action", a.ID, "err", err)
		r.Text += "\n没能核对每个人的结果，请看处罚公示"
		r.OK = false
		return r
	}
	for _, q := range list {
		r.Done = append(r.Done, q.UserID)
	}
	var miss []string
	for _, uid := range p.Action.Targets {
		if !slices.Contains(r.Done, uid) {
			miss = append(miss, "<@"+uid+">")
		}
	}
	if r.OK && len(miss) > 0 {
		r.OK = false
		if left := len(miss) - proxyMiss; left > 0 {
			miss = append(miss[:proxyMiss], fmt.Sprintf("……还有%d个，见公示的子区", left))
		}
		r.Text = fmt.Sprintf("%d个人里封上了%d个\n没封上的：%s\n%s", len(p.Action.Targets), len(r.Done), strings.Join(miss, " "), r.Text)
	}
	return r
}

// shortResult 编号，和不寻常的地方。
func shortResult(ctx context.Context, rt *core.Runtime, a *core.Action, undone []int64, text string) string {
	var ids []string
	for _, id := range undone {
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	if list, err := rt.Store.PunishmentsByAction(context.WithoutCancel(ctx), a.ID); err == nil {
		for _, q := range list {
			ids = append(ids, strconv.FormatInt(q.ID, 10))
		}
	}
	s := ""
	if len(ids) > 0 {
		s = " 编号" + strings.Join(ids, "、")
	}
	if a.Extra[extraKeptUntil] != "" {
		s += "（原来的禁言更长，没有缩短）"
	}
	for _, w := range []string{"同步失败", "附加警告没加上", "没撤成功"} {
		if strings.Contains(text, w) {
			s += "（" + w + "，看日志）"
		}
	}
	return s
}

// manyProblem 几个人时：每个人都能罚才行，不能的写明是谁。
func (p *ProxyPunish) manyProblem(ctx context.Context, rt *core.Runtime, m *discordgo.Member) (string, error) {
	const tail = "\n名单里有人不行，就都没有执行。换一位能做的管理来点，或者重新说一次、去掉这个人。"
	for _, one := range p.Each {
		if why, err := one.Problem(ctx, rt, m); err != nil || why != "" {
			if why != "" {
				why = "<@" + one.Action.Targets[0] + ">：" + why + tail
			}
			return why, err
		}
	}
	return "", nil
}

// skippedProblem 批量封禁会把不能封的人悄悄剔除，面板上写明了要封谁，所以有剔除就不执行。
func skippedProblem(a *core.Action) string {
	if s := skippedOf(a); a.Kind == KindBanBatch && len(s) > 0 {
		return "名单里有" + strconv.Itoa(len(s)) + "个人不能封，就都没有执行：" + skipLines(s, 10) + "\n请重新说一次、去掉这些人。"
	}
	return ""
}
