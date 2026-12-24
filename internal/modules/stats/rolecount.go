package stats

import (
	"encoding/json"
	"fmt"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// roleMemberCounts 用 Discord 的「各身份组人数」接口（GET /guilds/{id}/roles/member-counts）一次取全。
// 服务器 40 多万人，不可能把成员全拉下来数；这个接口不可用时返回错误，人数显示「—」。
func roleMemberCounts(rt *core.Runtime, guildID string) (map[string]int, error) {
	url := discordgo.EndpointGuildRoles(guildID) + "/member-counts"
	body, err := rt.S.RequestWithBucketID("GET", url, nil, discordgo.EndpointGuildRoles(guildID)+"/member-counts")
	if err != nil {
		return nil, fmt.Errorf("Discord 接口：%s", core.ExplainError(err))
	}
	return parseRoleCounts(body)
}

func parseRoleCounts(body []byte) (map[string]int, error) {
	out := map[string]int{}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("看不懂 Discord 返回的人数：%w", err)
	}
	return out, nil
}
