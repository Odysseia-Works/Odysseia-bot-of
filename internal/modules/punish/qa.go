package punish

// /答疑组禁言：答疑组专用的禁言指令，用法与 Odysseia-Main 的同名指令一致，不用面板。
//
//	/答疑组禁言 成员 时长 [原因] [图片] [警告天数]
//
//   - 时长写 5m、12h、1d，最长 7 天；写 0 表示不禁言、只给警告。
//   - 警告天数是整数，最长 30 天，默认 0（不警告）。时长和警告天数不能同时为 0。
//   - 原因可以不填；图片会贴在公示和留痕区的卡片里。
//   - 不弹面板。确认方式看能力表（通常写 approval: direct，提交即执行）。
//
// 谁能用：能力表里有 qa_timeout（禁言，可同时警告）/ qa_warn（只警告、禁言时附加警告）的身份组，
// 时长上限也可以在能力表的 max 里再收紧。
//
// /答疑组永封 成员：理由固定（见 QABanReason）（bot 不核对次数，由答疑组自己把关），
// 不删消息，发起人自己确认一次就执行（能力表 qa_ban，不要写 approval: direct）。
// 不能封自己、机器人、别的答疑组成员（有 qa_* 动作的人）和有职务的人。
//
// 执行时换回 timeout、warn 交给 /处罚 的执行代码：记录写进同一张处罚表（来源记成「答疑组」），
// 公示、留痕区、发起频道提示、私信本人、跨服同步、撤销都和别的处罚一样，公示的「管理员」一栏写成「答疑组成员」。

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	cmdQAMute = "答疑组禁言"
	cmdQABan  = "答疑组永封"

	// QABanReason 答疑组永封的固定理由。
	QABanReason = "有效答题处罚满 3 次"

	optQAMember = "成员"
	optQATime   = "时长"
	optQAReason = "原因"
	optQAImage  = "图片"
	optQAWarn   = "警告天数"

	KindQATimeout = "qa_timeout"
	KindQAWarn    = "qa_warn"
	KindQABan     = "qa_ban"

	qaSource = "答疑组" // 处罚记录的来源
	extraQA  = "by_qa"

	// 硬上限；能力表的 max 只能比它更短。
	qaMaxMute     = 7 * 24 * time.Hour
	qaMaxWarnDays = 30

	// 公示里带的图：交互附件的地址、文件名（执行时下载下来，当附件发进公示）。
	extraImageURL  = "image_url"
	extraImageName = "image_name"
	maxImageBytes  = 10 << 20
)

// qaKinds 答疑组动作 → /处罚 的种类。
var qaKinds = map[string]string{KindQATimeout: "timeout", KindQAWarn: "warn", KindQABan: "ban"}

// QAActions 答疑组的处罚动作（cmdperm 用）。
func QAActions() []string { return []string{KindQATimeout, KindQAWarn, KindQABan} }

// isQAMember 这个人是不是答疑组成员（能力表里有任何一个答疑组动作）。
func isQAMember(rt *core.Runtime, s policy.Subject) bool {
	for _, k := range QAActions() {
		if rt.Policy.Can(s, k) {
			return true
		}
	}
	return false
}

func qaBanCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        cmdQABan,
		Description: "答疑组永久封禁成员",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionUser, Name: optQAMember, Description: "要永久封禁的成员", Required: true},
		},
	}
}

func handleQABanCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	if !rt.Policy.Can(core.SubjectOf(i.Member), KindQABan) {
		rt.ReplyEphemeral(i, "❌ 只有答疑组成员能用这个指令。")
		return
	}
	_, o := core.Options(i)
	rt.Propose(ctx, i, &core.Action{Kind: KindQABan, Targets: []string{o.ID(optQAMember)}, Reason: QABanReason,
		Extra: map[string]string{"delete_days": "0"}})
}

func init() {
	for _, k := range QAActions() {
		core.Register(k, qaAction{})
		core.CardKinds[k] = true
	}
}

func byQA(a *core.Action) bool { return a.Extra[extraQA] == "1" }

func qaCommand() *discordgo.ApplicationCommand {
	zero := 0.0
	return &discordgo.ApplicationCommand{
		Name:        cmdQAMute,
		Description: "答疑组禁言成员",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionUser, Name: optQAMember, Description: "要禁言的成员", Required: true},
			{Type: discordgo.ApplicationCommandOptionString, Name: optQATime, Description: "禁言多久：5m、12h、1d，最长 7 天；只警告填 0", Required: true, MaxLength: 20},
			{Type: discordgo.ApplicationCommandOptionString, Name: optQAReason, Description: "原因（可选）", MaxLength: 300},
			{Type: discordgo.ApplicationCommandOptionAttachment, Name: optQAImage, Description: "图片（可选），会贴在处罚公示里"},
			{Type: discordgo.ApplicationCommandOptionInteger, Name: optQAWarn, Description: "警告几天，最长 30 天；不填就不警告", MinValue: &zero, MaxValue: qaMaxWarnDays},
		},
	}
}

// parseQATime 认 0，或者「数字 + m / h / d」。认不出返回 false。
func parseQATime(s string) (time.Duration, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "0" {
		return 0, true
	}
	if len(s) < 2 {
		return 0, false
	}
	unit := map[byte]time.Duration{'m': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour}[s[len(s)-1]]
	n := atoiStrict(s[:len(s)-1])
	if unit == 0 || n < 0 {
		return 0, false
	}
	return time.Duration(n) * unit, true
}

// atoiStrict 只认纯数字（最多 6 位），别的返回 -1。
func atoiStrict(s string) int {
	if s == "" || len(s) > 6 {
		return -1
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// qaInputProblem 时长和警告天数合不合规矩。
func qaInputProblem(mute time.Duration, warnDays int64) string {
	switch {
	case mute <= 0 && warnDays <= 0:
		return "❌ 时长和警告天数至少要有一个不是 0。"
	case mute > qaMaxMute:
		return "❌ 禁言最长 7 天。"
	case warnDays > qaMaxWarnDays:
		return "❌ 警告最长 30 天。"
	}
	return ""
}

// qaActionOf 把指令参数整理成操作：有禁言时长的是 qa_timeout（警告天数作为附加警告），只有警告天数的是 qa_warn。
func qaActionOf(uid string, mute time.Duration, warnDays int64, reason string) *core.Action {
	warn := time.Duration(warnDays) * 24 * time.Hour
	a := &core.Action{Targets: []string{uid}, Reason: strings.TrimSpace(reason), Extra: map[string]string{}}
	if mute > 0 {
		a.Kind, a.Duration = KindQATimeout, mute
		setAttachedWarn(a, warn)
	} else {
		a.Kind, a.Duration = KindQAWarn, warn
	}
	return a
}

func handleQACommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	actor := core.SubjectOf(i.Member)
	if !rt.Policy.Can(actor, KindQATimeout) && !rt.Policy.Can(actor, KindQAWarn) {
		rt.ReplyEphemeral(i, "❌ 只有答疑组成员能用这个指令。")
		return
	}
	_, o := core.Options(i)
	mute, ok := parseQATime(o.String(optQATime))
	if !ok {
		rt.ReplyEphemeral(i, "❌ 看不懂这个时长。写成 5m、12h、1d 这样；只警告不禁言就填 0。")
		return
	}
	if why := qaInputProblem(mute, o.Int(optQAWarn)); why != "" {
		rt.ReplyEphemeral(i, why)
		return
	}
	a := qaActionOf(o.ID(optQAMember), mute, o.Int(optQAWarn), o.String(optQAReason))
	if id := o.ID(optQAImage); id != "" {
		data := i.ApplicationCommandData()
		var att *discordgo.MessageAttachment
		if data.Resolved != nil {
			att = data.Resolved.Attachments[id]
		}
		if why := imageProblem(att); why != "" {
			rt.ReplyEphemeral(i, "❌ "+why)
			return
		}
		a.Extra[extraImageURL], a.Extra[extraImageName] = att.URL, imageName(att.Filename)
	}
	rt.Propose(ctx, i, a)
}

// ---- 动作 ----

type qaAction struct{}

// inner 换回 /处罚 的种类交给 memberAction 执行（同一个操作编号）。
func (qaAction) inner(a *core.Action) *core.Action {
	in := *a
	in.Kind = qaKinds[a.Kind]
	in.Extra = map[string]string{}
	for k, v := range a.Extra {
		in.Extra[k] = v
	}
	in.Extra[extraQA] = "1"
	return &in
}

func (q qaAction) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	in := q.inner(a)
	if in.Kind == "" || len(a.Targets) != 1 {
		return policy.Request{}, fmt.Errorf("不认识的答疑组操作")
	}
	if a.Kind == KindQABan && (a.Reason != QABanReason || (a.Extra["delete_days"] != "" && a.Extra["delete_days"] != "0")) {
		return policy.Request{}, fmt.Errorf("答疑组永封的理由是固定的，也不能删消息")
	}
	w := attachedWarn(in)
	if a.Kind == KindQATimeout && a.Duration > qaMaxMute {
		return policy.Request{}, fmt.Errorf("禁言最长 7 天")
	}
	if w > qaMaxWarnDays*24*time.Hour || (a.Kind == KindQAWarn && a.Duration > qaMaxWarnDays*24*time.Hour) {
		return policy.Request{}, fmt.Errorf("警告最长 30 天")
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, err
	}
	req := policy.Request{Channels: chain, Duration: a.Duration, Reason: a.Reason, Ref: a.Ref}
	mem, err := rt.Member(ctx, a.GuildID, a.Targets[0])
	if err != nil {
		return req, err
	}
	if mem == nil {
		return req, fmt.Errorf("<@%s> 不在服务器里", a.Targets[0])
	}
	req.Targets = []policy.Subject{core.SubjectOf(mem)}
	if a.Kind == KindQABan && isQAMember(rt, req.Targets[0]) {
		return req, fmt.Errorf("不能封禁答疑组成员")
	}
	// 禁言时附加的警告：还要有 qa_warn，而且 qa_warn 的确认方式不能比 qa_timeout 严
	if err := checkAttachedWarnAs(ctx, rt, w, actor, req, KindQATimeout, KindQAWarn); err != nil {
		return req, err
	}
	return req, nil
}

func (q qaAction) Describe(rt *core.Runtime, a *core.Action) []string {
	from := "/" + cmdQAMute
	if a.Kind == KindQABan {
		from = "/" + cmdQABan
	}
	lines := append([]string{"执行人身份：答疑组（" + from + "）"}, memberAction{}.Describe(rt, q.inner(a))...)
	if a.Extra[extraImageURL] != "" {
		lines = append(lines, "附图：公示里会带上你传的图片")
	}
	return lines
}

func (q qaAction) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	return memberAction{}.Execute(ctx, rt, q.inner(a))
}

// ---- 公示里带的图 ----

var imageExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true}

// imageName 发进公示时用的文件名：只留扩展名，免得原文件名里的字符在 attachment:// 里出问题。
func imageName(filename string) string {
	ext := strings.ToLower(path.Ext(filename))
	if !imageExts[ext] {
		return ""
	}
	return "evidence" + ext
}

// imageProblem 指令里传的附件能不能当公示图，不能返回原因。
func imageProblem(att *discordgo.MessageAttachment) string {
	switch {
	case att == nil || att.URL == "":
		return "没读到你传的图片，请重新传一次。"
	case imageName(att.Filename) == "" || (att.ContentType != "" && !strings.HasPrefix(att.ContentType, "image/")):
		return "「图片」只能传 png、jpg、gif、webp 图片。"
	case att.Size > maxImageBytes:
		return "图片太大了，最多 10MB。"
	case !discordCDN(att.URL):
		return "这张图片的地址不是 Discord 的，没法用。"
	}
	return ""
}

// discordCDN 地址是不是 Discord 自己的附件地址（只从这里下载）。
func discordCDN(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return false
	}
	return u.Host == "cdn.discordapp.com" || u.Host == "media.discordapp.net"
}

var imageClient = &http.Client{Timeout: 20 * time.Second}

// loadImage 把操作里带的图下载下来。没带图返回 nil；下载失败只记日志、返回 nil（处罚照常，公示不带图）。
func loadImage(ctx context.Context, rt *core.Runtime, a *core.Action) *core.File {
	raw, name := a.Extra[extraImageURL], a.Extra[extraImageName]
	if raw == "" || name == "" || !discordCDN(raw) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil
	}
	resp, err := imageClient.Do(req)
	if err != nil {
		rt.Log.Warn("下载处罚附图失败", "action", a.ID, "err", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		rt.Log.Warn("下载处罚附图失败", "action", a.ID, "status", resp.StatusCode)
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxImageBytes {
		rt.Log.Warn("下载处罚附图失败", "action", a.ID, "size", len(data), "err", err)
		return nil
	}
	return &core.File{Name: name, Data: data}
}

// keepAttachedImages 原地改公示卡片前调用：卡片大图如果是这条消息自己的附件，把地址换回 attachment://文件名。
// 不换的话，改完以后 Discord 会把那个附件当成普通附件在卡片外面再显示一遍。
func keepAttachedImages(m *discordgo.Message) {
	for _, e := range m.Embeds {
		if e == nil || e.Image == nil {
			continue
		}
		u, err := url.Parse(e.Image.URL)
		if err != nil {
			continue
		}
		for _, att := range m.Attachments {
			if att != nil && att.Filename != "" && path.Base(u.Path) == att.Filename {
				e.Image = &discordgo.MessageEmbedImage{URL: "attachment://" + att.Filename}
				break
			}
		}
	}
}
