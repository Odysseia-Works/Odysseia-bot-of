package voting

// 这个文件都是纯函数：解析表单、渲染面板和结果。

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

const (
	maxOptions   = 10
	maxOptionLen = 50
	maxMinutes   = 7 * 24 * 60 // 最长 7 天

	btnSetup    = "vote_setup"
	modalSetup  = "vote_setup_modal"
	btnResult   = "vote_result_" // vote_result_<投票ID>
	btnOption   = "vote_"        // vote_<投票ID>_<选项序号>
	colorOpen   = 0x0099FF
	colorResult = 0x00FF00
	colorEnded  = 0xFF6B6B
)

// 投票 ID 的格式：vote_<36 进制毫秒>_<8 位十六进制>。ID 格式和按钮的 custom_id 为了识别旧数据保留，
// 导入的进行中投票，旧面板上的按钮照样能点。
var voteIDPattern = regexp.MustCompile(`^vote_[0-9a-z]+_[0-9a-f]{8}$`)

// Vote 是一场投票。
type Vote struct {
	ID        string
	GuildID   string
	ChannelID string
	MessageID string
	Title     string
	Options   []string
	Roles     []string // 允许投票的身份组，空＝所有人
	Anonymous bool
	RealTime  bool
	CreatedBy string
	CreatedAt time.Time
	EndAt     time.Time
	Status    string
}

const (
	statusOpen   = "open"
	statusClosed = "closed"
)

// parseOptionID 解析选项按钮：vote_<投票ID>_<序号>。投票 ID 自己带下划线，所以从最后一个下划线切。
func parseOptionID(customID string) (voteID string, idx int, ok bool) {
	if !strings.HasPrefix(customID, btnOption) || strings.HasPrefix(customID, btnResult) {
		return "", 0, false
	}
	cut := strings.LastIndex(customID, "_")
	if cut <= len(btnOption) {
		return "", 0, false
	}
	voteID = customID[len(btnOption):cut]
	n, err := strconv.Atoi(customID[cut+1:])
	if err != nil || n < 0 || !voteIDPattern.MatchString(voteID) {
		return "", 0, false
	}
	return voteID, n, true
}

// parseResultID 解析「查看当前结果」按钮：vote_result_<投票ID>。
func parseResultID(customID string) (string, bool) {
	id, found := strings.CutPrefix(customID, btnResult)
	return id, found && voteIDPattern.MatchString(id)
}

// parseOptions 校验投票选项（英文逗号分隔）。
func parseOptions(text string) ([]string, error) {
	var out []string
	for _, s := range strings.Split(text, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 && strings.TrimSpace(text) == "" {
		return nil, errors.New("投票选项不能为空")
	}
	if len(out) < 2 {
		return nil, errors.New("至少需要两个投票选项")
	}
	if len(out) > maxOptions {
		return nil, fmt.Errorf("投票选项不能超过%d个", maxOptions)
	}
	seen := map[string]bool{}
	for _, o := range out {
		if seen[o] {
			return nil, errors.New("投票选项不能重复")
		}
		seen[o] = true
	}
	for _, o := range out {
		if utf8.RuneCountInString(o) > maxOptionLen {
			return nil, fmt.Errorf("单个选项长度不能超过%d个字符", maxOptionLen)
		}
	}
	return out, nil
}

var durationUnits = []struct {
	re  *regexp.Regexp
	min int
}{
	{regexp.MustCompile(`(\d+)\s*d(?:ays|ay)?`), 24 * 60},
	{regexp.MustCompile(`(\d+)\s*h(?:ours|our)?`), 60},
	{regexp.MustCompile(`(\d+)\s*m(?:inutes|inute|in)?`), 1},
}

var leadingDigits = regexp.MustCompile(`^\d+`)

// parseEndTime 解析「投票结束时间」，返回分钟数。支持 6d4h27m、72h、30min、5days2hours，或直接写分钟数。
func parseEndTime(text string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(text))
	if s == "" {
		return 0, errors.New("结束时间不能为空")
	}
	total, matched := 0, false
	for _, u := range durationUnits {
		for _, m := range u.re.FindAllStringSubmatch(s, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				return 0, errors.New("结束时间不能超过7天")
			}
			total += n * u.min
			matched = true
		}
	}
	if !matched {
		d := leadingDigits.FindString(s)
		if d == "" {
			return 0, errors.New("时间格式错误。支持格式：30（分钟）、6d4h27m（6天4小时27分钟）、72h（72小时）、30min（30分钟）等")
		}
		n, err := strconv.Atoi(d)
		if err != nil {
			return 0, errors.New("结束时间不能超过7天")
		}
		total = n
	}
	if total <= 0 {
		return 0, errors.New("结束时间必须大于0")
	}
	if total > maxMinutes {
		return 0, errors.New("结束时间不能超过7天")
	}
	return total, nil
}

// parseSettings 解析「匿名:是/否,实时显示:是/否」。默认实名、实时显示。中文逗号和冒号也认。
func parseSettings(text string) (anonymous, realTime bool) {
	realTime = true
	text = strings.NewReplacer("，", ",", "：", ":").Replace(text)
	for _, pair := range strings.Split(text, ",") {
		k, v, _ := strings.Cut(pair, ":")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		yes := v == "是" || v == "true"
		switch k {
		case "匿名", "匿名投票":
			anonymous = yes
		case "实时显示", "实时":
			realTime = yes
		}
	}
	return anonymous, realTime
}

var roleRef = regexp.MustCompile(`^(?:<@&)?(\d{15,22})>?$`)

// resolveRoles 把「允许投票的身份组」（名字，英文逗号分隔；也可以写 ID 或 <@&ID>）换成 ID。
func resolveRoles(text string, guildRoles []*discordgo.Role) ([]string, error) {
	var ids, missing []string
	for _, name := range strings.Split(text, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		found := ""
		if m := roleRef.FindStringSubmatch(name); m != nil {
			for _, r := range guildRoles {
				if r.ID == m[1] {
					found = r.ID
				}
			}
		}
		if found == "" {
			for _, r := range guildRoles {
				if strings.EqualFold(r.Name, name) {
					found = r.ID
					break
				}
			}
		}
		if found == "" {
			missing = append(missing, name)
			continue
		}
		dup := false
		for _, id := range ids {
			dup = dup || id == found
		}
		if !dup {
			ids = append(ids, found)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("找不到以下身份组: %s", strings.Join(missing, ", "))
	}
	return ids, nil
}

// canVote 这个人能不能投（没限制身份组就是所有人）。
func canVote(v *Vote, memberRoles []string) bool {
	if len(v.Roles) == 0 {
		return true
	}
	for _, need := range v.Roles {
		for _, has := range memberRoles {
			if need == has {
				return true
			}
		}
	}
	return false
}

// ---- 渲染 ----

// tally[i] 是投了第 i 个选项的人，按投票先后。
type tally [][]string

func (t tally) total() int {
	n := 0
	for _, v := range t {
		n += len(v)
	}
	return n
}

func (t tally) count(i int) int {
	if i < len(t) {
		return len(t[i])
	}
	return 0
}

func percent(n, total int) string {
	if total == 0 {
		return "0"
	}
	return fmt.Sprintf("%.1f", float64(n)/float64(total)*100)
}

func progressBar(n, total, length int) string {
	if total == 0 {
		return strings.Repeat("▱", length)
	}
	filled := int(math.Floor(float64(n)/float64(total)*float64(length) + 0.5))
	filled = max(0, min(length, filled))
	return strings.Repeat("▰", filled) + strings.Repeat("▱", length-filled)
}

func footer(v *Vote) *discordgo.MessageEmbedFooter {
	kind := "实名投票"
	if v.Anonymous {
		kind = "匿名投票"
	}
	return &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("投票ID: %s | %s", v.ID, kind)}
}

// panelEmbed 进行中的投票面板。
func panelEmbed(v *Vote, t tally, now time.Time) *discordgo.MessageEmbed {
	total := t.total()
	var b strings.Builder
	switch {
	case v.RealTime && total > 0:
		b.WriteString("**当前投票结果：**\n")
		for i, opt := range v.Options {
			fmt.Fprintf(&b, "%d️⃣ %s: %d票 (%s%%)\n%s\n\n", i+1, opt, t.count(i), percent(t.count(i), total), progressBar(t.count(i), total, 10))
		}
		fmt.Fprintf(&b, "总票数: %d\n\n", total)
	case !v.RealTime:
		b.WriteString("**投票选项：**\n")
		for i, opt := range v.Options {
			fmt.Fprintf(&b, "%d️⃣ %s\n", i+1, opt)
		}
		fmt.Fprintf(&b, "\n总参与人数: %d\n\n", total)
	default:
		b.WriteString("**投票选项：**\n")
		for i, opt := range v.Options {
			fmt.Fprintf(&b, "%d️⃣ %s\n", i+1, opt)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "⏰ 投票截止: <t:%d:F>\n", v.EndAt.Unix())
	fmt.Fprintf(&b, "⏱️ 剩余时间: <t:%d:R>", v.EndAt.Unix())
	return &discordgo.MessageEmbed{
		Title:       "📊 " + v.Title,
		Description: b.String(),
		Color:       colorOpen,
		Footer:      footer(v),
		Timestamp:   now.Format(time.RFC3339),
	}
}

// panelComponents 选项按钮（一行 5 个），不实时显示的投票再加一个「查看当前结果」。
func panelComponents(v *Vote) []discordgo.MessageComponent {
	var rows []discordgo.MessageComponent
	row := discordgo.ActionsRow{}
	for i, opt := range v.Options {
		if i > 0 && i%5 == 0 {
			rows = append(rows, row)
			row = discordgo.ActionsRow{}
		}
		row.Components = append(row.Components, discordgo.Button{
			Label:    truncate(fmt.Sprintf("%d️⃣ %s", i+1, opt), 80),
			Style:    discordgo.PrimaryButton,
			CustomID: fmt.Sprintf("%s%s_%d", btnOption, v.ID, i),
		})
	}
	if len(row.Components) > 0 {
		rows = append(rows, row)
	}
	if !v.RealTime {
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "📈 查看当前结果", Style: discordgo.SecondaryButton, CustomID: btnResult + v.ID},
		}})
	}
	return rows
}

// resultEmbed 结果：按票数从高到低，实名投票列出投票人。ended 为 true 是到期后的最终公布。
func resultEmbed(v *Vote, t tally, ended bool, now time.Time) *discordgo.MessageEmbed {
	type item struct {
		opt    string
		voters []string
	}
	items := make([]item, len(v.Options))
	for i, opt := range v.Options {
		items[i].opt = opt
		if i < len(t) {
			items[i].voters = t[i]
		}
	}
	sort.SliceStable(items, func(a, b int) bool { return len(items[a].voters) > len(items[b].voters) })
	total := t.total()

	// 实名投票的人数多了会超过嵌入 4096 字的上限：每个选项列出的人数按剩余空间平分。
	const budget = 3600
	fixed := 0
	for _, it := range items {
		fixed += utf8.RuneCountInString(it.opt) + 60
	}
	perOption := 0
	if !v.Anonymous && len(items) > 0 {
		perOption = max(0, (budget-fixed)/len(items)/24) // 一个 <@ID> 加分隔大约 24 字
	}

	var b strings.Builder
	b.WriteString("**最终投票结果：**\n\n")
	for i, it := range items {
		medal := fmt.Sprintf("%d️⃣", i+1)
		switch i {
		case 0:
			medal = "🥇"
		case 1:
			medal = "🥈"
		case 2:
			medal = "🥉"
		}
		fmt.Fprintf(&b, "%s **%s**\n", medal, it.opt)
		fmt.Fprintf(&b, "%s %d票 (%s%%)\n", progressBar(len(it.voters), total, 15), len(it.voters), percent(len(it.voters), total))
		if !v.Anonymous && len(it.voters) > 0 {
			show := it.voters
			if len(show) > perOption {
				show = show[:perOption]
			}
			names := make([]string, len(show))
			for k, id := range show {
				names[k] = "<@" + id + ">"
			}
			b.WriteString("👥 " + strings.Join(names, ", "))
			if rest := len(it.voters) - len(show); rest > 0 {
				if len(show) > 0 {
					b.WriteString(" ")
				}
				fmt.Fprintf(&b, "等 %d 人", len(it.voters))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "🗳️ 总票数: %d", total)

	e := &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("📊 %s - 投票结果", v.Title),
		Description: b.String(),
		Color:       colorResult,
		Footer:      footer(v),
		Timestamp:   now.Format(time.RFC3339),
	}
	if ended {
		e.Title = fmt.Sprintf("🔒 %s - 投票已结束", v.Title)
		e.Color = colorEnded
	}
	return e
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
