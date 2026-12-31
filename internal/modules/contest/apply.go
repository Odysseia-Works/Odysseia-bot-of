package contest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// ---- 申请表单 ----

func applicationInputs(f FormData) []discordgo.TextInput {
	return []discordgo.TextInput{
		{CustomID: "contest_title", Label: "比赛标题", Style: discordgo.TextInputShort, Required: true, MaxLength: 50, Value: f.Title,
			Placeholder: "请输入简洁明了的比赛标题（最多50字符）"},
		{CustomID: "contest_theme", Label: "主题和参赛要求", Style: discordgo.TextInputParagraph, Required: true, MaxLength: 1500, Value: f.Theme,
			Placeholder: "详细描述比赛主题、参赛要求、作品格式等..."},
		{CustomID: "contest_duration", Label: "比赛持续时间", Style: discordgo.TextInputShort, Required: true, MaxLength: 20, Value: f.Duration,
			Placeholder: "例如：30天、2周、1个月等"},
		{CustomID: "contest_awards", Label: "奖项设置和评价标准", Style: discordgo.TextInputParagraph, Required: true, MaxLength: 1500, Value: f.Awards,
			Placeholder: "描述奖项设置、评价标准、评选方式等..."},
		{CustomID: "contest_notes", Label: "注意事项和其他补充", Style: discordgo.TextInputParagraph, MaxLength: 1000, Value: f.Notes,
			Placeholder: "其他需要说明的事项（可选）"},
	}
}

func formFrom(i *discordgo.InteractionCreate) FormData {
	v := modalValues(i)
	return FormData{Title: v["contest_title"], Theme: v["contest_theme"], Duration: v["contest_duration"], Awards: v["contest_awards"], Notes: v["contest_notes"]}
}

// trackOf 申请入口按钮：contest_application_<轨道> 或最早的 contest_application（用默认轨道）。
func trackOf(id string, st *Settings) string {
	if t, ok := strings.CutPrefix(id, "contest_application_"); ok {
		return t
	}
	if st != nil && st.DefaultTrackID != "" {
		return st.DefaultTrackID
	}
	return "default"
}

// applyCheck 申请入口和表单提交都要查：轨道在不在、有没有申请资格。
func (m *Module) applyCheck(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) (*Settings, string, string) {
	st, err := m.store(rt).Settings(ctx, i.GuildID)
	if err != nil {
		return nil, "", "❌ 出错了：" + err.Error()
	}
	track := trackOf(id, st)
	if st == nil || st.Tracks[track] == nil {
		return nil, "", fmt.Sprintf("❌ 赛事系统未配置完整或轨道 `%s` 不存在，请联系管理员设置。", track)
	}
	if !applyAllowed(subject(i).RoleIDs, st) {
		return nil, "", applyDeniedMessage(st.ApplicationPermissionRoles)
	}
	if ok, why := can(ctx, rt, i, kindApply); !ok {
		return nil, "", "❌ " + why
	}
	return st, track, ""
}

func (m *Module) onApplyButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	_, track, why := m.applyCheck(ctx, rt, i, id)
	if why != "" {
		reply(rt, i, why)
		return
	}
	showModal(rt, i, "contest_application_"+track, "赛事申请表单", applicationInputs(FormData{})...)
}

// reviewHint 审核帖里提示怎么审核（/赛事 审核，对应 TPB 的 /审核赛事申请）。
func reviewHint(id int64) string {
	return fmt.Sprintf("管理员可使用 `/赛事 审核 申请id:%d` 进行审核。", id)
}

func formBody(f FormData) string {
	notes := ""
	if f.Notes != "" {
		notes = "📋 **注意事项和其他补充**\n" + f.Notes + "\n\n"
	}
	return fmt.Sprintf("🏆 **比赛标题**\n%s\n\n📝 **主题和参赛要求**\n%s\n\n⏰ **比赛持续时间**\n%s\n\n🎖️ **奖项设置和评价标准**\n%s\n\n%s---\n\n",
		f.Title, f.Theme, f.Duration, f.Awards, notes)
}

func unixOf(iso string) int64 {
	t := parseISO(iso)
	if t.IsZero() {
		return time.Now().Unix()
	}
	return t.Unix()
}

// pendingContent 待审核的审核帖首楼。updated 表示是申请人改过之后的。
func pendingContent(a *Application, updated bool) string {
	head := fmt.Sprintf("👤 **申请人：** <@%s>\n📅 **申请时间：** <t:%d:f>\n🆔 **申请ID：** `%d`\n", a.ApplicantID, unixOf(a.CreatedAt), a.ID)
	if updated {
		head += fmt.Sprintf("🔄 **最后更新：** <t:%d:f>\n", time.Now().Unix())
	}
	return cut(head+"\n---\n\n"+formBody(a.FormData)+"⏳ **状态：** 等待审核\n\n"+reviewHint(a.ID), 2000)
}

var statusText = map[string][2]string{
	statusApproved:     {"✅", "审核通过"},
	statusRejected:     {"❌", "审核拒绝"},
	statusModification: {"⚠️", "需要修改"},
}

// reviewedContent 审核后的首楼；channelID 不空表示赛事频道已建好。
func reviewedContent(a *Application, channelID string) string {
	r := a.ReviewData
	if r == nil {
		r = &ReviewData{}
	}
	head := fmt.Sprintf("👤 **申请人：** <@%s>\n📅 **申请时间：** <t:%d:f>\n🆔 **申请ID：** `%d`\n👨‍💼 **审核员：** <@%s>\n📅 **审核时间：** <t:%d:f>\n",
		a.ApplicantID, unixOf(a.CreatedAt), a.ID, r.ReviewerID, unixOf(r.ReviewedAt))
	status := ""
	if channelID != "" {
		head += "🏆 **赛事频道：** <#" + channelID + ">\n"
		status = "🎉 **状态：** 赛事已开启\n\n"
	} else {
		s := statusText[r.Result]
		status = s[0] + " **状态：** " + s[1] + "\n\n"
	}
	reason := ""
	if r.Reason != "" {
		reason = "💬 **审核意见：** " + r.Reason + "\n\n"
	}
	return cut(head+"\n---\n\n"+formBody(a.FormData)+status+reason, 2000)
}

func editButtonRow(id int64) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{row(button(fmt.Sprintf("contest_edit_%d", id), "✏️ 编辑申请", discordgo.SecondaryButton, false))}
}

// maxOpenApplications 每人同时最多几个没审完的赛事申请。
const maxOpenApplications = 2

func (m *Module) onApplySubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	deferEph(rt, i)
	st, track, why := m.applyCheck(ctx, rt, i, id)
	if why != "" {
		editText(rt, i, why)
		return
	}
	t := st.Tracks[track]
	if t.ReviewForumID == "" {
		editText(rt, i, fmt.Sprintf("❌ 轨道 `%s` 未配置审批论坛，请联系管理员设置。", track))
		return
	}
	tagMap, err := ensureTags(ctx, rt, t.ReviewForumID)
	if err != nil {
		editText(rt, i, "❌ 无法访问审批论坛，请联系管理员检查设置。（"+core.ExplainError(err)+"）")
		return
	}
	store := m.store(rt)
	// 每人同时最多 maxOpenApplications 个没审完的申请（每提交一次就开一个审核帖、@ 一次审核组）
	if n, err := store.OpenApplications(ctx, i.GuildID, userID(i)); err != nil {
		editText(rt, i, "❌ 处理申请时出现错误："+err.Error()+"\n请稍后重试或联系管理员。")
		return
	} else if n >= maxOpenApplications {
		editText(rt, i, fmt.Sprintf("❌ 你已经有 %d 个申请在等审核，等审核完再提交新的；要改内容请到原来的审核帖里点「编辑申请」。", n))
		return
	}
	edit(rt, i, "⏳ 正在创建申请帖子...", nil, nil)
	now := nowISO()
	a := &Application{TrackID: track, ApplicantID: userID(i), GuildID: i.GuildID, Status: statusPending, FormData: formFrom(i),
		CreatedAt: now, UpdatedAt: now}
	if err := store.NewApplication(ctx, a); err != nil {
		editText(rt, i, "❌ 处理申请时出现错误："+err.Error()+"\n请稍后重试或联系管理员。")
		return
	}
	thread, err := rt.S.ForumThreadStartComplex(t.ReviewForumID, &discordgo.ThreadStart{Name: cut("【待审核】"+a.FormData.Title, 100),
		AppliedTags: []string{tagMap["PENDING"]}}, &discordgo.MessageSend{Content: pendingContent(a, false), Components: editButtonRow(a.ID),
		// 只 @ 申请人本人（正文是申请人自己填的，原来 Parse users 会让表单里写的 <@id> 也 @ 到人）
		AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{a.ApplicantID}}},
		discordgo.WithContext(ctx))
	if err != nil {
		_ = store.deleteApplication(ctx, a.ID)
		editText(rt, i, "❌ 处理申请时出现错误："+core.ExplainError(err)+"\n请稍后重试或联系管理员。")
		return
	}
	a.ThreadID = thread.ID
	if err := store.SaveApplication(ctx, a); err != nil {
		editText(rt, i, "❌ 处理申请时出现错误："+err.Error())
		return
	}
	if len(st.ApplicationNotifyRoles) > 0 {
		var ms []string
		for _, r := range st.ApplicationNotifyRoles {
			ms = append(ms, "<@&"+r+">")
		}
		if _, err := rt.S.ChannelMessageSendComplex(thread.ID, &discordgo.MessageSend{
			Content:         strings.Join(ms, " ") + fmt.Sprintf("\n📋 有新的赛事申请待审核，申请ID：`%d`", a.ID),
			AllowedMentions: &discordgo.MessageAllowedMentions{Roles: st.ApplicationNotifyRoles}}); err != nil {
			rt.Log.Warn("发送赛事申请通知失败", "err", err)
		}
	}
	name := t.Name
	if name == "" {
		name = track
	}
	editText(rt, i, fmt.Sprintf("✅ **申请提交成功！**\n\n📋 **申请ID：** `%d`\n🛤️ **轨道：** %s\n🔗 **审核帖子：** https://discord.com/channels/%s/%s\n\n您的申请已提交到审核论坛，请等待管理员审核。您可以在审核帖子中编辑申请内容。",
		a.ID, name, i.GuildID, thread.ID))
	rt.Log.Info("赛事申请", "id", a.ID, "track", track, "thread", thread.ID, "user", a.ApplicantID)
}

func parseAppID(s string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n
}

// ---- 申请人编辑 ----

func (m *Module) onEditButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, idStr string) {
	a, err := m.store(rt).Application(ctx, parseAppID(idStr))
	if err != nil || a == nil {
		reply(rt, i, "❌ 找不到对应的申请记录。")
		return
	}
	if a.ApplicantID != userID(i) {
		reply(rt, i, "❌ 只有申请人可以编辑申请内容。")
		return
	}
	if a.Status != statusPending && a.Status != statusModification {
		reply(rt, i, "❌ 当前申请状态不允许编辑。")
		return
	}
	showModal(rt, i, "contest_edit_application", "编辑赛事申请", applicationInputs(a.FormData)...)
}

// onEditSubmit 编辑表单（TPB 按所在帖子找申请）。
func (m *Module) onEditSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	deferEph(rt, i)
	st := m.store(rt)
	a, err := st.ApplicationByThread(ctx, i.ChannelID)
	if err != nil || a == nil {
		editText(rt, i, "❌ 无法确定申请ID，请重新尝试。")
		return
	}
	if a.ApplicantID != userID(i) {
		editText(rt, i, "❌ 只有申请人可以编辑申请内容。")
		return
	}
	if a.Status != statusPending && a.Status != statusModification {
		editText(rt, i, "❌ 当前申请状态不允许编辑。")
		return
	}
	original := a.Status
	a.FormData, a.Status, a.UpdatedAt = formFrom(i), statusPending, nowISO()
	if err := st.SaveApplication(ctx, a); err != nil {
		editText(rt, i, "❌ 更新申请时出现错误："+err.Error())
		return
	}
	edit(rt, i, "⏳ 正在更新申请内容...", nil, nil)
	content := pendingContent(a, true)
	comps := editButtonRow(a.ID)
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: a.ThreadID, ID: a.ThreadID, Content: &content, Components: &comps,
		AllowedMentions: noMentions}, discordgo.WithContext(ctx)); err != nil {
		editText(rt, i, "❌ 更新申请时出现错误："+core.ExplainError(err))
		return
	}
	if th, err := rt.S.Channel(a.ThreadID, discordgo.WithContext(ctx)); err == nil {
		if name := cut("【待审核】"+a.FormData.Title, 100); th.Name != name {
			_, _ = rt.S.ChannelEdit(th.ID, &discordgo.ChannelEdit{Name: name}, discordgo.WithContext(ctx))
		}
		status := "PENDING"
		if original == statusModification {
			status = "PENDING_RECHECK"
		}
		if err := setThreadStatus(ctx, rt, th, status); err != nil {
			rt.Log.Warn("更新审核帖标签失败", "err", err)
		}
	}
	editText(rt, i, "✅ 申请内容已成功更新！")
}

// ---- 审核（/赛事 审核，TPB 的 /审核赛事申请） ----

func (m *Module) review(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id int64, result, reason string) {
	st := m.store(rt)
	settings, _ := st.Settings(ctx, i.GuildID)
	if !isReviewer(ctx, rt, i, settings) {
		reply(rt, i, msgReviewDenied)
		return
	}
	deferEph(rt, i)
	a, err := st.Application(ctx, id)
	if err != nil || a == nil {
		editText(rt, i, fmt.Sprintf("❌ 找不到申请ID为 `%d` 的申请。", id))
		return
	}
	if a.Status == statusApproved && result == statusApproved {
		editText(rt, i, fmt.Sprintf("❌ 申请ID `%d` 已经审核通过了。", id))
		return
	}
	if a.Status == statusRejected && result == statusRejected {
		editText(rt, i, fmt.Sprintf("❌ 申请ID `%d` 已经被拒绝了。", id))
		return
	}
	a.Status, a.UpdatedAt = result, nowISO()
	a.ReviewData = &ReviewData{ReviewerID: userID(i), Result: result, Reason: reason, ReviewedAt: a.UpdatedAt}
	if err := st.SaveApplication(ctx, a); err != nil {
		editText(rt, i, "❌ 处理审核时出现错误："+err.Error())
		return
	}
	msgs := map[string]string{
		statusApproved:     fmt.Sprintf("✅ 申请ID `%d` 已审核通过！申请人现在可以确认建立赛事频道了。", id),
		statusRejected:     fmt.Sprintf("❌ 申请ID `%d` 已被拒绝。", id),
		statusModification: fmt.Sprintf("⚠️ 申请ID `%d` 需要修改。", id),
	}
	if reason != "" && result == statusRejected {
		msgs[result] += "\n**拒绝原因：** " + reason
	}
	if result == statusModification {
		if reason != "" {
			msgs[result] += "\n**修改要求：** " + reason
		}
		msgs[result] += "\n申请人可以继续编辑申请内容。"
	}
	edit(rt, i, "⏳ 正在更新审核帖子...", nil, nil)
	done := msgs[result]
	err = m.updateReviewThread(ctx, rt, a)
	switch {
	case errors.Is(err, errThreadGone): // 私信会叫人去审核帖点按钮，帖子没了就不发
		done += "\n\n⚠️ 审核结果已保存，但审核帖子已经被删了，申请人点不到后面的按钮，也没有给TA发私信。请直接联系申请人重新提交。"
	case err != nil:
		rt.Log.Warn("更新审核帖失败", "id", id, "err", err)
		done += "\n\n⚠️ 审核结果已保存，但审核帖子没更新成功，申请人可能看不到后面的按钮。请先把结果改成「需要修改」，再重新审核一次。"
		m.sendReviewDM(rt, a)
	default:
		m.sendReviewDM(rt, a)
	}
	editText(rt, i, done)
	rt.Log.Info("赛事申请审核", "id", id, "result", result, "by", userID(i))
}

// errThreadGone 审核帖已经被删了。
var errThreadGone = errors.New("审核帖已经被删了")

func (m *Module) updateReviewThread(ctx context.Context, rt *core.Runtime, a *Application) error {
	th, err := rt.S.Channel(a.ThreadID, discordgo.WithContext(ctx))
	if err != nil {
		if core.IsNotFound(err) {
			return errThreadGone // 审核帖已经删了，结果照样保存
		}
		return err
	}
	// 归档了的帖子改不了消息（「确认建立频道」按钮就出不来），先解除归档
	if th.ThreadMetadata != nil && th.ThreadMetadata.Archived {
		no := false
		if _, err := rt.S.ChannelEditComplex(th.ID, &discordgo.ChannelEdit{Archived: &no}, discordgo.WithContext(ctx)); err != nil {
			return err
		}
	}
	content := reviewedContent(a, "")
	var comps []discordgo.MessageComponent
	switch a.ReviewData.Result {
	case statusApproved:
		comps = []discordgo.MessageComponent{row(
			button(fmt.Sprintf("contest_confirm_%d", a.ID), "✅ 确认建立频道", discordgo.SuccessButton, false),
			button(fmt.Sprintf("contest_cancel_%d", a.ID), "❌ 撤销办理", discordgo.DangerButton, false))}
	case statusModification:
		comps = editButtonRow(a.ID)
	default:
		comps = []discordgo.MessageComponent{}
	}
	if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: th.ID, ID: th.ID, Content: &content, Components: &comps,
		AllowedMentions: noMentions}, discordgo.WithContext(ctx)); err != nil {
		return err
	}
	if err := setThreadStatus(ctx, rt, th, tagStatusOf(a.ReviewData.Result)); err != nil {
		rt.Log.Warn("更新审核帖标签失败", "err", err)
	}
	switch a.ReviewData.Result {
	case statusApproved:
		_, _ = rt.S.ChannelEdit(th.ID, &discordgo.ChannelEdit{Name: cut("【已通过】"+a.FormData.Title, 100)}, discordgo.WithContext(ctx))
	case statusRejected:
		_, _ = rt.S.ChannelEdit(th.ID, &discordgo.ChannelEdit{Name: cut("【未通过】"+a.FormData.Title, 100)}, discordgo.WithContext(ctx))
	}
	if _, err := rt.S.ChannelMessageSendComplex(th.ID, &discordgo.MessageSend{Content: reviewHistory(a),
		AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{a.ApplicantID}}}); err != nil {
		rt.Log.Warn("发送审核记录失败", "err", err)
	}
	return nil
}

// reviewHistory 审核记录消息（TPB postReviewHistoryMessage）。
func reviewHistory(a *Application) string {
	r := a.ReviewData
	cfg := map[string][2]string{
		statusApproved:     {"✅ **审核结果：** 审核通过", "💡 申请人现在可以点击上方的 **\"✅ 确认建立频道\"** 按钮来创建赛事频道。"},
		statusRejected:     {"❌ **审核结果：** 审核拒绝", "📝 如有疑问，申请人可以联系审核员了解详细情况。"},
		statusModification: {"⚠️ **审核结果：** 需要修改", "💡 申请人可以点击上方的 **\"✏️ 编辑申请\"** 按钮进行修改。修改后将进入再次审核流程。"},
	}
	c, ok := cfg[r.Result]
	if !ok {
		c = cfg[statusModification]
	}
	reason := r.Reason
	if reason == "" {
		reason = "无具体意见"
	}
	return cut(fmt.Sprintf("<@%s> 您的赛事申请已被审核！\n## 📋 审核记录       \n👨‍💼 **审核员：** <@%s>\n📅 **审核时间：** <t:%d:f>\n%s\n\n💬 **审核意见：**\n%s\n---\n%s",
		a.ApplicantID, r.ReviewerID, unixOf(r.ReviewedAt), c[0], reason, c[1]), 2000)
}

func (m *Module) dmEmbed(rt *core.Runtime, user string, e *discordgo.MessageEmbed) {
	dm, err := rt.S.UserChannelCreate(user)
	if err == nil {
		_, err = rt.S.ChannelMessageSendEmbed(dm.ID, e)
	}
	if err != nil {
		rt.Log.Info("赛事私信没发出去", "user", user, "err", err)
	}
}

// sendReviewDM 审核结果私信（TPB sendReviewNotification）。
func (m *Module) sendReviewDM(rt *core.Runtime, a *Application) {
	r := a.ReviewData
	s := statusText[r.Result]
	color := 0xFFA500
	desc := "📝 您的赛事申请需要修改。\n\n请前往审核帖子点击 **\"✏️ 编辑申请\"** 按钮进行修改。"
	switch r.Result {
	case statusApproved:
		color, desc = 0x00FF00, "🎉 恭喜！您的赛事申请已通过审核。\n\n请前往审核帖子点击 **\"✅ 确认建立频道\"** 按钮来创建赛事频道。"
	case statusRejected:
		color, desc = 0xFF0000, "😔 很抱歉，您的赛事申请未通过审核。\n\n如有疑问，请联系管理员或重新提交申请。"
	}
	e := &discordgo.MessageEmbed{Title: s[0] + " 赛事申请" + s[1], Color: color, Description: desc, Timestamp: nowStamp(),
		Fields: []*discordgo.MessageEmbedField{
			{Name: "📋 审核帖子", Value: fmt.Sprintf("[点击查看审核详情](https://discord.com/channels/%s/%s)", a.GuildID, a.ThreadID)},
			{Name: "🆔 申请ID", Value: fmt.Sprintf("`%d`", a.ID), Inline: true},
			{Name: "👨‍💼 审核员", Value: "<@" + r.ReviewerID + ">", Inline: true},
			{Name: "📅 审核时间", Value: fmt.Sprintf("<t:%d:f>", unixOf(r.ReviewedAt)), Inline: true},
		}}
	if r.Reason != "" {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "💬 审核意见", Value: cut(r.Reason, 1024)})
	}
	m.dmEmbed(rt, a.ApplicantID, e)
}

// ---- 撤销办理 ----

func (m *Module) onCancelApplication(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, idStr string) {
	deferEph(rt, i)
	st := m.store(rt)
	id := parseAppID(idStr)
	a, err := st.Application(ctx, id)
	if err != nil || a == nil {
		editText(rt, i, "❌ 找不到对应的申请记录。")
		return
	}
	if a.ApplicantID != userID(i) {
		editText(rt, i, "❌ 只有申请人可以撤销办理。")
		return
	}
	// 和申请时一样过能力表和暂停开关
	if ok, why := can(ctx, rt, i, kindApply); !ok {
		editText(rt, i, "❌ "+why)
		return
	}
	if a.Status != statusApproved {
		editText(rt, i, "❌ 只有已通过的申请可以撤销办理。")
		return
	}
	a.Status, a.UpdatedAt = statusCancelled, nowISO()
	if err := st.SaveApplication(ctx, a); err != nil {
		editText(rt, i, "❌ 撤销申请时出现错误："+err.Error())
		return
	}
	if th, err := rt.S.Channel(a.ThreadID, discordgo.WithContext(ctx)); err == nil {
		comps := []discordgo.MessageComponent{row(button(fmt.Sprintf("contest_cancelled_%d", a.ID), "❌ 已撤销", discordgo.SecondaryButton, true))}
		_, _ = rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: th.ID, ID: th.ID, Components: &comps}, discordgo.WithContext(ctx))
		if err := setThreadStatus(ctx, rt, th, "CANCELLED"); err != nil {
			rt.Log.Warn("更新审核帖标签失败", "err", err)
		}
	}
	editText(rt, i, fmt.Sprintf("✅ 申请ID `%d` 已撤销办理。", id))
}

// ---- 确认建立频道 ----

// confirmableApp 申请人本人、申请已通过（TPB 不查状态，这里加上，免得建好频道后再点又建一个）。
func (m *Module) confirmableApp(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id int64) (*Application, string) {
	a, err := m.store(rt).Application(ctx, id)
	if err != nil || a == nil {
		return nil, "❌ 找不到对应的申请记录。"
	}
	if a.ApplicantID != userID(i) {
		return nil, "❌ 只有申请人才能确认建立频道。"
	}
	if a.Status != statusApproved {
		if a.Status == statusCompleted && a.ContestChannelID != "" {
			return nil, "❌ 这个申请已经建好赛事频道了：<#" + a.ContestChannelID + ">"
		}
		return nil, "❌ 只有已通过的申请可以建立频道。"
	}
	return a, ""
}

func (m *Module) onConfirmButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, idStr string) {
	a, why := m.confirmableApp(ctx, rt, i, parseAppID(idStr))
	if why != "" {
		reply(rt, i, why)
		return
	}
	st, _ := m.store(rt).Settings(ctx, i.GuildID)
	var ext []string
	show := false
	if st != nil {
		ext, show = st.AllowedExternalServers, st.AllowExternalSubmissionOptIn
	}
	embed, comps := confirmSelection(a, ext, show)
	replyEmbeds(rt, i, []*discordgo.MessageEmbed{embed}, comps)
}

// confirmSelection 「🏗️ 确认建立赛事频道」（TPB createConfirmChannelSelection）。
func confirmSelection(a *Application, ext []string, showSelect bool) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	desc := fmt.Sprintf("**赛事名称：** %s\n\n管理员已关闭外部投稿开关，此比赛默认仅允许本服务器投稿。\n请点击下方按钮继续设置频道详情。", a.FormData.Title)
	if showSelect {
		desc = fmt.Sprintf("**赛事名称：** %s\n\n请先选择是否允许外部服务器投稿，然后点击确认按钮继续设置频道详情。", a.FormData.Title)
	}
	e := &discordgo.MessageEmbed{Title: "🏗️ 确认建立赛事频道", Description: desc, Color: 0x4CAF50, Timestamp: nowStamp()}
	var comps []discordgo.MessageComponent
	proceed := button(fmt.Sprintf("proceed_channel_creation_%d_false", a.ID), "📝 继续设置频道详情", discordgo.PrimaryButton, false)
	if showSelect {
		yes := "允许外部服务器投稿（需要管理员配置）"
		if len(ext) > 0 {
			yes = fmt.Sprintf("允许 %d 个外部服务器投稿", len(ext))
		}
		comps = append(comps, row(discordgo.SelectMenu{CustomID: fmt.Sprintf("external_server_select_%d", a.ID), Placeholder: "选择是否允许外部服务器投稿",
			Options: []discordgo.SelectMenuOption{
				{Label: "否 - 仅允许本服务器投稿", Description: "只有本服务器的链接可以投稿", Value: "no", Emoji: &discordgo.ComponentEmoji{Name: "🏠"}},
				{Label: "是 - 允许外部服务器投稿", Description: yes, Value: "yes", Emoji: &discordgo.ComponentEmoji{Name: "🌐"}},
			}}))
		proceed = button(fmt.Sprintf("proceed_channel_creation_%d", a.ID), "📝 继续设置频道详情", discordgo.PrimaryButton, true)
	}
	comps = append(comps, row(proceed, button(fmt.Sprintf("cancel_channel_creation_%d", a.ID), "❌ 取消", discordgo.SecondaryButton, false)))
	return e, comps
}

// onExternalSelect 选了是否允许外部投稿：把选择记进「继续」按钮的 ID，并启用它。
func (m *Module) onExternalSelect(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, idStr string) {
	a, why := m.confirmableApp(ctx, rt, i, parseAppID(idStr))
	if why != "" {
		reply(rt, i, why)
		return
	}
	vals := i.MessageComponentData().Values
	allow := len(vals) > 0 && vals[0] == "yes"
	embed, comps := confirmSelection(a, nil, true)
	sel := "否 - 仅允许本服务器投稿"
	if allow {
		sel = "是 - 允许外部服务器投稿"
	}
	embed.Description = fmt.Sprintf("**赛事名称：** %s\n\n✅ **外部服务器投稿：** %s\n\n请点击下方按钮继续设置频道详情。", a.FormData.Title, sel)
	comps[1] = row(button(fmt.Sprintf("proceed_channel_creation_%d_%t", a.ID, allow), "📝 继续设置频道详情", discordgo.PrimaryButton, false),
		button(fmt.Sprintf("cancel_channel_creation_%d", a.ID), "❌ 取消", discordgo.SecondaryButton, false))
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{embed}, Components: comps}}); err != nil {
		rt.Log.Warn("更新建频道选择失败", "err", err)
	}
}

// splitIDFlag "<申请编号>_<true|false>"（布尔段可以没有）。
func splitIDFlag(s string) (int64, bool) {
	id, flag, _ := strings.Cut(s, "_")
	return parseAppID(id), flag == "true"
}

// defaultChannelContent 赛事频道首条消息的默认内容（TPB buildDefaultChannelContent）。
func defaultChannelContent(f FormData, external bool) string {
	ext := ""
	if external {
		ext = "🌐 **外部服务器投稿：** 已启用\n\n"
	}
	notes := ""
	if f.Notes != "" {
		notes = "📋 **注意事项**\n" + f.Notes + "\n\n"
	}
	return fmt.Sprintf("%s🏆 **%s**\n\n📝 **主题和参赛要求**\n%s\n\n⏰ **比赛持续时间**\n%s\n\n🎖️ **奖项设置和评价标准**\n%s\n\n%s---\n\n欢迎参加本次比赛！请在下方投稿入口提交您的作品。",
		ext, f.Title, f.Theme, f.Duration, f.Awards, notes)
}

func (m *Module) onProceed(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, rest string) {
	id, allow := splitIDFlag(rest)
	a, why := m.confirmableApp(ctx, rt, i, id)
	if why != "" {
		reply(rt, i, why)
		return
	}
	showModal(rt, i, fmt.Sprintf("contest_confirm_channel_%d_%t", a.ID, allow), "确认建立赛事频道",
		discordgo.TextInput{CustomID: "channel_name", Label: "频道名称", Style: discordgo.TextInputShort, Required: true, MaxLength: 100,
			Value: cut(a.FormData.Title, 100), Placeholder: "赛事频道的名称"},
		discordgo.TextInput{CustomID: "channel_content", Label: "首条消息内容", Style: discordgo.TextInputParagraph, Required: true, MaxLength: 4000,
			Value: cut(defaultChannelContent(a.FormData, allow), 4000), Placeholder: "赛事频道首条消息的内容，将显示赛事详情"})
}

func (m *Module) onConfirmChannelSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, rest string) {
	deferEph(rt, i)
	id, allow := splitIDFlag(rest)
	a, why := m.confirmableApp(ctx, rt, i, id)
	if why != "" {
		editText(rt, i, strings.Replace(why, "才能", "可以", 1))
		return
	}
	if ok, why := can(ctx, rt, i, kindApply); !ok {
		editText(rt, i, "❌ "+why)
		return
	}
	v := modalValues(i)
	name, content := strings.TrimSpace(v["channel_name"]), strings.TrimSpace(v["channel_content"])
	edit(rt, i, "⏳ 正在创建赛事频道...", nil, nil)
	ch, err := m.createContestChannel(ctx, rt, i, a, name, content, allow)
	if err != nil {
		editText(rt, i, "❌ 创建赛事频道时出现错误："+core.ExplainError(err))
		return
	}
	st := m.store(rt)
	a.Status, a.ContestChannelID, a.AllowExternalServers, a.CompletedAt = statusCompleted, ch.ID, allow, nowISO()
	if err := st.SaveApplication(ctx, a); err != nil {
		rt.Log.Warn("保存申请状态失败", "id", a.ID, "err", err)
	}
	if th, err := rt.S.Channel(a.ThreadID, discordgo.WithContext(ctx)); err == nil {
		text := reviewedContent(a, ch.ID)
		comps := []discordgo.MessageComponent{row(button(fmt.Sprintf("contest_opened_%d", a.ID), "🎉 赛事已开启", discordgo.SuccessButton, true))}
		if _, err := rt.S.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: th.ID, ID: th.ID, Content: &text, Components: &comps,
			AllowedMentions: noMentions}, discordgo.WithContext(ctx)); err != nil {
			rt.Log.Warn("更新审核帖失败", "err", err)
		}
		if err := setThreadStatus(ctx, rt, th, "CHANNEL_CREATED"); err != nil {
			rt.Log.Warn("更新审核帖标签失败", "err", err)
		}
	}
	m.dmEmbed(rt, a.ApplicantID, &discordgo.MessageEmbed{Title: "🎉 赛事频道创建成功！", Description: "您的赛事频道已成功创建，现在可以开始管理比赛了！",
		Color: 0x00FF00, Timestamp: nowStamp(), Fields: []*discordgo.MessageEmbedField{
			{Name: "📋 审核帖子", Value: fmt.Sprintf("[点击查看审核详情](https://discord.com/channels/%s/%s)", a.GuildID, a.ThreadID)},
			{Name: "📍 频道位置", Value: "<#" + ch.ID + ">", Inline: true},
			{Name: "🔗 直达链接", Value: fmt.Sprintf("[点击前往](https://discord.com/channels/%s/%s)", a.GuildID, ch.ID), Inline: true},
			{Name: "🆔 申请ID", Value: fmt.Sprintf("`%d`", a.ID), Inline: true},
			{Name: "📋 接下来您可以：", Value: "• 使用 `/赛事 更新信息` 修改赛事详情\n• 使用 `/赛事 更新标题` 修改频道名称\n• 查看参赛者的投稿作品\n• 管理赛事进程"},
		}})
	ext := ""
	if allow {
		ext = "\n🌐 **外部服务器投稿：** 已启用"
	}
	editText(rt, i, fmt.Sprintf("✅ **赛事频道创建成功！**\n\n📍 **频道：** <#%s>\n🏷️ **名称：** %s%s\n\n赛事频道已准备就绪，参赛者现在可以开始投稿了！", ch.ID, name, ext))
	rt.Log.Info("赛事频道已创建", "application", a.ID, "channel", ch.ID, "external", allow)
}

func memberName(m *discordgo.Member) string {
	if m == nil {
		return "未知"
	}
	if m.Nick != "" {
		return m.Nick
	}
	if m.User != nil {
		if m.User.GlobalName != "" {
			return m.User.GlobalName
		}
		return m.User.Username
	}
	return "未知"
}

// 申请人在赛事频道里的权限（TPB 一样）
const organizerAllow = discordgo.PermissionManageChannels | discordgo.PermissionManageMessages | discordgo.PermissionManageThreads |
	discordgo.PermissionSendMessages | discordgo.PermissionViewChannel | discordgo.PermissionEmbedLinks | discordgo.PermissionAttachFiles |
	discordgo.PermissionUseExternalEmojis

// createContestChannel 在轨道的赛事分类下建频道（年龄限制、同步分类权限、给申请人管理权限），发三条消息并置顶，存记录。
func (m *Module) createContestChannel(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, a *Application, name, content string, allow bool) (*discordgo.Channel, error) {
	st := m.store(rt)
	settings, err := st.Settings(ctx, i.GuildID)
	if err != nil {
		return nil, err
	}
	track := a.TrackID
	if track == "" && settings != nil {
		track = settings.DefaultTrackID
	}
	if settings == nil || settings.Tracks[track] == nil {
		return nil, fmt.Errorf("轨道 %s 未配置或不存在", track)
	}
	catID := settings.Tracks[track].ContestCategoryID
	if catID == "" {
		return nil, fmt.Errorf("轨道 %s 未设置赛事分类，无法创建频道", track)
	}
	cat, err := rt.S.Channel(catID, discordgo.WithContext(ctx))
	if err != nil || cat.Type != discordgo.ChannelTypeGuildCategory {
		return nil, fmt.Errorf("指定的赛事分类不存在或类型错误")
	}
	applicant, _ := rt.Member(ctx, i.GuildID, a.ApplicantID)
	topic := fmt.Sprintf("🏆 %s | 主办: %s", a.FormData.Title, memberName(applicant))
	if allow {
		topic += " | 允许外部服务器投稿"
	}
	overwrites := append([]*discordgo.PermissionOverwrite{}, cat.PermissionOverwrites...)
	overwrites = append(overwrites, &discordgo.PermissionOverwrite{ID: a.ApplicantID, Type: discordgo.PermissionOverwriteTypeMember, Allow: organizerAllow})
	ch, err := rt.S.GuildChannelCreateComplex(i.GuildID, discordgo.GuildChannelCreateData{Name: name, Type: discordgo.ChannelTypeGuildText,
		ParentID: cat.ID, NSFW: true, Topic: cut(topic, 1024), PermissionOverwrites: overwrites}, discordgo.WithContext(ctx),
		core.AuditReason(fmt.Sprintf("赛事申请 %d 确认建立频道", a.ID)))
	if err != nil {
		return nil, err
	}
	footer := &discordgo.MessageEmbedFooter{Text: "申请人: " + memberName(applicant)}
	if applicant != nil {
		footer.IconURL = applicant.AvatarURL("")
	}
	info, err := rt.S.ChannelMessageSendComplex(ch.ID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{{Title: cut("🏆 "+a.FormData.Title, 256),
		Description: cut(content, 4096), Color: colorInfo, Footer: footer, Timestamp: nowStamp()}}})
	if err != nil {
		return ch, err
	}
	entryEmbed, entryComps := submissionEntry(ch.ID, allow)
	entry, err := rt.S.ChannelMessageSendComplex(ch.ID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{entryEmbed}, Components: entryComps})
	if err != nil {
		return ch, err
	}
	disp, err := rt.S.ChannelMessageSendComplex(ch.ID, &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{{Title: "🎨 参赛作品展示",
		Description: "暂无投稿作品\n\n快来成为第一个投稿的参赛者吧！", Color: colorDisplay, Footer: &discordgo.MessageEmbedFooter{Text: "第 1 页 | 共 0 个作品"}}}})
	if err != nil {
		return ch, err
	}
	for _, id := range []string{info.ID, entry.ID, disp.ID} {
		if err := rt.S.ChannelMessagePin(ch.ID, id); err != nil {
			rt.Log.Warn("标注赛事消息失败", "channel", ch.ID, "err", err)
		}
	}
	c := &Channel{ChannelID: ch.ID, TrackID: track, ApplicationID: a.ID, ApplicantID: a.ApplicantID, GuildID: i.GuildID,
		ContestTitle: a.FormData.Title, ContestTheme: a.FormData.Theme, ContestInfo: info.ID, SubmissionEntry: entry.ID, DisplayMessage: disp.ID,
		CurrentPage: 1, ItemsPerPage: settings.ItemsPerPage, Submissions: []int64{}, AllowExternalServers: allow, CreatedAt: nowISO()}
	if err := st.SaveChannel(ctx, c); err != nil {
		return ch, err
	}
	m.forumAsync(rt, func(f *forumClient) error { return f.createTournament(f.ctx, m, rt, c) })
	return ch, nil
}
