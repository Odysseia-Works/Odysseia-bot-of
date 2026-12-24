package proposalgate

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// gatePerms 给当事人在入口频道上单独打开的权限：能看到频道、看到提交面板那条消息、用斜杠指令。
const gatePerms = discordgo.PermissionViewChannel | discordgo.PermissionReadMessageHistory | discordgo.PermissionUseSlashCommands

var numRe = regexp.MustCompile(`\d+`)

// parseTicketNumber 认「123」「工单-123」「#123」这类写法，只能有一串数字。
func parseTicketNumber(s string) (int, bool) {
	all := numRe.FindAllString(strings.TrimSpace(s), -1)
	if len(all) != 1 || len(all[0]) > 9 {
		return 0, false
	}
	n, err := strconv.Atoi(all[0])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// withGate 在原有覆盖上加入口权限（原来拒绝的这几项改成允许，其他不动）。
func withGate(allow, deny int64) (int64, int64) {
	return allow | gatePerms, deny &^ gatePerms
}

// findOverwrite 这个人在频道上原有的单独覆盖。
func findOverwrite(ch *discordgo.Channel, userID string) (allow, deny int64, ok bool) {
	if ch == nil {
		return 0, 0, false
	}
	for _, o := range ch.PermissionOverwrites {
		if o.Type == discordgo.PermissionOverwriteTypeMember && o.ID == userID {
			return o.Allow, o.Deny, true
		}
	}
	return 0, 0, false
}

var ticketNameRe = regexp.MustCompile(`^(?:工单|ticket)-(\d{1,9})$`)

// ticketNumberOfChannel 工单频道名「工单-123」里的编号（工单 bot 和本 bot 的工单模块都这样起名）。
func ticketNumberOfChannel(name string) (int, bool) {
	m := ticketNameRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(name)))
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil && n > 0
}

var snowflakeRe = regexp.MustCompile(`\d{17,20}`)

// candidates 预审频道里一条新消息（或新帖）可能是谁的提案。
//   - 真人自己发的：只认发消息的人和帖主（别人的提案里 @ 到谁不算那个人的提案）。
//   - bot / webhook 代发的（提案 bot 把提交的提案转进预审区）：认帖主、@ 到的人，以及正文和嵌入卡片里
//     出现的用户 ID（代发时通常把发起人写成 <@ID> 或 ID）。
//
// 结果只拿来和「正拿着入口权限的人」比对。
func candidates(m *discordgo.Message, threadOwner string) map[string]bool {
	out := map[string]bool{}
	add := func(id string) {
		if id != "" {
			out[id] = true
		}
	}
	add(threadOwner)
	if m == nil {
		return out
	}
	if m.Author != nil && !m.Author.Bot && m.WebhookID == "" {
		add(m.Author.ID)
		return out
	}
	for _, u := range m.Mentions {
		if u != nil {
			add(u.ID)
		}
	}
	scanText := func(s string) {
		for _, id := range snowflakeRe.FindAllString(s, -1) {
			add(id)
		}
	}
	scanText(m.Content)
	for _, e := range m.Embeds {
		if e == nil {
			continue
		}
		scanText(e.Title)
		scanText(e.Description)
		scanText(e.URL)
		if e.Author != nil {
			scanText(e.Author.Name)
			scanText(e.Author.URL)
		}
		if e.Footer != nil {
			scanText(e.Footer.Text)
		}
		for _, f := range e.Fields {
			if f != nil {
				scanText(f.Name)
				scanText(f.Value)
			}
		}
	}
	return out
}

// inWatch 频道（或它的上级频道）是不是预审频道。
func inWatch(watch []string, channelID, parentID string) bool {
	for _, w := range watch {
		if w == channelID || (parentID != "" && w == parentID) {
			return true
		}
	}
	return false
}
