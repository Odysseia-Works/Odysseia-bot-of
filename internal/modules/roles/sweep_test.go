package roles

import (
	"slices"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	roleAbyss    = "1000000000000000002" // 深渊之钥
	roleEight    = "1000000000000000003" // 老八
	roleVerified = "1000000000000000001" // 已验证
)

func sweepEngine() *policy.Engine {
	return policy.New(&config.Config{Offices: config.Offices{Prerequisites: map[string][]string{
		roleAbyss: {roleVerified},
		roleEight: {roleVerified},
		roleQA:    {roleQAAI},
	}}})
}

func mem(id string, roles ...string) *discordgo.Member {
	return &discordgo.Member{User: &discordgo.User{ID: id}, Roles: roles}
}

func TestSweepScope(t *testing.T) {
	scope := []string{roleAbyss, roleEight}
	if got := sweepScope(scope, []string{roleEight, roleVerified, roleOther}); !slices.Equal(got, []string{roleEight}) {
		t.Fatalf("只扫服务器里真有的组：%v", got)
	}
	if got := sweepScope(scope, []string{roleOther}); len(got) != 0 {
		t.Fatalf("分服里没有这些组，不扫：%v", got)
	}
}

func TestCollectOrphans(t *testing.T) {
	p := sweepEngine()
	page := []*discordgo.Member{
		mem("1", roleAbyss, roleVerified),     // 有前置组，不收
		mem("2", roleAbyss),                   // 缺已验证，收深渊之钥
		mem("3", roleAbyss, roleEight),        // 两个都收
		mem("4", roleQA),                      // 缺前置组，但答疑协管不在补扫范围
		mem("5", roleOther),                   // 跟这些组没关系
		nil,                                   // 防御
		{Roles: []string{roleAbyss}},          // 没有 User，跳过
		mem("6", roleEight, roleOther),        // 缺已验证，收老八
		mem("7", roleVerified),                // 只有已验证
		mem("8", roleQA, roleQAAI, roleEight), // 老八缺已验证
	}
	scope := []string{roleAbyss, roleEight}
	got := collectOrphans(p, scope, page)
	want := []sweepHit{
		{"2", roleAbyss}, {"3", roleAbyss}, {"3", roleEight}, {"6", roleEight}, {"8", roleEight},
	}
	// Orphaned 按 ID 排序，深渊之钥（1337…）在老八（1376…）前面
	if !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}

	// 只扫深渊之钥
	got = collectOrphans(p, []string{roleAbyss}, page)
	if !slices.Equal(got, []sweepHit{{"2", roleAbyss}, {"3", roleAbyss}}) {
		t.Fatalf("只扫指定组：%v", got)
	}
}

func TestSweepTally(t *testing.T) {
	p := sweepEngine()
	scope := []string{roleAbyss, roleEight}
	tl := newSweepTally(scope, true)
	tl.add(3, collectOrphans(p, scope, []*discordgo.Member{mem("1", roleAbyss), mem("2", roleAbyss, roleEight), mem("3", roleVerified, roleAbyss)}))
	tl.add(1, collectOrphans(p, scope, []*discordgo.Member{mem("4", roleEight)}))
	if tl.Scanned != 4 || tl.Found[roleAbyss] != 2 || tl.Found[roleEight] != 2 {
		t.Fatalf("%+v", tl)
	}
	s := tl.summary()
	if !strings.Contains(s, "演练") || !strings.Contains(s, "扫了 4 人") || !strings.Contains(s, "<@&"+roleAbyss+">：缺前置组 2 人") ||
		strings.Contains(s, "收回 ") || !strings.Contains(s, "dry_run 改成 false") {
		t.Fatalf("演练汇总不对：\n%s", s)
	}

	tl.DryRun = false
	tl.record(roleAbyss, revokeDone)
	tl.record(roleAbyss, revokeFailed)
	tl.record(roleEight, revokeDone)
	tl.record(roleEight, revokeSkipped)
	tl.stop("列成员失败：x")
	tl.stop("bot 被暂停（收回到第 3/4 个）")
	s = tl.summary()
	for _, want := range []string{
		"<@&" + roleAbyss + ">：缺前置组 2 人，收回 1，失败 1",
		"<@&" + roleEight + ">：缺前置组 2 人，收回 1，失败 0，再查时已不用收 1",
		"没扫完：列成员失败：x；bot 被暂停",
		"auto_role_revoke_failed",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("汇总里缺「%s」：\n%s", want, s)
		}
	}
	if strings.Contains(s, "演练") {
		t.Fatalf("不是演练：\n%s", s)
	}
	if len(s) > 1900 {
		t.Fatal("汇总太长")
	}
}
