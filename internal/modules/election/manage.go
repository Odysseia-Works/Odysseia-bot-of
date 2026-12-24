package election

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// /募选管理 的子指令。查看类（查看候选池、查看报名、列表）只读，走 CheckOnly（election_view）；
// 配置打开面板（election_config）；其余都是写操作，组成 election_manage 动作交给 rt.Propose。

const (
	opCreate    = "发起"
	opCancel    = "取消"
	opImport    = "导入候选池"
	opReject    = "打回"
	opRestore   = "恢复"
	opPublicity = "开启公示"
	opVoting    = "开启投票"
	opResend    = "补发投票面板"
	opExtend    = "顺延投票截止"
	opSettle    = "结算"
	opPublish   = "公示"
	opTie       = "裁定平票"
	opDiscard   = "作废" // 待确认卡上的「❌ 作废」按钮
)

// roundOps 针对某一场的写操作。
var roundOps = map[string]bool{opCancel: true, opReject: true, opRestore: true, opPublicity: true, opVoting: true, opResend: true,
	opExtend: true, opSettle: true, opPublish: true, opTie: true, opDiscard: true}

func manageAction(op string, round int64, extra map[string]string) *core.Action {
	e := map[string]string{"op": op}
	if round > 0 {
		e["round"] = strconv.FormatInt(round, 10)
	}
	for k, v := range extra {
		e[k] = v
	}
	a := &core.Action{Kind: KindManage, Extra: e}
	if u := e["user"]; u != "" {
		a.Targets = []string{u}
	}
	if r := e["reason"]; r != "" {
		a.Reason = r
	}
	return a
}

func optFloat(o core.Opts, k string) (float64, bool) {
	if v, ok := o[k]; ok {
		if f, ok := v.Value.(float64); ok {
			return f, true
		}
	}
	return 0, false
}

func fstr(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func handleManage(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	sub, o := core.Options(i)
	round := o.Int("场次id")
	switch sub {
	case "配置":
		openConfig(ctx, rt, i)
	case "查看候选池", "查看报名", "列表":
		a := &core.Action{Kind: KindView, Extra: map[string]string{"op": sub, "round": strconv.FormatInt(round, 10)}}
		if !rt.CheckOnly(ctx, i, a) {
			return
		}
		rt.ReplyEphemeral(i, viewText(ctx, rt, i.GuildID, sub, round))
	case opCreate:
		extra := map[string]string{"title": strings.TrimSpace(o.String("标题")), "vacancy": strconv.FormatInt(o.Int("空位数"), 10)}
		if f, ok := optFloat(o, "自荐时长小时"); ok {
			extra["nominate_hours"] = fstr(f)
		}
		if f, ok := optFloat(o, "投票时长小时"); ok {
			extra["vote_hours"] = fstr(f)
		}
		if f, ok := optFloat(o, "公示时长天数"); ok {
			extra["publicity_days"] = fstr(f)
		}
		if o.Has("启用大众投票") {
			extra["public"] = strconv.FormatBool(o.Bool("启用大众投票"))
		}
		if o.Has("启用管理投票") {
			extra["admin"] = strconv.FormatBool(o.Bool("启用管理投票"))
		}
		rt.Propose(ctx, i, manageAction(opCreate, 0, extra))
	case opImport:
		extra := map[string]string{}
		if o.Has("config_id") {
			extra["config_id_set"] = "1"
			extra["config_id"] = strings.TrimSpace(o.String("config_id"))
		}
		rt.Propose(ctx, i, manageAction(opImport, 0, extra))
	case opReject:
		extra := map[string]string{"user": o.ID("用户")}
		if r := strings.TrimSpace(o.String("理由")); r != "" {
			extra["reason"] = r
		}
		rt.Propose(ctx, i, manageAction(opReject, round, extra))
	case opRestore:
		rt.Propose(ctx, i, manageAction(opRestore, round, map[string]string{"user": o.ID("用户")}))
	case opExtend:
		f, _ := optFloat(o, "小时")
		rt.Propose(ctx, i, manageAction(opExtend, round, map[string]string{"hours": fstr(f)}))
	case opTie:
		picks := dedupe(snowflakes.FindAllString(o.String("当选名单"), -1))
		if len(picks) == 0 {
			rt.ReplyEphemeral(i, "❌ 没解析出候选人。请 @ 他们，或直接填用户 ID（多人用空格分隔）。")
			return
		}
		rt.Propose(ctx, i, manageAction(opTie, round, map[string]string{"picks": strings.Join(picks, ",")}))
	case opCancel, opPublicity, opVoting, opResend, opSettle, opPublish:
		rt.Propose(ctx, i, manageAction(sub, round, nil))
	default:
		rt.ReplyEphemeral(i, "❌ 未知的子指令。")
	}
}

var snowflakes = regexp.MustCompile(`\d{15,25}`)

// ---- 查看 ----

type viewHandler struct{}

func (viewHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain}, nil
}
func (viewHandler) Describe(*core.Runtime, *core.Action) []string { return []string{"查看募选"} }
func (viewHandler) Execute(context.Context, *core.Runtime, *core.Action) (string, error) {
	return "", errors.New("查看不用执行")
}

func viewText(ctx context.Context, rt *core.Runtime, guildID, sub string, round int64) string {
	x := runnerOf(rt)
	switch sub {
	case "查看候选池":
		pool, err := x.st.listPool(ctx, guildID)
		if err != nil {
			return "❌ 读候选池失败：" + err.Error()
		}
		if len(pool) == 0 {
			return "候选池当前为空。请先用 `/募选管理 导入候选池` 从旧 bot 同步。"
		}
		names := map[string]string{}
		for _, p := range pool {
			names[p.UserID] = p.DisplayName
		}
		header := fmt.Sprintf("🗂️ **候选池（在池 %d 人）**\n", len(pool))
		var rows []string
		for i, p := range pool {
			when := "—"
			if p.PassedAt > 0 {
				when = fmt.Sprintf("<t:%d:f>", p.PassedAt)
			}
			rows = append(rows, fmt.Sprintf("%d. %s｜通过：%s", i+1, nameTag(names, p.UserID), when))
		}
		return header + fitRows(rows, len([]rune(header)), "\n\n…（其余 %d 人未显示）")
	case "查看报名":
		r, err := x.st.round(ctx, round)
		if err != nil || r.GuildID != guildID {
			return fmt.Sprintf("❌ 未找到募选 #%d。", round)
		}
		noms, _ := x.st.nominations(ctx, r.ID, false)
		if len(noms) == 0 {
			return fmt.Sprintf("募选 #%d（%s）暂无人自荐。", r.ID, r.Title)
		}
		names := x.names(ctx, guildID, nomIDs(noms), 60)
		active := 0
		var lines []string
		for i, n := range noms {
			tag, reason := "", ""
			if n.Rejected {
				tag = "🚫【已打回】"
				if n.RejectReason != "" {
					reason = "（理由：" + n.RejectReason + "）"
				}
			} else {
				active++
			}
			l := fmt.Sprintf("%d. %s%s", i+1, tag, nameTag(names, n.UserID))
			if p := preview(n.Statement, 60); p != "" {
				l += "｜" + p
			}
			lines = append(lines, l+reason)
		}
		extra := ""
		if len(noms) > active {
			extra = fmt.Sprintf("，已打回 %d 人", len(noms)-active)
		}
		return fmt.Sprintf("📋 **募选 #%d｜%s 自荐名单（有效 %d 人%s）**\n", r.ID, r.Title, active, extra) + cut(strings.Join(lines, "\n"), 1800)
	case "列表":
		list, err := x.st.rounds(ctx, guildID, []string{StNominating, StPublicity, StVoting, StPending}, false)
		if err != nil {
			return "❌ 读募选失败：" + err.Error()
		}
		if len(list) == 0 {
			return "当前没有进行中的募选。"
		}
		var lines []string
		for _, r := range list {
			stage := "投票截止 " + ts(r.VoteDeadline, "R")
			switch r.Status {
			case StNominating:
				stage = "自荐截止 " + ts(r.NominateDeadline, "R")
			case StPublicity:
				stage = "公示截止 " + ts(r.PublicityDeadline, "R")
			}
			n, _ := x.st.countNominations(ctx, r.ID, false)
			lines = append(lines, fmt.Sprintf("**#%d** %s｜%s｜空位 %d｜自荐 %d 人｜%s", r.ID, r.Title, label(r.Status), r.VacancyCount, n, stage))
		}
		return cut("🗳️ **进行中的募选**\n"+strings.Join(lines, "\n"), 1990)
	}
	return "❌ 未知的子指令。"
}

// fitRows 拼行，超过 Discord 长度时截掉后面的并注明还有几行没显示。
func fitRows(rows []string, used int, more string) string {
	total := used
	for _, r := range rows {
		total += len([]rune(r)) + 1
	}
	if total <= 1900 {
		return strings.Join(rows, "\n")
	}
	var kept []string
	n := used
	for _, r := range rows {
		if n+len([]rune(r))+1 > 1800 {
			break
		}
		kept = append(kept, r)
		n += len([]rune(r)) + 1
	}
	return strings.Join(kept, "\n") + fmt.Sprintf(more, len(rows)-len(kept))
}

// ---- election_manage ----

type manageHandler struct{}

func roundOf(a *core.Action) int64 {
	n, _ := strconv.ParseInt(a.Extra["round"], 10, 64)
	return n
}

func (manageHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	req := policy.Request{Channels: chain}
	// 没权限的人直接交给能力表拒绝，不用看下面的提示
	if !rt.Policy.Can(actor, a.Kind) {
		return req, nil
	}
	op := a.Extra["op"]
	if roundOps[op] {
		r, err := storeOf(rt).round(ctx, roundOf(a))
		if err != nil || r.GuildID != a.GuildID {
			return req, fmt.Errorf("未找到募选 #%d。", roundOf(a))
		}
	}
	switch op {
	case opCreate:
		_, err := parseCreate(a)
		if err != nil {
			return req, err
		}
		s, _ := storeOf(rt).settings(ctx, a.GuildID)
		if s.EntryChannelID == "" {
			return req, errors.New("尚未设置**入口频道**。请先 `/募选管理 配置 → 频道` 设置后再发起。")
		}
		pub, adm := enabledFor(a, s)
		if !pub && !adm {
			return req, errors.New("大众投票与管理投票至少启用一种。")
		}
	case opReject, opRestore:
		if a.Extra["user"] == "" {
			return req, errors.New("要指定用户。")
		}
	case opExtend:
		if h, err := strconv.ParseFloat(a.Extra["hours"], 64); err != nil || h < 0.1 || h > 24*365 {
			return req, errors.New("顺延小时数不对。")
		}
	case opTie:
		if a.Extra["picks"] == "" {
			return req, errors.New("没解析出候选人。请 @ 他们，或直接填用户 ID（多人用空格分隔）。")
		}
	case opImport, opCancel, opPublicity, opVoting, opResend, opSettle, opPublish, opDiscard:
	default:
		return req, errors.New("未知的操作")
	}
	return req, nil
}

type createSpec struct {
	title                                string
	vacancy                              int
	nominateHours, voteHours, publicDays float64
}

func parseCreate(a *core.Action) (createSpec, error) {
	var c createSpec
	c.title = strings.TrimSpace(a.Extra["title"])
	v, err := strconv.Atoi(a.Extra["vacancy"])
	if err != nil || v < 1 || v > 25 {
		return c, errors.New("空位数要在 1～25 之间。")
	}
	c.vacancy = v
	if c.title == "" || len([]rune(c.title)) > 100 {
		return c, errors.New("标题不能为空，最多 100 字。")
	}
	c.nominateHours, err = strconv.ParseFloat(a.Extra["nominate_hours"], 64)
	if err != nil || c.nominateHours < 0.1 || c.nominateHours > 24*365 {
		return c, errors.New("自荐时长不对（至少 0.1 小时）。")
	}
	c.voteHours, err = strconv.ParseFloat(a.Extra["vote_hours"], 64)
	if err != nil || c.voteHours < 0.1 || c.voteHours > 24*365 {
		return c, errors.New("投票时长不对（至少 0.1 小时）。")
	}
	c.publicDays = 3
	if s, ok := a.Extra["publicity_days"]; ok {
		c.publicDays, err = strconv.ParseFloat(s, 64)
		if err != nil || c.publicDays < 0 || c.publicDays > 365 {
			return c, errors.New("公示时长不对。")
		}
	}
	return c, nil
}

func enabledFor(a *core.Action, s Settings) (pub, adm bool) {
	pub, adm = s.EnablePublic, s.EnableAdmin
	if v, ok := a.Extra["public"]; ok {
		pub = v == "true"
	}
	if v, ok := a.Extra["admin"]; ok {
		adm = v == "true"
	}
	return pub, adm
}

func hoursDur(h float64) time.Duration { return time.Duration(math.Round(h * float64(time.Hour))) }

// deadlines 自荐截止 → 公示截止（+公示天数）→ 投票截止（+投票小时）。
func deadlines(now time.Time, c createSpec) (nom, pub, vote time.Time) {
	nom = now.Add(hoursDur(c.nominateHours)).Truncate(time.Second)
	pub = nom.Add(hoursDur(c.publicDays * 24)).Truncate(time.Second)
	vote = pub.Add(hoursDur(c.voteHours)).Truncate(time.Second)
	return nom, pub, vote
}

func (manageHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	id := roundOf(a)
	head := fmt.Sprintf("募选 #%d", id)
	if r, err := storeOf(rt).round(context.Background(), id); err == nil {
		head = fmt.Sprintf("募选 #%d「%s」（%s）", r.ID, r.Title, label(r.Status))
	}
	switch op := a.Extra["op"]; op {
	case opCreate:
		c, err := parseCreate(a)
		if err != nil {
			return []string{"发起募选"}
		}
		s, _ := storeOf(rt).settings(context.Background(), a.GuildID)
		pub, adm := enabledFor(a, s)
		var ways []string
		if pub {
			ways = append(ways, "大众投票")
		}
		if adm {
			ways = append(ways, "管理内部投票")
		}
		return []string{
			fmt.Sprintf("发起募选：**%s**（空位 %d）", c.title, c.vacancy),
			fmt.Sprintf("自荐 %s 小时 → 公示 %s 天 → 投票 %s 小时（从确认时算起）", fstr(c.nominateHours), fstr(c.publicDays), fstr(c.voteHours)),
			"投票方式：" + strings.Join(ways, " + "),
			fmt.Sprintf("权重（大众:管理）：%s:%s · 入口频道 %s", fmtWeight(s.WeightPublic), fmtWeight(s.WeightAdmin), chMention(s.EntryChannelID)),
		}
	case opImport:
		if a.Extra["config_id_set"] != "" {
			return []string{fmt.Sprintf("立即同步候选池（config_id=%s）", orNone(a.Extra["config_id"]))}
		}
		return []string{"立即同步候选池（默认用 API，未配置则解析当前频道名单）"}
	case opReject:
		l := []string{head, fmt.Sprintf("打回候选人 <@%s>，取消其本场参选资格并私信通知", a.Extra["user"])}
		if a.Extra["reason"] != "" {
			l = append(l, "理由："+a.Extra["reason"])
		}
		return l
	case opRestore:
		return []string{head, fmt.Sprintf("恢复候选人 <@%s> 的参选资格并私信通知", a.Extra["user"])}
	case opExtend:
		return []string{head, "顺延投票截止 " + a.Extra["hours"] + " 小时（已过期则从现在起算）"}
	case opTie:
		return []string{head, "裁定平票，当选：" + mentionJoin(strings.Split(a.Extra["picks"], ",")) + "（裁定后自动公示）"}
	case opDiscard:
		return []string{head, "作废待确认的结果（不公示）"}
	case opCancel:
		return []string{head, "取消本场募选"}
	case opPublicity:
		return []string{head, "立即结束自荐，进入公示期"}
	case opVoting:
		return []string{head, "立即结束公示并开启投票"}
	case opResend:
		return []string{head, "检查并补发投票面板"}
	case opSettle:
		return []string{head, "立即结算投票并出结果"}
	case opPublish:
		return []string{head, "公示待确认的结算结果"}
	default:
		return []string{head, op}
	}
}

func (manageHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	x := runnerOf(rt)
	op := a.Extra["op"]
	switch op {
	case opCreate:
		return createRound(ctx, rt, x, a)
	case opImport:
		return importPool(ctx, rt, x, a)
	}
	id := roundOf(a)
	r, err := x.st.round(ctx, id)
	if err != nil || r.GuildID != a.GuildID {
		return "", fmt.Errorf("未找到募选 #%d。", id)
	}
	l := roundLock(id)
	l.Lock()
	defer l.Unlock()
	var res RunResult
	switch op {
	case opCancel:
		res = x.cancel(ctx, id)
	case opReject:
		res = x.disqualify(ctx, id, a.Extra["user"], a.ActorID, a.Extra["reason"])
	case opRestore:
		res = x.restore(ctx, id, a.Extra["user"])
	case opPublicity:
		res = x.openPublicity(ctx, id)
	case opVoting:
		res = x.openVoting(ctx, id, false)
	case opResend:
		res = x.resendVotePanels(ctx, id)
	case opExtend:
		h, _ := strconv.ParseFloat(a.Extra["hours"], 64)
		res = x.extend(ctx, id, hoursDur(h))
	case opSettle:
		res = x.settle(ctx, id)
	case opPublish:
		res = x.publishPending(ctx, id)
	case opTie:
		res = x.resolveTie(ctx, id, strings.Split(a.Extra["picks"], ","))
	case opDiscard:
		res = x.rejectPending(ctx, id)
	default:
		return "", errors.New("未知的操作")
	}
	if !res.OK {
		return "", fmt.Errorf("场次 #%d：%s", id, res.Msg)
	}
	if ch, msg := a.Extra["prompt_channel"], a.Extra["prompt_message"]; ch != "" && msg != "" && (op == opPublish || op == opDiscard) {
		text := "✅ 已确认并公示结果。"
		if op == opDiscard {
			text = "❌ 已作废本次结果，未公示。"
		}
		_ = x.edit(ctx, ch, msg, &text, nil, []discordgo.MessageComponent{})
	}
	switch op {
	case opReject, opRestore:
		return fmt.Sprintf("<@%s>：%s", a.Extra["user"], res.Msg), nil
	case opCancel, opExtend:
		return res.Msg, nil
	}
	return fmt.Sprintf("场次 #%d：%s", id, res.Msg), nil
}

func createRound(ctx context.Context, rt *core.Runtime, x *runner, a *core.Action) (string, error) {
	c, err := parseCreate(a)
	if err != nil {
		return "", err
	}
	s, _ := x.st.settings(ctx, a.GuildID)
	if s.EntryChannelID == "" {
		return "", errors.New("尚未设置入口频道。请先 `/募选管理 配置 → 频道` 设置后再发起。")
	}
	pub, adm := enabledFor(a, s)
	if !pub && !adm {
		return "", errors.New("大众投票与管理投票至少启用一种。")
	}
	// 发起前用默认 config_id 刷新一次候选池，自荐资格按最新名单。API 没配或失败都不挡发起，只附一句提示。
	// 测试模式下跳过，免得覆盖 /募选测试 手动注入的候选池。
	poolNote := ""
	if rt.Cfg.Election.TestMode {
		poolNote = "\n🧪 测试模式：已跳过候选池自动拉取（请用 /募选测试 注入候选池 手动管理）。"
	} else if res, _ := x.syncViaAPI(ctx, a.GuildID, nil); res.OK {
		poolNote = "\n📥 已刷新候选池：" + res.Msg
	} else {
		poolNote = "\n⚠️ 候选池未刷新（" + res.Msg + "），将沿用上次同步的名单。"
	}
	if _, err := rt.Channel(ctx, s.EntryChannelID); err != nil {
		return "", errors.New("入口频道无法发送消息（可能已删除或缺少权限）。请检查配置与机器人权限。")
	}
	if lack := missing(x.botPerms(s.EntryChannelID), permSend); len(lack) > 0 {
		return "", fmt.Errorf("入口频道无法发送消息（机器人缺少权限：%s）。", strings.Join(lack, "、"))
	}
	now := time.Now()
	nom, pubEnd, vote := deadlines(now, c)
	r := &Round{GuildID: a.GuildID, Title: c.title, CreatedBy: a.ActorID, CreatedAt: now, NominateDeadline: nom, PublicityDeadline: pubEnd, VoteDeadline: vote,
		EnablePublic: pub, EnableAdmin: adm, WeightPublic: s.WeightPublic, WeightAdmin: s.WeightAdmin, VacancyCount: c.vacancy,
		TieBreak: s.TieBreak, RequireConfirm: s.RequireConfirm, EntryChannelID: s.EntryChannelID}
	id, err := x.st.createRound(ctx, r)
	if err != nil {
		return "", fmt.Errorf("保存募选失败：%w", err)
	}
	r, _ = x.st.round(ctx, id)
	e, comps := entryMessage(r, 0, "")
	msg, err := x.send(ctx, s.EntryChannelID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}, Components: comps})
	if err != nil {
		_, _ = x.st.transition(ctx, id, StCancelled, StNominating)
		return "", fmt.Errorf("入口面板发送失败：%s", core.ExplainError(err))
	}
	_ = x.st.setField(ctx, id, "entry_message_id", msg.ID)
	link := fmt.Sprintf("https://discord.com/channels/%s/%s/%s", a.GuildID, msg.ChannelID, msg.ID)
	if len(s.NominateNotifyRoleIDs) > 0 {
		var mentions []string
		for _, rid := range s.NominateNotifyRoleIDs {
			mentions = append(mentions, "<@&"+rid+">")
		}
		n, err := x.send(ctx, s.EntryChannelID, &discordgo.MessageSend{
			Content: fmt.Sprintf("%s\n📢 管理组开放新空位 **%s**（%d 个名额），现已开放自荐！\n👉 前往报名：%s\n自荐截止 %s",
				strings.Join(mentions, " "), c.title, c.vacancy, link, ts(nom, "R")),
			AllowedMentions: &discordgo.MessageAllowedMentions{Roles: s.NominateNotifyRoleIDs},
		})
		if err == nil {
			_ = x.st.setField(ctx, id, "nominate_notify_message_id", n.ID)
		}
	}
	return fmt.Sprintf("已发起募选 **#%d｜%s**（空位 %d），自荐面板已发到 <#%s>。\n⏳ 自荐截止 %s → 公示 %s 天（可打回候选人）→ 投票截止 %s\n%s%s",
		id, c.title, c.vacancy, s.EntryChannelID, ts(nom, "R"), fstr(c.publicDays), ts(vote, "R"), link, poolNote), nil
}

func importPool(ctx context.Context, rt *core.Runtime, x *runner, a *core.Action) (string, error) {
	s, _ := x.st.settings(ctx, a.GuildID)
	// 首选：候选池 API（环境变量里有 Token）
	if apiToken() != "" {
		var override *string
		if a.Extra["config_id_set"] != "" {
			v := a.Extra["config_id"]
			override = &v
		}
		res, sr := x.syncViaAPI(ctx, a.GuildID, override)
		if !res.OK || sr == nil {
			return "", fmt.Errorf("%s\n可到 `/募选管理 配置 → 候选池` 核对 API 设置；或去掉环境变量里的 Token 改用频道名单解析。", res.Msg)
		}
		src := "候选池 API"
		if override != nil {
			src += "（config_id=" + *override + "）"
		}
		return syncText(*sr, "• 来源："+src, ""), nil
	}
	// 回退：解析当前频道里旧 bot 发的名单
	ch, err := rt.Channel(ctx, a.ChannelID)
	if err != nil || ch.Type != discordgo.ChannelTypeGuildText {
		return "", errors.New("尚未配置候选池 API Token。若走回退方案，请在旧 bot 发出名单的**文字频道**里运行本命令。")
	}
	msgs, err := rt.S.ChannelMessages(a.ChannelID, 50, "", "", "", discordgo.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("读频道消息失败：%s", core.ExplainError(err))
	}
	m := findPoolMessage(msgs, s.OldBotID)
	if m == nil {
		if s.OldBotID != "" {
			return "", fmt.Errorf("最近 50 条消息里没找到旧 bot（<@%s>）发出的候选池名单。\n请先在本频道运行旧 bot 的通过名单命令，再导入；或改用候选池 API。", s.OldBotID)
		}
		return "", errors.New("未配置候选池 API，也未在最近消息里找到名单。\n建议在环境变量里设置 API Token（" + envAPIToken + "）。")
	}
	entries, truncated := parsePoolMessage(m)
	if len(entries) == 0 {
		return "", errors.New("找到了疑似名单消息，但没解析出任何 `<@用户>`。请确认名单里的 @ 是真实可点击的提及。")
	}
	sr, err := x.st.syncPool(ctx, a.GuildID, entries)
	if err != nil {
		return "", fmt.Errorf("保存候选池失败：%w", err)
	}
	warn := ""
	if truncated {
		warn = "⚠️ 名单接近 Discord 长度上限，**可能被截断/分页**，请核对人数是否完整。"
	}
	link := fmt.Sprintf("https://discord.com/channels/%s/%s/%s", a.GuildID, m.ChannelID, m.ID)
	return syncText(sr, "• 来源：频道名单 "+link, warn), nil
}

func syncText(r SyncResult, source, warn string) string {
	lines := []string{"**候选池已同步**",
		fmt.Sprintf("• 在池人数：**%d**", r.Total),
		fmt.Sprintf("• 新进池：**%d**　离池：**%d**　保留：**%d**", r.Added, r.Removed, r.Kept),
		source}
	if warn != "" {
		lines = append(lines, "", warn)
	}
	return strings.Join(lines, "\n")
}
