package summary

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func openStore(t *testing.T) *sql.DB {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st.DB()
}

func TestPresetStore(t *testing.T) {
	ctx := context.Background()
	s := storeFor(openStore(t))
	const g = "1"
	isNew, err := s.save(ctx, preset{GuildID: g, OwnerID: "a", Name: "日报", Model: "m1"}, now)
	if err != nil || !isNew {
		t.Fatal(isNew, err)
	}
	if isNew, _ := s.save(ctx, preset{GuildID: g, OwnerID: "a", Name: "日报", Model: "m2"}, now); isNew {
		t.Fatal("同名应该是更新")
	}
	_, _ = s.save(ctx, preset{GuildID: g, OwnerID: "b", Name: "公开周报", IsPublic: true}, now)
	_, _ = s.save(ctx, preset{GuildID: g, OwnerID: "b", Name: "b的私有"}, now)

	vis, _ := s.visible(ctx, g, "a")
	if len(vis) != 2 || vis[0].Name != "公开周报" || vis[1].Model != "m2" {
		t.Fatalf("a 应看到自己的和公开的（公开在前）：%+v", vis)
	}
	if p, _ := s.get(ctx, g, "a", "公开周报"); p == nil || p.OwnerID != "b" {
		t.Fatal("应能用别人的公开预设")
	}
	if p, _ := s.get(ctx, g, "a", "b的私有"); p != nil {
		t.Fatal("不能用别人的私有预设")
	}
	if n, _ := s.count(ctx, `guild_id=? AND is_public=1`, g); n != 1 {
		t.Fatal(n)
	}
	if ok, _ := s.remove(ctx, g, "a", "公开周报"); ok {
		t.Fatal("不能用自己的身份删别人的")
	}
	if ok, _ := s.remove(ctx, g, "", "公开周报"); !ok {
		t.Fatal("管理应能删")
	}

	// 讨论预设
	if isNew, _ := s.saveDiscussion(ctx, preset{GuildID: g, Name: "讨论", Model: "x"}, "a", now); !isNew {
		t.Fatal("应是新建")
	}
	if isNew, _ := s.saveDiscussion(ctx, preset{GuildID: g, Name: "讨论", Model: "y"}, "b", now); isNew {
		t.Fatal("应是更新")
	}
	d, _ := s.discussion(ctx, g, "讨论")
	if d == nil || d.Model != "y" || d.OwnerID != "a" {
		t.Fatalf("创建人应保留：%+v", d)
	}
	if names, _ := s.discussionNames(ctx, g); len(names) != 1 {
		t.Fatal(names)
	}
	if ok, _ := s.removeDiscussion(ctx, g, "讨论"); !ok {
		t.Fatal("删不掉")
	}
}

func TestFlows(t *testing.T) {
	ctx := context.Background()
	s := storeFor(openStore(t))
	f := flow{ID: "abc123", Kind: flowPreset, GuildID: "1", ChannelID: "2", UserID: "3", PresetName: "日报", CreatedAt: now}
	if err := s.createFlow(ctx, f); err != nil {
		t.Fatal(err)
	}
	got, _ := s.getFlow(ctx, "abc123", now.Add(10*time.Minute))
	if got == nil || got.PresetName != "日报" {
		t.Fatal("会话应该还在")
	}
	got.Model = "改过的"
	_ = s.updateFlow(ctx, *got)
	got, _ = s.getFlow(ctx, "abc123", now)
	if got.Model != "改过的" {
		t.Fatal("改参数没存上")
	}
	if got, _ := s.getFlow(ctx, "abc123", now.Add(31*time.Minute)); got != nil {
		t.Fatal("30 分钟后应该过期")
	}
	if ok, _ := s.takeFlow(ctx, "abc123"); !ok {
		t.Fatal("第一次应能取走")
	}
	if ok, _ := s.takeFlow(ctx, "abc123"); ok {
		t.Fatal("同一张卡只能执行一次")
	}
}

func TestCustomID(t *testing.T) {
	for _, kind := range []string{flowPreset, flowDiscussion} {
		for _, act := range []string{actOK, actEdit, actCancel, actModal} {
			id := customID(act, kind, "0123456789ab")
			a, k, f, ok := parseCustomID(id)
			if !ok || a != act || k != kind || f != "0123456789ab" || len(id) > 100 {
				t.Fatalf("%s → %s %s %s %v", id, a, k, f, ok)
			}
		}
	}
	for _, bad := range []string{"summary:ok:x:1", "summary:zz:p:1", "summary:ok:p:", "op:ok:1", "preset_confirm_x"} {
		if _, _, _, ok := parseCustomID(bad); ok {
			t.Errorf("%q 不该认", bad)
		}
	}
	if !tpbLegacy("preset_confirm_8c1f") || !tpbLegacy("discussion_preset_edit_x") || !tpbLegacy("preset_panel_add_role") || tpbLegacy("summary:ok:p:1") {
		t.Fatal("旧 bot 的卡识别不对")
	}
}

func TestEmbeds(t *testing.T) {
	e := presetEmbed(presetView{Name: "周报", Model: "m", ViewerID: "a", OwnerID: "b", IsPublic: true, Extra: strings.Repeat("字", 2000)}, now)
	if !strings.Contains(e.Title, "🌍（公开预设）") || e.Color != 0x2ecc71 {
		t.Fatal(e.Title)
	}
	names := map[string]string{}
	for _, f := range e.Fields {
		names[f.Name] = f.Value
		if len([]rune(f.Value)) > 1024 {
			t.Fatalf("%s 超过 1024 字", f.Name)
		}
	}
	if names["创建者"] != "<@b>" || names["开始时间"] != "（没填）" || names["模型"] != "m" {
		t.Fatalf("%+v", names)
	}
	for k := range names {
		if strings.Contains(k, "API") {
			t.Fatalf("卡片上不该再有 %s", k)
		}
	}
	l := presetListEmbed([]preset{{Name: "公开", OwnerID: "b", IsPublic: true}, {Name: "我的", OwnerID: "a"}}, "a", 5)
	if l.Footer.Text != "你的私有预设 1/5 · 别人的公开预设 1 个" || !strings.Contains(l.Description, "• 🌍 **公开** · <@b> 的") {
		t.Fatalf("%s\n%s", l.Footer.Text, l.Description)
	}
	m := editModal(&flow{ID: "x", Kind: flowDiscussion, StartTime: "2026-11-01"})
	row := m.Components[0].(discordgo.ActionsRow)
	if ti := row.Components[0].(discordgo.TextInput); ti.Required || ti.Value != "2026-11-01" {
		t.Fatal("讨论预设的时间可以留空，且要带上原值")
	}
	if got := modelChoices("d", nil, "abc"); len(got) != 2 || got[0] != "abc" {
		t.Fatal(got)
	}
	if got := modelChoices("d", []string{"deepseek", "glm", "gpt"}, "G"); len(got) != 2 {
		t.Fatal(got)
	}
	if got := filterNames([]string{"A", "a", "A"}, "a"); len(got) != 2 {
		t.Fatal(got)
	}
}

func TestCommandShape(t *testing.T) {
	cmds := (&Module{}).Commands()
	if len(cmds) != 1 || cmds[0].Name != "总结" {
		t.Fatal("只能有一条 /总结")
	}
	var subs []string
	for _, o := range cmds[0].Options {
		for _, s := range o.Options {
			if s.Type == discordgo.ApplicationCommandOptionSubCommand {
				subs = append(subs, o.Name+" "+s.Name)
			}
			for _, opt := range s.Options {
				if opt.Name == "url" || opt.Name == "api" {
					t.Fatal("不能再让成员填接口地址和密钥")
				}
			}
		}
		if o.Type == discordgo.ApplicationCommandOptionSubCommand {
			subs = append(subs, o.Name)
		}
	}
	want := "频道内容,预设 保存,预设 列表,预设 删除,预设 使用,接口 设置,接口 查看,接口 清除,我的接口 设置,我的接口 查看,我的接口 清除,讨论预设 保存,讨论预设 使用,讨论预设 删除"
	if strings.Join(subs, ",") != want {
		t.Fatalf("%v", subs)
	}
}
