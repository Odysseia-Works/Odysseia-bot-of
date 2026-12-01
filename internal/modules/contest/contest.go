// Package contest 是赛事模块：申请办赛（审批论坛发帖、审核、确认建频道）、
// 投稿（频道里的投稿入口按钮）、作品展示（置顶的最近投稿、翻页的完整列表）、主办人拒稿 / 设奖 / 完赛、
// 参赛身份组、书单同步（外部索引页，默认关）。
//
// 指令（TPB 原来是 20 多条单独的指令，这里收成三处）：
//
//	/查看赛事稿件                    所有人（TPB 的 /view-submissions，中文名就是它）
//	/赛事 更新信息|更新标题|重新生成消息|比赛身份组   主办人（申请人）和管理员在赛事频道里用（TPB 的 /赛事-更新赛事信息 等）
//	/赛事 审核|书单|绑定身份组          审核员（赛事委员会）和管理员（审核员不是管理组，看不到 /管理）
//	/管理 赛事 入口|轨道|名单|外部投稿|工具   管理员（轨道、审核员、许可论坛、外部服务器、通知身份组、申请权限、
//	                                外部投稿开关、初始化标签、数据统计），见 bot/nest.go
//
// TPB 发在频道里的消息（申请入口、审核帖、投稿入口、作品展示、完整列表、完赛确认）上的按钮和表单 custom_id
// 全部照旧认，新发的消息也用同样的 ID。数据用 tools/tpbimport-contest 从 TPB 的 data/contest*.json 导入。
package contest

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	CmdName     = "赛事"
	CmdView     = "查看赛事稿件"
	EnvForumKey = "FORUM_API_KEY"
)

type Module struct {
	core.Base
	forumKey string

	stOnce sync.Once
	st     *Store

	sel   sync.Map // 主办人在完整列表里选中的投稿：用户|频道 → selection（TPB 也是内存里存 10 分钟）
	picks sync.Map // 参赛身份组手动发放/移除时勾选的人：用户|频道|模式 → *pickState
}

type selection struct {
	globalID int64
	at       time.Time
}

// New 读走环境变量里的书单接口密钥（读完就从环境里去掉）。
func New() *Module {
	k := strings.TrimSpace(os.Getenv(EnvForumKey))
	os.Unsetenv(EnvForumKey)
	return &Module{forumKey: k}
}

func (m *Module) Name() string { return "contest" }

func (m *Module) store(rt *core.Runtime) *Store {
	m.stOnce.Do(func() { m.st = NewStore(rt.Store.DB()) })
	return m.st
}

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	if err := m.store(rt).Init(ctx); err != nil {
		rt.Log.Error("赛事建表失败", "err", err)
	}
	if rt.Cfg.Contest.ForumAPI.Enabled && m.forumKey == "" {
		rt.Log.Warn("赛事书单同步已打开，但没有读到环境变量 " + EnvForumKey + "，同步会全部失败")
	}
	if rt.Cfg.Contest.ForumAPI.Enabled && rt.Cfg.Contest.ForumAPI.BaseURLOr() == "" {
		rt.Log.Warn("赛事书单同步已打开，但没有配置 contest.forum_api.base_url，同步不会进行")
	}
	m.refreshPlatformLinks(ctx, rt) // Start 本身就在单独的 goroutine 里跑
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	d := i.ApplicationCommandData()
	if d.Name != CmdName && d.Name != CmdView {
		return false
	}
	if i.Member == nil || i.Member.User == nil {
		reply(rt, i, "❌ 此指令只能在服务器中使用，不能在私信中使用。")
		return true
	}
	if err := m.store(rt).Init(ctx); err != nil {
		reply(rt, i, "❌ 出错了："+err.Error())
		return true
	}
	if d.Name == CmdView {
		deferEph(rt, i)
		m.showFull(ctx, rt, i, i.ChannelID, 1, 5, true)
		return true
	}
	m.handleContestCommand(ctx, rt, i)
	return true
}

func customID(i *discordgo.InteractionCreate) string {
	switch i.Type {
	case discordgo.InteractionMessageComponent:
		return i.MessageComponentData().CustomID
	case discordgo.InteractionModalSubmit:
		return i.ModalSubmitData().CustomID
	}
	return ""
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	id := customID(i)
	if id == "" {
		return false
	}
	var h func()
	if i.Type == discordgo.InteractionModalSubmit {
		h = m.routeModal(ctx, rt, i, id)
	} else {
		h = m.routeComponent(ctx, rt, i, id)
	}
	if h == nil {
		return false
	}
	if err := m.store(rt).Init(ctx); err != nil {
		reply(rt, i, "❌ 出错了："+err.Error())
		return true
	}
	h()
	return true
}

func has(id string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	return false
}

// routeComponent 按钮、下拉。不是赛事的返回 nil。顺序照 TPB 的 interactionCreate.js。
func (m *Module) routeComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) func() {
	switch {
	// 申请入口、审核帖
	case strings.HasPrefix(id, "contest_application") && !strings.HasPrefix(id, "contest_edit_"):
		return func() { m.onApplyButton(ctx, rt, i, id) }
	case strings.HasPrefix(id, "contest_edit_"):
		return func() { m.onEditButton(ctx, rt, i, strings.TrimPrefix(id, "contest_edit_")) }
	case strings.HasPrefix(id, "contest_confirm_"):
		return func() { m.onConfirmButton(ctx, rt, i, strings.TrimPrefix(id, "contest_confirm_")) }
	case strings.HasPrefix(id, "proceed_channel_creation_"):
		return func() { m.onProceed(ctx, rt, i, strings.TrimPrefix(id, "proceed_channel_creation_")) }
	case strings.HasPrefix(id, "cancel_channel_creation_"):
		return func() { updateMsg(rt, i, "❌ 已取消建立频道。", nil) }
	case strings.HasPrefix(id, "external_server_select_"):
		return func() { m.onExternalSelect(ctx, rt, i, strings.TrimPrefix(id, "external_server_select_")) }
	case strings.HasPrefix(id, "contest_cancel_"):
		return func() { m.onCancelApplication(ctx, rt, i, strings.TrimPrefix(id, "contest_cancel_")) }
	// 投稿入口
	case strings.HasPrefix(id, idSubmit) && !strings.HasPrefix(id, "contest_submit_disabled_"):
		return func() { m.onSubmitButton(ctx, rt, i, strings.TrimPrefix(id, idSubmit)) }
	// 作品展示（最近投稿）
	case has(id, idRefresh, "contest_prev_", "contest_next_", "contest_refresh_"):
		return func() { m.onRecentRefresh(ctx, rt, i, lastSegment(id)) }
	case has(id, idViewAll, "contest_view_all_"):
		return func() { deferEph(rt, i); m.showFull(ctx, rt, i, lastSegment(id), 1, 5, false) }
	// 完整列表
	case has(id, idIPP+"5_", idIPP+"10_", idIPP+"20_", "contest_items_per_page_"):
		return func() { m.onPerPage(ctx, rt, i, lastSegment(id), ippFromID(id)) }
	case has(id, idFullFirst, idFullPrev, idFullNext, idFullLast, idFullRef,
		"contest_full_first_", "contest_full_prev_", "contest_full_next_", "contest_full_last_", "contest_full_refresh_"):
		return func() { m.onFullNav(ctx, rt, i, id) }
	case has(id, idPageJump, "contest_full_page_jump_"):
		return func() { m.onPageJumpButton(ctx, rt, i, lastSegment(id)) }
	case strings.HasPrefix(id, idTextList):
		return func() { m.onTextList(ctx, rt, i, strings.TrimPrefix(id, idTextList)) }
	case strings.HasPrefix(id, idCopy):
		return func() { m.onCopy(ctx, rt, i) }
	// 主办人操作
	case strings.HasPrefix(id, idSelect):
		return func() { m.onSelect(ctx, rt, i, strings.TrimPrefix(id, idSelect)) }
	case has(id, idQuickDelete, idDeleteWhy, idDeletePage):
		return func() { m.onManageAction(ctx, rt, i, id) }
	case strings.HasPrefix(id, idAwardSet):
		return func() { m.onAwardSet(ctx, rt, i, strings.TrimPrefix(id, idAwardSet)) }
	case strings.HasPrefix(id, idAwardRemove):
		return func() { m.onAwardRemove(ctx, rt, i, strings.TrimPrefix(id, idAwardRemove)) }
	case strings.HasPrefix(id, idFinish):
		return func() { m.onFinish(ctx, rt, i, strings.TrimPrefix(id, idFinish)) }
	case strings.HasPrefix(id, "finish_contest_close_"):
		return func() {
			updateMsg(rt, i, "✅ 已关闭获奖清单预览。\n\n您可以继续管理比赛，或稍后重新查看完赛选项。", nil)
		}
	case strings.HasPrefix(id, "finish_contest_confirm_"):
		return func() { m.onFinishConfirm(ctx, rt, i, strings.TrimPrefix(id, "finish_contest_confirm_")) }
	case strings.HasPrefix(id, "final_confirm_proceed_"):
		return func() { m.onFinalProceed(ctx, rt, i, strings.TrimPrefix(id, "final_confirm_proceed_")) }
	case strings.HasPrefix(id, "final_confirm_cancel_"):
		return func() { m.onFinalCancel(rt, i) }
	// TPB 更早的稿件管理面板（TPB 自己后来也接不上了）：能对上的照做，其余请重新打开
	case strings.HasPrefix(id, "manage_close_"):
		return func() { updateMsg(rt, i, "✅ 稿件管理界面已关闭。", nil) }
	case has(id, "confirm_delete_", "quick_delete_"):
		return func() { m.onLegacyDelete(ctx, rt, i, id) }
	case strings.HasPrefix(id, "show_rejection_modal_"):
		return func() { m.onLegacyRejectModal(ctx, rt, i, id) }
	case has(id, "contest_manage_", "manage_prev_", "manage_next_", "submission_action_"):
		return func() {
			reply(rt, i, "❌ 这个稿件管理面板已经过期，请在赛事频道使用 `/查看赛事稿件` 重新打开。")
		}
	// 参赛身份组
	case strings.HasPrefix(id, "role_manage_"):
		return func() { m.onRolePanel(ctx, rt, i, id) }
	case strings.HasPrefix(id, pickPrefix):
		return func() { m.onPick(ctx, rt, i, id) }
	case strings.HasPrefix(id, blDelPrefix):
		return func() { m.onBooklistDelete(ctx, rt, i, strings.TrimPrefix(id, blDelPrefix)) }
	}
	return nil
}

// routeModal 表单提交。
func (m *Module) routeModal(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) func() {
	switch {
	case id == "contest_edit_application":
		return func() { m.onEditSubmit(ctx, rt, i) }
	case strings.HasPrefix(id, "contest_application"):
		return func() { m.onApplySubmit(ctx, rt, i, id) }
	case strings.HasPrefix(id, "contest_confirm_channel_"):
		return func() { m.onConfirmChannelSubmit(ctx, rt, i, strings.TrimPrefix(id, "contest_confirm_channel_")) }
	case strings.HasPrefix(id, "contest_submission_"):
		return func() { m.onSubmissionSubmit(ctx, rt, i, strings.TrimPrefix(id, "contest_submission_")) }
	case strings.HasPrefix(id, "rejection_reason_"):
		return func() { m.onRejectionSubmit(ctx, rt, i, id) }
	case strings.HasPrefix(id, "contest_page_jump_"):
		return func() { m.onPageJumpSubmit(ctx, rt, i, strings.TrimPrefix(id, "contest_page_jump_")) }
	case strings.HasPrefix(id, "award_modal_"):
		return func() { m.onAwardSubmit(ctx, rt, i, strings.TrimPrefix(id, "award_modal_")) }
	}
	return nil
}

// guildName 外部投稿来源服务器的名字（bot 在的话），否则「ID: xxx」。
func guildName(rt *core.Runtime, id string) string {
	if rt.S.State != nil {
		if g, err := rt.S.State.Guild(id); err == nil && g != nil && g.Name != "" {
			return g.Name
		}
	}
	return "ID: " + id
}

func nowStamp() string { return time.Now().Format(time.RFC3339) }
