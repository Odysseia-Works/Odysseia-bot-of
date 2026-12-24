package verify

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// 成员这边的答题流程：在验证面板点「开始答题」→ 只有自己看得到的答题卡，
// 一题一页，单选点字母、多选点字母切换、填空点「写答案」弹表单，上一道/下一道，最后一题「交卷」。
// 答题进度存在数据库里（verify_sessions），bot 重启后答题卡上的按钮照样能用。

const (
	// 面板按钮沿用 Main 的 custom_id
	btnStartZH = "verify:start_quiz:zh_cn"
	btnStartEN = "verify:start_quiz:en_us"
	btnStatus  = "verify:check_status"

	quizPrefix  = "verify:q:"  // verify:q:<sid>:<op>[:<arg>]
	modalPrefix = "verify:qf:" // verify:qf:<sid>
	fieldAnswer = "answer"

	opChoice = "c"
	opMulti  = "m"
	opFill   = "f"
	opPrev   = "p"
	opNext   = "n"
	opSubmit = "s"

	colorBlue   = 0x3498DB
	colorGreen  = 0x2ECC71
	colorRed    = 0xE74C3C
	colorOrange = 0xE67E22
	colorGold   = 0xF1C40F
)

func quizID(sid, op, arg string) string {
	id := quizPrefix + sid + ":" + op
	if arg != "" {
		id += ":" + arg
	}
	return id
}

// parseQuizID 拆 verify:q:<sid>:<op>[:<arg>]。
func parseQuizID(id string) (sid, op, arg string, ok bool) {
	rest, found := strings.CutPrefix(id, quizPrefix)
	if !found {
		return "", "", "", false
	}
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", false
	}
	if len(parts) == 3 {
		arg = parts[2]
	}
	return parts[0], parts[1], arg, true
}

// renderQuiz 画出答题卡：当前这道题和下面的按钮。
func renderQuiz(s *session) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	n, cur, lang := len(s.Questions), s.Current, s.Lang
	q := s.Questions[cur]
	t := q.Text(lang)
	e := &discordgo.MessageEmbed{
		Title: tr(lang, fmt.Sprintf("🎯 入群答题 (%d/%d)", cur+1, n), fmt.Sprintf("🎯 Entry Quiz (%d/%d)", cur+1, n)),
		Color: colorBlue,
	}
	text := t.Question
	if strings.TrimSpace(text) == "" {
		text = "这道题没读出来"
	}
	e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "📝 问题", Value: text})
	if q.QType() != config.QFill && len(t.Choices) > 0 {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "📋 可选", Value: strings.Join(t.Choices, "\n")})
	}
	if a := s.Answers[cur]; a != nil {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "✅ 你的答案", Value: tr(lang, "现在选的是："+*a, "Your answer: "+*a)})
	}
	e.Footer = &discordgo.MessageEmbedFooter{Text: tr(lang, fmt.Sprintf("第 %d 题，共 %d 题", cur+1, n), fmt.Sprintf("Progress: %d/%d", cur+1, n))}

	var rows []discordgo.MessageComponent
	var row []discordgo.MessageComponent
	flush := func() {
		if len(row) > 0 {
			rows = append(rows, discordgo.ActionsRow{Components: row})
			row = nil
		}
	}
	cur0 := ""
	if a := s.Answers[cur]; a != nil {
		cur0 = *a
	}
	switch q.QType() {
	case config.QSingle, config.QMultiple:
		for _, c := range t.Choices {
			id := config.ChoiceID(c)
			selected, op := cur0 == id, opChoice
			if q.QType() == config.QMultiple {
				selected, op = strings.Contains(cur0, id), opMulti
			}
			style := discordgo.SecondaryButton
			if selected {
				style = discordgo.SuccessButton
			}
			if len(row) == 5 {
				flush()
			}
			row = append(row, discordgo.Button{Label: id, Style: style, CustomID: quizID(s.SID, op, id)})
		}
	case config.QFill:
		row = append(row, discordgo.Button{Label: tr(lang, "写答案", "Type Answer"), Style: discordgo.PrimaryButton, CustomID: quizID(s.SID, opFill, "")})
	}
	flush()
	if cur > 0 {
		row = append(row, discordgo.Button{Label: tr(lang, "⬅️ 上一道", "⬅️ Back"), Style: discordgo.SecondaryButton, CustomID: quizID(s.SID, opPrev, "")})
	}
	if cur < n-1 {
		row = append(row, discordgo.Button{Label: tr(lang, "下一道 ➡️", "Next ➡️"), Style: discordgo.SecondaryButton, CustomID: quizID(s.SID, opNext, "")})
	} else {
		row = append(row, discordgo.Button{Label: tr(lang, "✅ 交卷", "✅ Submit"), Style: discordgo.SuccessButton, CustomID: quizID(s.SID, opSubmit, "")})
	}
	flush()
	return e, rows
}

func expiredEmbed() *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{Title: "❌ 这张答题卡过期了", Description: "超时了，或者你又开了一份新的。回到面板重新开始吧。", Color: colorRed}
}

func pausedText(lang string) string {
	return tr(lang, "❌ bot 暂停中，现在答不了题，过一会儿再来。", "❌ The bot is paused right now. Try again a bit later.")
}

func respond(rt *core.Runtime, i *discordgo.InteractionCreate, typ discordgo.InteractionResponseType, data *discordgo.InteractionResponseData) {
	if data != nil && data.AllowedMentions == nil {
		data.AllowedMentions = &discordgo.MessageAllowedMentions{}
	}
	if err := rt.S.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: typ, Data: data}); err != nil {
		rt.Log.Warn("答题验证：回应交互失败", "err", err)
	}
}

func ephemeral(rt *core.Runtime, i *discordgo.InteractionCreate, text string) {
	respond(rt, i, discordgo.InteractionResponseChannelMessageWithSource, &discordgo.InteractionResponseData{Content: text, Flags: discordgo.MessageFlagsEphemeral})
}

// updateQuiz 把答题卡换成 s 的当前题。
func updateQuiz(rt *core.Runtime, i *discordgo.InteractionCreate, s *session) {
	e, comps := renderQuiz(s)
	respond(rt, i, discordgo.InteractionResponseUpdateMessage, &discordgo.InteractionResponseData{
		Content: "", Embeds: []*discordgo.MessageEmbed{e}, Components: comps,
	})
}

func updateExpired(rt *core.Runtime, i *discordgo.InteractionCreate) {
	respond(rt, i, discordgo.InteractionResponseUpdateMessage, &discordgo.InteractionResponseData{
		Embeds: []*discordgo.MessageEmbed{expiredEmbed()}, Components: []discordgo.MessageComponent{},
	})
}

var rng = rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(time.Now().Unix())))

// startQuiz 成员点了「开始答题」。
func startQuiz(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, lang string) {
	v := rt.Cfg.VerifySettings(i.GuildID)
	if v == nil {
		ephemeral(rt, i, tr(lang, "❌ 这个服务器没开入群答题。", "❌ This server has no entry quiz."))
		return
	}
	if i.Member == nil || i.Member.User == nil {
		ephemeral(rt, i, "❌ 系统错误")
		return
	}
	if rt.Paused(ctx) {
		ephemeral(rt, i, pausedText(lang))
		return
	}
	db, uid, now := rt.Store.DB(), i.Member.User.ID, time.Now()
	u, err := getUser(ctx, db, i.GuildID, uid)
	if err != nil {
		rt.Log.Error("答题验证：查答题记录失败", "err", err)
		ephemeral(rt, i, "❌ 系统错误")
		return
	}
	if m := minutesLeft(u.CooldownUntil, now); m > 0 {
		ephemeral(rt, i, "❌ "+tr(lang, fmt.Sprintf("你错太多次了，%d 分钟后才能再答", m),
			fmt.Sprintf("Too many wrong attempts. You can try again in %d minutes.", m)))
		return
	}
	if hasAnyRole(v, i.Member.Roles) {
		ephemeral(rt, i, "❌ "+tr(lang, "你已经有对应的身份组了，不用再答", "You already have the role, no need to take the quiz."))
		return
	}
	qs := pickQuestions(v.Questions, v.QuestionsPerQuiz, rng)
	if qs == nil {
		ephemeral(rt, i, "❌ "+tr(lang, "题库里的题不够", "Not enough questions in the bank"))
		return
	}
	s := &session{SID: core.NewID(), Lang: lang, Questions: qs, Answers: make([]*string, len(qs))}
	// 新的答题覆盖之前没答完的
	if err := saveSession(ctx, db, i.GuildID, uid, s, now); err != nil {
		rt.Log.Error("答题验证：保存答题失败", "err", err)
		ephemeral(rt, i, "❌ 系统错误")
		return
	}
	e, comps := renderQuiz(s)
	respond(rt, i, discordgo.InteractionResponseChannelMessageWithSource, &discordgo.InteractionResponseData{
		Embeds: []*discordgo.MessageEmbed{e}, Components: comps, Flags: discordgo.MessageFlagsEphemeral,
	})
}

// onQuizButton 答题卡上的按钮。
func onQuizButton(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, sid, op, arg string) {
	v := rt.Cfg.VerifySettings(i.GuildID)
	if v == nil || i.Member == nil || i.Member.User == nil {
		updateExpired(rt, i)
		return
	}
	db, uid, now := rt.Store.DB(), i.Member.User.ID, time.Now()
	s, err := loadSession(ctx, db, i.GuildID, uid, sid, now, v.SessionTTL.D())
	if err != nil {
		rt.Log.Error("答题验证：读答题失败", "err", err)
	}
	if s == nil {
		updateExpired(rt, i)
		return
	}
	q := s.Questions[s.Current]
	switch op {
	case opChoice:
		a := arg
		s.Answers[s.Current] = &a
	case opMulti:
		cur := ""
		if s.Answers[s.Current] != nil {
			cur = *s.Answers[s.Current]
		}
		a := toggleChoice(cur, arg)
		s.Answers[s.Current] = &a
	case opPrev:
		if s.Current > 0 {
			s.Current--
		}
	case opNext:
		if s.Current < len(s.Questions)-1 {
			s.Current++
		}
	case opFill:
		if q.QType() != config.QFill {
			updateQuiz(rt, i, s)
			return
		}
		openFill(rt, i, s)
		return
	case opSubmit:
		submit(ctx, rt, i, v, s)
		return
	default:
		updateExpired(rt, i)
		return
	}
	if err := saveSession(ctx, db, i.GuildID, uid, s, now); err != nil {
		rt.Log.Error("答题验证：保存答题失败", "err", err)
	}
	updateQuiz(rt, i, s)
}

func openFill(rt *core.Runtime, i *discordgo.InteractionCreate, s *session) {
	respond(rt, i, discordgo.InteractionResponseModal, &discordgo.InteractionResponseData{
		CustomID: modalPrefix + s.SID,
		Title:    tr(s.Lang, "写答案", "Type Answer"),
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{
			CustomID: fieldAnswer, Label: tr(s.Lang, "答案", "Answer"), Style: discordgo.TextInputShort,
			Placeholder: tr(s.Lang, "在这里写…", "Type here…"), Required: true, MaxLength: 100,
		}}}},
	})
}

// onFillSubmit 填空题的表单交上来了。
func onFillSubmit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, sid string) {
	v := rt.Cfg.VerifySettings(i.GuildID)
	if v == nil || i.Member == nil || i.Member.User == nil {
		updateExpired(rt, i)
		return
	}
	db, uid, now := rt.Store.DB(), i.Member.User.ID, time.Now()
	s, err := loadSession(ctx, db, i.GuildID, uid, sid, now, v.SessionTTL.D())
	if err != nil {
		rt.Log.Error("答题验证：读答题失败", "err", err)
	}
	if s == nil {
		updateExpired(rt, i)
		return
	}
	a := strings.TrimSpace(modalValue(i, fieldAnswer))
	s.Answers[s.Current] = &a
	if err := saveSession(ctx, db, i.GuildID, uid, s, now); err != nil {
		rt.Log.Error("答题验证：保存答题失败", "err", err)
	}
	updateQuiz(rt, i, s)
}

func modalValue(i *discordgo.InteractionCreate, field string) string {
	for _, row := range i.ModalSubmitData().Components {
		r, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, c := range r.Components {
			if ti, ok := c.(*discordgo.TextInput); ok && ti.CustomID == field {
				return ti.Value
			}
		}
	}
	return ""
}

// submit 交卷（Main 的 _process_quiz_submission）：全对发缓冲区或已验证，答错按连续次数冷却。
func submit(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, v *config.Verify, s *session) {
	respond(rt, i, discordgo.InteractionResponseDeferredMessageUpdate, nil)
	lang, gid, uid, now, db := s.Lang, i.GuildID, i.Member.User.ID, time.Now(), rt.Store.DB()
	// 结果用文字（和 Main 一样），直接替换掉答题卡
	done := func(text string) {
		embeds := []*discordgo.MessageEmbed{}
		comps := []discordgo.MessageComponent{}
		if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Embeds: &embeds, Components: &comps,
			AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
			rt.Log.Warn("答题验证：回复结果失败", "err", err)
		}
	}
	if rt.Paused(ctx) {
		// 不删答题，恢复后还能接着交
		_, _ = rt.S.FollowupMessageCreate(i.Interaction, false, &discordgo.WebhookParams{Content: pausedText(lang), Flags: discordgo.MessageFlagsEphemeral})
		return
	}
	n := len(s.Questions)
	got := countCorrect(s.Questions, s.Answers)
	ok := got == n
	if claimed, err := claimSession(ctx, db, gid, uid, s.SID); err != nil || !claimed {
		return // 已经交过了（连点），第一次的结果会显示出来
	}

	if !ok {
		if err := recordAttempt(ctx, db, gid, uid, false, now, "", false); err != nil {
			rt.Log.Error("答题验证：记录答题失败", "err", err)
		}
		msg := tr(lang, fmt.Sprintf("❌ 没通过：%d 题里对了 %d 题", n, got), fmt.Sprintf("❌ Not passed: %d of %d correct", got, n))
		failed, err := recentFailures(ctx, db, gid, uid, now, v.AttemptReset.D())
		if err != nil {
			rt.Log.Error("答题验证：查失败次数失败", "err", err)
		}
		cd, remaining := failCooldown(failed, v.MaxAttempts, v.FailCooldown)
		if cd > 0 {
			if err := setCooldown(ctx, db, gid, uid, now.Add(cd)); err != nil {
				rt.Log.Error("答题验证：设置冷却失败", "err", err)
			}
			m := minutes(cd)
			msg += "\n" + tr(lang, fmt.Sprintf("错太多次了，%d 分钟后才能再答", m),
				fmt.Sprintf("Too many wrong attempts. You can try again in %d minutes", m))
		} else {
			msg += "\n" + tr(lang, fmt.Sprintf("再错 %d 次就要等一会儿才能答", remaining), fmt.Sprintf("%d more failed attempts before a wait", remaining))
		}
		done(msg)
		return
	}

	msg := tr(lang, fmt.Sprintf("🎉 通过了！（%d/%d）", got, n), fmt.Sprintf("🎉 You passed! (%d/%d)", got, n))
	role, key := v.VerifiedRole, "verified_success"
	if v.Buffer() {
		role, key = v.BufferRole, "buffer_success"
	}
	if err := recordAttempt(ctx, db, gid, uid, true, now, role, v.Buffer()); err != nil {
		rt.Log.Error("答题验证：记录答题失败", "err", err)
	}
	id := core.NewID()
	detail := map[string]any{"guild_id": gid, "user_id": uid, "role_id": role, "correct": got, "total": n}
	if err := rt.S.GuildMemberRoleAdd(gid, uid, role, discordgo.WithContext(ctx), core.AuditReason("答题验证通过 编号 "+id)); err != nil {
		detail["error"] = err.Error()
		_ = rt.Store.Log(ctx, id, uid, "verify_grant_failed", detail)
		rt.Audit(gid, fmt.Sprintf("⚠️ **答题验证通过但发身份组失败** · <@%s> · <@&%s> · 编号 `%s`\n错误：%s", uid, role, id, core.ExplainError(err)))
		msg += tr(lang, "\n⚠️ 身份组没加上，找一下管理员", "\n⚠️ The role could not be added. Please ask an admin.")
		done(msg)
		return
	}
	_ = rt.Store.Log(ctx, id, uid, "verify_pass", detail)
	done(msg + v.Message(key, lang))
}
