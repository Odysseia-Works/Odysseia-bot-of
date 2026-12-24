package midtier

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func TestCommands(t *testing.T) {
	cmds := New().Commands()
	if len(cmds) != 2 || cmds[0].Name != "中层" || cmds[1].Name != "中层配置" || len(cmds[0].Options) != 5 || cmds[0].Options[0].Required ||
		cmds[0].Options[1].Name != "改理由" || cmds[0].Options[2].Name != "改时长" || cmds[0].Options[3].Name != "锁帖" || cmds[0].Options[4].Name != "解锁" {
		t.Fatalf("指令不对：%+v", cmds)
	}
	if !config.KnownAction(KindConfig) {
		t.Fatal("mid_config 不在动作表里")
	}
	if _, ok := core.HandlerFor(KindConfig); !ok {
		t.Fatal("mid_config 没注册")
	}
}

func TestDiffAndLimits(t *testing.T) {
	before := store.MidTier{AllowedRoles: []string{"2", "1"}, MaxTimeoutS: 28 * 86400, MaxWarnS: 60 * 86400}
	if d := diff(before, store.MidTier{AllowedRoles: []string{"1", "2", "2"}, MaxTimeoutS: before.MaxTimeoutS, MaxWarnS: before.MaxWarnS}); len(d) != 0 {
		t.Fatalf("顺序、重复不算改动：%v", d)
	}
	after, err := withLimits(before, "2h", "7天")
	if err != nil || after.MaxTimeout() != 2*time.Hour || after.MaxWarn() != 7*24*time.Hour {
		t.Fatalf("改上限不对：%+v %v", after, err)
	}
	after.AllowedRoles = []string{"1", "3"}
	d := diff(before, after)
	if len(d) != 3 || !strings.Contains(d[0], "加 <@&3>") || !strings.Contains(d[0], "去掉 <@&2>") ||
		d[1] != "禁言上限：28 天 → 2 小时" || d[2] != "警告上限：60 天 → 7 天" {
		t.Fatalf("对比不对：%v", d)
	}
	for _, bad := range [][2]string{{"366d", "7d"}, {"x", "7d"}, {"1h", "y"}, {"1h", "400d"}} {
		if _, err := withLimits(before, bad[0], bad[1]); err == nil {
			t.Errorf("%v 应报错", bad)
		}
	}
	if after, err := withLimits(before, "90d", "7d"); err != nil || after.MaxTimeout() != 90*24*time.Hour {
		t.Errorf("中层禁言上限可以超过 28 天：%+v %v", after, err)
	}
	if compactDuration(28*24*time.Hour) != "28d" || compactDuration(3*time.Hour) != "3h" || compactDuration(90*time.Minute) != "90m" {
		t.Error("compactDuration 不对")
	}
}

// 安全：@everyone、找不到、bot 自带、带管理权限、管理组、职务不比操作者低的组都不能加。
func TestRoleProblems(t *testing.T) {
	const g = "100"
	infos := map[string]roleInfo{
		"1": {Exists: true},
		"2": {Exists: true, Managed: true},
		"3": {Exists: true, Perms: discordgo.PermissionBanMembers},
		"4": {Exists: true, Perms: discordgo.PermissionModerateMembers}, // 禁言权限不算管理类
		"5": {Exists: true},
		"6": {Exists: true},
	}
	info := func(id string) roleInfo { return infos[id] }
	admin := func(id string) bool { return id == "5" }
	rankOK := func(id string) bool { return id != "6" }
	if p := roleProblems(g, []string{"1", "4"}, info, admin, rankOK); len(p) != 0 {
		t.Fatalf("正常的组不该拦：%v", p)
	}
	for id, want := range map[string]string{g: "@everyone", "9": "找不到", "2": "bot", "3": "管理类权限", "5": "管理组", "6": "职务"} {
		p := roleProblems(g, []string{id}, info, admin, rankOK)
		if len(p) != 1 || !strings.Contains(p[0], want) {
			t.Errorf("%s：应报「%s」，得到 %v", id, want, p)
		}
	}
}

func TestMergeSeedRoles(t *testing.T) {
	seed := store.MidTier{AllowedRoles: []string{"1", "2", "3"}}
	// 配置文件写进去的：补新加的，原来的顺序和上限不动
	cur := store.MidTier{AllowedRoles: []string{"2", "1"}, MaxTimeoutS: 5, Source: store.MidTierFromConfig}
	got, added := mergeSeedRoles(cur, seed)
	if !slices.Equal(added, []string{"3"}) || !slices.Equal(got.AllowedRoles, []string{"2", "1", "3"}) || got.MaxTimeoutS != 5 {
		t.Fatalf("got %+v added %v", got, added)
	}
	if !slices.Equal(cur.AllowedRoles, []string{"2", "1"}) {
		t.Fatal("不该改到原来的切片")
	}
	// 改过的、TPB 导入的不动
	for _, src := range []string{store.MidTierEdited, store.MidTierFromTPB} {
		c := store.MidTier{AllowedRoles: []string{"1"}, Source: src}
		if got, added := mergeSeedRoles(c, seed); len(added) != 0 || !slices.Equal(got.AllowedRoles, []string{"1"}) {
			t.Fatalf("%s 不该动：%+v", src, got)
		}
	}
	// 都有了就不动
	if _, added := mergeSeedRoles(store.MidTier{AllowedRoles: []string{"3", "2", "1"}, Source: store.MidTierFromConfig}, seed); len(added) != 0 {
		t.Fatal("都有了不该补")
	}
}
