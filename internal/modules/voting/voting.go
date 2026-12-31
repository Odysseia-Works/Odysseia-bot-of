// Package voting 是投票模块：
//
//	/投票 开启 → 点「📊 设置投票」→ 填表单（主题、选项、允许投票的身份组、结束时间、匿名/实时显示）
//	→ 在当前频道发投票面板 → 成员点选项按钮投票（再点同一个取消，点别的改票）
//	→ 到期自动把面板换成最终结果，并在频道里再发一条结果。
//
// 按钮的 custom_id 与 TPB 的投票面板相同，TPB 发过的面板也能点。发起投票走能力表（vote_create），
// 投票和票存在数据库里（重启后按钮照样能用、到期照样结算）。
//
// 同一个包里还有 TPB 投票模块附带的「通知身份组」自助面板，见 notify.go。
//
// TPB 是两条指令（/投票-开启投票、/投票-设置通知身份组），这里合成一条 /投票：
// 开启（原 /投票-开启投票）、通知身份组入口（原 创建入口）、查看通知配置（原 查看配置）。
package voting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	cmdVote    = "投票"
	subCreate  = "开启"
	kindCreate = "vote_create"

	// 实时显示的面板最多隔这么久刷新一次：人多的时候一票改一次消息会撞 Discord 的限速。
	refreshDelay = 2 * time.Second
	// 到期结算多久查一次（TPB 也是 30 秒）。
	settleEvery = 30 * time.Second
	// 启动时如果设了这个环境变量，就把 TPB 的 votes.json 导进来（只导一次也没关系，重复的会跳过）。
	envImport = "TPB_VOTES_JSON"
)

type Module struct {
	core.Base

	mu      sync.Mutex
	pending map[string]bool // 已经排了刷新的投票
}

func New() *Module { return &Module{pending: map[string]bool{}} }

func (m *Module) Name() string { return "voting" }

func init() {
	core.Register(kindCreate, createHandler{})
	core.Register(kindNotifyPanel, notifyPanelHandler{})
	core.Register(kindNotifySelf, notifySelfHandler{})
}

// 每个数据库一个 voteStore（正常运行时只有一个）。
var stores sync.Map

func storeOf(rt *core.Runtime) *voteStore {
	db := rt.Store.DB()
	if s, ok := stores.Load(db); ok {
		return s.(*voteStore)
	}
	s, _ := stores.LoadOrStore(db, &voteStore{db: db})
	return s.(*voteStore)
}

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	return []*discordgo.ApplicationCommand{{
		Name:        cmdVote,
		Description: "投票和通知身份组",
		// 只是让普通成员菜单里看不到；真正能不能用由能力表决定（同步可见范围后按能力表显示）
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageMessages),
		Options: append([]*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionSubCommand, Name: subCreate, Description: "创建一个新的投票"},
		}, notifyOptions()...),
	}}
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	if i.ApplicationCommandData().Name != cmdVote {
		return false
	}
	sub, _ := core.Options(i)
	switch sub {
	case subCreate:
		if !m.mayCreate(rt, i) {
			return true
		}
		respond(rt, i, &discordgo.InteractionResponseData{
			Content: "点击下方按钮来设置投票详情：",
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.Button{Label: "📊 设置投票", Style: discordgo.PrimaryButton, CustomID: btnSetup},
			}}},
		})
	case subNotifyEntry, subNotifyView:
		handleNotifyCommand(ctx, rt, i)
	default:
		rt.ReplyEphemeral(i, "❌ 未知的子指令。")
	}
	return true
}

// mayCreate 粗查发起人有没有 vote_create（弹表单前不能做慢的检查）。真正的检查在提交后的 Propose 里。
func (m *Module) mayCreate(rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return false
	}
	actor := core.SubjectOf(i.Member)
	if !rt.Policy.Can(actor, kindCreate) {
		rt.ReplyEphemeral(i, "❌ 你没有「发起投票」的权限")
		return false
	}
	return true
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type == discordgo.InteractionModalSubmit {
		if i.ModalSubmitData().CustomID != modalSetup {
			return false
		}
		m.onSetupSubmit(ctx, rt, i)
		return true
	}
	id := i.MessageComponentData().CustomID
	if handleNotifyComponent(ctx, rt, i, id) {
		return true
	}
	if id == btnSetup {
		if m.mayCreate(rt, i) {
			showSetupModal(rt, i)
		}
		return true
	}
	if voteID, ok := parseResultID(id); ok {
		m.onResult(ctx, rt, i, voteID)
		return true
	}
	if voteID, idx, ok := parseOptionID(id); ok {
		m.onVote(ctx, rt, i, voteID, idx)
		return true
	}
	return false
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	st := storeOf(rt)
	if err := st.init(); err != nil {
		rt.Log.Error("投票建表失败", "err", err)
		return
	}
	if path := os.Getenv(envImport); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			rt.Log.Warn("读 TPB 投票数据失败", "path", path, "err", err)
		} else if n, err := st.importTPB(ctx, data, func(g string) bool { return rt.Cfg.Guild(g) != nil }); err != nil {
			rt.Log.Warn("导入 TPB 投票失败", "imported", n, "err", err)
		} else {
			rt.Log.Info("已导入 TPB 投票", "count", n)
		}
	}
	t := time.NewTicker(settleEvery)
	defer t.Stop()
	for {
		m.settleDue(ctx, rt)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ---- 发起 ----

func respond(rt *core.Runtime, i *discordgo.InteractionCreate, data *discordgo.InteractionResponseData) {
	data.Flags = discordgo.MessageFlagsEphemeral
	if data.AllowedMentions == nil {
		data.AllowedMentions = &discordgo.MessageAllowedMentions{}
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource, Data: data,
	}); err != nil {
		rt.Log.Warn("回应交互失败", "err", err)
	}
}

func textInput(id, label string, style discordgo.TextInputStyle, placeholder string, required bool, maxLen int) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.TextInput{CustomID: id, Label: label, Style: style, Placeholder: placeholder, Required: required, MaxLength: maxLen},
	}}
}

func showSetupModal(rt *core.Runtime, i *discordgo.InteractionCreate) {
	err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: modalSetup,
			Title:    "设置投票详情",
			Components: []discordgo.MessageComponent{
				textInput("vote_title", "投票主题", discordgo.TextInputShort, "请输入投票主题...", true, 100),
				textInput("vote_options", "投票选项 (用逗号分隔)", discordgo.TextInputParagraph, "选项1,选项2,选项3", true, 500),
				textInput("vote_roles", "允许投票的身份组 (用逗号分隔，留空表示所有人)", discordgo.TextInputShort, "身份组1,身份组2", false, 200),
				textInput("vote_end_time", "投票结束时间", discordgo.TextInputShort, "例：6d4h27m, 72h, 30min, 或直接输入分钟数", true, 20),
				textInput("vote_settings", "投票设置 (匿名:是/否,实时显示:是/否)", discordgo.TextInputShort, "匿名:否,实时显示:是", false, 50),
			},
		},
	})
	if err != nil {
		rt.Log.Warn("弹投票表单失败", "err", err)
	}
}

func modalValues(i *discordgo.InteractionCreate) map[string]string {
	out := map[string]string{}
	for _, row := range i.ModalSubmitData().Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if ti, ok := c.(*discordgo.TextInput); ok {
				out[ti.CustomID] = ti.Value
			}
		}
	}
	return out
}

func guildRoles(rt *core.Runtime, guildID string) ([]*discordgo.Role, error) {
	if rt.S.State != nil {
		if g, err := rt.S.State.Guild(guildID); err == nil && g != nil && len(g.Roles) > 0 {
			return g.Roles, nil
		}
	}
	return rt.S.GuildRoles(guildID)
}

func (m *Module) onSetupSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	f := modalValues(i)
	title := strings.TrimSpace(f["vote_title"])
	if title == "" {
		rt.ReplyEphemeral(i, "❌ 投票主题不能为空")
		return
	}
	options, err := parseOptions(f["vote_options"])
	if err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	var roles []string
	if strings.TrimSpace(f["vote_roles"]) != "" {
		all, err := guildRoles(rt, i.GuildID)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ 查身份组失败："+core.ExplainError(err))
			return
		}
		if roles, err = resolveRoles(f["vote_roles"], all); err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return
		}
	}
	minutes, err := parseEndTime(f["vote_end_time"])
	if err != nil {
		rt.ReplyEphemeral(i, "❌ "+err.Error())
		return
	}
	anon, realTime := parseSettings(f["vote_settings"])
	rt.Propose(ctx, i, &core.Action{
		Kind:      kindCreate,
		ChannelID: i.ChannelID,
		Duration:  time.Duration(minutes) * time.Minute,
		Extra:     encodeSpec(title, options, roles, anon, realTime),
	})
}

func encodeSpec(title string, options, roles []string, anon, realTime bool) map[string]string {
	o, _ := json.Marshal(options)
	r, _ := json.Marshal(append([]string{}, roles...))
	return map[string]string{"title": title, "options": string(o), "roles": string(r),
		"anon": strconv.FormatBool(anon), "realtime": strconv.FormatBool(realTime)}
}

func decodeSpec(a *core.Action) (*Vote, error) {
	v := &Vote{GuildID: a.GuildID, ChannelID: a.ChannelID, CreatedBy: a.ActorID, Title: a.Extra["title"],
		Anonymous: a.Extra["anon"] == "true", RealTime: a.Extra["realtime"] == "true"}
	if err := json.Unmarshal([]byte(a.Extra["options"]), &v.Options); err != nil || len(v.Options) < 2 || len(v.Options) > maxOptions {
		return nil, errors.New("投票选项不对")
	}
	_ = json.Unmarshal([]byte(a.Extra["roles"]), &v.Roles)
	if v.Title == "" || a.Duration <= 0 || a.Duration > maxMinutes*time.Minute {
		return nil, errors.New("投票主题或结束时间不对")
	}
	return v, nil
}

// createHandler 是 vote_create：在频道里发投票面板。
type createHandler struct{}

func (createHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	if _, err := decodeSpec(a); err != nil {
		return policy.Request{}, err
	}
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain}, nil
}

func (createHandler) Describe(rt *core.Runtime, a *core.Action) []string {
	v, err := decodeSpec(a)
	if err != nil {
		return []string{"发起投票"}
	}
	lines := []string{
		fmt.Sprintf("在 <#%s> 发起投票：**%s**", a.ChannelID, v.Title),
		"选项：" + strings.Join(v.Options, "、"),
	}
	if len(v.Roles) > 0 {
		ids := make([]string, len(v.Roles))
		for k, id := range v.Roles {
			ids[k] = "<@&" + id + ">"
		}
		lines = append(lines, "允许投票："+strings.Join(ids, " "))
	} else {
		lines = append(lines, "允许投票：所有人")
	}
	kind, show := "实名", "实时显示票数"
	if v.Anonymous {
		kind = "匿名"
	}
	if !v.RealTime {
		show = "结束后才公布票数"
	}
	lines = append(lines, fmt.Sprintf("时长：%d 分钟 · %s · %s", int(a.Duration/time.Minute), kind, show))
	return lines
}

func (createHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	v, err := decodeSpec(a)
	if err != nil {
		return "", err
	}
	now := time.Now()
	v.ID, v.CreatedAt, v.EndAt, v.Status = newVoteID(now), now, now.Add(a.Duration), statusOpen
	st := storeOf(rt)
	if err := st.create(ctx, v); err != nil {
		return "", fmt.Errorf("保存投票失败：%w", err)
	}
	msg, err := rt.S.ChannelMessageSendComplex(v.ChannelID, &discordgo.MessageSend{
		Embeds:          []*discordgo.MessageEmbed{panelEmbed(v, make(tally, len(v.Options)), now)},
		Components:      panelComponents(v),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx))
	if err != nil {
		st.remove(ctx, v.ID)
		return "", fmt.Errorf("发投票面板失败：%w", err)
	}
	if err := st.setMessage(ctx, v.ID, msg.ID); err != nil {
		rt.Log.Warn("记投票面板消息失败", "vote", v.ID, "err", err)
	}
	return fmt.Sprintf("投票已成功创建！「%s」https://discord.com/channels/%s/%s/%s （投票ID %s，<t:%d:F> 截止）",
		v.Title, v.GuildID, v.ChannelID, msg.ID, v.ID, v.EndAt.Unix()), nil
}

// ---- 投票 ----

func (m *Module) onVote(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, voteID string, idx int) {
	if i.Member == nil || i.Member.User == nil {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	st := storeOf(rt)
	v, err := st.get(ctx, voteID)
	if errors.Is(err, errNotFound) || (err == nil && v.GuildID != i.GuildID) {
		rt.ReplyEphemeral(i, "❌ 投票不存在或已过期")
		return
	}
	if err != nil {
		rt.Log.Warn("读投票失败", "vote", voteID, "err", err)
		rt.ReplyEphemeral(i, "❌ 投票失败，请稍后重试")
		return
	}
	if v.Status != statusOpen || time.Now().After(v.EndAt) {
		rt.ReplyEphemeral(i, "❌ 投票已结束")
		return
	}
	if !canVote(v, i.Member.Roles) {
		rt.ReplyEphemeral(i, "❌ 您没有权限参与此投票")
		return
	}
	if idx < 0 || idx >= len(v.Options) {
		rt.ReplyEphemeral(i, "❌ 无效的投票选项")
		return
	}
	if rt.Paused(ctx) {
		rt.ReplyEphemeral(i, "❌ bot 已被暂停，现在不处理投票，您的操作未被记录。")
		return
	}
	prev, canceled, err := st.cast(ctx, voteID, i.Member.User.ID, idx, time.Now())
	switch {
	case errors.Is(err, errEnded):
		rt.ReplyEphemeral(i, "❌ 投票已结束")
		return
	case err != nil:
		rt.Log.Warn("记票失败", "vote", voteID, "err", err)
		rt.ReplyEphemeral(i, "❌ 投票失败，请稍后重试")
		return
	}
	switch {
	case canceled:
		rt.ReplyEphemeral(i, fmt.Sprintf("✅ 已取消对\"%s\"的投票", v.Options[idx]))
	case prev >= 0 && prev < len(v.Options):
		rt.ReplyEphemeral(i, fmt.Sprintf("✅ 已将投票从\"%s\"更改为\"%s\"", v.Options[prev], v.Options[idx]))
	default:
		rt.ReplyEphemeral(i, fmt.Sprintf("✅ 已投票给\"%s\"", v.Options[idx]))
	}
	// 不实时显示的面板上也有「总参与人数」，所以都刷新
	m.refreshSoon(rt, voteID)
}

func (m *Module) onResult(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, voteID string) {
	st := storeOf(rt)
	v, err := st.get(ctx, voteID)
	if err != nil || v.GuildID != i.GuildID {
		rt.ReplyEphemeral(i, "❌ 投票不存在或已过期")
		return
	}
	t, err := st.tally(ctx, v)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 投票失败，请稍后重试")
		return
	}
	respond(rt, i, &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{resultEmbed(v, t, false, time.Now())}})
}

// refreshSoon 过一小会儿刷新面板；这段时间里再有人投票不会重复排队。
func (m *Module) refreshSoon(rt *core.Runtime, voteID string) {
	m.mu.Lock()
	if m.pending[voteID] {
		m.mu.Unlock()
		return
	}
	m.pending[voteID] = true
	m.mu.Unlock()
	time.AfterFunc(refreshDelay, func() {
		m.mu.Lock()
		delete(m.pending, voteID)
		m.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		m.refresh(ctx, rt, voteID)
	})
}

func (m *Module) refresh(ctx context.Context, rt *core.Runtime, voteID string) {
	st := storeOf(rt)
	v, err := st.get(ctx, voteID)
	if err != nil || v.Status != statusOpen || v.MessageID == "" || !time.Now().Before(v.EndAt) {
		return // 已经结束的交给结算
	}
	t, err := st.tally(ctx, v)
	if err != nil {
		return
	}
	embeds := []*discordgo.MessageEmbed{panelEmbed(v, t, time.Now())}
	comps := panelComponents(v)
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{
		Channel: v.ChannelID, ID: v.MessageID, Embeds: &embeds, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("刷新投票面板失败", "vote", voteID, "err", core.ExplainError(err))
	}
}

// ---- 到期结算 ----

func (m *Module) settleDue(ctx context.Context, rt *core.Runtime) {
	if rt.Paused(ctx) {
		return // 暂停时不发消息，恢复后再结算
	}
	st := storeOf(rt)
	list, err := st.due(ctx, time.Now())
	if err != nil {
		rt.Log.Warn("查到期投票失败", "err", err)
		return
	}
	for _, v := range list {
		if ctx.Err() != nil {
			return
		}
		m.settle(ctx, rt, v)
	}
}

// settle 结算一场到期的投票：面板换成最终结果并去掉按钮，再在频道里发一条结果。只会做一次。
func (m *Module) settle(ctx context.Context, rt *core.Runtime, v *Vote) {
	st := storeOf(rt)
	t, err := st.tally(ctx, v)
	if err != nil {
		rt.Log.Warn("统计投票失败", "vote", v.ID, "err", err)
		return
	}
	first, err := st.close(ctx, v.ID, time.Now())
	if err != nil || !first {
		return
	}
	if rt.Cfg.Guild(v.GuildID) == nil {
		return // 已经不在配置里的服务器：只标成结束
	}
	result := resultEmbed(v, t, true, time.Now())
	none := &discordgo.MessageAllowedMentions{}
	if v.MessageID != "" {
		embeds := []*discordgo.MessageEmbed{result}
		comps := []discordgo.MessageComponent{}
		if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{
			Channel: v.ChannelID, ID: v.MessageID, Embeds: &embeds, Components: &comps, AllowedMentions: none,
		}, discordgo.WithContext(ctx)); err != nil {
			rt.Log.Warn("更新投票消息失败", "vote", v.ID, "err", core.ExplainError(err))
		}
	}
	if _, err := rt.S.ChannelMessageSendComplex(v.ChannelID, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{result}, AllowedMentions: none,
	}, discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("发送投票结束通知失败", "vote", v.ID, "err", core.ExplainError(err))
	}
	_ = rt.Store.Log(ctx, v.ID, v.CreatedBy, "vote_settled", map[string]any{"title": v.Title, "total": t.total()})
	rt.Log.Info("投票已结束并处理完成", "vote", v.ID)
}
