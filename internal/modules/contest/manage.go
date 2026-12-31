package contest

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const defaultRejectReason = "主办人拒稿退回了您的投稿"

func selKey(user, ch string) string { return user + "|" + ch }

// onSelect 主办人在完整列表的下拉里选了一个投稿：记 10 分钟（TPB 也是只存在内存里）。
func (m *Module) onSelect(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	deferUpdate(rt, i)
	vals := i.MessageComponentData().Values
	if len(vals) == 0 {
		return
	}
	id, err := strconv.ParseInt(vals[0], 10, 64)
	if err != nil {
		return
	}
	m.sel.Store(selKey(userID(i), ch), selection{globalID: id, at: time.Now()})
}

func (m *Module) selected(user, ch string) int64 {
	v, ok := m.sel.Load(selKey(user, ch))
	if !ok {
		return 0
	}
	s := v.(selection)
	if time.Since(s.at) > 10*time.Minute {
		m.sel.Delete(selKey(user, ch))
		return 0
	}
	return s.globalID
}

// organizerOnly 拒稿、设奖、完赛只有这个赛事的主办人能做（TPB 的面板只给申请人看，按钮也只认申请人）。
func (m *Module) organizerOnly(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) (*Channel, bool) {
	c, err := m.store(rt).Channel(ctx, ch)
	if err != nil || c == nil || !isOrganizer(ctx, rt, i, c) {
		reply(rt, i, msgPermDenied)
		return nil, false
	}
	return c, true
}

func (m *Module) onManageAction(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	ch := lastSegment(id)
	c, ok := m.organizerOnly(ctx, rt, i, ch)
	if !ok {
		return
	}
	uid := userID(i)
	switch {
	case strings.HasPrefix(id, idQuickDelete):
		gid := m.selected(uid, ch)
		if gid == 0 {
			reply(rt, i, "❌ 请先从下拉菜单中选择要拒稿的投稿作品，然后再点击拒稿按钮。")
			return
		}
		deferEph(rt, i)
		if msg, err := m.deleteWithReason(ctx, rt, c, gid, defaultRejectReason); err != nil {
			editText(rt, i, "❌ 拒稿投稿时出现错误，请稍后重试。")
		} else {
			editText(rt, i, msg)
		}
		m.sel.Delete(selKey(uid, ch))
	case strings.HasPrefix(id, idDeleteWhy):
		gid := m.selected(uid, ch)
		if gid == 0 {
			reply(rt, i, "❌ 请先从下拉菜单中选择要拒稿的投稿作品，然后再点击拒稿按钮。")
			return
		}
		showRejectModal(rt, i, gid, ch)
	case strings.HasPrefix(id, idDeletePage):
		deferEph(rt, i)
		// 只拒屏幕上列着的那几个：列表可能已经变了，按页码重新取会拒到没看过的投稿
		gids := listedSubs(i.Message, ch)
		if len(gids) == 0 {
			editText(rt, i, "❌ 当前页面没有投稿作品，请点 🔄 刷新后再试。")
			return
		}
		var done, noDM []string
		for _, gid := range gids {
			sub, sent, err := m.rejectOne(ctx, rt, c, gid, "主办人批量拒稿退回了投稿")
			if err != nil {
				rt.Log.Warn("批量拒稿失败", "channel", ch, "global", gid, "err", err)
			}
			if err != nil || sub == nil {
				continue
			}
			done = append(done, fmt.Sprintf("`%d`", sub.ContestSubmissionID))
			if !sent {
				noDM = append(noDM, "<@"+sub.SubmitterID+">")
			}
		}
		m.sel.Delete(selKey(uid, ch))
		if len(done) == 0 {
			editText(rt, i, "❌ 这一页的投稿都没有拒稿：可能已经处理过了，请点 🔄 刷新查看最新列表。")
			return
		}
		note := ""
		if len(noDM) > 0 {
			note = "\n📨 **私信没发出去（可能关了私信），请自行告知：** " + strings.Join(noDM, " ")
		}
		editText(rt, i, fmt.Sprintf("✅ **批量拒稿成功！**\n\n📊 **拒稿统计：** 已成功拒稿退回 %d 个投稿作品\n🆔 **投稿ID：** %s%s\n\n💡 **提示：** 请点击界面上的 🔄 刷新按钮来查看最新的投稿列表。", len(done), strings.Join(done, "、"), note))
	}
}

func showRejectModal(rt *core.Runtime, i *discordgo.InteractionCreate, gid int64, ch string) {
	showModal(rt, i, fmt.Sprintf("rejection_reason_%d_%s", gid, ch), "拒稿退回 - 说明理由",
		discordgo.TextInput{CustomID: "rejection_reason", Label: "拒稿理由（可选）", Style: discordgo.TextInputParagraph, MaxLength: 500,
			Placeholder: "请输入拒稿理由或说明（可选）\n例如：不符合比赛主题等..."})
}

// onRejectionSubmit rejection_reason_<全局编号>_<频道>。
func (m *Module) onRejectionSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	parts := strings.Split(id, "_")
	if len(parts) < 4 {
		reply(rt, i, "❌ 表单已失效。")
		return
	}
	gid, _ := strconv.ParseInt(parts[2], 10, 64)
	ch := parts[3]
	c, ok := m.organizerOnly(ctx, rt, i, ch)
	if !ok {
		return
	}
	deferEph(rt, i)
	reason := strings.TrimSpace(modalValues(i)["rejection_reason"])
	if reason == "" {
		reason = defaultRejectReason
	}
	msg, err := m.deleteWithReason(ctx, rt, c, gid, reason)
	if err != nil {
		editText(rt, i, "❌ 处理拒稿说明时出现错误："+err.Error())
		return
	}
	editText(rt, i, msg)
	m.sel.Delete(selKey(userID(i), ch))
}

// onLegacyDelete TPB 更早的稿件管理面板：confirm_delete_<全局编号>_<频道>、quick_delete_<全局编号>_<频道>。
func (m *Module) onLegacyDelete(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	parts := strings.Split(id, "_")
	if len(parts) < 4 {
		reply(rt, i, "❌ 这个面板已经过期。")
		return
	}
	gid, _ := strconv.ParseInt(parts[2], 10, 64)
	c, ok := m.organizerOnly(ctx, rt, i, parts[3])
	if !ok {
		return
	}
	deferEph(rt, i)
	msg, err := m.deleteWithReason(ctx, rt, c, gid, "主办人删除了您的投稿")
	if err != nil {
		editText(rt, i, "❌ 删除投稿时出现错误："+err.Error())
		return
	}
	editText(rt, i, msg)
}

// onLegacyRejectModal show_rejection_modal_<全局编号>_<频道>。
func (m *Module) onLegacyRejectModal(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	parts := strings.Split(id, "_")
	if len(parts) < 5 {
		reply(rt, i, "❌ 这个面板已经过期。")
		return
	}
	gid, _ := strconv.ParseInt(parts[3], 10, 64)
	if _, ok := m.organizerOnly(ctx, rt, i, parts[4]); !ok {
		return
	}
	showRejectModal(rt, i, gid, parts[4])
}

// deleteWithReason 拒稿：私信投稿人、删记录、同步书单、更新展示（TPB deleteSubmissionWithReason）。返回给主办人看的结果。
func (m *Module) deleteWithReason(ctx context.Context, rt *core.Runtime, c *Channel, gid int64, reason string) (string, error) {
	sub, sent, err := m.rejectOne(ctx, rt, c, gid, reason)
	if err != nil {
		return "", err
	}
	if sub == nil {
		return "❌ 未找到指定的投稿。", nil
	}
	notice := "已向投稿者发送退回通知"
	if !sent {
		notice = "私信没发出去（对方可能关了私信），请自行告知"
	}
	return fmt.Sprintf("✅ **投稿已拒稿退回**\n\n🆔 **投稿ID：** `%d`\n📝 **退回理由：** %s\n📨 **通知状态：** %s\n\n💡 **提示：** 请点击界面上的 🔄 刷新按钮来查看最新的投稿列表。",
		sub.ContestSubmissionID, reason, notice), nil
}

// rejectOne 拒一件投稿。返回被拒的投稿（找不到返回 nil）和私信有没有发出去。
func (m *Module) rejectOne(ctx context.Context, rt *core.Runtime, c *Channel, gid int64, reason string) (*Submission, bool, error) {
	st := m.store(rt)
	sub, err := st.Submission(ctx, gid)
	if err != nil {
		return nil, false, err
	}
	if sub == nil || sub.ContestChannelID != c.ChannelID {
		return nil, false, nil
	}
	if err := st.DeleteSubmission(ctx, gid); err != nil {
		return nil, false, err
	}
	sent := m.sendRejectionDM(rt, c, sub, reason) // 删成功了再通知
	m.forumAsync(rt, func(f *forumClient) error { return f.removeSubmission(sub) })
	m.refreshDisplays(ctx, rt, c)
	rt.Log.Info("赛事拒稿", "channel", c.ChannelID, "id", sub.ContestSubmissionID, "global", gid, "reason", reason)
	return sub, sent, nil
}

// listedSubs 稿件管理面板上现在列着的投稿编号（从面板自己的下拉菜单里取）。
func listedSubs(msg *discordgo.Message, ch string) []int64 {
	if msg == nil {
		return nil
	}
	var out []int64
	for _, c := range msg.Components {
		r, ok := c.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, x := range r.Components {
			if sel, ok := x.(*discordgo.SelectMenu); ok && sel.CustomID == idSelect+ch {
				for _, o := range sel.Options {
					if gid, err := strconv.ParseInt(o.Value, 10, 64); err == nil {
						out = append(out, gid)
					}
				}
			}
		}
	}
	return out
}

// rejectionEmbed 拒稿私信（TPB sendRejectionNotification）。
func rejectionEmbed(c *Channel, sub *Submission, reason string) *discordgo.MessageEmbed {
	title := c.ContestTitle
	if title == "" {
		title = "未知比赛"
	}
	reasonText := reason
	if reasonText == "" {
		reasonText = "无具体说明"
	}
	if reason == defaultRejectReason {
		reasonText = "主办人进行了直接拒稿操作，未提供具体理由"
	}
	return &discordgo.MessageEmbed{
		Title:       "📝 投稿拒稿退回通知",
		Description: fmt.Sprintf("您在 **%s** 中的投稿作品已被主办人拒稿退回。", title),
		Color:       0xFF6B6B,
		Fields: []*discordgo.MessageEmbedField{
			{Name: "🏆 比赛频道", Value: "<#" + sub.ContestChannelID + ">"},
			{Name: "🎨 投稿作品链接", Value: fmt.Sprintf("https://discord.com/channels/%s/%s", sub.ParsedInfo.GuildID, sub.ParsedInfo.ChannelID)},
			{Name: "🆔 投稿ID", Value: fmt.Sprintf("`%d`", sub.ContestSubmissionID), Inline: true},
			{Name: "📅 投稿时间", Value: fmt.Sprintf("<t:%d:f>", sub.submittedTime().Unix()), Inline: true},
			{Name: "📝 拒稿理由", Value: cut(reasonText, 1024)},
		},
		Footer:    &discordgo.MessageEmbedFooter{Text: "如有疑问，请联系比赛主办人 | 您的原作品不会受到任何影响"},
		Timestamp: nowStamp(),
	}
}

// sendRejectionDM 返回有没有发出去。
func (m *Module) sendRejectionDM(rt *core.Runtime, c *Channel, sub *Submission, reason string) bool {
	dm, err := rt.S.UserChannelCreate(sub.SubmitterID)
	if err == nil {
		_, err = rt.S.ChannelMessageSendEmbed(dm.ID, rejectionEmbed(c, sub, reason))
	}
	if err != nil {
		rt.Log.Info("拒稿通知没发出去（可能关了私信）", "user", sub.SubmitterID, "err", err)
	}
	return err == nil
}

// ---- 获奖 ----

func (m *Module) onAwardSet(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	if _, ok := m.organizerOnly(ctx, rt, i, ch); !ok {
		return
	}
	gid := m.selected(userID(i), ch)
	if gid == 0 {
		reply(rt, i, "❌ 请先从下拉菜单中选择要设置获奖的投稿作品，然后再点击设置获奖作品按钮。")
		return
	}
	showModal(rt, i, fmt.Sprintf("award_modal_%s_%d", ch, gid), "设置获奖作品",
		discordgo.TextInput{CustomID: "award_name", Label: "获得的奖项", Style: discordgo.TextInputShort, Required: true, MaxLength: 100,
			Placeholder: "例如：一等奖、最佳创意奖、特别奖等"},
		discordgo.TextInput{CustomID: "award_message", Label: "额外提示内容", Style: discordgo.TextInputParagraph, MaxLength: 500,
			Placeholder: "获奖感言、评语或其他补充信息（可选）"})
	m.sel.Delete(selKey(userID(i), ch))
}

// onAwardSubmit award_modal_<频道>_<全局编号>。
func (m *Module) onAwardSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, rest string) {
	ch, g, _ := strings.Cut(rest, "_")
	gid, _ := strconv.ParseInt(g, 10, 64)
	if _, ok := m.organizerOnly(ctx, rt, i, ch); !ok {
		return
	}
	deferEph(rt, i)
	v := modalValues(i)
	name, msg := strings.TrimSpace(v["award_name"]), strings.TrimSpace(v["award_message"])
	sub, err := m.store(rt).UpdateSubmission(ctx, gid, func(s *Submission) {
		s.AwardInfo = &Award{AwardName: name, AwardMessage: msg, AwardedAt: nowISO()}
	})
	if err != nil {
		editText(rt, i, "❌ 设置获奖作品时出现错误，请稍后重试。")
		return
	}
	if sub == nil || sub.ContestChannelID != ch {
		editText(rt, i, "❌ 找不到指定的投稿作品。")
		return
	}
	text := fmt.Sprintf("✅ **获奖作品设置成功！**\n\n🏆 **奖项：** %s\n📝 **作品：** %s\n🆔 **投稿ID：** `%d`", name, sub.WorkURL(), sub.ContestSubmissionID)
	if msg != "" {
		text += "\n💬 **备注：** " + msg
	}
	editText(rt, i, text)
}

func (m *Module) onAwardRemove(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	if _, ok := m.organizerOnly(ctx, rt, i, ch); !ok {
		return
	}
	gid := m.selected(userID(i), ch)
	if gid == 0 {
		reply(rt, i, "❌ 请先从下拉菜单中选择要移除获奖的投稿作品，然后再点击移除获奖作品按钮。")
		return
	}
	deferEph(rt, i)
	st := m.store(rt)
	sub, err := st.Submission(ctx, gid)
	if err != nil || sub == nil || sub.ContestChannelID != ch {
		editText(rt, i, "❌ 找不到指定的投稿作品。")
		return
	}
	if !sub.HasAward() {
		editText(rt, i, "❌ 该作品尚未设置获奖信息，无需移除。")
		return
	}
	old := sub.AwardInfo.AwardName
	if _, err := st.UpdateSubmission(ctx, gid, func(s *Submission) { s.AwardInfo = nil }); err != nil {
		editText(rt, i, "❌ 移除获奖信息失败。")
		return
	}
	editText(rt, i, fmt.Sprintf("✅ **获奖信息移除成功！**\n\n📝 **作品：** %s\n🆔 **投稿ID：** `%d`\n🏆 **已移除奖项：** %s", sub.WorkURL(), sub.ContestSubmissionID, old))
	m.sel.Delete(selKey(userID(i), ch))
}

func (m *Module) awarded(ctx context.Context, rt *core.Runtime, ch string) ([]*Submission, error) {
	subs, err := m.store(rt).Submissions(ctx, ch)
	if err != nil {
		return nil, err
	}
	var out []*Submission
	for _, s := range subs {
		if s.IsValid && s.HasAward() {
			out = append(out, s)
		}
	}
	return out, nil
}

// ---- 完赛：清单 → 确认 → 最终确认（不可逆） ----

func (m *Module) onFinish(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	if _, ok := m.organizerOnly(ctx, rt, i, ch); !ok {
		return
	}
	deferEph(rt, i)
	aw, err := m.awarded(ctx, rt, ch)
	if err != nil {
		editText(rt, i, "❌ 处理完赛时出现错误，请稍后重试。")
		return
	}
	e := &discordgo.MessageEmbed{Title: "🏁 确认完赛", Color: colorInfo, Timestamp: nowStamp()}
	if len(aw) == 0 {
		e.Description = "当前没有设置任何获奖作品。\n\n确认完赛后，将关闭投稿入口，但不会发布获奖清单。"
	} else {
		e.Description = cut("以下是当前设置的获奖作品清单：\n\n"+awardListText(aw, "   "), 4096)
	}
	edit(rt, i, "", []*discordgo.MessageEmbed{e}, []discordgo.MessageComponent{row(
		button("finish_contest_close_"+ch, "❌ 关闭清单", discordgo.SecondaryButton, false),
		button("finish_contest_confirm_"+ch, "✅ 确认完赛", discordgo.DangerButton, false),
	)})
}

func (m *Module) onFinishConfirm(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	if _, ok := m.organizerOnly(ctx, rt, i, ch); !ok {
		return
	}
	deferEph(rt, i)
	aw, err := m.awarded(ctx, rt, ch)
	if err != nil {
		editText(rt, i, "❌ 显示确认界面时出现错误，请稍后重试。")
		return
	}
	e := &discordgo.MessageEmbed{Title: "确认完赛", Color: 0xFF4444, Timestamp: nowStamp(),
		Description: fmt.Sprintf("完赛后投稿入口永久关闭，获奖清单公布并置顶，**不能撤回**。\n\n获奖作品：%d 个", len(aw))}
	edit(rt, i, "", []*discordgo.MessageEmbed{e}, []discordgo.MessageComponent{row(
		button("final_confirm_cancel_"+ch, "❌ 取消操作", discordgo.SecondaryButton, false),
		button("final_confirm_proceed_"+ch, "✅ 确认完赛", discordgo.DangerButton, false),
	)})
}

func (m *Module) onFinalCancel(rt *core.Runtime, i *discordgo.InteractionCreate) {
	updateMsg(rt, i, "", []*discordgo.MessageEmbed{{Title: "✅ 操作已取消",
		Description: "完赛操作已取消，比赛继续进行中。\n\n您可以继续管理投稿作品，或稍后再进行完赛操作。", Color: 0x00FF00, Timestamp: nowStamp()}})
}

func (m *Module) onFinalProceed(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, ch string) {
	if _, ok := m.organizerOnly(ctx, rt, i, ch); !ok {
		return
	}
	deferEph(rt, i)
	c, err := m.store(rt).UpdateChannel(ctx, ch, func(c *Channel) {
		now := nowISO()
		c.IsFinished, c.FinishedAt = true, &now
	})
	if err != nil || c == nil {
		editText(rt, i, "❌ 完赛处理时出现错误，请稍后重试。如果问题持续存在，请联系管理员。")
		return
	}
	aw, _ := m.awarded(ctx, rt, ch)
	m.closeSubmissionEntry(ctx, rt, c)
	if len(aw) > 0 {
		m.publishAwards(ctx, rt, c, aw)
	}
	pinned := ""
	if len(aw) > 0 {
		pinned = "• 📌 获奖清单已发布并置顶"
	}
	editText(rt, i, fmt.Sprintf("🎉 **比赛已成功完赛！**\n\n📊 **最终统计：**\n• 🏆 获奖作品数量：%d\n• 🚫 投稿入口已永久关闭\n%s\n• ⏰ 完赛时间：<t:%d:f>\n\n🎊 感谢所有参赛者的精彩参与！比赛圆满结束！",
		len(aw), pinned, time.Now().Unix()))
	rt.Log.Info("赛事完赛", "channel", ch, "awards", len(aw), "by", userID(i))
}

// closeSubmissionEntry 投稿入口变灰（TPB disableSubmissionEntry）。
func (m *Module) closeSubmissionEntry(ctx context.Context, rt *core.Runtime, c *Channel) {
	msg, err := rt.S.ChannelMessage(c.ChannelID, c.SubmissionEntry, discordgo.WithContext(ctx))
	if err != nil {
		rt.Log.Warn("禁用投稿入口失败", "channel", c.ChannelID, "err", err)
		return
	}
	e := &discordgo.MessageEmbed{}
	if len(msg.Embeds) > 0 {
		cp := *msg.Embeds[0]
		e = &cp
	}
	e.Title, e.Description, e.Color = "📝 作品投稿入口（已关闭）", "本次比赛已结束，投稿入口已关闭。\n\n感谢所有参赛者的参与！", 0x808080
	embeds := []*discordgo.MessageEmbed{e}
	comps := []discordgo.MessageComponent{row(button("contest_submit_disabled_"+c.ChannelID, "📝 投稿已结束", discordgo.SecondaryButton, true))}
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: c.ChannelID, ID: msg.ID, Embeds: &embeds, Components: &comps},
		discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("禁用投稿入口失败", "channel", c.ChannelID, "err", err)
	}
}

// publishAwards 发获奖清单并置顶（TPB publishAwardList）。
func (m *Module) publishAwards(ctx context.Context, rt *core.Runtime, c *Channel, aw []*Submission) {
	e := &discordgo.MessageEmbed{Title: "🏆 获奖作品清单", Color: colorInfo, Timestamp: nowStamp(),
		Description: cut("恭喜以下获奖作品和参赛者！\n\n"+awardListText(aw, "")+"感谢所有参赛者的精彩作品！", 4096)}
	msg, err := rt.S.ChannelMessageSendComplex(c.ChannelID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{e}, AllowedMentions: noMentions},
		discordgo.WithContext(ctx))
	if err != nil {
		rt.Log.Warn("发布获奖清单失败", "channel", c.ChannelID, "err", err)
		return
	}
	if err := rt.S.ChannelMessagePin(c.ChannelID, msg.ID, discordgo.WithContext(ctx)); err != nil {
		rt.Log.Warn("置顶获奖清单失败", "channel", c.ChannelID, "err", err)
	}
}
