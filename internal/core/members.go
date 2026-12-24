package core

import (
	"context"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	// MemberPageSize Discord 列成员接口一页最多 1000 人。
	MemberPageSize    = 1000
	memberPageRetries = 3
)

// MembersPage 列一页全服成员（after 之后的 MemberPageSize 个），失败了退避重试几次（discordgo 自己会等 429）。
func (rt *Runtime) MembersPage(ctx context.Context, guildID, after string) ([]*discordgo.Member, error) {
	var err error
	for try := 0; try <= memberPageRetries; try++ {
		if try > 0 && !Sleep(ctx, time.Duration(try)*5*time.Second) {
			return nil, ctx.Err()
		}
		var page []*discordgo.Member
		page, err = rt.S.GuildMembers(guildID, after, MemberPageSize, discordgo.WithContext(ctx))
		if err == nil {
			return page, nil
		}
	}
	return nil, err
}

// Sleep 等 d，ctx 取消了提前返回 false。
func Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
