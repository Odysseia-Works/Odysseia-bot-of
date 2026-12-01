package election

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// TieBreak 并列时按哪一类得票率优先。
const (
	TiePublic = "public"
	TieAdmin  = "admin"
)

// Settings 是一个服务器的募选配置（整体存成 JSON，读的时候补默认值）。
//
// 有两项不在这里：
//   - 没有「募选管理权限身份组」：谁能用 /募选管理 只看能力表（election_*）。
//   - 没有 API Token：只从环境变量 ELECTION_APPROVED_API_TOKEN 读。
type Settings struct {
	// 入口频道：发布空位需求 + 自荐入口
	EntryChannelID string `json:"entryChannelId,omitempty"`
	// 大众投票频道
	PublicVoteChannelID string `json:"publicVoteChannelId,omitempty"`
	// 结果公示频道（公示名单、结果、得票明细都发这里）
	ResultChannelID string `json:"resultChannelId,omitempty"`
	// 管理内投频道（每场在每个频道各开一个子区投票）
	AdminVoteChannelIDs []string `json:"adminVoteChannelIds,omitempty"`
	// 大众投票资格身份组
	ActiveRoleIDs []string `json:"activeRoleIds,omitempty"`
	// 管理投票资格身份组
	AdminVoteRoleIDs []string `json:"adminVoteRoleIds,omitempty"`
	// 自荐开放通知身份组：发起时在入口频道 @ 他们
	NominateNotifyRoleIDs []string `json:"nominateNotifyRoleIds,omitempty"`
	// 投票开始通知身份组：大众投票开始时在投票频道 @ 他们
	VoteNotifyRoleIDs []string `json:"voteNotifyRoleIds,omitempty"`
	// 旧募选 bot 的用户 ID（解析频道名单时校验来源）
	OldBotID string `json:"oldBotId,omitempty"`
	// 默认 config_id（候选池 API 和旧 bot 命令共用）
	PoolConfigID string `json:"poolConfigId,omitempty"`
	// 候选池 API 基址（留空用环境变量 ELECTION_APPROVED_API_BASE）
	APIBaseURL string `json:"apiBaseUrl,omitempty"`
	// API 查询用 guild_id（留空用环境变量 ELECTION_APPROVED_API_GUILD_ID，再没有用当前服务器）
	APIGuildID string `json:"apiGuildId,omitempty"`
	// 岗位名过滤 field_name（精确匹配，可选）
	APIFieldName string `json:"apiFieldName,omitempty"`
	// 候选池定时自动拉取（默认关）
	PollEnabled bool `json:"pollEnabled"`
	// 定时拉取间隔（分钟，默认 60，最少 10）
	PollIntervalMinutes int `json:"pollIntervalMinutes"`
	// 大众、管理权重（默认 0.7 : 0.3）
	WeightPublic float64 `json:"weightPublic"`
	WeightAdmin  float64 `json:"weightAdmin"`
	// 启用大众投票、管理投票（默认都启用）
	EnablePublic bool `json:"enablePublic"`
	EnableAdmin  bool `json:"enableAdmin"`
	// 结算后要管理确认才公示（默认否）
	RequireConfirm bool `json:"requireConfirm"`
	// 并列规则（默认 public：大众得票率高者优先）
	TieBreak string `json:"tieBreak"`
}

// 默认值。
const (
	DefaultWeightPublic = 0.7
	DefaultWeightAdmin  = 0.3
	DefaultPollMinutes  = 60
	MinPollMinutes      = 10
)

// DefaultSettings 没配置过的服务器用的配置。
func DefaultSettings() Settings {
	return Settings{
		PollIntervalMinutes: DefaultPollMinutes,
		WeightPublic:        DefaultWeightPublic,
		WeightAdmin:         DefaultWeightAdmin,
		EnablePublic:        true,
		EnableAdmin:         true,
		TieBreak:            TiePublic,
	}
}

// DecodeSettings 读 JSON，缺的项用默认值补（旧数据向前兼容）。读不出来就用默认值。
func DecodeSettings(raw string) Settings {
	s := DefaultSettings()
	if strings.TrimSpace(raw) == "" {
		return s
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return DefaultSettings()
	}
	return s.normalized()
}

// EncodeSettings 存数据库用。
func EncodeSettings(s Settings) string {
	b, _ := json.Marshal(s.normalized())
	return string(b)
}

func (s Settings) normalized() Settings {
	if s.TieBreak != TieAdmin {
		s.TieBreak = TiePublic
	}
	if s.PollIntervalMinutes < MinPollMinutes {
		if s.PollIntervalMinutes <= 0 {
			s.PollIntervalMinutes = DefaultPollMinutes
		} else {
			s.PollIntervalMinutes = MinPollMinutes
		}
	}
	for _, p := range []*[]string{&s.AdminVoteChannelIDs, &s.ActiveRoleIDs, &s.AdminVoteRoleIDs, &s.NominateNotifyRoleIDs, &s.VoteNotifyRoleIDs} {
		*p = dedupe(*p)
	}
	return s
}

func dedupe(ids []string) []string {
	var out []string
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// ParseWeights 权重表单：非负数字、不能同时为 0。
func ParseWeights(pub, adm string) (float64, float64, error) {
	wp, err1 := strconv.ParseFloat(strings.TrimSpace(pub), 64)
	wa, err2 := strconv.ParseFloat(strings.TrimSpace(adm), 64)
	if err1 != nil || err2 != nil || wp < 0 || wa < 0 || wp+wa <= 0 || wp != wp || wa != wa {
		return 0, 0, fmt.Errorf("权重需为非负数字且不能同时为 0（如 0.7 / 0.3）。")
	}
	return wp, wa, nil
}

// fmtWeight 显示权重（去掉多余的 0）。
func fmtWeight(w float64) string { return strconv.FormatFloat(w, 'f', -1, 64) }

func chMention(id string) string {
	if id == "" {
		return "_未设置_"
	}
	return "<#" + id + ">"
}

func chList(ids []string) string {
	if len(ids) == 0 {
		return "_未设置_"
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "<#" + id + ">"
	}
	return strings.Join(out, " ")
}

func roleList(ids []string) string {
	if len(ids) == 0 {
		return "_未设置_"
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "<@&" + id + ">"
	}
	return strings.Join(out, " ")
}

func onOff(b bool, on, off string) string {
	if b {
		return on
	}
	return off
}

// diffSettings 改前 → 改后，一项一行（确认卡和日志用）。
func diffSettings(a, b Settings) []string {
	var out []string
	str := func(name, x, y string) {
		if x != y {
			out = append(out, fmt.Sprintf("%s：%s → %s", name, orNone(x), orNone(y)))
		}
	}
	list := func(name string, x, y []string, f func([]string) string) {
		if !slices.Equal(x, y) {
			out = append(out, fmt.Sprintf("%s：%s → %s", name, f(x), f(y)))
		}
	}
	ch := func(name, x, y string) {
		if x != y {
			out = append(out, fmt.Sprintf("%s：%s → %s", name, chMention(x), chMention(y)))
		}
	}
	ch("入口频道", a.EntryChannelID, b.EntryChannelID)
	ch("大众投票频道", a.PublicVoteChannelID, b.PublicVoteChannelID)
	ch("结果公示频道", a.ResultChannelID, b.ResultChannelID)
	list("管理内投频道", a.AdminVoteChannelIDs, b.AdminVoteChannelIDs, chList)
	list("大众投票资格", a.ActiveRoleIDs, b.ActiveRoleIDs, roleList)
	list("管理投票资格", a.AdminVoteRoleIDs, b.AdminVoteRoleIDs, roleList)
	list("自荐开放通知", a.NominateNotifyRoleIDs, b.NominateNotifyRoleIDs, roleList)
	list("投票开始通知", a.VoteNotifyRoleIDs, b.VoteNotifyRoleIDs, roleList)
	if a.OldBotID != b.OldBotID {
		u := func(id string) string {
			if id == "" {
				return "（无）"
			}
			return "<@" + id + ">"
		}
		out = append(out, fmt.Sprintf("旧 bot：%s → %s", u(a.OldBotID), u(b.OldBotID)))
	}
	str("默认 config_id", a.PoolConfigID, b.PoolConfigID)
	str("API 地址", a.APIBaseURL, b.APIBaseURL)
	str("API guild", a.APIGuildID, b.APIGuildID)
	str("岗位 field_name", a.APIFieldName, b.APIFieldName)
	if a.PollEnabled != b.PollEnabled {
		out = append(out, fmt.Sprintf("定时拉取：%s → %s", onOff(a.PollEnabled, "开", "关"), onOff(b.PollEnabled, "开", "关")))
	}
	if a.PollIntervalMinutes != b.PollIntervalMinutes {
		out = append(out, fmt.Sprintf("定时拉取间隔：%d → %d 分钟", a.PollIntervalMinutes, b.PollIntervalMinutes))
	}
	if a.WeightPublic != b.WeightPublic || a.WeightAdmin != b.WeightAdmin {
		out = append(out, fmt.Sprintf("权重（大众:管理）：%s:%s → %s:%s", fmtWeight(a.WeightPublic), fmtWeight(a.WeightAdmin), fmtWeight(b.WeightPublic), fmtWeight(b.WeightAdmin)))
	}
	if a.EnablePublic != b.EnablePublic {
		out = append(out, fmt.Sprintf("大众投票：%s → %s", onOff(a.EnablePublic, "启用", "关闭"), onOff(b.EnablePublic, "启用", "关闭")))
	}
	if a.EnableAdmin != b.EnableAdmin {
		out = append(out, fmt.Sprintf("管理投票：%s → %s", onOff(a.EnableAdmin, "启用", "关闭"), onOff(b.EnableAdmin, "启用", "关闭")))
	}
	if a.RequireConfirm != b.RequireConfirm {
		out = append(out, fmt.Sprintf("结算二次确认：%s → %s", onOff(a.RequireConfirm, "需要", "否"), onOff(b.RequireConfirm, "需要", "否")))
	}
	if a.TieBreak != b.TieBreak {
		out = append(out, fmt.Sprintf("并列优先：%s → %s", tieLabel(a.TieBreak), tieLabel(b.TieBreak)))
	}
	return out
}

func orNone(s string) string {
	if s == "" {
		return "（无）"
	}
	return "`" + s + "`"
}

func tieLabel(t string) string {
	if t == TieAdmin {
		return "管理得票率优先"
	}
	return "大众得票率优先"
}
