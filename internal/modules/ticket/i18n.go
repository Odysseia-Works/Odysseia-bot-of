package ticket

import "strings"

// 界面文字：中文和英文两套（英文入口建的工单，投诉人看到的全用英文）。大部分沿用原工单 bot 的文案。
// 取的时候 tr(en, 键, "名字", 值, ...)，文字里的 {名字} 换成值。

var texts = map[string][2]string{
	"not_in_guild":   {"请在服务器内使用。", "Please use this in a server."},
	"not_enabled":    {"工单功能没有启用。", "The ticket system is not enabled."},
	"paused":         {"bot 已被暂停，现在不能提交工单。", "The bot is paused; tickets cannot be submitted right now."},
	"op_error":       {"操作出错：{error}", "Something went wrong: {error}"},
	"expired":        {"这一步已经过期了，请从入口重新开始。", "This step has expired. Please start again from the entry panel."},
	"success_title":  {"✅ 操作成功", "✅ Success"},
	"error_title":    {"❌ 操作失败", "❌ Action Failed"},
	"unknown_type":   {"未知类型", "Unknown type"},
	"page":           {"第 {page} / {pages} 页", "Page {page} / {pages}"},
	"prev":           {"上一页", "Previous"},
	"next":           {"下一页", "Next"},
	"rate_limited":   {"你在一小时内已经提交了 {n} 个工单，请稍后再试。", "You have already submitted {n} tickets in the past hour. Please try again later."},
	"entry.title":    {"📋 投诉中心", "📋 Complaint Center"},
	"entry.button":   {"🔒 提交投诉", "🔒 Submit a Complaint"},
	"entry.no_types": {"暂无可用的投诉类型。", "No complaint types are currently available."},
	"entry.description": {
		"如果你在社区中遇到了问题，或对管理团队的工作有意见，可以通过本系统提交投诉或反馈。\n\n" +
			"📌 **提交流程**\n1. 点击下方「提交投诉」按钮\n2. 选择投诉类型\n3. 填写投诉表单\n4. 系统将为你创建一个私密频道\n\n" +
			"🔒 **隐私保护**\n仅你本人和对应处理组成员可见，其他用户无法查看你的投诉内容。",
		"If you have a problem in the community or feedback for the moderation team, you can submit a complaint or report through this system.\n\n" +
			"📌 **How it works**\n1. Click the **Submit a Complaint** button below\n2. Choose a complaint type\n3. Fill out the complaint form\n4. The bot will create a private channel for you\n\n" +
			"🔒 **Privacy**\nOnly you and the relevant handling team can see your complaint. Other users cannot view its contents.",
	},

	"type.title":         {"📋 选择投诉类型", "📋 Choose a Complaint Type"},
	"type.intro":         {"请根据你的需求选择最匹配的投诉类型。", "Please choose the complaint type that best matches your needs."},
	"type.placeholder":   {"选择投诉类型...", "Select a complaint type..."},
	"type.reselect":      {"重新选择", "Choose again"},
	"type.group_line":    {"　　👁 处理组：{groups}", "👁 Handled by: {groups}"},
	"type.no_groups":     {"（无）", "(none)"},
	"type.visible":       {"**可见管理组**：{groups}", "**Visible team**: {groups}"},
	"type.confirm":       {"✅ 确认", "✅ Confirm"},
	"type.cancel":        {"❌ 取消", "❌ Cancel"},
	"type.click_confirm": {"点击 **确认** 开始填写投诉表单。", "Click **Confirm** to fill out the complaint form."},
	"type.not_found":     {"投诉类型不存在，请重新选择。", "That complaint type no longer exists. Please choose again."},
	"type.no_permission": {"⛔ 你没有权限提交此类工单。", "⛔ You are not allowed to submit this ticket type."},
	"type.cancelled":     {"已取消选择。", "Selection cancelled."},

	"form.missing":  {"这些必填项没有填：{fields}。请重新提交。", "These required fields are empty: {fields}. Please submit again."},
	"confirm.title": {"⚠️ 确认提交", "⚠️ Confirm Submission"},
	"confirm.intro": {"你即将提交一份 **{type}**。", "You are about to submit a **{type}**."},
	"confirm.bullets": {
		"提交后系统将：\n• 创建一个仅你和对应处理组可见的私密频道\n• 通知相关处理组成员加入处理\n• 你可以在频道中与处理组直接沟通",
		"After submission, the bot will:\n• Create a private channel visible only to you and the handling team\n• Notify the relevant handling team members\n• Let you communicate directly with the team in that channel",
	},
	"confirm.groups":    {"👁 **可见处理组**：{groups}", "👁 **Visible team**: {groups}"},
	"confirm.continue":  {"确定要继续吗？", "Do you want to continue?"},
	"confirm.submit":    {"✅ 确认提交", "✅ Submit"},
	"confirm.cancel":    {"❌ 取消", "❌ Cancel"},
	"confirm.cancelled": {"已取消提交。", "Submission cancelled."},
	"notice.unconfigured": {
		"⚠️ **未配置**：管理员还没有在工单配置里设置责任提示文案（`templates.default_responsibility_notice` 或类型的 `responsibility_notice`），请联系管理员。",
		"⚠️ **Not configured**: the administrators have not set a responsibility notice in the ticket configuration (`templates.default_responsibility_notice` or the type's `responsibility_notice`). Please contact an administrator.",
	},

	"create.creating": {"正在创建投诉频道...", "Creating your complaint channel..."},
	"create.no_archive": {"还没有配置归档频道（工单编号记在那里），请联系管理员。",
		"No archive channel is configured (ticket numbers are kept there). Please contact an administrator."},
	"create.no_category": {"还没有配置工单分类，或者分类不可用，请联系管理员。",
		"The ticket category is not configured or unavailable. Please contact an administrator."},
	"create.archive_perms": {
		"⚠️ **机器人权限不足**，无法分配工单编号。\n归档频道 <#{channel}> 缺少权限：{permissions}\n请联系服务器管理员为机器人身份组补齐上述权限后重试。",
		"⚠️ **The bot lacks permission** and cannot assign a ticket number.\nThe archive channel <#{channel}> is missing: {permissions}\nPlease ask a server administrator to grant these permissions to the bot role, then try again.",
	},
	"create.category_perms": {
		"⚠️ **机器人权限不足**，无法创建工单频道。\n工单分类 <#{channel}> 缺少权限：{permissions}\n请联系服务器管理员为机器人身份组补齐上述权限后重试。",
		"⚠️ **The bot lacks permission** and cannot create the ticket channel.\nThe ticket category <#{channel}> is missing: {permissions}\nPlease ask a server administrator to grant these permissions to the bot role, then try again.",
	},
	"create.failed":  {"创建频道失败：{error}", "Failed to create the channel: {error}"},
	"create.success": {"✅ 投诉频道已创建：{channel}（{ticket}）", "✅ Complaint channel created: {channel} ({ticket})"},

	"manage.title": {"🛠️ 频道管理面板", "🛠️ Ticket Management"},
	"manage.description": {
		"本面板用于管理投诉频道的各项操作。\n\n" +
			"• 📢 **召唤身份组**（仅管理员可用） — 邀请身份组加入本频道\n" +
			"• 👤 **召唤用户**（管理员或处理组可用） — 邀请特定用户加入本频道\n" +
			"• 🔀 **转接工单**（当前处理组成员或管理员可用） — 将工单转交给正确的投诉类型处理组\n" +
			"• 🗑️ **关闭频道**（仅管理员可用） — 如果处理完毕，可以归档并关闭本投诉频道",
		"Use this panel to manage the complaint ticket.\n\n" +
			"• 📢 **Add a Role** (administrators only) — Give a role access to this channel\n" +
			"• 👤 **Add a User** (administrators or handling team) — Invite a specific user to this channel\n" +
			"• 🔀 **Transfer Ticket** (handling team or administrators) — Move this ticket to the correct team\n" +
			"• 🗑️ **Close Channel** (administrators only) — Archive and close this ticket when resolved",
	},
	"manage.summon_role":      {"📢 召唤身份组", "📢 Add a Role"},
	"manage.summon_user":      {"👤 召唤用户", "👤 Add a User"},
	"manage.transfer":         {"🔀 转接工单", "🔀 Transfer Ticket"},
	"manage.close":            {"🗑️ 关闭频道", "🗑️ Close Channel"},
	"manage.admin_only":       {"仅管理员可使用此功能。", "Administrators only."},
	"manage.admin_or_handler": {"仅管理员或当前工单处理组可使用此功能。", "Administrators or the current handling team only."},
	"manage.not_ticket":       {"当前频道不是工单频道。", "This channel is not a ticket."},
	"manage.archived":         {"这个工单已经归档了。", "This ticket has already been archived."},

	"summon.role_title": {"📢 召唤身份组", "📢 Add a Role"},
	"summon.role_description": {
		"选择要邀请到本频道的身份组。\n\n被选中的身份组的所有成员将被：\n• 添加到频道权限，可以查看和发送消息\n\n⚠️ 为避免骚扰大量成员，不会发送 @mention 通知。\n如有需要，请手动 @ 相关人员。",
		"Choose the role to invite to this channel.\n\nAll members with the selected role will be able to:\n• View the channel and send messages\n\n⚠️ To avoid mass mentions, no @mention notification will be sent.\nMention the relevant people manually if needed.",
	},
	"summon.role_placeholder": {"选择要召唤的身份组...", "Select a role to add..."},
	"summon.user_title":       {"👤 召唤用户", "👤 Add a User"},
	"summon.user_description": {
		"选择要邀请到本频道的用户，最多可选择 10 位。\n\n被选中的用户将被：\n• 添加到频道权限，可以查看和发送消息\n• 收到加入通知",
		"Choose up to 10 users to invite to this channel.\n\nSelected users will be able to:\n• View the channel and send messages\n• Receive a notification that they were added",
	},
	"summon.user_placeholder": {"选择要召唤的用户...", "Select users to add..."},
	"transfer.title":          {"🔀 转接工单", "🔀 Transfer Ticket"},
	"transfer.description": {
		"当前工单类型：**{type}**\n\n请选择要转接到的投诉类型。\n转接后将移除旧处理组权限，并授予新处理组权限。",
		"Current ticket type: **{type}**\n\nChoose the type to transfer this ticket to.\nThe old handling team will lose access and the new team will be granted access.",
	},
	"transfer.placeholder":  {"选择转接目标类型...", "Select the target type..."},
	"transfer.notice_title": {"🔀 工单转接通知", "🔀 Ticket Transferred"},
	"transfer.notice": {"工单已由 <@{user}> 转接。\n**原类型**：{old}\n**新类型**：{new}",
		"This ticket was transferred by <@{user}>.\n**Previous type**: {old}\n**New type**: {new}"},

	"archive.title": {"⚠️ 确认归档", "⚠️ Confirm Archive"},
	"archive.description": {
		"由 {operator} 发起\n\n此操作将对本投诉频道执行归档（仅管理员可操作）：\n• 导出频道内所有消息为归档文件并保存\n• 归档文件将发送至归档频道永久保存\n• 归档完成后，可选择删除本频道\n\n⚠️ 删除频道后内容将无法恢复，请确认所有问题已处理完毕。\n\n确定要继续吗？",
		"Started by {operator}\n\nThis will archive the complaint ticket (administrators only):\n• Export all messages in this channel to an archive file\n• Send the archive to the archive channel for permanent storage\n• After archiving, you can choose to delete this channel\n\n⚠️ Once the channel is deleted its content cannot be restored. Please make sure the ticket is fully resolved.\n\nDo you want to continue?",
	},
	"archive.confirm": {"📦 归档频道", "📦 Archive Channel"},
	"archive.cancel":  {"❌ 取消", "❌ Cancel"},
	"archive.in_progress": {
		"⏳ **正在归档中，请稍等……**\n正在导出本频道的消息并发送至归档频道，完成后会在这里更新结果。",
		"⏳ **Archiving in progress, please wait...**\nExporting this channel's messages and sending them to the archive channel. The result will be posted here when it finishes.",
	},
	"archive.busy": {"这个频道正在归档，请等它结束。", "This channel is already being archived. Please wait for it to finish."},
	"archive.perms": {
		"⚠️ **机器人权限不足**，无法发送归档文件。\n归档频道 <#{channel}> 缺少权限：{permissions}\n请联系服务器管理员为机器人身份组补齐上述权限后重试。",
		"⚠️ **The bot lacks permission** and cannot send the archive file.\nThe archive channel <#{channel}> is missing: {permissions}\nPlease ask a server administrator to grant these permissions to the bot role, then try again.",
	},
	"archive.admin_only":    {"仅管理员可执行此操作。", "Only administrators can perform this action."},
	"archive.success_title": {"✅ 归档完成", "✅ Archive Complete"},
	"archive.success": {
		"本频道的所有消息已成功导出为归档文件，并发送至归档频道保存。\n\n📎 [查看归档]({url})\n\n管理员可点击下方按钮删除本频道，或保留以备后续参考。",
		"All messages in this channel have been exported and sent to the archive channel.\n\n📎 [View archive]({url})\n\nAn administrator can delete this channel below, or keep it for reference.",
	},
	"archive.failed":      {"归档失败：{error}\n频道没有被删除，可以重新点「归档频道」再试。", "Archive failed: {error}\nThe channel was not deleted. You can press Archive Channel to try again."},
	"archive.cancelled":   {"已取消归档操作。", "Archive cancelled."},
	"archive.delete":      {"🗑️ 删除频道", "🗑️ Delete Channel"},
	"archive.keep":        {"❌ 取消", "❌ Cancel"},
	"archive.kept":        {"已取消删除操作，频道保留。", "Deletion cancelled. The channel is kept."},
	"delete.confirm":      {"✅ 确认删除频道", "✅ Confirm Delete"},
	"delete.countdown":    {"频道将在 {seconds} 秒后删除...", "This channel will be deleted in {seconds} seconds..."},
	"delete.failed":       {"删除频道失败：{error}", "Failed to delete the channel: {error}"},
	"delete.not_archived": {"这个工单还没有成功归档，不能删除频道。", "This ticket has not been archived successfully, so the channel cannot be deleted."},

	"notify.title":       {"🔔 新工单通知", "🔔 New Ticket"},
	"notify.type":        {"类型", "Type"},
	"notify.number":      {"工单编号", "Ticket number"},
	"notify.complainant": {"投诉人", "Complainant"},
	"notify.channel":     {"频道", "Channel"},
	"platform.button":    {"在平台上处理", "Handle on the platform"},
}

// tr 取一段界面文字。kv 是成对的「名字, 值」。
func tr(en bool, key string, kv ...string) string {
	v, ok := texts[key]
	if !ok {
		return key
	}
	s := v[0]
	if en && v[1] != "" {
		s = v[1]
	}
	if len(kv) < 2 {
		return s
	}
	rep := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		rep = append(rep, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(rep...).Replace(s)
}

func isEn(locale string) bool { return locale == "en" }

func localeOf(en bool) string {
	if en {
		return "en"
	}
	return "zh"
}

// sep 列表的分隔符。
func sep(en bool) string {
	if en {
		return ", "
	}
	return "、"
}
