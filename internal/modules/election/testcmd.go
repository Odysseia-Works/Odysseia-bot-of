package election

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// /募选测试（只在 election.test_mode 打开时注册）：在测试服凭空造数据，把整条流程跑通，不依赖真实候选池 API。
// 测试用子指令：注入候选池 / 注入自荐 / 模拟投票 / 跳阶段 / 重新公示 / 清空。

// fakeID 测试用的假用户 ID（18 位，9 开头，真实用户不会撞上）。
func fakeID(seq int64) string { return strconv.FormatInt(900000000000000000+seq, 10) }

// freshBase 每次换一个随机起点，免得多次注入的假 ID 互相覆盖。
func freshBase() int64 { return rand.Int64N(1_000_000_000) }

func handleTest(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if !rt.Cfg.Election.TestMode {
		rt.ReplyEphemeral(i, "❌ 测试模式未开启（需在配置文件里设 election.test_mode: true 并重启）。")
		return
	}
	sub, o := core.Options(i)
	e := map[string]string{"op": sub}
	if o.Has("场次id") {
		e["round"] = strconv.FormatInt(o.Int("场次id"), 10)
	}
	for _, k := range []string{"虚拟数量", "大众票数", "管理票数"} {
		if o.Has(k) {
			e[k] = strconv.FormatInt(o.Int(k), 10)
		}
	}
	for _, k := range []string{"包含自己", "含候选池"} {
		if o.Has(k) {
			e[k] = strconv.FormatBool(o.Bool(k))
		}
	}
	var users []string
	for _, k := range []string{"用户1", "用户2", "用户3"} {
		if id := o.ID(k); id != "" {
			users = append(users, id)
		}
	}
	e["users"] = strings.Join(users, ",")
	if t := o.String("目标"); t != "" {
		e["target"] = t
	}
	rt.Propose(ctx, i, &core.Action{Kind: KindTest, Extra: e})
}

// collectIDs「自己 + 指定的真实用户 + N 个虚拟用户」。
func collectIDs(self string, includeSelf bool, users []string, fake int) []string {
	var out []string
	add := func(id string) {
		if id != "" && !contains(out, id) {
			out = append(out, id)
		}
	}
	if includeSelf {
		add(self)
	}
	for _, u := range users {
		add(u)
	}
	base := freshBase()
	for k := 0; k < fake; k++ {
		add(fakeID(base + int64(k)))
	}
	return out
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func splitUsers(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

type testHandler struct{}

func (testHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, actor policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	req := policy.Request{Channels: chain}
	if !rt.Cfg.Election.TestMode {
		return req, errors.New("测试模式未开启（需在配置文件里设 election.test_mode: true 并重启）。")
	}
	if !rt.Policy.Can(actor, a.Kind) {
		return req, nil
	}
	if a.Extra["round"] != "" {
		r, err := storeOf(rt).round(ctx, roundOf(a))
		if err != nil || r.GuildID != a.GuildID {
			return req, fmt.Errorf("未找到募选 #%d。", roundOf(a))
		}
	}
	return req, nil
}

func (testHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	l := "（测试）" + a.Extra["op"]
	if a.Extra["round"] != "" {
		l += " 募选 #" + a.Extra["round"]
	}
	return []string{l}
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func (testHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	x := runnerOf(rt)
	st := x.st
	id := roundOf(a)
	users := splitUsers(a.Extra["users"])
	now := time.Now().Unix()
	switch a.Extra["op"] {
	case "注入候选池":
		self := a.Extra["包含自己"] != "false" // 默认是
		ids := collectIDs(a.ActorID, self, users, atoi(a.Extra["虚拟数量"]))
		if len(ids) == 0 {
			return "", errors.New("没指定任何成员（关掉了“包含自己”又没填用户/虚拟数量）。")
		}
		entries := make([]PoolEntry, len(ids))
		for k, u := range ids {
			entries[k] = PoolEntry{UserID: u, PassedAt: now}
		}
		if err := st.addToPool(ctx, a.GuildID, entries); err != nil {
			return "", err
		}
		pool, _ := st.listPool(ctx, a.GuildID)
		return fmt.Sprintf("已注入 %d 名候选池成员，当前在池 **%d** 人。", len(ids), len(pool)), nil

	case "注入自荐":
		self := a.Extra["包含自己"] == "true" // 默认否
		ids := collectIDs(a.ActorID, self, users, atoi(a.Extra["虚拟数量"]))
		if len(ids) == 0 {
			return "", errors.New("没指定任何候选人。")
		}
		entries := make([]PoolEntry, len(ids))
		for k, u := range ids {
			entries[k] = PoolEntry{UserID: u, PassedAt: now}
		}
		_ = st.addToPool(ctx, a.GuildID, entries) // 顺带进池，数据一致
		for k, u := range ids {
			if _, err := st.upsertNomination(ctx, id, u, fmt.Sprintf("【测试】候选人 %d 的自荐宣言", k+1)); err != nil {
				return "", err
			}
		}
		n, _ := st.countNominations(ctx, id, false)
		return fmt.Sprintf("已给募选 #%d 注入 %d 名候选人，本场自荐共 **%d** 人。", id, len(ids), n), nil

	case "模拟投票":
		r, err := st.round(ctx, id)
		if err != nil {
			return "", err
		}
		cands, _ := st.nominations(ctx, id, false)
		if len(cands) == 0 {
			return "", errors.New("本场没有候选人，先用 `/募选测试 注入自荐`。")
		}
		ids := nomIDs(cands)
		maxPick := min(r.VacancyCount, len(ids))
		inject := func(kind string, count int) error {
			base := freshBase()
			for k := 0; k < count; k++ {
				picks := append([]string(nil), ids...)
				rand.Shuffle(len(picks), func(p, q int) { picks[p], picks[q] = picks[q], picks[p] })
				if err := st.replaceVotes(ctx, id, kind, fakeID(base+int64(k)), picks[:1+rand.IntN(maxPick)]); err != nil {
					return err
				}
			}
			return nil
		}
		pub, adm := atoi(a.Extra["大众票数"]), atoi(a.Extra["管理票数"])
		if err := inject(KindPublic, pub); err != nil {
			return "", err
		}
		if err := inject(KindAdmin, adm); err != nil {
			return "", err
		}
		return fmt.Sprintf("已给募选 #%d 模拟投票：大众 %d 人、管理 %d 人（候选 %d，每人最多选 %d）。\n用 `/募选管理 结算 场次id:%d` 看结果。",
			id, pub, adm, len(ids), maxPick, id), nil

	case "跳阶段":
		l := roundLock(id)
		l.Lock()
		defer l.Unlock()
		var res RunResult
		switch a.Extra["target"] {
		case "voting":
			res = x.openVoting(ctx, id, true)
		case "settle":
			res = x.settle(ctx, id)
		case "publish":
			res = x.publishPending(ctx, id)
		default:
			return "", errors.New("不认识的目标阶段")
		}
		if !res.OK {
			return "", fmt.Errorf("#%d：%s", id, res.Msg)
		}
		return fmt.Sprintf("#%d：%s", id, res.Msg), nil

	case "重新公示":
		res := x.republish(ctx, id)
		if !res.OK {
			return "", fmt.Errorf("#%d：%s", id, res.Msg)
		}
		return fmt.Sprintf("#%d：%s", id, res.Msg), nil

	case "清空":
		var parts []string
		if id > 0 {
			v, _ := st.clearVotes(ctx, id)
			n, _ := st.clearNominations(ctx, id)
			parts = append(parts, fmt.Sprintf("场次 #%d：清掉 %d 条自荐、%d 条投票", id, n, v))
		}
		if a.Extra["含候选池"] == "true" {
			p, _ := st.clearPool(ctx, a.GuildID)
			parts = append(parts, fmt.Sprintf("候选池：清掉 %d 条记录", p))
		}
		if len(parts) == 0 {
			return "", errors.New("没指定要清什么（填个场次id，或勾选“含候选池”）。")
		}
		return "已清空：\n• " + strings.Join(parts, "\n• "), nil
	}
	return "", errors.New("未知的子指令")
}
