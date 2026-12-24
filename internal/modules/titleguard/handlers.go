package titleguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
)

// /标题规范 各子命令。
// 只读的（列表、查看、检查、静默扫描……）用 rt.CheckOnly 查权限；会改东西的走 rt.Propose。

// capsFor 每组子命令需要哪项能力（任意一项满足即可）。
var capsFor = map[string][]string{
	"词典": {kindDict}, "分词": {kindDict}, "互斥组": {kindDict}, "tag映射": {kindDict},
	"论坛": {kindSettings}, "队列": {kindSettings}, "配置": {kindSettings}, "面板": {kindSettings},
	"案件": {kindReview},
	"豁免": {kindReview, kindOverride}, "还原": {kindReview, kindOverride},
	"检查": {kindDict, kindSettings, kindReview}, "扫描": {kindDict, kindSettings, kindReview},
	"权限": {kindReview, kindOverride, kindDict, kindSettings, kindAlert},
}

// capName 能力表动作 → title-guard 的能力名
var capName = map[string]string{kindReview: "复核", kindOverride: "覆盖", kindDict: "词表", kindSettings: "设置", kindAlert: "接警"}

var capAction = map[string]string{"复核": kindReview, "覆盖": kindOverride, "词表": kindDict, "设置": kindSettings, "接警": kindAlert}

var capHint = map[string]string{
	"复核": "处理升上来的申诉：驳回或放行", "覆盖": "通知上那个直接放行的按钮", "词表": "改词典、互斥关系、优先级、分词词库",
	"设置": "总开关、自动整改、宽限时长、论坛纳管", "接警": "出事时 @ 谁（不含任何操作权限）",
}

// pickKind 发起人有的第一项能力；都没有就用第一项（让权限检查给出拒绝原因）
func pickKind(rt *core.Runtime, i *discordgo.InteractionCreate, kinds []string) string {
	for _, k := range kinds {
		if can(rt, i, k) {
			return k
		}
	}
	return kinds[0]
}

var (
	reThreadLink = regexp.MustCompile(`channels/\d+/(\d+)`)
	reChanMent   = regexp.MustCompile(`^<#(\d+)>$`)
	reSnowflake  = regexp.MustCompile(`^\d{17,20}$`)
)

func parseThreadID(s string) string {
	s = strings.TrimSpace(s)
	if m := reThreadLink.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	if m := reChanMent.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return s
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand || i.ApplicationCommandData().Name != cmdName {
		return false
	}
	svc := svcOf(rt)
	if svc == nil {
		ephemeral(rt, i, "标题规范没有开启。")
		return true
	}
	if i.GuildID == "" {
		ephemeral(rt, i, "❌ 这个指令只能在服务器里使用。")
		return true
	}
	if i.GuildID != svc.guild {
		ephemeral(rt, i, fmt.Sprintf("❌ 标题规范只管服务器 `%s`。", svc.guild))
		return true
	}
	path, o := core.Options(i)
	grp, sub, _ := strings.Cut(path, " ")
	if sub == "" {
		sub, grp = grp, ""
	}
	key := grp
	if key == "" {
		key = sub
	}
	kinds := capsFor[key]
	if kinds == nil {
		kinds = []string{kindSettings}
	}
	h := &cmd{m: m, rt: rt, svc: svc, i: i, o: o, kind: pickKind(rt, i, kinds), guild: i.GuildID}
	switch grp {
	case "权限":
		h.perms(ctx, sub)
	case "论坛":
		h.forum(ctx, sub)
	case "词典":
		h.dict(ctx, sub)
	case "互斥组":
		h.exclusive(ctx, sub)
	case "分词":
		h.segmenter(ctx, sub)
	case "tag映射":
		h.tagMap(ctx, sub)
	case "案件":
		h.cases(ctx, sub)
	case "豁免":
		h.exempt(ctx, sub)
	case "队列":
		h.queue(ctx, sub)
	default:
		switch sub {
		case "面板":
			h.panel(ctx)
		case "配置":
			h.config(ctx)
		case "检查":
			h.inspect(ctx)
		case "扫描":
			h.scan(ctx)
		case "还原":
			tid := parseThreadID(o.String("帖子"))
			h.propose(ctx, map[string]string{"op": "revert", "thread": tid}, fmt.Sprintf("还原机器人对 <#%s> 最近一次的改动", tid))
		default:
			ephemeral(rt, i, "❌ 未知子命令。")
		}
	}
	return true
}

type cmd struct {
	m     *Module
	rt    *core.Runtime
	svc   *service
	i     *discordgo.InteractionCreate
	o     core.Opts
	kind  string
	guild string
}

// view 只读：查权限后回一段文字或 embed
func (h *cmd) view() bool {
	return h.rt.CheckOnly(context.Background(), h.i, &core.Action{Kind: h.kind, Extra: map[string]string{"op": "view"}})
}

func (h *cmd) say(text string) { editReply(h.rt, h.i, text, nil, nil, nil) }

func (h *cmd) embed(e *discordgo.MessageEmbed) {
	editReply(h.rt, h.i, "", []*discordgo.MessageEmbed{e}, nil, nil)
}

func (h *cmd) propose(ctx context.Context, extra map[string]string, desc string) {
	h.m.propose(ctx, h.rt, h.i, h.kind, extra, desc)
}

func field(name, value string, inline bool) *discordgo.MessageEmbedField {
	if value == "" {
		value = "—"
	}
	return &discordgo.MessageEmbedField{Name: name, Value: clipRunes(value, 1024), Inline: inline}
}

// ---------- 配置 ----------

var boolOpts = [][2]string{{"启用", "enabled"}, {"自动整改", "autoFixEnabled"}, {"启用llm", "llmEnabled"}, {"llm需确认", "llmNeedsConfirm"}}
var intOpts = [][2]string{{"新帖宽限小时", "graceNewHours"}, {"老帖宽限小时", "graceOldHours"}, {"老帖沉寂小时", "oldPostInactiveHours"},
	{"队列间隔分钟", "queueIntervalMinutes"}, {"快队列每批", "fastBatchSize"}, {"快队列间歇分钟", "fastBatchPauseMinutes"}}

func (h *cmd) config(ctx context.Context) {
	patch := map[string]any{}
	var desc []string
	if id := h.o.ID("接警频道"); id != "" {
		patch["alertChannelId"] = id
		desc = append(desc, "接警频道 → <#"+id+">")
	}
	for _, b := range boolOpts {
		if h.o.Has(b[0]) {
			patch[b[1]] = h.o.Bool(b[0])
			desc = append(desc, fmt.Sprintf("%s → %s", b[0], yesNo(h.o.Bool(b[0]))))
		}
	}
	for _, n := range intOpts {
		if h.o.Has(n[0]) {
			patch[n[1]] = h.o.Int(n[0])
			desc = append(desc, fmt.Sprintf("%s → %d", n[0], h.o.Int(n[0])))
		}
	}
	if len(patch) == 0 {
		if !h.view() {
			return
		}
		h.embed(h.svc.settingsEmbed(ctx, h.rt.Cfg, h.guild))
		return
	}
	b, _ := json.Marshal(patch)
	h.propose(ctx, map[string]string{"op": "config", "patch": string(b)}, "修改标题规范设置："+strings.Join(desc, "；"))
}

func yesNo(b bool) string {
	if b {
		return "是"
	}
	return "否"
}

func (s *service) settingsEmbed(ctx context.Context, cfg *config.Config, guild string) *discordgo.MessageEmbed {
	st, _ := s.st.Settings(ctx, guild)
	color := 0x99aab5
	if st.Enabled {
		color = 0x3ba55d
	}
	pick := func(b bool, y, n string) string {
		if b {
			return y
		}
		return n
	}
	llmDesc := "⛔ 已关闭"
	if st.LLMEnabled {
		llmDesc = s.llm.Describe()
	}
	alert := rolesWith(cfg, kindAlert)
	review := rolesWith(cfg, kindReview)
	alertText := "⚠️ _能力表里没有身份组有 titleguard_alert——出事时 @ 不到任何人_"
	if len(alert) > 0 {
		alertText = roleMentions(alert)
	}
	reviewText := "_能力表里没配 titleguard_review，申诉转人工时改 @ 接警身份组_"
	if len(review) > 0 {
		reviewText = roleMentions(review)
	}
	ch := "_未设置_"
	if st.AlertChannelID != "" {
		ch = "<#" + st.AlertChannelID + ">"
	}
	run := "✅ 正式运行"
	if s.dryRun() {
		run = "🧪 试运行（只检测、记日志、发报告，不发通知不改帖子；config.yaml 的 title_guard.dry_run）"
	}
	return &discordgo.MessageEmbed{Title: "⚙️ 标题规范设置", Color: color, Fields: []*discordgo.MessageEmbedField{
		field("总开关", pick(st.Enabled, "✅ 已启用", "⛔ 未启用"), true),
		field("自动整改", pick(st.AutoFixEnabled, "✅ 到期会动手", "⛔ 只通知不动手"), true),
		field("运行模式", run, false),
		field("LLM", llmDesc, false),
		field("LLM 判定需管理组确认", yesNo(st.LLMNeedsConfirm), true),
		field("新帖宽限", fmt.Sprintf("%d 小时", st.GraceNewHours), true),
		field("老帖宽限", fmt.Sprintf("%d 小时", st.GraceOldHours), true),
		field("老帖门槛", fmt.Sprintf("已归档且沉寂超过 %d 小时", st.OldPostInactiveHours), true),
		field("队列速率", fmt.Sprintf("活跃帖 %d 条/批，间歇 %d 分钟\n老帖 %d 分钟 / 帖", st.FastBatchSize, st.FastBatchPauseMinutes, st.QueueIntervalMinutes), true),
		field("队列状态", pick(st.QueuePaused, "⏸️ 已暂停", "▶️ 运行中"), true),
		field("接警身份组", alertText, false),
		field("负责人工复核", reviewText, false),
		field("接警频道", ch, false),
	}, Footer: &discordgo.MessageEmbedFooter{Text: "各项操作分别需要哪种权限，用 /标题规范 权限 列表 查看。"}}
}

// applyPatch 把 /标题规范 配置 的改动合进设置
func applyPatch(st *Settings, raw string) error {
	var p map[string]any
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return err
	}
	b, _ := json.Marshal(st)
	var cur map[string]any
	_ = json.Unmarshal(b, &cur)
	for k, v := range p {
		cur[k] = v
	}
	b, _ = json.Marshal(cur)
	return json.Unmarshal(b, st)
}

// ---------- 面板（简化版配置台） ----------

var panelToggles = [][2]string{{"enabled", "总开关"}, {"autoFixEnabled", "自动整改"}, {"llmEnabled", "LLM"}, {"llmNeedsConfirm", "LLM 需确认"}, {"queuePaused", "暂停队列"}}

func (s *service) panelComponents(st Settings) []discordgo.MessageComponent {
	vals := map[string]bool{"enabled": st.Enabled, "autoFixEnabled": st.AutoFixEnabled, "llmEnabled": st.LLMEnabled,
		"llmNeedsConfirm": st.LLMNeedsConfirm, "queuePaused": st.QueuePaused}
	var row []discordgo.MessageComponent
	for _, t := range panelToggles {
		style, mark := discordgo.SecondaryButton, "⬜ "
		if vals[t[0]] {
			style, mark = discordgo.SuccessButton, "✅ "
		}
		row = append(row, discordgo.Button{Label: mark + t[1], Style: style, CustomID: idPanel + t[0]})
	}
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: row}}
}

func (h *cmd) panel(ctx context.Context) {
	if !h.view() {
		return
	}
	st, _ := h.svc.st.Settings(ctx, h.guild)
	editReply(h.rt, h.i, "点按钮切换开关（每次切换都要确认）。论坛、词表、时长用对应的子命令改。",
		[]*discordgo.MessageEmbed{h.svc.settingsEmbed(ctx, h.rt.Cfg, h.guild)}, h.svc.panelComponents(st), nil)
}

func (m *Module) onPanelToggle(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, key string) {
	label := ""
	for _, t := range panelToggles {
		if t[0] == key {
			label = t[1]
		}
	}
	if label == "" {
		ephemeral(rt, i, "❌ 未知开关。")
		return
	}
	m.propose(ctx, rt, i, kindSettings, map[string]string{"op": "toggle", "key": key}, "切换标题规范设置：「"+label+"」")
}

// ---------- 权限 ----------

func (h *cmd) perms(ctx context.Context, sub string) {
	if sub == "授予" || sub == "收回" {
		cap := h.o.String("能力")
		act := capAction[cap]
		hint := "titleguard_review（复核）、titleguard_override（覆盖）、titleguard_dict（词表）、titleguard_settings（设置）、titleguard_alert（接警）"
		if act != "" {
			hint = "`" + act + "`（" + cap + "）"
		}
		ephemeral(h.rt, h.i, "ℹ️ 权限现在统一写在 config.yaml 的能力表（grants）里，改动走 git 提交、重启后生效，这里不能直接改。\n"+
			"对应的动作："+hint+"。\n用 `/标题规范 权限 列表` 看当前分配。")
		return
	}
	if !h.view() {
		return
	}
	e := &discordgo.MessageEmbed{Title: "🔑 标题规范 · 权限分配", Color: 0x5865f2,
		Description: "权限写在 config.yaml 的能力表（grants）里。某项能力一个身份组都没配时，只有超管能用。"}
	for _, k := range []string{kindReview, kindOverride, kindDict, kindSettings, kindAlert} {
		roles := rolesWith(h.rt.Cfg, k)
		v := "_未配置_"
		if len(roles) > 0 {
			v = roleMentions(roles)
		}
		n := capName[k]
		e.Fields = append(e.Fields, field(fmt.Sprintf("%s（%s）—— %s", n, k, capHint[n]), v, false))
	}
	h.embed(e)
}

// ---------- 论坛 ----------

func (h *cmd) resolveForum(ctx context.Context) (*discordgo.Channel, string) {
	id := h.o.ID("论坛")
	if id == "" {
		raw := strings.TrimSpace(h.o.String("频道id"))
		if raw == "" {
			return nil, "❌ 「论坛」和「频道id」至少要给一个。"
		}
		id = strings.NewReplacer("<", "", "#", "", ">", "").Replace(raw)
		if !reSnowflake.MatchString(id) {
			return nil, "❌ `" + raw + "` 不像一个频道 ID。"
		}
	}
	ch, err := h.svc.api.Channel(ctx, id)
	if err != nil || ch == nil {
		return nil, "❌ 找不到频道 `" + id + "`，可能是机器人不在那个服务器，或者没有查看权限。"
	}
	if !isForum(ch) {
		return nil, "❌ `" + id + "` 不是论坛频道。"
	}
	if ch.GuildID != h.guild {
		return nil, "❌ `" + ch.Name + "` 在另一个服务器，不能从这儿加。"
	}
	return ch, ""
}

func (h *cmd) forum(ctx context.Context, sub string) {
	if sub == "列表" {
		if !h.view() {
			return
		}
		list, _ := h.svc.st.Forums(ctx, h.guild)
		if len(list) == 0 {
			h.say("还没有纳入任何论坛。用 `/标题规范 论坛 添加` 开始。")
			return
		}
		var ls []string
		for _, f := range list {
			ls = append(ls, fmt.Sprintf("• <#%s> — %s，所有问题给 LLM：%s，首楼给 LLM：%s", f.ForumID,
				map[bool]string{true: "启用", false: "停用"}[f.Enabled], yesNo(f.ForceLLMReview), yesNo(f.SendBodyToLLM)))
		}
		h.say(fmt.Sprintf("**已纳入管理的论坛（%d）**\n%s", len(list), strings.Join(ls, "\n")))
		return
	}
	forum, errText := h.resolveForum(ctx)
	if errText != "" {
		ephemeral(h.rt, h.i, errText)
		return
	}
	if sub == "移除" {
		h.propose(ctx, map[string]string{"op": "forum_remove", "forum": forum.ID}, "把论坛 <#"+forum.ID+"> 移出标题规范管理")
		return
	}
	extra := map[string]string{"op": "forum_add", "forum": forum.ID}
	desc := "把论坛 <#" + forum.ID + "> 纳入标题规范管理"
	if h.o.Has("正文给llm") {
		extra["send_body"] = strconv.FormatBool(h.o.Bool("正文给llm"))
		desc += "；首楼给 LLM：" + yesNo(h.o.Bool("正文给llm"))
	}
	if h.o.Has("所有问题给llm") {
		extra["force"] = strconv.FormatBool(h.o.Bool("所有问题给llm"))
		desc += "；所有问题给 LLM：" + yesNo(h.o.Bool("所有问题给llm"))
	}
	h.propose(ctx, extra, desc)
}

// ---------- 词典 ----------

func (h *cmd) dict(ctx context.Context, sub string) {
	switch sub {
	case "添加":
		kind := h.o.String("类型")
		grp := strings.TrimSpace(h.o.String("分类组"))
		if kind != engine.KindWhite && grp == "" {
			ephemeral(h.rt, h.i, "❌ 除白名单外，都必须指定「分类组」。")
			return
		}
		rec := map[string]string{"op": "dict_add", "word": h.o.String("词"), "kind": kind, "group": grp, "tier": h.o.String("词档"),
			"replace": h.o.String("替换为"), "scope": h.o.String("范围"), "note": h.o.String("备注")}
		h.propose(ctx, rec, fmt.Sprintf("词典：新增/修改词条 **%s**（%s%s）", rec["word"], kind, map[bool]string{true: "→" + grp, false: ""}[grp != ""]))
	case "删除":
		w := h.o.String("词")
		h.propose(ctx, map[string]string{"op": "dict_remove", "word": w}, "词典：删除词条 **"+w+"**")
	case "导入":
		att := h.i.ApplicationCommandData().Resolved
		id := h.o.ID("文件")
		if att == nil || att.Attachments[id] == nil {
			ephemeral(h.rt, h.i, "❌ 没收到文件。")
			return
		}
		a := att.Attachments[id]
		if a.Size > 2<<20 {
			ephemeral(h.rt, h.i, "❌ 文件太大（超过 2MB）。")
			return
		}
		h.propose(ctx, map[string]string{"op": "dict_import", "url": a.URL, "name": a.Filename}, "词典：从文件 `"+a.Filename+"` 合并导入（同名词条覆盖）")
	case "导出":
		if !h.view() {
			return
		}
		b, n, err := h.svc.st.exportDict(ctx, h.guild)
		if err != nil {
			h.say("❌ 导出失败：" + err.Error())
			return
		}
		editReply(h.rt, h.i, "📤 已导出："+n.String()+"。\n改完用 `/标题规范 词典 导入` 传回来。", nil, nil,
			[]*discordgo.File{{Name: "标题规范词表.json", ContentType: "application/json", Reader: bytes.NewReader(b)}})
	default: // 列表
		if !h.view() {
			return
		}
		dict, _ := h.svc.st.Dict(ctx, h.guild)
		if len(dict) == 0 {
			h.say("词典是空的。用 `/标题规范 词典 添加` 维护，或 `/标题规范 词典 导入`。")
			return
		}
		var kinds []string
		by := map[string][]string{}
		for _, d := range dict {
			w := d.RawWord
			if w == "" {
				w = d.Word
			}
			line := w
			if d.Tier == engine.TierCore {
				line = "★" + line
			}
			if d.Group != "" {
				line += "→" + d.Group
			}
			if d.ReplaceTo != "" {
				line += " ⇒" + d.ReplaceTo
			}
			if !d.Enabled {
				line += "（停用）"
			}
			if by[d.Kind] == nil {
				kinds = append(kinds, d.Kind)
			}
			by[d.Kind] = append(by[d.Kind], line)
		}
		e := &discordgo.MessageEmbed{Title: fmt.Sprintf("📖 词典（共 %d 条）", len(dict)), Color: 0x5865f2,
			Footer: &discordgo.MessageEmbedFooter{Text: "★ = 本体词，写进标题就一定被搜到，所以从严处理；其余是关联词，落在正文里要结合上下文判"}}
		for _, k := range kinds {
			e.Fields = append(e.Fields, field(fmt.Sprintf("%s（%d）", k, len(by[k])), strings.Join(by[k], "、"), false))
		}
		h.embed(e)
	}
}

// ---------- 互斥组 ----------

func (h *cmd) exclusive(ctx context.Context, sub string) {
	switch sub {
	case "添加", "移除":
		dim, name, g := h.o.String("维度"), h.o.String("集合名"), h.o.String("分类组")
		what := "关键字互斥"
		if dim == engine.DimTag {
			what = "TAG 互斥"
		}
		op, verb := "ex_add", "加入"
		if sub == "移除" {
			op, verb = "ex_remove", "移出"
		}
		h.propose(ctx, map[string]string{"op": op, "dim": dim, "name": name, "group": g}, fmt.Sprintf("把 **%s** %s%s集合「%s」", g, verb, what, name))
	case "交叉":
		t, w := h.o.String("tag分类"), h.o.String("关键字分类")
		extra := map[string]string{"op": "cross", "tag": t, "word": w, "both": strconv.FormatBool(h.o.Bool("双向")), "remove": strconv.FormatBool(h.o.Bool("删除"))}
		verb := "添加"
		if h.o.Bool("删除") {
			verb = "删除"
		}
		desc := fmt.Sprintf("%s交叉互斥：挂 **%s** TAG 时标题里不得出现 **%s**", verb, t, w)
		if h.o.Bool("双向") {
			desc += "（双向）"
		}
		h.propose(ctx, extra, desc)
	case "优先级":
		g, p := h.o.String("分类组"), h.o.Int("优先级")
		h.propose(ctx, map[string]string{"op": "priority", "group": g, "value": strconv.FormatInt(p, 10)}, fmt.Sprintf("分类组 **%s** 的保留优先级设为 %d", g, p))
	default:
		if !h.view() {
			return
		}
		h.embed(h.svc.exclusiveEmbed(ctx, h.guild))
	}
}

func (s *service) exclusiveEmbed(ctx context.Context, guild string) *discordgo.MessageEmbed {
	sets, _ := s.st.ExclusiveSets(ctx, guild)
	cross, _ := s.st.Cross(ctx, guild)
	pri, _ := s.st.Priorities(ctx, guild)
	withP := func(gs []string) string {
		cp := append([]string(nil), gs...)
		sort.SliceStable(cp, func(a, b int) bool { return pri[cp[a]] > pri[cp[b]] })
		out := make([]string, len(cp))
		for i, g := range cp {
			out[i] = fmt.Sprintf("%s(%d)", g, pri[g])
		}
		return strings.Join(out, " > ")
	}
	e := &discordgo.MessageEmbed{Title: "⚔️ 互斥关系", Color: 0xed4245,
		Description: "TAG 和标题关键字是两套独立的东西，互不互斥分开配。\n括号里是保留优先级，撞上时留数值大的。"}
	for _, d := range [][2]string{{engine.DimTag, "TAG 之间互斥"}, {engine.DimWord, "标题关键字之间互斥"}} {
		var ls []string
		for _, x := range sets {
			if x.Dimension == d[0] {
				ls = append(ls, fmt.Sprintf("• **%s**：%s", x.Name, withP(x.Groups)))
			}
		}
		v := strings.Join(ls, "\n")
		if v == "" {
			v = "_还没配置。_"
		}
		e.Fields = append(e.Fields, field(d[1], v, false))
	}
	var cl []string
	for _, c := range cross {
		cl = append(cl, fmt.Sprintf("• 挂 **%s** TAG → 标题里不得出现 **%s**", c.TagGroup, c.WordGroup))
	}
	v := strings.Join(cl, "\n")
	if v == "" {
		v = "_还没配置。_"
	}
	e.Fields = append(e.Fields, field("交叉互斥（TAG × 关键字，有方向）", v, false))
	return e
}

// ---------- 分词 ----------

func (h *cmd) segmenter(ctx context.Context, sub string) {
	switch sub {
	case "补词", "拆词":
		w := strings.TrimSpace(h.o.String("词"))
		if w == "" {
			ephemeral(h.rt, h.i, "❌ 词不能是空的。")
			return
		}
		h.propose(ctx, map[string]string{"op": "seg_set", "word": w, "action": sub, "note": h.o.String("备注")}, "分词词库："+sub+" **"+w+"**")
	case "删除":
		w := strings.TrimSpace(h.o.String("词"))
		h.propose(ctx, map[string]string{"op": "seg_remove", "word": w}, "分词词库：删除 **"+w+"**")
	case "试切":
		if !h.view() {
			return
		}
		text := h.o.String("文字")
		c, err := h.svc.compiledFor(ctx, h.guild)
		if err != nil {
			h.say("出错了：" + err.Error())
			return
		}
		cut := cutForDebug(engine.NormText(text), c.Raw)
		if cut == nil {
			h.say("❌ 分词器没加载起来。")
			return
		}
		h.say("`" + text + "`\n切成：\n`" + strings.Join(cut, " / ") + "`\n\n命中只有起止都落在这些边界上才作数（仅限标题正文，标签区不受此限）。")
	default:
		if !h.view() {
			return
		}
		words, _ := h.svc.st.SegmenterWords(ctx, h.guild)
		e := &discordgo.MessageEmbed{Title: "✂️ 分词词库", Color: 0x5865f2,
			Description: "用来纠正中文分词器的切分。标题正文里的命中必须落在词边界上才作数，\n所以分词器切错了，判定就跟着错。"}
		for _, a := range [][2]string{{engine.SegAdd, "分词器不认识，加给它"}, {engine.SegSplit, "分词器粘得太狠，拆开"}} {
			var ls []string
			for _, w := range words {
				if w.Action == a[0] {
					l := "• **" + w.Word + "**"
					if w.Note != "" {
						l += " —— " + w.Note
					}
					ls = append(ls, l)
				}
			}
			v := strings.Join(ls, "\n")
			if v == "" {
				v = "_还没配置。_"
			}
			e.Fields = append(e.Fields, field(fmt.Sprintf("%s（%s）", a[0], a[1]), v, false))
		}
		h.embed(e)
	}
}

// cutForDebug 用和判定时一样的分词器切一段文字给人看
func cutForDebug(text string, cfg *engine.GuardConfig) []string {
	var jargon []string
	for _, d := range cfg.Dict {
		if d.Kind != engine.KindBlack {
			jargon = append(jargon, d.Word)
		}
	}
	return engine.GetBoundaryOracle(jargon, cfg.SegmenterWords).Cut(text)
}

// ---------- TAG 映射 ----------

func (h *cmd) tagMap(ctx context.Context, sub string) {
	switch sub {
	case "自动生成":
		f := h.o.ID("论坛")
		desc := "TAG 映射：按词典自动猜已纳管的全部论坛"
		if f != "" {
			desc = "TAG 映射：按词典自动猜 <#" + f + "> 的分类组"
		}
		h.propose(ctx, map[string]string{"op": "tagmap_auto", "forum": f}, desc+"（不覆盖已人工配置的）")
	case "修改":
		f, t, g := h.o.ID("论坛"), h.o.String("tag名"), strings.TrimSpace(h.o.String("分类组"))
		desc := fmt.Sprintf("TAG 映射：<#%s> 的「%s」→ **%s**", f, t, g)
		if g == "" {
			desc = fmt.Sprintf("TAG 映射：清除 <#%s> 的「%s」", f, t)
		}
		h.propose(ctx, map[string]string{"op": "tagmap_set", "forum": f, "tag": t, "group": g}, desc)
	default:
		if !h.view() {
			return
		}
		f := h.o.ID("论坛")
		list, _ := h.svc.st.TagMap(ctx, h.guild, f)
		if len(list) == 0 {
			h.say("这个论坛还没有映射记录，先跑 `/标题规范 tag映射 自动生成`。")
			return
		}
		var mapped, unmapped []string
		for _, m := range list {
			if m.Group != "" {
				mapped = append(mapped, m.TagName+" → **"+m.Group+"**")
			} else {
				unmapped = append(unmapped, m.TagName)
			}
		}
		name := f
		if ch, err := h.svc.api.Channel(ctx, f); err == nil && ch != nil {
			name = ch.Name
		}
		h.embed(&discordgo.MessageEmbed{Title: "🏷️ " + name + " 的 TAG 映射", Color: 0x5865f2, Fields: []*discordgo.MessageEmbedField{
			field(fmt.Sprintf("已映射（%d）", len(mapped)), strings.Join(mapped, "\n"), false),
			field(fmt.Sprintf("未映射（%d）", len(unmapped)), strings.Join(unmapped, "、"), false),
		}})
	}
}

// ---------- 检查 ----------

func (h *cmd) inspect(ctx context.Context) {
	if !h.view() {
		return
	}
	th, forum := h.svc.fetchThread(ctx, parseThreadID(h.o.String("帖子")))
	if th == nil {
		h.say("❌ 找不到这个帖子，或者它不是论坛帖。")
		return
	}
	ins, err := h.svc.inspect(ctx, th, forum, inspectOpts{})
	if err != nil {
		h.say("❌ 执行出错：" + err.Error())
		return
	}
	if ins.skipped != "" {
		h.say("ℹ️ 跳过：" + ins.skipped)
		return
	}
	h.embed(inspectEmbed(th, ins))
}

func inspectEmbed(th *discordgo.Channel, ins *inspection) *discordgo.MessageEmbed {
	vs := effectiveViolations(ins)
	color := 0x3ba55d
	if len(vs) > 0 {
		color = 0xf0a30a
	}
	var tags, segs, hits []string
	for _, t := range ins.tags {
		s := t.TagName
		if t.Group != "" {
			s += "(" + t.Group + ")"
		}
		tags = append(tags, s)
	}
	for _, s := range ins.detect.Segments {
		p := "【正文】"
		if s.Kind == engine.SegMarker {
			p = "【标记】"
		}
		segs = append(segs, p+s.Text)
	}
	for _, m := range ins.detect.Matches {
		s := m.Entry.Word + "[" + m.Entry.Kind
		if m.Entry.Group != "" {
			s += "/" + m.Entry.Group
		}
		where := "正文"
		if m.SegmentKind == engine.SegMarker {
			where = "标记"
		}
		hits = append(hits, s+"] @"+where)
	}
	e := &discordgo.MessageEmbed{Title: "🔍 检查结果", Color: color, Fields: []*discordgo.MessageEmbedField{
		field("标题", "`"+th.Name+"`", false),
		field("TAG", strings.Join(tags, "、"), false),
		field("切分结果", strings.Join(segs, "\n"), false),
		field("命中的词", strings.Join(hits, "\n"), false),
	}}
	if len(vs) > 0 {
		var ls []string
		for _, v := range vs {
			ls = append(ls, fmt.Sprintf("**%s** %s（%s裁决）", v.Rule, v.Message, v.Arbiter))
		}
		e.Fields = append(e.Fields, field("违规", strings.Join(ls, "\n"), false))
	} else {
		e.Fields = append(e.Fields, field("结论", "✅ 没有发现问题", false))
	}
	if ins.judgement != nil {
		e.Fields = append(e.Fields, field("LLM 判定", engine.SummarizeJudgement(ins.judgement), false))
	} else if ins.llmError != "" {
		e.Fields = append(e.Fields, field("LLM 判定", "没能取得结论："+ins.llmError, false))
	}
	if p := ins.plan; p != nil {
		auto := "是"
		if !p.AutoFixable {
			auto = "否 — " + p.BlockedReason
		}
		keep := p.KeepGroup
		if keep == "" {
			keep = "—"
		}
		e.Fields = append(e.Fields, field("整改方案", strings.Join([]string{
			"新标题：`" + p.NewTitle + "`",
			fmt.Sprintf("保留分类：%s（依据：%s）", keep, p.KeepSource),
			fmt.Sprintf("摘除 TAG：%d 个", len(p.RemoveTagIDs)),
			"可自动执行：" + auto,
		}, "\n"), false))
	}
	return e
}

// ---------- 扫描 ----------

func (h *cmd) forumIDs(ctx context.Context) []string {
	if f := h.o.ID("论坛"); f != "" {
		return []string{f}
	}
	list, _ := h.svc.st.Forums(ctx, h.guild)
	var out []string
	for _, f := range list {
		out = append(out, f.ForumID)
	}
	return out
}

func (h *cmd) scan(ctx context.Context) {
	silent := true
	if h.o.Has("静默") {
		silent = h.o.Bool("静默")
	}
	ids := h.forumIDs(ctx)
	if !silent {
		if len(ids) == 0 {
			ephemeral(h.rt, h.i, "还没纳管任何论坛。先用 `/标题规范 论坛 添加`。")
			return
		}
		h.propose(ctx, map[string]string{"op": "scan", "forums": strings.Join(ids, ",")},
			fmt.Sprintf("全量扫描 %d 个论坛：合格的记为已核查，违规的进整改队列（之后会按限速逐个发整改通知）", len(ids)))
		return
	}
	if !h.view() {
		return
	}
	if len(ids) == 0 {
		h.say("还没纳管任何论坛。先用 `/标题规范 论坛 添加`。")
		return
	}
	if msg := h.svc.emptyDictWarning(ctx, h.guild); msg != "" {
		h.say(msg)
		return
	}
	h.say(fmt.Sprintf("🔎 开始扫描 %d 个论坛　静默模式：只出报表，不发通知不改动…", len(ids)))
	res := h.svc.scanForums(ctx, h.guild, ids, true, func(p scanProgress) {
		h.say(fmt.Sprintf("🔎 扫描中… 已看 %d 个帖子，命中 %d 个", p.scanned, p.flagged))
	})
	editReply(h.rt, h.i, h.svc.scanSummary(ctx, h.guild, res, true), nil, nil,
		[]*discordgo.File{{Name: "扫描结果.csv", ContentType: "text/csv", Reader: bytes.NewReader(scanCSV(res.rows))}})
}

func (s *service) emptyDictWarning(ctx context.Context, guild string) string {
	dict, _ := s.st.Dict(ctx, guild)
	for _, d := range dict {
		if d.Enabled && d.Kind == engine.KindClassify && d.Group != "" {
			return ""
		}
	}
	return "🚨 **词表里一条分类词都没有，扫了也是白扫。**\n\n先导入：`/标题规范 词典 导入`\n\n（不拦住的话，所有帖子都会被判成合格；要是再用了 `静默:false`，它们还会被记成「已核查」。）"
}

func (s *service) scanSummary(ctx context.Context, guild string, r scanResult, dryRun bool) string {
	count := func(f func(scanRow) bool) int {
		n := 0
		for _, x := range r.rows {
			if f(x) {
				n++
			}
		}
		return n
	}
	fast := count(func(x scanRow) bool { return x.activity != "老帖" })
	slow := count(func(x scanRow) bool { return x.activity == "老帖" })
	st, _ := s.st.Settings(ctx, guild)
	p := r.progress
	b := &strings.Builder{}
	fmt.Fprintf(b, "✅ 扫描完成。\n• 看了 **%d** 个帖子（活跃 %d + 已归档 %d），跳过 %d 个\n", p.scanned, r.active, r.archived, p.skipped)
	fmt.Fprintf(b, "• 合格 **%d** 个%s\n", p.scanned-p.skipped-p.flagged, map[bool]string{true: "", false: "（已记为已核查）"}[dryRun])
	fmt.Fprintf(b, "• 违规 **%d** 个：可自动整改 %d、需模型定性 %d、转人工 %d\n", p.flagged,
		count(func(x scanRow) bool { return x.disposition == "可自动整改" }),
		count(func(x scanRow) bool { return x.disposition == "需模型定性" }),
		count(func(x scanRow) bool { return x.disposition == "转人工" }))
	fmt.Fprintf(b, "• 分队：活跃/近期归档 **%d** 个、老帖 **%d** 个\n", fast, slow)
	if dryRun {
		b.WriteString("\n静默模式：没发任何通知、没改任何东西、也没记账。\n确认这份表没问题之后，用 `静默:false` 再跑一次才会真动。")
	} else {
		fmt.Fprintf(b, "\n已入队。按当前速率：活跃那批约 %d 批 × %d 分钟，老帖那批约 %d 小时。",
			(fast+max(1, st.FastBatchSize)-1)/max(1, st.FastBatchSize), st.FastBatchPauseMinutes, (slow*st.QueueIntervalMinutes+59)/60)
	}
	if len(r.failed) > 0 {
		fmt.Fprintf(b, "\n\n⚠️ 有 %d 个论坛没扫成（频道删了或没权限），上面的数字不含它们。", len(r.failed))
	}
	if len(r.incomplete) > 0 {
		fmt.Fprintf(b, "\n\n🚨 **有 %d 个论坛的帖子没取全**，上面的数字是不完整的，别拿它当摸底结论：\n• %s", len(r.incomplete), strings.Join(r.incomplete, "\n• "))
	}
	return b.String()
}

// ---------- 案件 ----------

const casesPerPage = 4

func (s *service) casesView(ctx context.Context, guild string, page int) (string, []*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	list, total, err := s.st.OpenCases(ctx, guild, casesPerPage, page*casesPerPage)
	if err != nil {
		return "出错了：" + err.Error(), nil, nil
	}
	if total == 0 {
		return "没有未结案件。", nil, nil
	}
	pages := (total + casesPerPage - 1) / casesPerPage
	e := &discordgo.MessageEmbed{Title: fmt.Sprintf("📋 未结案件（共 %d 个）", total), Color: 0xf0a30a,
		Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("第 %d / %d 页", page+1, pages)}}
	for _, c := range list {
		rows := []string{"**帖子：**<#" + c.ThreadID + ">", "**标题：**" + clipOneLine(c.OriginalTitle, 140)}
		var msgs []string
		for _, v := range c.Violations {
			msgs = append(msgs, v.Message)
		}
		rows = append(rows, "**规则：**"+clipOneLine(strings.Join(msgs, "；"), 260))
		dl := "倒计时暂停"
		if c.Deadline > 0 {
			dl = fmt.Sprintf("<t:%d:R>", c.Deadline/1000)
		}
		rows = append(rows, "**状态：**"+stateLabel(c.State)+"　**期限：**"+dl)
		e.Fields = append(e.Fields, field(fmt.Sprintf("#%d", c.ID), strings.Join(rows, "\n"), false))
	}
	var comps []discordgo.MessageComponent
	if pages > 1 {
		comps = []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "上一页", Style: discordgo.SecondaryButton, CustomID: fmt.Sprintf("%s%d", idCases, page-1), Disabled: page == 0},
			discordgo.Button{Label: "下一页", Style: discordgo.SecondaryButton, CustomID: fmt.Sprintf("%s%d", idCases, page+1), Disabled: page >= pages-1},
		}}}
	}
	return "", []*discordgo.MessageEmbed{e}, comps
}

func clipOneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

func stateLabel(s string) string {
	return map[string]string{stateDetected: "待通知", stateNotified: "已通知", statePendingAdmin: "待管理组处理",
		stateFailed: "执行失败", stateResolved: "已解决", stateExempt: "已放行", stateDryRun: "试运行"}[s]
}

func (m *Module) onCasesPage(ctx context.Context, rt *core.Runtime, svc *service, i *discordgo.InteractionCreate, arg string) {
	if !can(rt, i, kindReview) {
		ephemeral(rt, i, "❌ 这个操作需要「复核」权限。")
		return
	}
	page, _ := strconv.Atoi(arg)
	deferUpdate(rt, i)
	text, embeds, comps := svc.casesView(ctx, svc.guild, max(0, page))
	editReply(rt, i, text, embeds, comps, nil)
}

func (h *cmd) cases(ctx context.Context, sub string) {
	if sub == "列表" {
		if !h.view() {
			return
		}
		text, embeds, comps := h.svc.casesView(ctx, h.guild, 0)
		editReply(h.rt, h.i, text, embeds, comps, nil)
		return
	}
	id := h.o.Int("编号")
	c, _ := h.svc.st.Case(ctx, id)
	if c == nil || c.GuildID != h.guild {
		ephemeral(h.rt, h.i, "❌ 找不到这个案件。")
		return
	}
	if sub == "关闭" {
		h.propose(ctx, map[string]string{"op": "case_close", "case": fmt.Sprint(id)}, fmt.Sprintf("关闭案件 #%d（<#%s>，不做任何修改）", id, c.ThreadID))
		return
	}
	h.propose(ctx, map[string]string{"op": "case_exec", "case": fmt.Sprint(id)}, fmt.Sprintf("立即执行案件 #%d（<#%s>）的整改方案", id, c.ThreadID))
}

// ---------- 豁免 ----------

func (h *cmd) exempt(ctx context.Context, sub string) {
	if sub == "列表" {
		if !h.view() {
			return
		}
		list, _ := h.svc.st.Exempts(ctx, h.guild, 25)
		if len(list) == 0 {
			h.say("豁免名单是空的。")
			return
		}
		var ls []string
		for _, e := range list {
			l := fmt.Sprintf("• <#%s> — 由 <@%s>", e.ThreadID, e.By)
			if e.Note != "" {
				l += "（" + e.Note + "）"
			}
			ls = append(ls, l)
		}
		h.say(fmt.Sprintf("**豁免名单（%d）**\n%s", len(list), strings.Join(ls, "\n")))
		return
	}
	tid := parseThreadID(h.o.String("帖子"))
	if sub == "移除" {
		h.propose(ctx, map[string]string{"op": "exempt_remove", "thread": tid}, "取消 <#"+tid+"> 的豁免")
		return
	}
	h.propose(ctx, map[string]string{"op": "exempt_add", "thread": tid, "note": h.o.String("备注")}, "豁免 <#"+tid+"> 的当前标题")
}

// ---------- 队列 ----------

func (h *cmd) queue(ctx context.Context, sub string) {
	switch sub {
	case "暂停":
		h.propose(ctx, map[string]string{"op": "queue_pause"}, "暂停整改队列（两条都停）")
	case "继续":
		h.propose(ctx, map[string]string{"op": "queue_resume"}, "继续整改队列")
	case "清空":
		h.propose(ctx, map[string]string{"op": "queue_clear"}, "清空整改队列（两条都清）")
	case "重置核查":
		h.propose(ctx, map[string]string{"op": "queue_reset"}, "清掉「已核查合格」记录")
	default:
		if !h.view() {
			return
		}
		h.say(h.svc.queueStatus(ctx, h.guild))
	}
}

func (s *service) queueStatus(ctx context.Context, guild string) string {
	stats, _ := s.st.QueueStats(ctx, guild)
	st, _ := s.st.Settings(ctx, guild)
	fast, slow := stats["fast"]["pending"], stats["slow"]["pending"]
	sum := func(k string) int { return stats["fast"][k] + stats["slow"][k] }
	fastBatches := (fast + max(1, st.FastBatchSize) - 1) / max(1, st.FastBatchSize)
	fastMin := max(0, fastBatches-1) * st.FastBatchPauseMinutes
	slowMin := slow * st.QueueIntervalMinutes
	dur := func(m int) string {
		switch {
		case m < 60:
			return fmt.Sprintf("%d 分钟", m)
		case m < 60*48:
			return fmt.Sprintf("%.1f 小时", float64(m)/60)
		}
		return fmt.Sprintf("%.1f 天", float64(m)/60/24)
	}
	var blockers []string
	if !st.Enabled {
		blockers = append(blockers, "🚨 **总开关是关的** —— 调度器根本不会碰队列。开：`/标题规范 配置 启用:true`")
	}
	if st.QueuePaused {
		blockers = append(blockers, "⏸️ **队列被暂停了**。继续：`/标题规范 队列 继续`")
	}
	if s.dryRun() {
		blockers = append(blockers, "🧪 现在是试运行：入案照常，但通知和整改只发报告。")
	}
	if len(blockers) == 0 && fast+slow > 0 {
		blockers = append(blockers, "▶️ 正在跑。调度器每分钟醒一次，快队列会在一次唤醒里连着发完这一批，慢队列按间隔一个一个来。")
	}
	lines := []string{"**整改队列**"}
	lines = append(lines, blockers...)
	lines = append(lines, "",
		fmt.Sprintf("🏃 **快队列**（活跃帖 + 近期归档）　待处理 **%d**", fast),
		fmt.Sprintf("　　%d 条一批，每批歇 %d 分钟　→ 共 %d 批，约 %s", st.FastBatchSize, st.FastBatchPauseMinutes, fastBatches, dur(fastMin)),
		"",
		fmt.Sprintf("🐢 **慢队列**（沉寂老帖）　待处理 **%d**", slow),
		fmt.Sprintf("　　%d 分钟一个　→ 约 %s", st.QueueIntervalMinutes, dur(slowMin)),
		"",
		fmt.Sprintf("累计：已完成 %d　跳过 %d　失败 %d", sum("done"), sum("skipped"), sum("failed")))
	if sum("skipped") > 0 {
		lines = append(lines, "_跳过 = 帖子没了 / 复查发现已经合规 / 已有未结案件。这些不占限速配额。_")
	}
	if sum("failed") > 0 {
		lines = append(lines, fmt.Sprintf("_失败 %d 个，去看机器人日志里的「队列整改失败」。_", sum("failed")))
	}
	lines = append(lines, "", "_两条队列并行跑，所以实际跑完的时间取慢的那条。_", "_限速是故意的：发通知一定会顶帖，一口气发几百条会把论坛首页整个刷掉。_")
	return strings.Join(lines, "\n")
}

// ============================================================
// 执行（经确认流程之后）
// ============================================================

func (s *service) execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	x := a.Extra
	g := s.guild
	caseID, _ := strconv.ParseInt(x["case"], 10, 64)
	switch x["op"] {
	case "override":
		return s.override(ctx, caseID, a.ActorID, a.ChannelID)
	case "reject":
		return s.reject(ctx, caseID, a.ActorID, a.ChannelID)
	case "case_close":
		if err := s.st.CloseCase(ctx, caseID, stateResolved); err != nil {
			return "", err
		}
		s.logOp(ctx, "titleguard_case_close", map[string]any{"case": caseID, "by": a.ActorID})
		s.refreshNotice(ctx, caseID)
		return fmt.Sprintf("已关闭案件 #%d（没有做任何修改）。", caseID), nil
	case "case_exec":
		return s.execCase(ctx, caseID, a.ActorID)
	case "revert":
		th, _ := s.fetchThread(ctx, x["thread"])
		if th == nil {
			return "", errors.New("找不到这个帖子")
		}
		return s.revertLast(ctx, th, "admin:"+a.ActorID)
	case "exempt_add":
		th, _ := s.fetchThread(ctx, x["thread"])
		if th == nil {
			return "", errors.New("找不到这个帖子")
		}
		if err := s.st.AddExempt(ctx, g, th.ID, th.Name, a.ActorID, x["note"]); err != nil {
			return "", err
		}
		if open, _ := s.st.OpenCase(ctx, th.ID); open != nil {
			_ = s.st.CloseCase(ctx, open.ID, stateExempt)
			s.refreshNotice(ctx, open.ID)
		}
		return fmt.Sprintf("已豁免 <#%s> 的当前标题。\n作者之后如果再改标题，会重新走一次检查。", th.ID), nil
	case "exempt_remove":
		if _, err := s.st.RemoveExempt(ctx, g, x["thread"]); err != nil {
			return "", err
		}
		return fmt.Sprintf("已取消 <#%s> 的豁免。", x["thread"]), nil

	case "config", "toggle":
		st, err := s.st.Settings(ctx, g)
		if err != nil {
			return "", err
		}
		if x["op"] == "config" {
			if err := applyPatch(&st, x["patch"]); err != nil {
				return "", err
			}
		} else {
			toggle(&st, x["key"])
		}
		if err := s.st.SaveSettings(ctx, g, st); err != nil {
			return "", err
		}
		return "设置已保存。用 `/标题规范 配置` 查看。", nil
	case "forum_add":
		var sb, fl *bool
		if v, ok := x["send_body"]; ok {
			b := v == "true"
			sb = &b
		}
		if v, ok := x["force"]; ok {
			b := v == "true"
			fl = &b
		}
		if err := s.st.UpsertForum(ctx, g, x["forum"], sb, fl); err != nil {
			return "", err
		}
		forum, err := s.api.Channel(ctx, x["forum"])
		if err != nil || !isForum(forum) {
			return "已纳入 <#" + x["forum"] + ">（读不到它的 TAG，稍后用 `tag映射 自动生成` 补）。", nil
		}
		r, err := s.autoMapTags(ctx, g, forum)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已纳入 <#%s>。\n顺便扫了一遍它的 %d 个 TAG，其中 %d 个按词典自动猜出了分类组。\n用 `/标题规范 tag映射 查看` 核对，猜错的用 `tag映射 修改` 改。",
			forum.ID, r.total, r.guessed), nil
	case "forum_remove":
		if _, err := s.st.RemoveForum(ctx, g, x["forum"]); err != nil {
			return "", err
		}
		return "已把 <#" + x["forum"] + "> 移出管理。", nil
	case "queue_pause", "queue_resume":
		st, err := s.st.Settings(ctx, g)
		if err != nil {
			return "", err
		}
		st.QueuePaused = x["op"] == "queue_pause"
		if err := s.st.SaveSettings(ctx, g, st); err != nil {
			return "", err
		}
		if st.QueuePaused {
			return "⏸️ 整改队列已暂停（两条都停）。", nil
		}
		return "▶️ 整改队列已继续。", nil
	case "queue_clear":
		if _, err := s.st.ClearQueue(ctx, g); err != nil {
			return "", err
		}
		return "整改队列已清空（两条都清）。", nil
	case "queue_reset":
		n, err := s.st.ResetClean(ctx, g)
		if err != nil {
			return "", err
		}
		if n == 0 {
			return "「已核查合格」本来就是空的，不用清。", nil
		}
		return fmt.Sprintf("已清掉 %d 条「已核查合格」记录。\n下次 `/标题规范 扫描` 会把这些帖子重新判一遍。", n), nil
	case "scan":
		if msg := s.emptyDictWarning(ctx, g); msg != "" {
			return "", errors.New(msg)
		}
		ids := strings.Split(x["forums"], ",")
		actor := a.ActorID
		// 扫描可能要好几分钟，放到后台跑，完成后私信发起人
		rt.Go("titleguard:扫描", func() {
			bctx := context.WithoutCancel(ctx)
			res := s.scanForums(bctx, g, ids, false, nil)
			s.logOp(bctx, "titleguard_scan", map[string]any{"by": actor, "forums": ids, "scanned": res.progress.scanned, "flagged": res.progress.flagged})
			rt.DM(actor, s.scanSummary(bctx, g, res, false))
		})
		return "已开始扫描，完成后私信告诉你结果（需要报表请用 `静默:true` 再跑一次）。", nil

	case "dict_add":
		rec := DictRecord{DictEntry: engine.DictEntry{RawWord: x["word"], Kind: x["kind"], Group: x["group"], Tier: x["tier"],
			Scope: x["scope"], ReplaceTo: x["replace"], Note: x["note"]}, Enabled: true}
		if rec.Tier == "" {
			if cur, _ := s.st.DictEntry(ctx, g, x["word"]); cur != nil {
				rec.Tier = cur.Tier // 不填就保持原样
			}
		}
		saved, err := s.st.UpsertDict(ctx, g, rec)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已保存词条 **%s**\n类型：%s　分类组：%s　词档：%s　范围：%s\n替换为：%s　词边界：%s", saved.RawWord, saved.Kind,
			dash(saved.Group), saved.Tier, saved.Scope, dash(saved.ReplaceTo), yesNo(saved.AsciiBoundary)), nil
	case "dict_remove":
		ok, err := s.st.RemoveDict(ctx, g, x["word"])
		if err != nil {
			return "", err
		}
		if !ok {
			return "词典里没有 **" + x["word"] + "**。", nil
		}
		return "已删除词条 **" + x["word"] + "**。", nil
	case "dict_import":
		raw, err := download(ctx, x["url"])
		if err != nil {
			return "", fmt.Errorf("导入失败：%w", err)
		}
		n, err := s.st.importDict(ctx, g, raw)
		if err != nil {
			return "", fmt.Errorf("导入失败：%w", err)
		}
		return "已导入：" + n.String() + "。", nil
	case "ex_add":
		_ = s.st.EnsureGroup(ctx, g, x["group"])
		if err := s.st.AddToExclusiveSet(ctx, g, x["dim"], x["name"], x["group"]); err != nil {
			return "", err
		}
		return fmt.Sprintf("已把 **%s** 加入%s集合「%s」。", x["group"], dimLabel(x["dim"]), x["name"]), nil
	case "ex_remove":
		if _, err := s.st.RemoveFromExclusiveSet(ctx, g, x["dim"], x["name"], x["group"]); err != nil {
			return "", err
		}
		return fmt.Sprintf("已把 **%s** 移出%s集合「%s」。", x["group"], dimLabel(x["dim"]), x["name"]), nil
	case "cross":
		pairs := [][2]string{{x["tag"], x["word"]}}
		if x["both"] == "true" {
			pairs = append(pairs, [2]string{x["word"], x["tag"]})
		}
		var ds []string
		for _, p := range pairs {
			if x["remove"] == "true" {
				if _, err := s.st.RemoveCross(ctx, g, p[0], p[1]); err != nil {
					return "", err
				}
				ds = append(ds, p[0]+" TAG × "+p[1]+" 关键字")
				continue
			}
			_ = s.st.EnsureGroup(ctx, g, p[0])
			_ = s.st.EnsureGroup(ctx, g, p[1])
			if err := s.st.AddCross(ctx, g, p[0], p[1], ""); err != nil {
				return "", err
			}
			ds = append(ds, "挂 **"+p[0]+"** TAG 时标题里不得出现 **"+p[1]+"**")
		}
		if x["remove"] == "true" {
			return "已删除交叉互斥：" + strings.Join(ds, "、") + "。", nil
		}
		return "已添加交叉互斥：" + strings.Join(ds, "；") + "。\n撞上时按分类优先级裁决：优先级低的那边被摘掉，在 TAG 侧就摘 TAG，在关键字侧就删标题里的词。", nil
	case "priority":
		v, _ := strconv.Atoi(x["value"])
		if err := s.st.SetPriority(ctx, g, x["group"], v); err != nil {
			return "", err
		}
		return fmt.Sprintf("分类组 **%s** 的保留优先级已设为 %d。", x["group"], v), nil
	case "seg_set":
		before := cutForDebug(x["word"], &engine.GuardConfig{})
		if err := s.st.SetSegmenterWord(ctx, g, x["word"], x["action"], x["note"]); err != nil {
			return "", err
		}
		words, _ := s.st.SegmenterWords(ctx, g)
		after := cutForDebug(x["word"], &engine.GuardConfig{SegmenterWords: words})
		msg := "已" + x["action"] + "：**" + x["word"] + "**\n"
		if before != nil && after != nil {
			msg += fmt.Sprintf("「%s」现在切成：%s（原来：%s）", x["word"], strings.Join(after, " / "), strings.Join(before, " / "))
		} else {
			msg += "（分词器没加载起来，这条配置暂时不会生效）"
		}
		return msg, nil
	case "seg_remove":
		ok, err := s.st.RemoveSegmenterWord(ctx, g, x["word"])
		if err != nil {
			return "", err
		}
		if !ok {
			return "词库里没有 **" + x["word"] + "**。", nil
		}
		return "已删除分词配置 **" + x["word"] + "**。", nil
	case "tagmap_set":
		forum, err := s.api.Channel(ctx, x["forum"])
		if err != nil || !isForum(forum) {
			return "", errors.New("读不到这个论坛")
		}
		for _, t := range forum.AvailableTags {
			if t.Name == x["tag"] {
				if err := s.st.SetTagMapping(ctx, g, forum.ID, t.ID, t.Name, x["group"]); err != nil {
					return "", err
				}
				if x["group"] == "" {
					return "已清除 TAG「" + t.Name + "」的分类映射。", nil
				}
				return "TAG「" + t.Name + "」→ 分类组 **" + x["group"] + "**。", nil
			}
		}
		return "", fmt.Errorf("这个论坛里没有叫「%s」的 TAG", x["tag"])
	case "tagmap_auto":
		return s.autoMapAll(ctx, g, x["forum"])
	}
	return "", errors.New("这个操作不能直接执行")
}

func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func dimLabel(d string) string {
	if d == engine.DimTag {
		return "TAG 互斥"
	}
	return "关键字互斥"
}

func toggle(st *Settings, key string) {
	switch key {
	case "enabled":
		st.Enabled = !st.Enabled
	case "autoFixEnabled":
		st.AutoFixEnabled = !st.AutoFixEnabled
	case "llmEnabled":
		st.LLMEnabled = !st.LLMEnabled
	case "llmNeedsConfirm":
		st.LLMNeedsConfirm = !st.LLMNeedsConfirm
	case "queuePaused":
		st.QueuePaused = !st.QueuePaused
	}
}

// execCase 管理组对某个案件立即执行整改方案
func (s *service) execCase(ctx context.Context, caseID int64, actor string) (string, error) {
	c, err := s.st.Case(ctx, caseID)
	if err != nil || c == nil {
		return "", errors.New("找不到这个案件")
	}
	th, forum := s.fetchThread(ctx, c.ThreadID)
	if th == nil {
		return "", errors.New("找不到这个帖子了")
	}
	ins, err := s.inspect(ctx, th, forum, inspectOpts{})
	if err != nil {
		return "", err
	}
	if ins.plan == nil {
		return "", errors.New("生成不了整改方案")
	}
	if !ins.plan.AutoFixable {
		return "", errors.New("这个方案不能自动执行：" + ins.plan.BlockedReason)
	}
	if _, err := s.applyPlan(ctx, th, ins.plan, "admin:"+actor, c.ID); err != nil {
		return "", fmt.Errorf("执行失败：%w", err)
	}
	_ = s.st.CloseCase(ctx, c.ID, stateResolved)
	s.refreshNotice(ctx, c.ID)
	return fmt.Sprintf("已执行案件 #%d。新标题：`%s`", caseID, ins.plan.NewTitle), nil
}

func (s *service) autoMapAll(ctx context.Context, g, forumID string) (string, error) {
	var targets []*discordgo.Channel
	var missing []string
	ids := []string{forumID}
	if forumID == "" {
		ids = nil
		list, _ := s.st.Forums(ctx, g)
		for _, f := range list {
			ids = append(ids, f.ForumID)
		}
	}
	for _, id := range ids {
		if ch, err := s.api.Channel(ctx, id); err == nil && isForum(ch) {
			targets = append(targets, ch)
		} else {
			missing = append(missing, "`"+id+"`")
		}
	}
	if len(targets) == 0 {
		if forumID != "" {
			return "", errors.New("读不到这个论坛")
		}
		return "", errors.New("还没有纳管任何论坛。先用 `/标题规范 论坛 添加`")
	}
	var lines []string
	total, guessed, mapped := 0, 0, 0
	for _, f := range targets {
		r, err := s.autoMapTags(ctx, g, f)
		if err != nil {
			return "", err
		}
		total, guessed, mapped = total+r.total, guessed+r.guessed, mapped+r.mapped
		left := r.total - r.mapped
		l := fmt.Sprintf("• <#%s> %d 个 TAG，新猜出 %d 个", f.ID, r.total, r.guessed)
		if left > 0 {
			l += fmt.Sprintf("，还有 **%d** 个没对上", left)
		} else {
			l += "，全部有归属"
		}
		lines = append(lines, l)
	}
	out := []string{fmt.Sprintf("跑完 %d 个论坛，共 %d 个 TAG，新猜出 %d 个分类组。", len(targets), total, guessed)}
	out = append(out, lines...)
	out = append(out, "", "已人工配置过的映射不会被覆盖。")
	if left := total - mapped; left > 0 {
		out = append(out, fmt.Sprintf("还有 **%d** 个 TAG 没对上分类组 —— 多半是画风、平台这类非分类 TAG，那就不用管；真是分类 TAG 的用 `/标题规范 tag映射 修改` 手工指一下。", left))
	} else {
		out = append(out, "所有 TAG 都有归属了。")
	}
	if len(missing) > 0 {
		out = append(out, "", fmt.Sprintf("⚠️ 有 %d 个纳管的论坛读不到（频道删了或没权限）：%s", len(missing), strings.Join(missing, "、")))
	}
	return strings.Join(out, "\n"), nil
}

// attachmentHTTP 下载词典附件：30 秒超时，不跟随重定向（只认 Discord CDN 本身的回应）
var attachmentHTTP = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

const maxDictBytes = 2 << 20

// download 读 Discord 附件（限 2MB）；主机必须完全等于 Discord 的附件服务器
func download(ctx context.Context, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Host != "cdn.discordapp.com" && u.Host != "media.discordapp.net") {
		return nil, errors.New("只接受 Discord 附件")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	res, err := attachmentHTTP.Do(req)
	if err != nil {
		return nil, errors.New("下载附件失败")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载附件失败：HTTP %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxDictBytes+1))
	if err != nil {
		return nil, errors.New("下载附件失败")
	}
	if len(b) > maxDictBytes {
		return nil, errors.New("附件超过 2MB")
	}
	return b, nil
}
