package punish

// 代弹面板的另一半：解封、提前解除禁言、撤销处罚。和 /解封、/查记录 上的按钮是同一套动作，权限、次数、公示、留痕都一样。
//
//   - 解封（unban）：按用户 ID，不看有没有记录，别的 bot 封的、人已经不在服务器的都行。
//   - 解除禁言（untimeout）：提前放出来，记录照旧有效。人不在服务器里时 Discord 不让改，只能撤销那条记录。
//   - 撤销（revoke）：罚错了，记录作废，还在生效的一起解除。除了原来罚的人自己，要职务比他高才行（本来的规则，见 revokeAction）。
//
// 面板上写清楚动的是哪几条；点确认时那几条变了（别人刚解除、又罚了一次）就不执行，重新弹一张。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// UndoForm 要解除什么。Only 是只撤哪一种（timeout / warn / ban），不写就同一次处罚一起撤。
type UndoForm struct {
	Kind, Reason, Only string
	number             int64
}

// UndoText 面板上写的内容。Notes 是以前写的理由，只给看面板的人看；hints 是对谁都一样的说明。
type UndoText struct{ Lines, Notes, hints []string }

// UndoPart 一张面板：要做的和面板上写的内容。
type UndoPart struct {
	Punish *ProxyPunish
	Text   UndoText
}

// UndoTarget 要解除的一个人；Number 是他的哪一条处罚，只有撤销用，可以不写。
type UndoTarget struct {
	User   *discordgo.User
	Number int64
}

// undoLabels 能做的几种和叫法。
var undoLabels = map[string]string{"unban": "解封", "untimeout": "解除禁言", kindRevoke: "撤销处罚"}

// PunishedUser 这个编号的处罚罚的是谁，没有返回空串。
func PunishedUser(ctx context.Context, rt *core.Runtime, number int64) string {
	p, err := rt.Store.GetPunishment(ctx, number)
	if err != nil || p == nil {
		return ""
	}
	return p.UserID
}

// inForce 这条处罚现在还在生效，并且能由 bot 解除（导入的历史记录、踢出、aff 记次不算）。
func inForce(p *store.Punishment, now time.Time) bool {
	switch p.Kind {
	case "timeout", "warn", "ban":
	default:
		return false
	}
	return p.RevokedAt.IsZero() && p.LiftedAt.IsZero() && !store.IsHistorySource(p.Source) && (p.ExpiresAt.IsZero() || p.ExpiresAt.After(now))
}

// active 这个人还在生效的处罚，从新到旧。kind 不写就是全部种类。
func active(ctx context.Context, rt *core.Runtime, uid, kind string) ([]*store.Punishment, error) {
	list, err := rt.Store.ListPunishments(ctx, uid, 200)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return slices.DeleteFunc(list, func(p *store.Punishment) bool { return !inForce(p, now) || kind != "" && p.Kind != kind }), nil
}

func punishIDs(list []*store.Punishment) []int64 {
	var out []int64
	for _, p := range list {
		out = append(out, p.ID)
	}
	return out
}

// undoLine 一条处罚写成一行，不带理由。
func undoLine(p *store.Punishment) string {
	q := *p
	q.Reason = ""
	s := recordLine(&q, time.Now(), false)
	if q.RevokedAt.IsZero() && q.LiftedAt.IsZero() && !q.ExpiresAt.IsZero() && q.ExpiresAt.After(time.Now()) {
		s += fmt.Sprintf("，到 <t:%d:f>", q.ExpiresAt.Unix())
	}
	return "· " + s
}

func undoLines(list []*store.Punishment) []string {
	var out []string
	for i, p := range list {
		if i == 10 {
			return append(out, fmt.Sprintf("· 还有%d条", len(list)-i))
		}
		out = append(out, undoLine(p))
	}
	return out
}

// banOf 现在是不是被封着，和 Discord 上写的封禁理由。
func banOf(ctx context.Context, rt *core.Runtime, guildID, uid string) (bool, string, error) {
	b, err := rt.S.GuildBan(guildID, uid, discordgo.WithContext(ctx))
	if core.IsNotFound(err) {
		return false, "", nil
	}
	if err != nil || b == nil {
		return false, "", err
	}
	return true, b.Reason, nil
}

// banInScope 在执行范围里有没有哪个服务器封着他，发起的服务器优先。
func banInScope(ctx context.Context, rt *core.Runtime, a *core.Action) (bool, string, error) {
	for _, gid := range guildsFor(rt, a) {
		if on, why, err := banOf(ctx, rt, gid, a.Targets[0]); err != nil || on {
			return on, why, err
		}
	}
	return false, "", nil
}

// BuildUndo 组解封、解除禁言或撤销，几个人都行：照禁言那样逐个来，每 10 个一张面板。
// 返回的错误都是给人看的话，里面不带以前写的处罚理由。
func BuildUndo(ctx context.Context, rt *core.Runtime, guildID, channelID string, list []UndoTarget, f UndoForm) ([]UndoPart, error) {
	if len(list) == 0 || len(list) > ProxyMax {
		return nil, fmt.Errorf("一次要有1到%d个。", ProxyMax)
	}
	var out []UndoPart
	for part := range slices.Chunk(list, proxyPanelMax) {
		p := &ProxyPunish{Undo: true}
		var t UndoText
		for i, x := range part {
			f.number = x.Number
			one, text, err := buildUndo(ctx, rt, guildID, channelID, x.User.ID, f)
			if err != nil {
				if len(list) > 1 {
					err = fmt.Errorf("<@%s>：%w", x.User.ID, err)
				}
				return nil, err
			}
			if len(list) == 1 {
				p = one
				t.Lines = append([]string{"用户名：" + userLabel(x.User)}, text.Lines...)
				t.Notes = text.Notes
			} else {
				p.add(one)
				t.Lines = append(append(t.Lines, fmt.Sprintf("%d. <@%s>（%s）%s", i+1, x.User.ID, x.User.ID, userLabel(x.User))), text.Lines[1:]...)
				for _, n := range text.Notes {
					t.Notes = append(t.Notes, fmt.Sprintf("%d. %s", i+1, truncate(n, 80)))
				}
			}
			for _, h := range text.hints {
				if !slices.Contains(t.hints, h) {
					t.hints = append(t.hints, h)
				}
			}
		}
		if len(list) > 1 {
			t.Lines = append([]string{fmt.Sprintf("**%s，这张%d个，点一次后逐个执行**，各走各的记录", p.Form, len(part))}, t.Lines...)
		}
		t.Lines = append(append(t.Lines, t.hints...), p.Form+"理由："+strings.TrimSpace(f.Reason))
		if len([]rune(strings.Join(t.Lines, "\n"))) > proxyText {
			return nil, errors.New("这些人的处罚记录太多，一张面板写不下，请分几次。")
		}
		out = append(out, UndoPart{p, t})
	}
	return out, nil
}

// add 把一个人的并进来。Action 只是合在一起的样子，不执行。
func (p *ProxyPunish) add(one *ProxyPunish) {
	if p.Each, p.Form = append(p.Each, one), one.Form; p.Action == nil {
		a := *one.Action
		a.Targets = nil
		p.Action = &a
	}
	p.Action.Targets = append(p.Action.Targets, one.Action.Targets...)
}

func buildUndo(ctx context.Context, rt *core.Runtime, guildID, channelID, uid string, f UndoForm) (*ProxyPunish, UndoText, error) {
	var t UndoText
	label, reason := undoLabels[f.Kind], strings.TrimSpace(f.Reason)
	switch {
	case label == "":
		return nil, t, errors.New("kind 只能填 unban（解封）、untimeout（提前解除禁言，记录照旧有效）、revoke（罚错了，撤销记录）")
	case reason == "":
		return nil, t, errors.New("没说为什么" + label + "，理由会写进公示，问清楚再交")
	case len([]rune(reason)) > 300:
		return nil, t, errors.New("理由最多300字")
	case f.Kind != kindRevoke && (f.number > 0 || f.Only != ""):
		return nil, t, errors.New("number、only 只有撤销（revoke）能填")
	}
	a := &core.Action{Kind: f.Kind, GuildID: guildID, ChannelID: channelID, Targets: []string{uid}, Reason: reason, Extra: map[string]string{core.ExtraNoNotice: "1"}}
	p := &ProxyPunish{Action: a, Form: label, Undo: true}
	t.Lines = []string{"对象：" + mentions(a.Targets)}
	var hit []*store.Punishment
	var err error
	switch f.Kind {
	case "unban":
		hit, err = p.buildUnban(ctx, rt, &t)
	case "untimeout":
		hit, err = p.buildUntimeout(ctx, rt, &t)
	default:
		hit, err = p.buildRevoke(ctx, rt, f, &t)
	}
	if err != nil {
		return nil, t, err
	}
	p.Records = punishIDs(hit)
	for _, q := range hit {
		if q.Reason != "" {
			t.Notes = append(t.Notes, fmt.Sprintf("`%d` 当时的理由：%s", q.ID, truncate(q.Reason, 300)))
		}
	}
	rest, err := active(ctx, rt, uid, "")
	if err != nil {
		return nil, t, err
	}
	rest = slices.DeleteFunc(rest, func(q *store.Punishment) bool { return slices.Contains(p.Records, q.ID) })
	if len(rest) > 0 {
		t.Lines = append(append(t.Lines, "这次不动、还在生效的："), undoLines(rest)...)
	}
	return p, t, nil
}

func (p *ProxyPunish) buildUnban(ctx context.Context, rt *core.Runtime, t *UndoText) ([]*store.Punishment, error) {
	a := p.Action
	on, why, err := banInScope(ctx, rt, a)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, errors.New("这个人现在没有被封禁，不用解封")
	}
	hit, err := active(ctx, rt, a.Targets[0], "ban")
	if err != nil {
		return nil, err
	}
	if len(hit) == 0 {
		t.Lines = append(t.Lines, "没有找到这次封禁的记录（可能是别的 bot 或手动封的），照样能解")
	} else {
		t.Lines = append(append(t.Lines, "解除的封禁（记录照旧有效，不是撤销）："), undoLines(hit)...)
	}
	if why != "" {
		t.Notes = append(t.Notes, "Discord 上的封禁理由："+truncate(why, 300))
	}
	t.hints = append(t.hints, "解封后对方要自己重新加入；封禁时删掉的消息不会恢复")
	if syncs(rt, a.Kind) && len(rt.OtherGuilds(a.GuildID)) > 0 {
		t.hints = append(t.hints, "会同步到其他服务器")
	}
	return hit, nil
}

func (p *ProxyPunish) buildUntimeout(ctx context.Context, rt *core.Runtime, t *UndoText) ([]*store.Punishment, error) {
	a := p.Action
	m, err := memberInScope(ctx, rt, a, a.Targets[0])
	if err != nil {
		return nil, err
	}
	hit, err := active(ctx, rt, a.Targets[0], "timeout")
	if err != nil {
		return nil, err
	}
	muted := m != nil && m.CommunicationDisabledUntil != nil && m.CommunicationDisabledUntil.After(time.Now())
	switch {
	case m == nil && len(hit) > 0:
		return nil, errors.New("这个人现在不在服务器里，禁言没法提前解除（重新加入会接着禁言）。确定不罚了的，可以撤销（revoke）那条处罚")
	case !muted && len(hit) == 0:
		return nil, errors.New("这个人现在没有在禁言，不用解除")
	case len(hit) == 0:
		t.Lines = append(t.Lines, fmt.Sprintf("现在禁言到 <t:%d:f>，没有找到记录（可能是别的 bot 或手动禁言的），照样能解", m.CommunicationDisabledUntil.Unix()))
	default:
		t.Lines = append(append(t.Lines, "解除的禁言（记录照旧有效，不是撤销）："), undoLines(hit)...)
	}
	if syncs(rt, a.Kind) && len(rt.OtherGuilds(a.GuildID)) > 0 {
		t.hints = append(t.hints, "会同步到其他服务器")
	}
	return hit, nil
}

// buildRevoke 有编号就撤那一条；没有就从还在生效的里认，认不出唯一一次就列出来让对方挑。
func (p *ProxyPunish) buildRevoke(ctx context.Context, rt *core.Runtime, f UndoForm, t *UndoText) ([]*store.Punishment, error) {
	a := p.Action
	uid := a.Targets[0]
	switch f.Only {
	case "", "timeout", "warn", "ban":
	default:
		return nil, errors.New("only 只能填 timeout（禁言）、warn（警告）、ban（封禁）")
	}
	var main *store.Punishment
	if f.number > 0 {
		q, err := rt.Store.GetPunishment(ctx, f.number)
		switch {
		case err != nil || q == nil || q.UserID != uid:
			return nil, fmt.Errorf("这个人没有编号 %d 的处罚", f.number)
		case !q.RevokedAt.IsZero():
			return nil, fmt.Errorf("处罚 %d 已经撤销过了", f.number)
		case store.IsHistorySource(q.Source):
			return nil, fmt.Errorf("处罚 %d 是从别的 bot 导入的历史记录，不能撤销；还封着的可以解封（unban）", f.number)
		case f.Only != "" && q.Kind != f.Only:
			return nil, fmt.Errorf("处罚 %d 是%s，和 only 对不上", f.number, verb(q.Kind))
		}
		main = q
	} else {
		list, err := active(ctx, rt, uid, f.Only)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, errors.New("没有找到还在生效、能撤销的" + map[string]string{"": "处罚", "timeout": "禁言", "warn": "警告", "ban": "封禁"}[f.Only] +
				"。别的 bot 封的用解封（unban）；要把已经结束的记录作废，请对方写处罚编号")
		}
		main = list[0]
		for _, q := range list[1:] {
			if q.ActionID != main.ActionID || main.ActionID == "" {
				return nil, errors.New("还在生效的处罚不止一次，分不清撤哪条，请对方写编号：\n" + strings.Join(undoLines(list), "\n"))
			}
		}
	}
	a.Extra["punishment"] = strconv.FormatInt(main.ID, 10)
	hit := []*store.Punishment{main}
	if group := affGroup(ctx, rt, main); len(group) > 0 {
		hit = append(hit, group...)
		t.Lines = append(t.Lines, "这是一次 aff 处罚，禁言、警告、记次会一起撤销，次数减一")
	} else if pair := revokePair(ctx, rt, main); f.number == 0 && f.Only == "" && len(pair) > 0 {
		a.Extra[extraTogether] = "1"
		hit = append(hit, pair...)
	}
	t.Lines = append(append(t.Lines, "撤销的处罚（记录作废，还在生效的一起解除）："), undoLines(hit)...)
	if slices.ContainsFunc(hit, func(q *store.Punishment) bool { return q.Kind == "ban" || q.Kind == "kick" }) {
		t.hints = append(t.hints, "封禁、踢出的，对方要自己重新加入；当时删掉的消息不会恢复")
	}
	t.hints = append(t.hints, "除了当时罚的人自己，要职务比他高的才能点")
	return hit, nil
}

// undoChanged 点确认时再看一遍：面板上写的那几条变了就不能照旧执行。
func (p *ProxyPunish) undoChanged(ctx context.Context, rt *core.Runtime) (string, error) {
	const again = "请重新跟 Odysseia 说一次，会弹新的面板。"
	a := p.Action
	uid := a.Targets[0]
	kind := map[string]string{"unban": "ban", "untimeout": "timeout"}[a.Kind]
	if kind == "" { // 撤销：那几条都还没撤
		var now []*store.Punishment
		for _, id := range p.Records {
			if q, err := rt.Store.GetPunishment(ctx, id); err == nil && q != nil && q.RevokedAt.IsZero() {
				now = append(now, q)
			}
		}
		if len(now) != len(p.Records) {
			return "面板上的处罚有的已经撤销过了，" + again, nil
		}
		return "", nil
	}
	now, err := active(ctx, rt, uid, kind)
	if err != nil {
		return "", err
	}
	if !slices.Equal(punishIDs(now), p.Records) {
		return "面板弹出来之后，这个人的" + verb(kind) + "变过了，" + again, nil
	}
	if kind == "ban" {
		if on, _, err := banInScope(ctx, rt, a); err != nil || !on {
			return "这个人现在已经没有被封禁了。", err
		}
		return "", nil
	}
	m, err := memberInScope(ctx, rt, a, uid)
	if err != nil {
		return "", err
	}
	if m == nil {
		return "这个人已经不在服务器里，禁言没法提前解除。", nil
	}
	if len(now) == 0 && (m.CommunicationDisabledUntil == nil || !m.CommunicationDisabledUntil.After(time.Now())) {
		return "这个人现在已经没有在禁言了。", nil
	}
	return "", nil
}
