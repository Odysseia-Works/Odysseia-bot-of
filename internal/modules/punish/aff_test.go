package punish

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func affRuntime(t *testing.T) *core.Runtime {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &core.Runtime{Cfg: &config.Config{}, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// 默认档位：第 1 次警告 3 天，第 2 次起禁言 3 天并警告 30 天，次数超过档数用最后一档。
func TestAffTiers(t *testing.T) {
	var f config.Aff
	cases := map[int]string{0: "警告 3 天", 1: "禁言 3 天，同时警告 30 天", 5: "禁言 3 天，同时警告 30 天", -1: "警告 3 天"}
	for prior, want := range cases {
		if got := f.Tier(prior).Summary(); got != want {
			t.Errorf("以前 %d 次：得到 %q，应为 %q", prior, got, want)
		}
	}
	if f.Reason() == "" {
		t.Error("默认理由不能空")
	}
	f.Tiers = []config.AffTier{{Mute: config.Duration(time.Hour)}}
	if got := f.Tier(3).Summary(); got != "禁言 1 小时" {
		t.Errorf("自定义档位：%q", got)
	}
}

func TestAffDMNote(t *testing.T) {
	var f config.Aff
	first := affDMNote(f, 1)
	if !strings.Contains(first, "第 1 次") || !strings.Contains(first, "禁言 3 天，同时警告 30 天") {
		t.Errorf("第 1 次要提示下一档：%s", first)
	}
	last := affDMNote(f, 2)
	if !strings.Contains(last, "从重处理") || strings.Contains(last, "升级为") {
		t.Errorf("最后一档不再提示升级：%s", last)
	}
	f.NextTip = "下次：{next}"
	if got := affDMNote(f, 1); !strings.Contains(got, "下次：禁言 3 天") {
		t.Errorf("自定义提示：%s", got)
	}
}

// 补录只写一条 aff 记次；次数所有服务器合计，撤销的和导入的历史记录不算；发起后次数变了不执行。
func TestAffBackfillAndCount(t *testing.T) {
	ctx := context.Background()
	rt := affRuntime(t)
	h := affAction{backfill: true}
	a := AffAction(true, "u1", "", "", "")
	a.ID, a.GuildID, a.ActorID = "op1", "g1", "admin"
	a.Extra[extraAffPrior] = "0"
	res, err := h.Execute(ctx, rt, a)
	if err != nil || !strings.Contains(res, "现在有效 1 次") {
		t.Fatalf("补录：%q %v", res, err)
	}
	// 另一个服务器的记次也算；历史记录和撤销的不算
	ins := func(p store.Punishment) int64 {
		id, err := rt.Store.InsertPunishment(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	ins(store.Punishment{GuildID: "g2", UserID: "u1", Kind: kindAffMark, ActionID: "op2"})
	ins(store.Punishment{GuildID: "g1", UserID: "u1", Kind: kindAffMark, Source: "history:Odysseia-Main"})
	rev := ins(store.Punishment{GuildID: "g1", UserID: "u1", Kind: kindAffMark, ActionID: "op3"})
	if err := rt.Store.RevokePunishment(ctx, rev, "admin", "错了"); err != nil {
		t.Fatal(err)
	}
	ins(store.Punishment{GuildID: "g1", UserID: "u2", Kind: kindAffMark})
	if n, err := affCount(ctx, rt, "u1"); err != nil || n != 2 {
		t.Fatalf("有效次数：%d %v", n, err)
	}

	// 发起时是 1 次，现在已经 2 次：不执行
	b := AffAction(true, "u1", "", "", "")
	b.ID, b.GuildID = "op4", "g1"
	b.Extra[extraAffPrior] = "1"
	if _, err := h.Execute(ctx, rt, b); err == nil || !strings.Contains(err.Error(), "刚刚变了") {
		t.Fatalf("次数变了要拒绝：%v", err)
	}
	list, _ := rt.Store.ListPunishments(ctx, "u1", 20)
	if len(list) != 4 {
		t.Errorf("拒绝时不能写记录：%d 条", len(list))
	}
	if list[len(list)-1].Source != affBackfillSource || !strings.Contains(list[len(list)-1].Reason, "补录") {
		t.Errorf("补录记录：%+v", list[len(list)-1])
	}
}

// 撤销 aff 处罚的任何一条，同一次的禁言、附加警告、记次一起撤；普通处罚和补录不连带。
func TestAffGroup(t *testing.T) {
	ctx := context.Background()
	rt := affRuntime(t)
	ins := func(p store.Punishment) *store.Punishment {
		id, err := rt.Store.InsertPunishment(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		q, _ := rt.Store.GetPunishment(ctx, id)
		return q
	}
	to := ins(store.Punishment{ActionID: "a1", GuildID: "g", UserID: "u", Kind: "timeout"})
	w := ins(store.Punishment{ActionID: "a1", GuildID: "g", UserID: "u", Kind: "warn"})
	m := ins(store.Punishment{ActionID: "a1", GuildID: "g", UserID: "u", Kind: kindAffMark})
	ids := func(l []*store.Punishment) []int64 {
		var out []int64
		for _, p := range l {
			out = append(out, p.ID)
		}
		return out
	}
	if g := ids(affGroup(ctx, rt, to)); len(g) != 2 || g[0] != w.ID || g[1] != m.ID {
		t.Errorf("撤禁言要连带警告和记次：%v", g)
	}
	if g := ids(affGroup(ctx, rt, m)); len(g) != 2 {
		t.Errorf("撤记次要连带禁言和警告：%v", g)
	}
	_ = rt.Store.RevokePunishment(ctx, w.ID, "x", "y")
	if g := ids(affGroup(ctx, rt, to)); len(g) != 1 || g[0] != m.ID {
		t.Errorf("已经撤销的不再连带：%v", g)
	}

	// 普通禁言 + 附加警告（没有记次）不连带
	pt := ins(store.Punishment{ActionID: "a2", GuildID: "g", UserID: "u", Kind: "timeout"})
	ins(store.Punishment{ActionID: "a2", GuildID: "g", UserID: "u", Kind: "warn"})
	if g := affGroup(ctx, rt, pt); g != nil {
		t.Errorf("普通处罚不连带：%v", ids(g))
	}
	// 补录的记次单独撤
	bf := ins(store.Punishment{ActionID: "a3", GuildID: "g", UserID: "u", Kind: kindAffMark, Source: affBackfillSource})
	if g := affGroup(ctx, rt, bf); g != nil {
		t.Errorf("补录不连带：%v", ids(g))
	}
}

func TestAffDescribe(t *testing.T) {
	rt := &core.Runtime{Cfg: &config.Config{}}
	a := AffAction(false, "u1", "", "https://discord.com/channels/1/2/3", "发了返利链接")
	a.Extra[extraAffPrior] = "1"
	got := strings.Join(affAction{}.Describe(rt, a), "\n")
	for _, want := range []string{"以前的有效 aff 记录：1 次", "第 2 次 aff → 禁言 3 天，同时警告 30 天", "理由：违规发布", "依据：https://", "额外说明：发了返利链接"} {
		if !strings.Contains(got, want) {
			t.Errorf("确认卡缺 %q：\n%s", want, got)
		}
	}
	got = strings.Join(affAction{backfill: true}.Describe(rt, a), "\n")
	if !strings.Contains(got, "补录后 2 次") {
		t.Errorf("补录确认卡：\n%s", got)
	}
}
