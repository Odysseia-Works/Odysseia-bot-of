package ticket

// 成员这一边：入口面板 → 选类型（可翻页）→ 类型详细说明、确认 → 表单 → 二次确认 → 建工单。

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// pendingForm 填完表单、等二次确认的一份工单。只放内存里，10 分钟没确认就丢掉。
type pendingForm struct {
	UserID string
	TypeID string
	En     bool
	Form   map[string]string
	At     time.Time
}

var customEmoji = regexp.MustCompile(`^<(a?):([A-Za-z0-9_]{1,40}):(\d{15,22})>$`)

// emojiOf 配置里的 emoji 换成组件能用的；不像 emoji 的（带字母数字）不用，免得整条消息被 Discord 拒掉。
func emojiOf(s string) *discordgo.ComponentEmoji {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if m := customEmoji.FindStringSubmatch(s); m != nil {
		return &discordgo.ComponentEmoji{Name: m[2], ID: m[3], Animated: m[1] == "a"}
	}
	for _, r := range s {
		if r < 0x80 {
			return nil
		}
	}
	if len([]rune(s)) > 8 {
		return nil
	}
	return &discordgo.ComponentEmoji{Name: s}
}

// entryPanel 入口面板。
func entryPanel(en bool) *discordgo.MessageSend {
	return &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{Title: tr(en, "entry.title"), Description: tr(en, "entry.description"), Color: colorInfo}},
		Components: []discordgo.MessageComponent{btnRow(discordgo.Button{
			Label: tr(en, "entry.button"), Style: discordgo.PrimaryButton, CustomID: prefix + "entry:" + localeOf(en)})},
		AllowedMentions: noMentions(),
	}
}

// visibleTypes 这个人在入口能看到的类型：不是隐藏的，并且没限制提交组、或者他在提交组里。
func visibleTypes(cfg *config.Ticket, roles []string) []*config.TicketType {
	var out []*config.TicketType
	for i := range cfg.Types {
		tp := &cfg.Types[i]
		if !tp.Hidden && canSubmit(cfg.RoleIDs(tp.SubmitterRoleGroups), roles) {
			out = append(out, tp)
		}
	}
	return out
}

func groupsText(cfg *config.Ticket, tp *config.TicketType, en bool) string {
	labels := cfg.GroupLabels(tp.TargetRoleGroups, en)
	if len(labels) == 0 {
		return tr(en, "type.no_groups")
	}
	return strings.Join(labels, sep(en))
}

// pageOf 第 page 页的那几项，和总页数。page 越界时收回来。
func pageOf[T any](items []T, page int) ([]T, int, int) {
	pages := max(1, (len(items)+pageSize-1)/pageSize)
	page = min(max(page, 0), pages-1)
	return items[page*pageSize : min(len(items), (page+1)*pageSize)], page, pages
}

// pager 翻页按钮一行；只有一页时返回 nil。
func pager(en bool, idPrefix string, page, pages int) []discordgo.MessageComponent {
	if pages <= 1 {
		return nil
	}
	return []discordgo.MessageComponent{btnRow(
		discordgo.Button{Label: tr(en, "prev"), Style: discordgo.SecondaryButton, CustomID: idPrefix + strconv.Itoa(page-1), Disabled: page == 0},
		discordgo.Button{Label: tr(en, "page", "page", strconv.Itoa(page+1), "pages", strconv.Itoa(pages)), Style: discordgo.SecondaryButton,
			CustomID: prefix + "noop", Disabled: true},
		discordgo.Button{Label: tr(en, "next"), Style: discordgo.SecondaryButton, CustomID: idPrefix + strconv.Itoa(page+1), Disabled: page >= pages-1},
	)}
}

// typeSelectView 选类型的面板。selected 不空时显示那个类型的详细说明，等确认。
func typeSelectView(cfg *config.Ticket, en bool, types []*config.TicketType, page int, selected string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	lang := localeOf(en)
	items, page, pages := pageOf(types, page)
	var sel *config.TicketType
	opts := make([]discordgo.SelectMenuOption, 0, len(items))
	for _, tp := range items {
		if tp.ID == selected {
			sel = tp
		}
		opts = append(opts, discordgo.SelectMenuOption{Label: cut(tp.LocLabel(en), 100), Value: tp.ID,
			Description: cut(tp.LocDescription(en), 100), Emoji: emojiOf(tp.Emoji), Default: tp.ID == selected})
	}
	placeholder := tr(en, "type.placeholder")
	okID := prefix + "tok:" + lang + ":-"
	var e *discordgo.MessageEmbed
	if sel != nil {
		placeholder = tr(en, "type.reselect")
		okID = prefix + "tok:" + lang + ":" + sel.ID
		detail := sel.LocDescription(en)
		if d := sel.LocDetail(en); d != "" {
			detail += "\n\n" + d
		}
		e = &discordgo.MessageEmbed{Title: cut(sel.Name(en), 256), Color: colorWarn,
			Description: cut(detail, 3500) + "\n\n" + tr(en, "type.visible", "groups", groupsText(cfg, sel, en)) + "\n\n" + tr(en, "type.click_confirm")}
	} else {
		lines := []string{tr(en, "type.intro") + "\n"}
		for _, tp := range items {
			line := "**" + tp.LocLabel(en) + "**"
			if tp.Emoji != "" {
				line = tp.Emoji + " " + line
			}
			if d := tp.LocDescription(en); d != "" {
				line += " — " + d
			}
			lines = append(lines, line+"\n"+tr(en, "type.group_line", "groups", groupsText(cfg, tp, en)))
		}
		e = &discordgo.MessageEmbed{Title: tr(en, "type.title"), Description: cut(strings.Join(lines, "\n\n"), 4000), Color: colorInfo}
	}
	comps := []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			CustomID: prefix + "ts:" + lang + ":" + strconv.Itoa(page), Placeholder: placeholder, Options: opts}}},
		btnRow(
			discordgo.Button{Label: tr(en, "type.confirm"), Style: discordgo.SuccessButton, CustomID: okID, Disabled: sel == nil},
			discordgo.Button{Label: tr(en, "type.cancel"), Style: discordgo.SecondaryButton, CustomID: prefix + "tno:" + lang},
		),
	}
	return e, append(comps, pager(en, prefix+"tp:"+lang+":", page, pages)...)
}

func (m *Module) onEntry(_ context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, en bool) {
	cfg := m.cfg()
	types := visibleTypes(cfg, i.Member.Roles)
	if len(types) == 0 {
		rt.ReplyEphemeral(i, tr(en, "entry.no_types"))
		return
	}
	e, comps := typeSelectView(cfg, en, types, 0, "")
	replyEmbed(rt, i, e, comps)
}

// onTypePage 在选类型面板上选了一项（pick=true）或者翻页。
func (m *Module) onTypePage(_ context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, en bool, pageArg string, pick bool) {
	cfg := m.cfg()
	types := visibleTypes(cfg, i.Member.Roles)
	if len(types) == 0 {
		updateEmbed(rt, i, errEmbed(en, tr(en, "entry.no_types")), nil)
		return
	}
	page, _ := strconv.Atoi(pageArg)
	selected := ""
	if vals := i.MessageComponentData().Values; pick && len(vals) > 0 {
		selected = vals[0]
	}
	e, comps := typeSelectView(cfg, en, types, page, selected)
	updateEmbed(rt, i, e, comps)
}

// submittable 这个类型现在还能不能由这个人提交（类型还在、不是隐藏的、身份组对得上）。
// 下拉里选的值是客户端传来的，面板打开后身份组也可能变了，所以确认、交表单、最后提交时都重新查。
func submittable(cfg *config.Ticket, typeID string, roles []string, en bool) (*config.TicketType, string) {
	tp := cfg.Type(typeID)
	if tp == nil || tp.Hidden {
		return nil, tr(en, "type.not_found")
	}
	if !canSubmit(cfg.RoleIDs(tp.SubmitterRoleGroups), roles) {
		return nil, tr(en, "type.no_permission")
	}
	return tp, ""
}

// onTypeConfirm 看完详细说明点了「确认」：弹表单。没有表单项的类型直接到二次确认。
func (m *Module) onTypeConfirm(_ context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, en bool, typeID string) {
	cfg := m.cfg()
	tp, why := submittable(cfg, typeID, i.Member.Roles, en)
	if tp == nil {
		rt.ReplyEphemeral(i, why)
		return
	}
	if len(tp.FormFields) == 0 {
		m.showConfirm(rt, i, cfg, tp, en, map[string]string{})
		return
	}
	rows := make([]discordgo.MessageComponent, 0, config.TicketMaxFields)
	for n, f := range tp.FormFields {
		if n >= config.TicketMaxFields {
			break
		}
		style := discordgo.TextInputShort
		if f.Style == config.TicketStyleLong {
			style = discordgo.TextInputParagraph
		}
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
			CustomID: f.Key, Label: cut(f.LocLabel(en), 45), Style: style, Placeholder: cut(f.LocPlaceholder(en), 100),
			Required: f.IsRequired(), MaxLength: f.MaxLen()}}})
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{CustomID: prefix + "form:" + localeOf(en) + ":" + tp.ID, Title: cut(tp.Name(en), 45), Components: rows},
	}); err != nil {
		rt.Log.Warn("工单：弹表单失败", "type", tp.ID, "err", err)
		rt.ReplyEphemeral(i, tr(en, "op_error", "error", core.ExplainError(err)))
	}
}

// formValues 从交上来的表单里按类型的字段读值（去掉首尾空白，超长的截掉）。
func formValues(tp *config.TicketType, d discordgo.ModalSubmitInteractionData) map[string]string {
	got := map[string]string{}
	for _, row := range d.Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if in, ok := c.(*discordgo.TextInput); ok {
				got[in.CustomID] = in.Value
			}
		}
	}
	return cleanForm(tp, got)
}

// cleanForm 只留类型里定义过的字段，去掉首尾空白，按长文本 1000 字、短文本 200 字截断。
func cleanForm(tp *config.TicketType, got map[string]string) map[string]string {
	out := map[string]string{}
	for _, f := range tp.FormFields {
		v := strings.TrimSpace(got[f.Key])
		if v == "" {
			continue
		}
		if r := []rune(v); len(r) > f.MaxLen() {
			v = string(r[:f.MaxLen()])
		}
		out[f.Key] = v
	}
	return out
}

// missingRequired 必填但没填的字段名。
func missingRequired(tp *config.TicketType, form map[string]string, en bool) []string {
	var out []string
	for _, f := range tp.FormFields {
		if f.IsRequired() && form[f.Key] == "" {
			out = append(out, f.LocLabel(en))
		}
	}
	return out
}

func (m *Module) onForm(_ context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, en bool, typeID string) {
	cfg := m.cfg()
	tp, why := submittable(cfg, typeID, i.Member.Roles, en)
	if tp == nil {
		rt.ReplyEphemeral(i, why)
		return
	}
	form := formValues(tp, i.ModalSubmitData())
	if miss := missingRequired(tp, form, en); len(miss) > 0 {
		rt.ReplyEphemeral(i, tr(en, "form.missing", "fields", strings.Join(miss, sep(en))))
		return
	}
	m.showConfirm(rt, i, cfg, tp, en, form)
}

// confirmEmbed 二次确认：要提交的类型、谁看得到、责任提示（类型的 > 全局默认 > 醒目的「未配置」）。
func confirmEmbed(cfg *config.Ticket, tp *config.TicketType, en bool) *discordgo.MessageEmbed {
	notice := cfg.Notice(tp, en)
	if notice == "" {
		notice = tr(en, "notice.unconfigured")
	}
	return &discordgo.MessageEmbed{Title: tr(en, "confirm.title"), Color: colorWarn, Description: cut(strings.Join([]string{
		tr(en, "confirm.intro", "type", tp.Name(en)),
		tr(en, "confirm.bullets"),
		tr(en, "confirm.groups", "groups", groupsText(cfg, tp, en)),
		notice,
		tr(en, "confirm.continue"),
	}, "\n\n"), 4000)}
}

// showConfirm 存下表单，显示二次确认。
func (m *Module) showConfirm(rt *core.Runtime, i *discordgo.InteractionCreate, cfg *config.Ticket, tp *config.TicketType, en bool, form map[string]string) {
	id := core.NewID()
	m.pending.Store(id, &pendingForm{UserID: i.Member.User.ID, TypeID: tp.ID, En: en, Form: form, At: time.Now()})
	comps := []discordgo.MessageComponent{btnRow(
		discordgo.Button{Label: tr(en, "confirm.submit"), Style: discordgo.SuccessButton, CustomID: prefix + "sub:" + id},
		discordgo.Button{Label: tr(en, "confirm.cancel"), Style: discordgo.SecondaryButton, CustomID: prefix + "subno:" + id + ":" + localeOf(en)},
	)}
	if i.Message != nil {
		updateEmbed(rt, i, confirmEmbed(cfg, tp, en), comps) // 选类型的面板原地变成确认
		return
	}
	replyEmbed(rt, i, confirmEmbed(cfg, tp, en), comps)
}

// onSubmit 二次确认点了「确认提交」：建工单。
func (m *Module) onSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	cfg := m.cfg()
	// 先看限频（表单留着，过一会儿还能点「确认提交」）
	if limit := cfg.HourlyLimit(); limit > 0 && !rt.Cfg.IsSuper(i.Member.User.ID) {
		if n, err := m.st.countRecent(ctx, i.Member.User.ID, time.Now().Add(-time.Hour)); err == nil && n >= limit {
			en := false
			if v, ok := m.pending.Load(id); ok {
				en = v.(*pendingForm).En
			}
			rt.ReplyEphemeral(i, tr(en, "rate_limited", "n", strconv.Itoa(n)))
			return
		}
	}
	v, ok := m.pending.LoadAndDelete(id) // 取走就删，连点两下也只建一个
	if !ok {
		updateEmbed(rt, i, errEmbed(false, tr(false, "expired")), nil)
		return
	}
	p := v.(*pendingForm)
	en := p.En
	if p.UserID != i.Member.User.ID || time.Since(p.At) > pendingTTL {
		updateEmbed(rt, i, errEmbed(en, tr(en, "expired")), nil)
		return
	}
	tp, why := submittable(cfg, p.TypeID, i.Member.Roles, en)
	if tp == nil {
		updateEmbed(rt, i, errEmbed(en, why), nil)
		return
	}
	if miss := missingRequired(tp, p.Form, en); len(miss) > 0 {
		updateEmbed(rt, i, errEmbed(en, tr(en, "form.missing", "fields", strings.Join(miss, sep(en)))), nil)
		return
	}
	// 先回应（建频道要好几个请求，会超过 3 秒）
	updateEmbed(rt, i, &discordgo.MessageEmbed{Description: tr(en, "create.creating"), Color: colorInfo}, nil)
	t, err := m.open(ctx, rt, cfg, openReq{GuildID: i.GuildID, UserID: p.UserID, Type: tp, Form: p.Form, En: en, Source: sourcePanel})
	if err != nil {
		rt.Log.Warn("工单：建单失败", "user", p.UserID, "type", tp.ID, "err", err)
		editOriginal(rt, i, errEmbed(en, userMessage(err, en)), nil)
		return
	}
	editOriginal(rt, i, okEmbed(en, tr(en, "create.success", "channel", "<#"+t.ChannelID+">", "ticket", ticketName(t.Number))), nil)
}

// userMessage 建单失败时给人看的话。
func userMessage(err error, en bool) string {
	if oe, ok := err.(*openError); ok {
		return oe.Msg
	}
	return tr(en, "create.failed", "error", fmt.Sprint(core.ExplainError(err)))
}
