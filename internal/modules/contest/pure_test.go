package contest

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

func TestParseLink(t *testing.T) {
	for _, c := range []struct {
		url, typ string
		p        ParsedInfo
		ok       bool
	}{
		{"https://discord.com/channels/1/22/333", "message", ParsedInfo{"1", "22", "333"}, true},
		{"https://discordapp.com/channels/1/22/333", "message", ParsedInfo{"1", "22", "333"}, true},
		{"https://discord.com/channels/1/22", "channel", ParsedInfo{GuildID: "1", ChannelID: "22"}, true},
		{"https://discord.com/channels/1/22/", "channel", ParsedInfo{GuildID: "1", ChannelID: "22"}, true},
		{"https://example.com/channels/1/22/333", "", ParsedInfo{}, false},
		{"随便写的", "", ParsedInfo{}, false},
	} {
		typ, p, ok := parseLink(c.url)
		if typ != c.typ || p != c.p || ok != c.ok {
			t.Errorf("parseLink(%q) = %q %+v %v", c.url, typ, p, ok)
		}
	}
}

func TestDuplicate(t *testing.T) {
	p := ParsedInfo{"1", "2", "3"}
	subs := []*Submission{{IsValid: false, ParsedInfo: p}, {IsValid: true, ParsedInfo: ParsedInfo{"1", "2", "4"}}}
	if duplicate(subs, p) {
		t.Error("无效投稿不算重复")
	}
	subs = append(subs, &Submission{IsValid: true, ParsedInfo: p})
	if !duplicate(subs, p) {
		t.Error("同一个作品应算重复")
	}
}

func TestPaginate(t *testing.T) {
	for _, c := range []struct {
		total, page, per int
		want             pageInfo
	}{
		{0, 1, 5, pageInfo{Page: 1, TotalPages: 1, Total: 0, Start: 0, End: 0}},
		{12, 3, 5, pageInfo{Page: 3, TotalPages: 3, Total: 12, Start: 10, End: 12}},
		{12, 9, 5, pageInfo{Page: 3, TotalPages: 3, Total: 12, Start: 10, End: 12}},
		{12, 0, 5, pageInfo{Page: 1, TotalPages: 3, Total: 12, Start: 0, End: 5}},
		{7, 1, 0, pageInfo{Page: 1, TotalPages: 2, Total: 7, Start: 0, End: 5}},
	} {
		if got := paginate(c.total, c.page, c.per); got != c.want {
			t.Errorf("paginate(%d,%d,%d) = %+v，应为 %+v", c.total, c.page, c.per, got, c.want)
		}
	}
}

func TestParseFooter(t *testing.T) {
	page, total, per := parseFooter("第 3 页 / 共 7 页 | 共 33 个作品 | 每页 10 个")
	if page != 3 || total != 7 || per != 10 {
		t.Errorf("得到 %d %d %d", page, total, per)
	}
	page, total, per = parseFooter("")
	if page != 1 || total != 0 || per != 5 {
		t.Errorf("空页脚得到 %d %d %d", page, total, per)
	}
	// 和 fullEmbed 写出来的格式对得上
	valid := make([]*Submission, 12)
	for k := range valid {
		valid[k] = &Submission{IsValid: true, ContestSubmissionID: int64(k + 1)}
	}
	e := fullEmbed(valid, paginate(12, 2, 5), 5, "")
	if page, total, per = parseFooter(e.Footer.Text); page != 2 || total != 3 || per != 5 {
		t.Errorf("fullEmbed 页脚 %q 读回 %d %d %d", e.Footer.Text, page, total, per)
	}
}

func TestIppAndLastSegment(t *testing.T) {
	for id, want := range map[string]int{"c_ipp5_123": 5, "c_ipp10_123": 10, "c_ipp20_123": 20,
		"contest_items_per_page_10_123": 10, "c_ipp7_123": 5} {
		if got := ippFromID(id); got != want {
			t.Errorf("ippFromID(%q) = %d", id, got)
		}
	}
	if lastSegment("contest_full_next_999") != "999" || lastSegment("abc") != "abc" {
		t.Error("lastSegment")
	}
}

func TestApplyAllowed(t *testing.T) {
	if applyAllowed(nil, nil) {
		t.Error("没有设置不能申请")
	}
	if !applyAllowed(nil, &Settings{}) {
		t.Error("没设前置身份组＝都能申请")
	}
	st := &Settings{ApplicationPermissionRoles: []string{"r1", "r2"}}
	if applyAllowed([]string{"x"}, st) || !applyAllowed([]string{"x", "r2"}, st) {
		t.Error("前置身份组判断错")
	}
	if applyAllowed([]string{"r1"}, &Settings{ApplicationPermissionRoles: []string{""}}) {
		t.Error("坏配置不能当成不限")
	}
	msg := applyDeniedMessage([]string{"r1"})
	if !strings.Contains(msg, "<@&r1>") || !strings.Contains(msg, "管理员申请同样需要前置身份组") {
		t.Error(msg)
	}
}

func TestReviewerByRoles(t *testing.T) {
	st := &Settings{ReviewerRoles: []string{"rv"}}
	if !reviewerByRoles([]string{"a", "rv"}, st) || reviewerByRoles([]string{"a"}, st) || reviewerByRoles([]string{"rv"}, nil) {
		t.Error("reviewerByRoles")
	}
}

func TestStatusTags(t *testing.T) {
	tagMap := map[string]string{"PENDING": "t1", "APPROVED": "t2"}
	got := withStatusTag([]string{"other", "t1"}, tagMap, "APPROVED")
	if !slices.Equal(got, []string{"other", "t2"}) {
		t.Errorf("withStatusTag = %v", got)
	}
	if got := withStatusTag([]string{"t1"}, tagMap, "REJECTED"); len(got) != 0 {
		t.Errorf("没有对应标签时只去掉旧的：%v", got)
	}
	have := []discordgo.ForumTag{{Name: "🔵 待审核"}, {Name: "别的"}}
	miss := missingTags(have)
	if len(miss) != len(statusTags)-1 {
		t.Errorf("缺 %d 个", len(miss))
	}
	if tagStatusOf(statusApproved) != "APPROVED" || tagStatusOf("怪") != "PENDING" {
		t.Error("tagStatusOf")
	}
}

func TestTrackOfAndSplit(t *testing.T) {
	st := &Settings{DefaultTrackID: "2"}
	if trackOf("contest_application", st) != "2" || trackOf("contest_application_default", st) != "default" ||
		trackOf("contest_application", nil) != "default" {
		t.Error("trackOf")
	}
	if id, f := splitIDFlag("12_true"); id != 12 || !f {
		t.Error("splitIDFlag true")
	}
	if id, f := splitIDFlag("12"); id != 12 || f {
		t.Error("splitIDFlag 无标记")
	}
}

func TestSettingsNormalize(t *testing.T) {
	s := &Settings{ReviewForumID: "f", ContestCategoryID: "c"}
	s.normalize()
	if s.DefaultTrackID != "default" || s.Tracks["default"] == nil || s.Tracks["default"].ReviewForumID != "f" || s.ItemsPerPage != 6 {
		t.Errorf("老数据迁移成默认轨道：%+v", s)
	}
	s.Tracks["track_3"] = &Track{}
	if got := s.NextTrackID(); got != "track_4" {
		t.Errorf("NextTrackID = %s", got)
	}
	if ids := s.TrackIDs(); ids[0] != "default" {
		t.Errorf("默认轨道排第一：%v", ids)
	}
}

func TestBuildPreview(t *testing.T) {
	ts := time.UnixMilli(1700000000000)
	msg := &discordgo.Message{Content: "标题行\n\n正文一\n正文二", Timestamp: ts,
		Author:      &discordgo.User{ID: "1", Username: "u", GlobalName: "显示名"},
		Attachments: []*discordgo.MessageAttachment{{URL: "https://x/a.png", ContentType: "image/png"}}}
	p := buildPreview(msg, "频道", false)
	if p.Title != "标题行" || p.Content != "正文一\n正文二" || p.ImageURL != "https://x/a.png" || p.AuthorName != "显示名" || p.Timestamp != 1700000000000 {
		t.Errorf("普通消息：%+v", p)
	}
	p = buildPreview(&discordgo.Message{Content: "", Timestamp: ts}, "帖子标题", true)
	if p.Title != "帖子标题" || p.Content != "无内容" || p.AuthorName != "未知用户" {
		t.Errorf("论坛帖：%+v", p)
	}
}

func TestRecentAndEntry(t *testing.T) {
	var valid []*Submission
	for k := 1; k <= 7; k++ {
		valid = append(valid, &Submission{IsValid: true, ContestSubmissionID: int64(k), GlobalID: int64(k),
			SubmittedAt: time.Unix(int64(1700000000+k), 0).UTC().Format(time.RFC3339),
			ParsedInfo:  ParsedInfo{"g", "c", "m"}, CachedPreview: Preview{Title: "作品"}})
	}
	r := recentSubmissions(valid)
	if len(r) != 5 || r[0].ContestSubmissionID != 7 {
		t.Errorf("最近 5 个、最新的在前：%d %d", len(r), r[0].ContestSubmissionID)
	}
	e := recentEmbed(r, len(valid), func(string) string { return "" }, "")
	if !strings.Contains(e.Footer.Text, "共 7 个作品") || e.Title != "🎨 最近投稿作品展示" || !isDisplayMessage(&discordgo.Message{Embeds: []*discordgo.MessageEmbed{e}}) {
		t.Errorf("recentEmbed：%+v", e)
	}
	if len(listLines(valid)) == 0 {
		t.Error("listLines 空")
	}
	ent, comps := submissionEntry("123", true)
	if !strings.Contains(ent.Description, "外部服务器的作品") {
		t.Error("外部投稿说明")
	}
	b := comps[0].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if b.CustomID != "contest_submit_123" {
		t.Errorf("投稿按钮 ID %s", b.CustomID)
	}
}

func TestRoleProblemOf(t *testing.T) {
	all := []*discordgo.Role{{ID: "bot", Position: 10}, {ID: "low", Position: 3}, {ID: "high", Position: 20}}
	if why := roleProblemOf(&discordgo.Role{ID: "low", Name: "low", Position: 3}, all, []string{"bot"}); why != "" {
		t.Errorf("无权限、比 bot 低应该可以：%s", why)
	}
	if why := roleProblemOf(&discordgo.Role{ID: "low", Name: "low", Permissions: discordgo.PermissionSendMessages}, all, []string{"bot"}); !strings.Contains(why, "包含权限") {
		t.Errorf("有权限的组：%s", why)
	}
	if why := roleProblemOf(&discordgo.Role{ID: "high", Name: "high", Position: 20}, all, []string{"bot"}); !strings.Contains(why, "层级") {
		t.Errorf("比 bot 高：%s", why)
	}
	if why := roleProblemOf(&discordgo.Role{ID: "high", Name: "high", Position: 20}, all, nil); why != "" {
		t.Errorf("查不到 bot 身份组时不拦：%s", why)
	}
}

func TestPickIDAndView(t *testing.T) {
	id := pickID("grant", "123", "ok")
	mode, ch, act, ok := parsePickID(id)
	if !ok || mode != "grant" || ch != "123" || act != "ok" {
		t.Errorf("parsePickID(%q)", id)
	}
	if _, _, _, ok := parsePickID(pickPrefix + "evil:1:ok"); ok {
		t.Error("未知模式不该认")
	}
	var mems []*discordgo.Member
	for k := range 30 {
		mems = append(mems, &discordgo.Member{User: &discordgo.User{ID: itoa(int64(k)), Username: "u" + itoa(int64(k))}})
	}
	ps := &pickState{targets: mems, page: 5, selected: map[string]bool{"0": true}}
	e, comps := pickView(ps, "revoke", "c")
	if ps.page != 2 || !strings.Contains(e.Footer.Text, "已选择: 1 人 | 第 2 / 2 页") {
		t.Errorf("页码夹到范围内：%d %q", ps.page, e.Footer.Text)
	}
	sel := comps[0].(discordgo.ActionsRow).Components[0].(discordgo.SelectMenu)
	if len(sel.Options) != 5 || sel.MaxValues != 5 {
		t.Errorf("第二页 5 个选项：%d", len(sel.Options))
	}
}

func TestChunkRowsAndProgress(t *testing.T) {
	rows := []string{strings.Repeat("a", 900), strings.Repeat("b", 900), strings.Repeat("c", 900)}
	ch := chunkRows("头\n", rows, 1900)
	if len(ch) != 2 || !strings.HasPrefix(ch[0], "头") {
		t.Errorf("分成 %d 段", len(ch))
	}
	for _, c := range ch {
		if len([]rune(c)) > 1900 {
			t.Errorf("一段 %d 字", len([]rune(c)))
		}
	}
	if progressBar(0, 0, 4) != "▱▱▱▱" || progressBar(2, 4, 4) != "▰▰▱▱" || progressBar(9, 4, 4) != "▰▰▰▰" {
		t.Error("progressBar")
	}
}

func TestRegenResult(t *testing.T) {
	s := regenResult("9", "all", map[string]string{"info": "1", "display": "3"}, true, []string{"投稿入口：没有权限"})
	for _, want := range []string{"<#9>", "全部消息", "管理员", "比赛详情 (ID: `1`)", "作品展示 (ID: `3`)", "生成失败"} {
		if !strings.Contains(s, want) {
			t.Errorf("缺 %q：%s", want, s)
		}
	}
}

// 指令里的子命令都有处理，搬进 /管理 的都存在，选项名和处理时读的一致。
func TestCommandsShape(t *testing.T) {
	cmds := (&Module{}).Commands()
	if len(cmds) != 2 || cmds[0].Name != CmdView || cmds[1].Name != CmdName {
		t.Fatalf("指令：%v", cmds)
	}
	subs := map[string]*discordgo.ApplicationCommandOption{}
	for _, o := range cmds[1].Options {
		subs[o.Name] = o
		if o.Type != discordgo.ApplicationCommandOptionSubCommand {
			t.Errorf("%s 不是子命令", o.Name)
		}
	}
	for _, s := range AdminSubs {
		if subs[s] == nil {
			t.Errorf("AdminSubs 里的 %s 不存在", s)
		}
	}
	if len(subs) > 25 {
		t.Errorf("子命令 %d 个", len(subs))
	}
	has := func(sub, opt string) {
		for _, o := range subs[sub].Options {
			if o.Name == opt {
				return
			}
		}
		t.Errorf("/%s %s 没有选项 %s", CmdName, sub, opt)
	}
	// reviewHint 里写的 /赛事 审核 申请id:N
	has(subReview, "申请id")
	has(subReview, "审核结果")
	has(subReview, "审核意见")
	has(subBook, "操作")
	has(subBook, "频道id")
	has(subRegen, "赛事频道id")
	has(subRegen, "消息类型")
	if !strings.Contains(reviewHint(5), "/"+CmdName+" "+subReview+" 申请id:5") {
		t.Errorf("reviewHint：%s", reviewHint(5))
	}
}

// TPB 发过的消息上的 custom_id 都要认，别的模块的不能抢。
func TestRoutes(t *testing.T) {
	m := &Module{}
	comp := []string{
		"contest_application", "contest_application_default", "contest_application_2", "contest_edit_5", "contest_confirm_5",
		"proceed_channel_creation_5_true", "cancel_channel_creation_5", "external_server_select_5", "contest_cancel_5",
		"contest_submit_123", "c_ref_123", "contest_refresh_123", "contest_prev_123", "contest_next_123",
		"c_all_123", "contest_view_all_123", "c_ipp5_123", "c_ipp10_123", "c_ipp20_123", "contest_items_per_page_5_123",
		"c_ff_123", "c_fp_123", "c_fn_123", "c_fl_123", "c_fref_123", "contest_full_first_123", "contest_full_refresh_123",
		"c_fpj_123", "contest_full_page_jump_123", "c_td_123", "c_cp_123",
		"manage_select_submission_123", "manage_quick_delete_123", "manage_delete_with_reason_123", "manage_delete_page_123",
		"award_set_123", "award_remove_123", "contest_finish_123", "finish_contest_close_123", "finish_contest_confirm_123",
		"final_confirm_proceed_123", "final_confirm_cancel_123", "manage_close_123", "confirm_delete_1_123", "quick_delete_1_123",
		"show_rejection_modal_1_123", "contest_manage_123", "manage_prev_123", "submission_action_123",
		"role_manage_toggle_auto_9", "role_manage_grant_list_9", "role_manage_revoke_list_9", "role_manage_bulk_grant_guide_9",
		"role_manage_list_all_9", pickID("grant", "123", "sel"), blDelPrefix + "all",
	}
	for _, id := range comp {
		if m.routeComponent(nil, nil, nil, id) == nil {
			t.Errorf("按钮 %s 没人管", id)
		}
	}
	modal := []string{"contest_application", "contest_application_2", "contest_edit_application", "contest_confirm_channel_5_true",
		"contest_submission_123", "rejection_reason_1_123", "contest_page_jump_123", "award_modal_1_123"}
	for _, id := range modal {
		if m.routeModal(nil, nil, nil, id) == nil {
			t.Errorf("表单 %s 没人管", id)
		}
	}
	for _, id := range []string{"contest_submit_disabled_123", "punish_x", "role_claim", "c_other", "vote_1", "selfmod_x"} {
		if m.routeComponent(nil, nil, nil, id) != nil {
			t.Errorf("%s 不该归赛事", id)
		}
	}
}

func TestForumHelpers(t *testing.T) {
	if got := apiTime("2025-06-05T02:52:45.403Z"); got != "2025-06-05T02:52:45.403" {
		t.Errorf("apiTime = %s", got)
	}
	if apiTime("") != "" {
		t.Error("空时间")
	}
	long := strings.Repeat("字", 600)
	if c := clipRunes(long, descriptionMax); len([]rune(c)) != descriptionMax || !strings.HasSuffix(c, "…") {
		t.Errorf("简介截到 %d", len([]rune(c)))
	}
	if clipRunes("短", 10) != "短" {
		t.Error("短的不截")
	}
}

func TestReservedInConfig(t *testing.T) {
	c := &config.Config{
		Ranks:     []config.Rank{{Name: "管理", Roles: []string{"rank"}}},
		Grants:    []config.Grant{{Name: "g", Roles: []string{"grant"}}},
		Offices:   config.Offices{Exclusive: [][]string{{"ex"}}, Prerequisites: map[string][]string{"office": {"pre"}}},
		RoleApply: map[string]config.RoleApply{"apply": {}},
	}
	for _, id := range []string{"rank", "grant", "ex", "office", "pre", "apply"} {
		if !reservedInConfig(c, id) {
			t.Errorf("%s 应该是保留组", id)
		}
	}
	if reservedInConfig(c, "deco") {
		t.Error("普通装饰组不应算保留组")
	}
}
