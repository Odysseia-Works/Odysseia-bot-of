package modules

import (
	"slices"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/cmdperm"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/backtop"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/botmsg"
)

func allCommands() []*discordgo.ApplicationCommand {
	cfg := &config.Config{}
	cfg.BackTop.Enabled = true
	var out []*discordgo.ApplicationCommand
	for _, m := range All(cfg) {
		out = append(out, m.Commands()...)
	}
	return out
}

// 入口收拢后的指令清单（含归档 bot 的 /归档 /归档查看 /子区清理）：斜杠、用户右键 2 条、消息右键 6 条（Discord 上限 100 / 15 / 15；右键以前是 5）。
func TestCommandCounts(t *testing.T) {
	var slash, user, msg []string
	for _, c := range allCommands() {
		switch c.Type {
		case discordgo.UserApplicationCommand:
			user = append(user, c.Name)
		case discordgo.MessageApplicationCommand:
			msg = append(msg, c.Name)
		default:
			slash = append(slash, c.Name)
		}
	}
	wantSlash := []string{"bot", "查记录", "解封", "职务", "领取面板", "自助身份组申请-查询我的活跃度", "自助管理", "嵌入恢复", "冲水", "帖子", "改频道名", "回到顶部", "管理", "创作者审核", "投票", "机器人消息", "数据统计", "验证", "分服受控邀请", "总结", "搬石公投", "中层", "中层配置", "归档", "归档查看", "子区清理", "赛事", "查看赛事稿件",
		"论坛标题", "分管轮替", "呼唤蛙人", "募选管理", "标题规范", "答疑组禁言"} // 答疑组永封目前不注册
	wantUser := []string{"处罚", "子区禁言/解除"}
	wantMsg := []string{"删除消息", "标注/取消标注", backtop.MenuName, "处罚这条消息的作者", "搬石公投", botmsg.MenuEdit}
	for _, c := range []struct {
		what      string
		got, want []string
		limit     int
	}{{"斜杠", slash, wantSlash, 100}, {"用户右键", user, wantUser, 15}, {"消息右键", msg, wantMsg, 15}} {
		got, want := slices.Clone(c.got), slices.Clone(c.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s指令：得到 %d 条 %v，应为 %d 条 %v", c.what, len(c.got), c.got, len(c.want), c.want)
		}
		if len(c.got) > c.limit {
			t.Errorf("%s指令 %d 条，超过 Discord 上限 %d", c.what, len(c.got), c.limit)
		}
	}
}

// 除了回到顶部，每条指令都要登记在 cmdperm 对照表里（不然会全员可见）。
func TestCommandsInPermTable(t *testing.T) {
	// 归档 bot 的两条：/归档 靠 Discord 默认权限（管理服务器）隐藏、执行时再查，/归档查看 全员可用。
	// /自助身份组申请-查询我的活跃度 全员可用（只看自己的数字）。
	public := []string{backtop.SlashName, backtop.MenuName, "归档", "归档查看", "自助身份组申请-查询我的活跃度"}
	for _, p := range cmdperm.Build(&config.Config{}, "1", nil, allCommands()) {
		listed := !strings.HasPrefix(p.Note, "不在列表里")
		if listed == slices.Contains(public, p.Name) {
			t.Errorf("指令 %q：在对照表里=%v（%s）", p.Name, listed, p.Note)
		}
	}
}
