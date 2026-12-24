package threads

// 帖主自助管理：帖主在自己的帖子里能做的几件事。
//
//   - 右键消息「删除消息」「标注/取消标注」
//   - 右键成员「子区禁言/解除」：没被禁言就弹表单填时长、原因；已经被禁言就解除
//   - /自助管理 菜单：私密下拉菜单，选了再弹表单或确认
//
// 所有操作最后都交给 rt.Propose，权限仍由能力表判断（帖主条目用 own_thread）。
// 这里的提前检查只是为了给帖主更好懂的提示，不代替能力表。
//
// 组件的 custom_id：sm:<op>:<帖子ID>[:<成员ID>]，状态都在里面，bot 不用记。

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	cmdSelfManage = "自助管理"
	subSelfMenu   = "菜单"
	cmdThreadMute = "子区禁言/解除"

	smPrefix = "sm:"
)

// 提示语
const (
	msgOnlyThread    = "自助管理要在帖子里用，去你自己开的帖子里再打开吧。"
	msgNotOwnCmd     = "别人的帖子里不能用这条指令"
	msgNotOwnFeature = "别人的帖子里不能用这个功能。"
	msgSwitched      = "你已经到别的帖子了，重新打开一次菜单吧。"
	menuTitle        = "帖子自助管理"
	menuDesc         = "在下拉框里选你要做的事。"
)

// 自助菜单里的功能：值 → 动作。顺序就是菜单里的顺序。
var selfMenuItems = []struct {
	Value, Label, Desc, Kind string
}{
	{"slowmode", "慢速模式", "限制每人多久能发一条", "slowmode"},
	{"title", "改标题", "给帖子换个标题", "thread_rename"},
	{"lock", "锁帖并归档", "锁上后只有管理员能回复", "thread_lock"},
	{"delete", "删帖", "只有帖主能删，要确认两次", "thread_delete"},
}

const moreFeaturesHelp = "下面这些不在菜单里，要用右键或斜杠指令：\n\n" +
	"**右键**（在帖子里右键消息或成员 →「应用」）\n" +
	"• 消息：`删除消息`、`标注/取消标注`\n" +
	"• 成员：`子区禁言/解除`（没禁言就禁言，禁言了就解除）\n\n" +
	"**斜杠指令**（在帖子里输入）\n" +
	"• `/帖子 解锁`、`/帖子 移出` 等\n"

// smID 拼 custom_id。
func smID(op, threadID string, extra ...string) string {
	return smPrefix + strings.Join(append([]string{op, threadID}, extra...), ":")
}

// parseSmID 拆 custom_id，返回 op、帖子 ID 和其余部分。
func parseSmID(id string) (op, threadID string, rest []string, ok bool) {
	if !strings.HasPrefix(id, smPrefix) {
		return "", "", nil, false
	}
	parts := strings.Split(strings.TrimPrefix(id, smPrefix), ":")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", nil, false
	}
	return parts[0], parts[1], parts[2:], true
}

// ---- 提前检查 ----

func actorOf(i *discordgo.InteractionCreate) (policy.Subject, bool) {
	if i.Member == nil || i.Member.User == nil {
		return policy.Subject{}, false
	}
	return core.SubjectOf(i.Member), true
}

func grantMatches(g config.Grant, s policy.Subject) bool {
	if slices.Contains(g.Users, s.UserID) {
		return true
	}
	for _, r := range s.RoleIDs {
		if slices.Contains(g.Roles, r) {
			return true
		}
	}
	return false
}

// ownThreadOnly 发起人做这个动作是不是只能靠「只限自己的帖子」的条目（没有别的条目能用）。
// 只用来决定提示语，真正的判断仍在能力表里。
func ownThreadOnly(cfg *config.Config, actor policy.Subject, kind string) bool {
	found := false
	for _, g := range cfg.Grants {
		r, ok := g.Actions[kind]
		if !ok || !grantMatches(g, actor) {
			continue
		}
		if !r.OwnThread {
			return false
		}
		found = true
	}
	return found
}

// ownThreadHint 帖主自助时的提示：不在子区、不是自己的子区。没问题返回空串。
func ownThreadHint(ch *discordgo.Channel, actorID string) string {
	if ch == nil || !ch.IsThread() {
		return msgOnlyThread
	}
	if ch.OwnerID != actorID {
		return msgNotOwnCmd
	}
	return ""
}

// selfPrecheck 只能在自己帖子里用这个动作的人，先给个好懂的提示。返回 false 表示已经回复过了。
func selfPrecheck(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, kind string) bool {
	actor, ok := actorOf(i)
	if !ok || !ownThreadOnly(rt.Cfg, actor, kind) {
		return true
	}
	ch, err := rt.Channel(ctx, i.ChannelID)
	if err != nil {
		return true // 查不到就交给能力表
	}
	if why := ownThreadHint(ch, actor.UserID); why != "" {
		rt.ReplyEphemeral(i, why)
		return false
	}
	return true
}

// ---- 右键成员：子区禁言/解除 ----

func resolvedUser(data discordgo.ApplicationCommandInteractionData) *discordgo.User {
	if data.Resolved == nil || data.Resolved.Users == nil {
		return nil
	}
	return data.Resolved.Users[data.TargetID]
}

// muteToggleLift 右键「子区禁言/解除」这次该做哪个：这个人在这个帖子里正被禁言就解除，否则禁言
// （和「标注/取消标注」一样，打开时按现在的状态决定）。
func muteToggleLift(set *muteSet, threadID, userID string, now time.Time) bool {
	_, on := set.active(threadID, userID, now)
	return on
}

func (m *Module) onThreadMuteMenu(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	u := resolvedUser(i.ApplicationCommandData())
	actor, ok := actorOf(i)
	if u == nil || !ok {
		rt.ReplyEphemeral(i, "找不到这个人。")
		return
	}
	ch, err := rt.Channel(ctx, i.ChannelID)
	if err != nil || !ch.IsThread() {
		rt.ReplyEphemeral(i, msgOnlyThread)
		return
	}
	lift := muteToggleLift(mutes, ch.ID, u.ID, time.Now())
	if ownThreadOnly(rt.Cfg, actor, "thread_mute") && ch.OwnerID != actor.UserID {
		if lift {
			rt.ReplyEphemeral(i, "只有帖主或管理员能这么做")
		} else {
			rt.ReplyEphemeral(i, msgNotOwnCmd)
		}
		return
	}
	if lift {
		a := &core.Action{Kind: "thread_mute", ChannelID: ch.ID, Targets: []string{u.ID}, Extra: map[string]string{"lift": "1"}}
		rt.Propose(ctx, i, a)
		return
	}
	switch {
	case u.Bot:
		rt.ReplyEphemeral(i, "❌ bot 不能禁言")
		return
	case u.ID == actor.UserID:
		rt.ReplyEphemeral(i, "不能禁言你自己")
		return
	}
	// 表单必须是第一个回应，不能先 Defer
	err = rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: smID("mute", ch.ID, u.ID),
			Title:    "子区禁言",
			Components: []discordgo.MessageComponent{
				textRow("duration", "时长", discordgo.TextInputShort, "", "例如 10m、1h、1d、7天", true, 16),
				textRow("reason", "原因（可选）", discordgo.TextInputParagraph, "", "", false, 500),
			},
		},
	})
	if err != nil {
		rt.Log.Warn("弹出子区禁言表单失败", "err", err)
	}
}

func textRow(id, label string, style discordgo.TextInputStyle, value, placeholder string, required bool, maxLen int) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
		CustomID: id, Label: label, Style: style, Value: value, Placeholder: placeholder, Required: required, MaxLength: maxLen,
	}}}
}

// modalFields 读出表单里每个输入框的值（去掉首尾空白）。
func modalFields(data discordgo.ModalSubmitInteractionData) map[string]string {
	out := map[string]string{}
	for _, row := range data.Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if ti, ok := c.(*discordgo.TextInput); ok {
				out[ti.CustomID] = strings.TrimSpace(ti.Value)
			}
		}
	}
	return out
}

// parseMuteDuration 子区禁言表单里的时长。
func parseMuteDuration(s string) (time.Duration, string) {
	if strings.TrimSpace(s) == "" {
		return 0, "❌ 要填时长，例如 10m、1h、1d"
	}
	d, err := config.ParseDuration(s)
	if err != nil {
		return 0, "❌ 时长看不懂，用 m/h/d 结尾（例如 30m、2h、1d、7天）"
	}
	if d < time.Minute {
		return 0, "❌ 时长最短 1 分钟"
	}
	return d, ""
}

// ---- /自助管理 菜单 ----

func selfManageCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        cmdSelfManage,
		Description: "帖主管理自己的帖子",
		Options: []*discordgo.ApplicationCommandOption{{
			Type: discordgo.ApplicationCommandOptionSubCommand, Name: subSelfMenu, Description: "打开帖子自助管理菜单",
		}},
	}
}

func (m *Module) onSelfManage(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	actor, ok := actorOf(i)
	if !ok {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return
	}
	ch, err := rt.Channel(ctx, i.ChannelID)
	if err != nil || !ch.IsThread() {
		rt.ReplyEphemeral(i, msgOnlyThread)
		return
	}
	if ch.OwnerID != actor.UserID {
		rt.ReplyEphemeral(i, msgNotOwnCmd)
		return
	}
	embeds, comps := menuHome(rt, actor, ch.ID)
	if len(comps) == 0 {
		rt.ReplyEphemeral(i, "这里没有你能用的自助管理功能。")
		return
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Embeds: embeds, Components: comps, Flags: discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{}},
	}); err != nil {
		rt.Log.Warn("发自助管理菜单失败", "err", err)
	}
}

// menuOptions 发起人能用的菜单项（粗查能力表，不看帖子，执行前仍会完整检查）。
func menuOptions(can func(kind string) bool) []discordgo.SelectMenuOption {
	var opts []discordgo.SelectMenuOption
	for _, it := range selfMenuItems {
		if can(it.Kind) {
			opts = append(opts, discordgo.SelectMenuOption{Label: it.Label, Value: it.Value, Description: it.Desc})
		}
	}
	if len(opts) > 0 {
		opts = append(opts, discordgo.SelectMenuOption{Label: "其他功能", Value: "more", Description: "右键和斜杠指令能做的事"})
	}
	return opts
}

func menuHome(rt *core.Runtime, actor policy.Subject, threadID string) ([]*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	opts := menuOptions(func(k string) bool { return rt.Policy.Can(actor, k) })
	embeds := []*discordgo.MessageEmbed{{Title: menuTitle, Description: menuDesc, Color: 0x3498DB}}
	if len(opts) == 0 {
		return embeds, nil
	}
	return embeds, []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.SelectMenu{CustomID: smID("sel", threadID), Placeholder: "选一项…", Options: opts},
	}}}
}

func backRow(threadID string, more ...discordgo.MessageComponent) discordgo.MessageComponent {
	return discordgo.ActionsRow{Components: append(more,
		discordgo.Button{Label: "回到菜单", Style: discordgo.SecondaryButton, CustomID: smID("home", threadID)})}
}

func confirmRows(okID, threadID string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "确认", Style: discordgo.SuccessButton, CustomID: okID},
		discordgo.Button{Label: "取消", Style: discordgo.DangerButton, CustomID: smID("x", threadID)},
	}}}
}

func update(rt *core.Runtime, i *discordgo.InteractionCreate, content string, embeds []*discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	if embeds == nil {
		embeds = []*discordgo.MessageEmbed{}
	}
	if comps == nil {
		comps = []discordgo.MessageComponent{}
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Content: content, Embeds: embeds, Components: comps,
			AllowedMentions: &discordgo.MessageAllowedMentions{}},
	}); err != nil {
		rt.Log.Warn("更新自助管理菜单失败", "err", err)
	}
}

// predictDirect 预先看一下这个操作在能力表里是不是「直接执行」（不弹确认卡）。
// 是的话菜单自己先确认，像 Main 一样；否则确认卡本身就是那次确认。
func predictDirect(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, a *core.Action) bool {
	actor, ok := actorOf(i)
	if !ok {
		return false
	}
	req, _, err := baseRequest(ctx, rt, a, a.ChannelID)
	if err != nil {
		return false
	}
	req.Action, req.Actor = a.Kind, actor
	d := rt.Policy.Check(req)
	return d.Allowed && d.Approval == policy.Direct
}

func selfAction(kind, threadID string) *core.Action {
	return &core.Action{Kind: kind, ChannelID: threadID, Extra: map[string]string{"selfmanage": "1"}}
}

// handleSelfComponent 处理自助菜单的下拉框、按钮、表单。不是的返回 false。
func handleSelfComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, customID string) bool {
	op, threadID, rest, ok := parseSmID(customID)
	if !ok {
		return false
	}
	actor, ok := actorOf(i)
	if !ok {
		rt.ReplyEphemeral(i, "请在服务器里使用。")
		return true
	}
	if i.ChannelID != threadID {
		rt.ReplyEphemeral(i, msgSwitched)
		return true
	}
	ch, err := rt.Channel(ctx, threadID)
	if err != nil || !ch.IsThread() {
		rt.ReplyEphemeral(i, "要在帖子里用。")
		return true
	}

	// 右键「子区禁言」的表单（管理也会用到，不要求是帖主，交给能力表）
	if op == "mute" {
		if len(rest) != 1 {
			rt.ReplyEphemeral(i, "这个表单过期了，重新打开一次吧。")
			return true
		}
		f := modalFields(i.ModalSubmitData())
		d, why := parseMuteDuration(f["duration"])
		if why != "" {
			rt.ReplyEphemeral(i, why)
			return true
		}
		a := &core.Action{Kind: "thread_mute", ChannelID: threadID, Targets: []string{rest[0]}, Duration: d, Reason: f["reason"]}
		rt.Propose(ctx, i, a)
		return true
	}

	// 下面都是自助菜单，只有帖主能用
	if ch.OwnerID != actor.UserID {
		rt.ReplyEphemeral(i, msgNotOwnFeature)
		return true
	}
	switch op {
	case "home":
		embeds, comps := menuHome(rt, actor, threadID)
		update(rt, i, "", embeds, comps)
	case "x":
		update(rt, i, "🚫 取消了。", nil, nil)
	case "sel":
		vals := i.MessageComponentData().Values
		if len(vals) == 0 {
			return true
		}
		onMenuSelect(ctx, rt, i, ch, vals[0])
	case "slow":
		vals := i.MessageComponentData().Values
		if len(vals) == 0 {
			return true
		}
		n, err := strconv.Atoi(vals[0])
		if err != nil || n < 0 || n > maxSlowmode {
			rt.ReplyEphemeral(i, "慢速秒数不对。")
			return true
		}
		a := selfAction("slowmode", threadID)
		a.Extra["seconds"] = strconv.Itoa(n)
		rt.Propose(ctx, i, a)
	case "title":
		name := strings.TrimSpace(modalFields(i.ModalSubmitData())["title"])
		switch {
		case name == "":
			rt.ReplyEphemeral(i, "❌ 标题不能是空的")
			return true
		case len([]rune(name)) > 100:
			rt.ReplyEphemeral(i, "❌ 标题最多 100 个字")
			return true
		case name == ch.Name:
			rt.ReplyEphemeral(i, "标题跟原来一样。")
			return true
		}
		a := selfAction("thread_rename", threadID)
		a.Extra["old"], a.Extra["name"] = ch.Name, name
		rt.Propose(ctx, i, a)
	case "lock":
		a := selfAction("thread_lock", threadID)
		a.Extra["archive"] = "1"
		rt.Propose(ctx, i, a)
	case "del1":
		a := selfAction("thread_delete", threadID)
		if predictDirect(ctx, rt, i, a) {
			update(rt, i, "", []*discordgo.MessageEmbed{deleteEmbed(ch.Name, 2)}, confirmRows(smID("del2", threadID), threadID))
			return true
		}
		a.Extra["step"] = "2/2"
		rt.Propose(ctx, i, a)
	case "del2":
		rt.Propose(ctx, i, selfAction("thread_delete", threadID))
	default:
		rt.ReplyEphemeral(i, "这个菜单过期了，重新打开一次吧。")
	}
	return true
}

func deleteEmbed(name string, step int) *discordgo.MessageEmbed {
	desc := fmt.Sprintf("⚠️ **要删帖了**\n\n确定删掉 **%s** 吗？\n\n**删了就找不回来，帖子里的消息会全部消失。**", name)
	if step == 2 {
		desc = fmt.Sprintf("⚠️ **最后确认一次**\n\n真的要删掉 **%s** 吗？\n\n**删了就找不回来。**", name)
	}
	return &discordgo.MessageEmbed{Title: fmt.Sprintf("删帖（%d/2）", step), Description: desc, Color: 0xE74C3C,
		Footer: &discordgo.MessageEmbedFooter{Text: "「确认」继续，「取消」不删了"}}
}

func onMenuSelect(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch *discordgo.Channel, v string) {
	switch v {
	case "slowmode":
		var opts []discordgo.SelectMenuOption
		for _, o := range slowmodeOptions {
			opts = append(opts, discordgo.SelectMenuOption{Label: o.Label, Value: strconv.Itoa(o.Sec), Default: o.Sec == ch.RateLimitPerUser})
		}
		update(rt, i, "", []*discordgo.MessageEmbed{{Title: "慢速模式", Description: "选每人多久能发一条（帖子里会发一条通知）。", Color: 0x3498DB}},
			[]discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
					CustomID: smID("slow", ch.ID), Placeholder: "选间隔…", Options: opts}}},
				backRow(ch.ID),
			})
	case "title":
		if w := renameWaitNow(rt, ch.ID); w > maxLocalWait {
			rt.ReplyEphemeral(i, "⏳ "+renameWaitMessage(w))
			return
		}
		cur := []rune(ch.Name)
		if len(cur) > 100 {
			cur = cur[:100]
		}
		if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseModal,
			Data: &discordgo.InteractionResponseData{
				CustomID: smID("title", ch.ID), Title: "改标题",
				Components: []discordgo.MessageComponent{textRow("title", "新标题", discordgo.TextInputShort, string(cur), "", true, 100)},
			},
		}); err != nil {
			rt.Log.Warn("弹出修改标题表单失败", "err", err)
		}
	case "lock":
		if ch.ThreadMetadata != nil && ch.ThreadMetadata.Locked {
			update(rt, i, "这个帖子已经锁了。", nil, nil)
			return
		}
		// 能解锁，不再先问一遍：能力表是 direct 就直接锁，否则由确认卡确认
		a := selfAction("thread_lock", ch.ID)
		a.Extra["archive"] = "1"
		rt.Propose(ctx, i, a)
	case "delete":
		update(rt, i, "", []*discordgo.MessageEmbed{deleteEmbed(ch.Name, 1)}, confirmRows(smID("del1", ch.ID), ch.ID))
	case "more":
		update(rt, i, "", []*discordgo.MessageEmbed{{Title: "其他功能", Description: moreFeaturesHelp, Color: 0x11806A}},
			[]discordgo.MessageComponent{backRow(ch.ID)})
	default:
		rt.ReplyEphemeral(i, "不认识的功能。")
	}
}
