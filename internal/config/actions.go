package config

// 能力表里能写的动作。新增动作要先加在这里，否则配置文件会报错。
var knownActions = map[string]string{
	// 处罚
	"timeout":     "禁言",
	"untimeout":   "解除禁言",
	"warn":        "警告",
	"ban":         "封禁",
	"unban":       "解封",
	"kick":        "踢出",
	"revoke":      "撤销处罚",
	"history":     "查处罚记录",
	"ban_request": "申请封禁",
	"ban_batch":   "批量永封",
	// 消息
	"delete_message":    "删消息",
	"delete_first_post": "删帖子首楼",
	"purge":             "批量删消息",
	"embed_restore":     "恢复消息嵌入",
	// 身份组
	"role_add":     "加身份组",
	"role_remove":  "减身份组",
	"role_claim":   "自助领取身份组",
	"role_unclaim": "自助退出身份组",
	"role_panel":   "发布领取面板",
	// 管理在 /领取面板 设置 里改身份组领取规则（存在数据库里，配置文件的 role_apply 只当初始值）
	"role_rule_edit": "修改身份组领取规则",
	// 荣誉身份组：维护名单（/管理 荣誉身份组），以及给、摘荣誉组、改它的领取规则（只给 admin）
	"honor_manage": "管理荣誉身份组",
	// 帖子和频道
	"thread_lock":    "锁帖",
	"thread_unlock":  "解锁帖子",
	"thread_archive": "归档帖子",
	"thread_pin":     "置顶帖子",
	"thread_delete":  "删帖",
	"slowmode":       "慢速模式",
	"thread_rename":  "改帖子名称",
	"thread_kick":    "移出帖子",
	"thread_mute":    "帖内禁言",
	"message_pin":    "标注消息",
	"channel_rename": "改频道名",
	// 系统
	"bot_pause": "暂停 bot",
	// 管理功能（/管理；四字在 /处罚 面板里）
	"invites_pause":    "关门（暂停服务器邀请）",
	"invites_resume":   "开门（恢复服务器邀请）",
	"role_bulk":        "批量加减身份组",
	"channel_grant":    "频道授权（批量加减频道权限）",
	"forum_retag":      "论坛换标签（批量把旧标签换成新标签）",
	"fourword_punish":  "四字处罚",
	"fourword_restore": "四字恢复",
	"aff_punish":       "aff 处罚",
	"aff_backfill":     "aff 补录",
	// 创作者审核
	"creator_claim": "创作者审核",
	"creator_entry": "管理创作者审核入口",
	// 投票和通知身份组
	"vote_create":  "发起投票",
	"notify_panel": "发布通知身份组入口",
	"notify_role":  "自助通知身份组",
	// 以 bot 名义发言
	"botmsg_send":      "以 bot 名义发消息",
	"botmsg_send_ping": "以 bot 名义发消息并 @ 提醒",
	"botmsg_edit":      "编辑 bot 消息",
	"call_everyone":    "呼叫所有人",
	"notify_push":      "推送通知（@ 通知身份组）",
	// 数据统计（替代已停用的 Odysseia-Stats）：只读，结果只有自己看得到
	"stats_view": "查看数据统计",
	// 答题验证（/验证）
	"verify_admin": "管理答题验证",
	"verify_query": "查询成员答题状态",
	"verify_reset": "重置成员答题记录",
	// 分服受控邀请（/分服受控邀请）
	"invite_request":   "申请分服邀请码",
	"invite_view":      "查看受控邀请配置和记录",
	"invite_toggle":    "开关受控邀请",
	"invite_entry":     "发布或刷新受控邀请入口",
	"invite_revoke":    "撤销受控邀请码",
	"invite_blacklist": "受控邀请黑名单",
	// 频道总结（/总结）。只看有没有这个动作和 scope、per_hour；approval 不起作用（不弹确认卡）。
	"summary_run":        "频道总结",
	"summary_admin":      "管理所有总结预设",
	"summary_discussion": "管理讨论专用总结预设",
	"summary_api":        "设置频道总结的 AI 接口",
	// 搬石公投（自助管理投票）
	"selfmod_delete":       "搬石公投：删除搬屎消息",
	"selfmod_mute":         "搬石公投：禁言（含极端不适禁言）",
	"selfmod_archive_view": "搬石公投：自助领取归档查看身份组",
	"selfmod_config":       "搬石公投：查看配置、管理黑名单",
	// 中层处罚（/中层、/中层配置）。mid_* 是上限：还要身份组在数据库的中层可用名单里才能用；
	// 禁言、警告的时长上限也在数据库里（/中层配置 改），能力表里的 max 不用写。
	"mid_timeout":   "中层禁言",
	"mid_warn":      "中层警告",
	"mid_untimeout": "中层解除禁言",
	"mid_config":    "修改中层配置",
	// 答疑组专用禁言（/答疑组禁言，用法与 Odysseia-Main 的同名指令兼容）。qa_timeout 禁言（可同时警告），
	// qa_warn 只警告、禁言时附加警告。代码里有硬上限（禁言 7 天、警告 30 天），能力表的 max 可以再收紧。
	"qa_timeout": "答疑组禁言",
	"qa_warn":    "答疑组警告",
	// /答疑组永封：理由固定、不删消息。不要写 approval: direct（封禁要发起人自己确认一次）。
	"qa_ban": "答疑组永封",
	// 赛事（/赛事、/查看赛事稿件、/管理 赛事）。都是上限：主办人＝申请人、审核员身份组这些细的判断在模块里，
	// 与 TPB 的 contestPermissions.js 对应。
	"contest_submit":   "赛事投稿、查看赛事稿件",
	"contest_apply":    "申请举办赛事",
	"contest_organize": "赛事主办人操作（拒稿、获奖、完赛、改赛事信息、参赛身份组）",
	"contest_review":   "审核赛事申请、管理书单、绑定参赛身份组",
	"contest_admin":    "赛事系统设置",
	// 论坛标题导出（/论坛标题）
	"forum_title_export": "论坛标题：查看列表、导出帖子标题和 Tag",
	"forum_title_edit":   "论坛标题：添加、移除导出的论坛",
	// 分管身份组轮替（/分管轮替、/呼唤蛙人）
	"rotation_config": "修改分管轮替配置",
	"rotation_run":    "分管轮替：立即问询、结算、招募、结束招募",
	"rotation_view":   "查看分管轮替配置和记录",
	"rotation_apply":  "申请担任分管身份组（公开招募）",
	"frog_call":       "呼唤蛙人",
	// 募选（/募选管理、/募选测试）
	"election_view":   "查看募选（候选池、报名、进行中的场次）",
	"election_manage": "募选管理（发起、取消、打回恢复、推进阶段、结算公示、导入候选池）",
	"election_config": "修改募选配置",
	"election_test":   "募选测试（造测试数据，只在测试模式可用）",
	// 标题规范（/标题规范）。一项对应 title-guard 的一种「能力」，
	// 在能力表里写给哪些身份组。
	"titleguard_review":   "标题规范·复核（处理申诉、执行或关闭案件）",
	"titleguard_override": "标题规范·覆盖（通知上直接放行、豁免、还原）",
	"titleguard_dict":     "标题规范·词表（词典、互斥关系、分词词库、TAG 映射）",
	"titleguard_settings": "标题规范·设置（总开关、自动整改、宽限时长、论坛纳管、队列）",
	"titleguard_alert":    "标题规范·接警（被 @、查看 AI 判定依据，不含操作权限）",
	// 工单（/工单、工单频道里的管理面板）。成员提交工单不看能力表（没验证的人也要能投诉），
	// 谁能提交哪种类型由工单配置的 submitter_role_groups 管。
	// ticket_summon_user、ticket_transfer 是上限：除了有 ticket_close 的管理员，还得是这个工单当前处理组的人才能用。
	"ticket_panel":       "工单：发布入口面板、重发管理面板",
	"ticket_config":      "工单：查看、下载、上传、重载配置",
	"ticket_summon_role": "工单：召唤身份组",
	"ticket_summon_user": "工单：召唤用户",
	"ticket_transfer":    "工单：转接类型",
	"ticket_close":       "工单：关闭并归档",
	"ticket_delete":      "工单：归档后删除频道",
	// 提案入口通行（proposalgate）：在「提案沟通」工单里给当事人发、撤销提案许可，发布提案入口面板。
	"proposal_permit": "提案许可：在工单里发放、撤销，发布提案入口面板",
	// 许愿区（wishboard）：许愿、认领建设合作谁都能用，不看能力表。
	"wish_manage":      "许愿区：发布入口面板、撤下愿望、代为结愿、移出冒险者",
	"wish_claim_large": "许愿区：认领「大型工程」",
	// 主服和分服身份组同步（rolesync，/身份组同步）。能动哪些组还要看排位、荣誉组和 role_sync.pairs 的 fix。
	"role_sync_view": "身份组同步：对照、查人",
	"role_sync_fix":  "身份组同步：修复、开关自动修复",
}

func KnownAction(k string) bool { _, ok := knownActions[k]; return ok }

// ActionLabel 返回动作的中文名。
func ActionLabel(k string) string {
	if v, ok := knownActions[k]; ok {
		return v
	}
	return k
}
