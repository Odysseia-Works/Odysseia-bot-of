// Package election 是募选模块：管理组空位的自荐 → 公示 → 双轨投票 → 结算公示。
//
//	/募选管理 发起 → 入口频道发「🙋 我要自荐」面板（候选池成员才能自荐，填自荐宣言）
//	→ 自荐截止：进入公示期，结果公示频道发候选人名单，管理可「打回」「恢复」
//	→ 公示截止：大众投票频道发大众投票面板，每个管理内投频道开子区发管理投票面板（多选，一人一票可改票）
//	→ 投票截止：大众得票率、管理得票率按权重合并排名，前「空位数」名当选；
//	  要二次确认或出现平票时先发待确认卡，否则直接公示，并在结果下开子区公布实名得票明细。
//
// 各阶段到点自动推进（后台每 election.check_every 查一次），也可以用子指令手动推进。
// 设计上的几点：
//   - 谁能用只看能力表：election_view（查看）、election_manage（发起、推进等）、election_config（改配置）、
//     election_test（/募选测试）。没有单独的「募选管理权限身份组」，也没有服主/管理员兜底。
//   - 写操作都走 rt.Propose（确认卡、日志），确认方式按能力表的 approval。
//   - 候选池 API 的 Token 只从环境变量读，配置面板里不能填。
//   - /募选测试 由配置文件的 election.test_mode 打开。
package election

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	CmdManage = "募选管理"
	CmdTest   = "募选测试"

	KindView   = "election_view"
	KindManage = "election_manage"
	KindConfig = "election_config"
	KindTest   = "election_test"

	prefix = "elect:"
)

// custom_id
func nominateID(round int64) string      { return fmt.Sprintf("%snom:%d", prefix, round) }
func nominateModalID(round int64) string { return fmt.Sprintf("%snomm:%d", prefix, round) }
func voteID(round int64, kind string) string {
	return fmt.Sprintf("%svote:%d:%s", prefix, round, kind)
}
func ballotID(round int64, kind string) string {
	return fmt.Sprintf("%sballot:%d:%s", prefix, round, kind)
}
func confirmID(round int64) string { return fmt.Sprintf("%sok:%d", prefix, round) }
func rejectID(round int64) string  { return fmt.Sprintf("%sno:%d", prefix, round) }

// parseID 拆 custom_id：elect:<what>:<round>[:<kind>]。
func parseID(id string) (what string, round int64, kind string, good bool) {
	if !strings.HasPrefix(id, prefix) {
		return "", 0, "", false
	}
	parts := strings.Split(strings.TrimPrefix(id, prefix), ":")
	if len(parts) < 2 {
		return parts[0], 0, "", false
	}
	n, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || n <= 0 {
		return parts[0], 0, "", false
	}
	if len(parts) == 3 {
		kind = parts[2]
		if kind != KindPublic && kind != KindAdmin {
			return parts[0], 0, "", false
		}
	} else if len(parts) != 2 {
		return parts[0], 0, "", false
	}
	return parts[0], n, kind, true
}

type Module struct {
	core.Base
	cfg *config.Config

	mu        sync.Mutex
	lastPoll  map[string]time.Time // 服务器 → 上次定时拉候选池
	voteRetry map[int64]time.Time  // 场次 → 开投票失败后的重试冷却
}

func New() *Module {
	return &Module{lastPoll: map[string]time.Time{}, voteRetry: map[int64]time.Time{}}
}

// WithConfig 让 Commands() 看得到 election.test_mode（Commands 调用时拿不到 Runtime）。
func (m *Module) WithConfig(cfg *config.Config) *Module {
	m.cfg = cfg
	return m
}

func (m *Module) Name() string { return "election" }

func init() {
	core.Register(KindView, viewHandler{})
	core.Register(KindManage, manageHandler{})
	core.Register(KindConfig, configHandler{})
	core.Register(KindTest, testHandler{})
}

var stores sync.Map

func storeOf(rt *core.Runtime) *electionStore {
	db := rt.Store.DB()
	if s, ok := stores.Load(db); ok {
		return s.(*electionStore)
	}
	s, _ := stores.LoadOrStore(db, &electionStore{db: db})
	st := s.(*electionStore)
	if err := st.init(); err != nil {
		rt.Log.Error("募选建表失败", "err", err)
	}
	return st
}

// sharedHTTP 不跟随重定向：3xx 当失败（防止白名单主机被跳到内网地址，也免得 Token 跟着跳）
var sharedHTTP = &http.Client{
	Timeout:       apiTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func runnerOf(rt *core.Runtime) *runner { return &runner{rt: rt, st: storeOf(rt), http: sharedHTTP} }

func testMode(cfg *config.Config) bool { return cfg != nil && cfg.Election.TestMode }

// ---- 指令定义 ----

func ptrF(v float64) *float64 { return &v }

func intOpt(name, desc string, required bool, minV, maxV float64) *discordgo.ApplicationCommandOption {
	o := &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: name, Description: desc, Required: required, MinValue: ptrF(minV)}
	if maxV > 0 {
		o.MaxValue = maxV
	}
	return o
}

func roundOpt(required bool) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: "场次id", Description: "募选编号", Required: required}
}

func numOpt(name, desc string, required bool, minV float64) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionNumber, Name: name, Description: desc, Required: required, MinValue: ptrF(minV)}
}

func strOpt(name, desc string, required bool) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: name, Description: desc, Required: required}
}

func boolOpt(name, desc string) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: name, Description: desc}
}

func userOpt(name, desc string, required bool) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: name, Description: desc, Required: required}
}

func sub(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
}

func manageCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        CmdManage,
		Description: "募选模块管理指令",
		// 只是让普通成员菜单里看不到；真正能不能用由能力表决定（同步可见范围后按能力表显示）
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageMessages),
		Options: []*discordgo.ApplicationCommandOption{
			sub("配置", "打开募选配置面板（频道/身份组/规则/候选池）"),
			sub("导入候选池", "立即同步候选池（默认用 API，未配置则解析当前频道名单）",
				strOpt("config_id", "临时覆盖默认 config_id（不填则用配置里的默认）", false)),
			sub("查看候选池", "查看当前在池的候选人名单"),
			sub("发起", "发起一场募选，在入口频道发出自荐面板",
				strOpt("标题", "空位/职位名称", true),
				intOpt("空位数", "录取名额，同时是每票最多可选数", true, 1, 25),
				numOpt("自荐时长小时", "自荐阶段持续小时数", true, 0.1),
				numOpt("投票时长小时", "公示截止后投票持续小时数", true, 0.1),
				numOpt("公示时长天数", "自荐截止后的公示/审核期天数，默认 3", false, 0),
				boolOpt("启用大众投票", "默认取配置值"),
				boolOpt("启用管理投票", "默认取配置值")),
			sub("取消", "取消一场进行中的募选", roundOpt(true)),
			sub("查看报名", "查看某场募选的自荐名单", roundOpt(true)),
			sub("列表", "列出进行中的募选"),
			sub("打回", "（投票开始前）打回某候选人，取消其本场参选资格并私信通知", roundOpt(true),
				userOpt("用户", "要打回的候选人", true),
				strOpt("理由", "打回理由（会私信告知本人，并展示在公示名单）", false)),
			sub("恢复", "（投票开始前）恢复某被打回候选人的参选资格并私信通知", roundOpt(true),
				userOpt("用户", "要恢复的候选人", true)),
			sub("开启公示", "（手动）立即结束自荐，进入公示期", roundOpt(true)),
			sub("开启投票", "（手动）立即结束公示并开启投票", roundOpt(true)),
			sub("补发投票面板", "（修复用）投票中但面板没发出来时，检查并补发投票面板", roundOpt(true)),
			sub("顺延投票截止", "（修复用）延长投票截止时间，并刷新投票面板上的时间", roundOpt(true),
				numOpt("小时", "顺延多少小时（已过期则从现在起算）", true, 0.1)),
			sub("结算", "（手动）立即结算投票并出结果", roundOpt(true)),
			sub("公示", "（手动）公示一个待确认的结算结果", roundOpt(true)),
			sub("裁定平票", "（平票时）从平票名单里人工指定当选者，指定后自动公示", roundOpt(true),
				strOpt("当选名单", "要当选的候选人：@ 他们或填用户ID，多人用空格分隔", true)),
		},
	}
}

func testCommand() *discordgo.ApplicationCommand {
	users := func(desc string) []*discordgo.ApplicationCommandOption {
		return []*discordgo.ApplicationCommandOption{userOpt("用户1", desc, false), userOpt("用户2", desc, false), userOpt("用户3", desc, false)}
	}
	return &discordgo.ApplicationCommand{
		Name:                     CmdTest,
		Description:              "（测试模式）造假数据跑通募选流程",
		DefaultMemberPermissions: core.Perm(discordgo.PermissionManageMessages),
		Options: []*discordgo.ApplicationCommandOption{
			sub("注入候选池", "把自己/指定用户/若干虚拟用户加入候选池", append([]*discordgo.ApplicationCommandOption{
				boolOpt("包含自己", "默认是"),
				intOpt("虚拟数量", "额外生成的虚拟成员数", false, 0, 100),
			}, users("加入候选池的真实用户")...)...),
			sub("注入自荐", "给某场直接塞入候选人（跳过自荐按钮）", append([]*discordgo.ApplicationCommandOption{
				roundOpt(true),
				intOpt("虚拟数量", "生成的虚拟候选人数", false, 0, 25),
				boolOpt("包含自己", "默认否"),
			}, users("作为候选人的真实用户")...)...),
			sub("模拟投票", "给投票中的某场灌入随机票", roundOpt(true),
				intOpt("大众票数", "模拟的大众投票人数", false, 0, 500),
				intOpt("管理票数", "模拟的管理投票人数", false, 0, 500)),
			sub("跳阶段", "直接把某场推进到指定阶段（投票会强制开，忽略人数限制）", roundOpt(true),
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "目标", Description: "要跳到的阶段", Required: true,
					Choices: []*discordgo.ApplicationCommandOptionChoice{
						{Name: "开启投票（强制）", Value: "voting"},
						{Name: "结算出结果", Value: "settle"},
						{Name: "公示（待确认时）", Value: "publish"},
					}}),
			sub("重新公示", "不改状态，按现有票重新公示一次结果（测试查看用）", roundOpt(true)),
			sub("清空", "清理测试数据", roundOpt(false), boolOpt("含候选池", "同时清空整个候选池（默认否）")),
		},
	}
}

func (m *Module) Commands() []*discordgo.ApplicationCommand {
	cmds := []*discordgo.ApplicationCommand{manageCommand()}
	// 只有测试模式才注册 /募选测试
	if testMode(m.cfg) {
		cmds = append(cmds, testCommand())
	}
	return cmds
}

func (m *Module) HandleCommand(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	if i.Type != discordgo.InteractionApplicationCommand {
		return false
	}
	switch i.ApplicationCommandData().Name {
	case CmdManage:
		handleManage(ctx, rt, i)
	case CmdTest:
		handleTest(ctx, rt, i)
	default:
		return false
	}
	return true
}

func (m *Module) HandleComponent(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) bool {
	var id string
	switch i.Type {
	case discordgo.InteractionMessageComponent:
		id = i.MessageComponentData().CustomID
	case discordgo.InteractionModalSubmit:
		id = i.ModalSubmitData().CustomID
	default:
		return false
	}
	if !strings.HasPrefix(id, prefix) {
		return false
	}
	if strings.HasPrefix(id, cfgPrefix) {
		handleConfigComponent(ctx, rt, i, id)
		return true
	}
	what, round, kind, good := parseID(id)
	if !good {
		rt.ReplyEphemeral(i, "这个按钮已经失效了。")
		return true
	}
	switch what {
	case "nom":
		onNominateButton(ctx, rt, i, round)
	case "nomm":
		onNominateSubmit(ctx, rt, i, round)
	case "vote":
		onVoteButton(ctx, rt, i, round, kind)
	case "ballot":
		onBallot(ctx, rt, i, round, kind)
	case "ok", "no":
		op := opPublish
		if what == "no" {
			op = opDiscard
		}
		// 记下待确认卡在哪，执行成功后把卡上的按钮撤掉
		var extra map[string]string
		if i.Message != nil {
			extra = map[string]string{"prompt_channel": i.ChannelID, "prompt_message": i.Message.ID}
		}
		rt.Propose(ctx, i, manageAction(op, round, extra))
	default:
		rt.ReplyEphemeral(i, "这个按钮已经失效了。")
	}
	return true
}

// ---- 后台：到点自动推进 + 定时拉候选池 ----

// 开投票失败（比如面板因权限发不出去、场次退回公示期）后的重试冷却：权限修好后能自动恢复，又不会每次都去撞 Discord。
const voteRetryCooldown = 5 * time.Minute

func (m *Module) Start(ctx context.Context, rt *core.Runtime) {
	storeOf(rt)
	t := time.NewTicker(rt.Cfg.Election.CheckInterval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if rt.Paused(ctx) {
			continue // 暂停时不推进、不发消息，恢复后再补
		}
		m.tick(ctx, rt, time.Now())
		m.pollPools(ctx, rt, time.Now())
	}
}

// due 场次这一刻该做哪一步（""＝不用做）。纯函数，方便测试。
func due(r *Round, now time.Time) string {
	switch r.Status {
	case StNominating:
		if !now.Before(r.NominateDeadline) {
			return opPublicity
		}
	case StPublicity:
		if !now.Before(r.PublicityDeadline) {
			return opVoting
		}
	case StVoting:
		if !now.Before(r.VoteDeadline) {
			return opSettle
		}
	}
	return "" // pending_confirm 不自动处理，等管理确认
}

func (m *Module) tick(ctx context.Context, rt *core.Runtime, now time.Time) {
	x := runnerOf(rt)
	list, err := x.st.rounds(ctx, "", []string{StNominating, StPublicity, StVoting}, true)
	if err != nil {
		rt.Log.Warn("查到点的募选失败", "err", err)
		return
	}
	for _, r := range list {
		if ctx.Err() != nil {
			return
		}
		if rt.Cfg.Guild(r.GuildID) == nil {
			continue
		}
		op := due(r, now)
		if op == "" {
			continue
		}
		if op == opVoting {
			m.mu.Lock()
			wait := now.Before(m.voteRetry[r.ID])
			m.mu.Unlock()
			if wait {
				continue
			}
		}
		l := roundLock(r.ID)
		if !l.TryLock() {
			continue // 有人正在手动推进这一场
		}
		var res RunResult
		switch op {
		case opPublicity:
			res = x.openPublicity(ctx, r.ID)
		case opVoting:
			res = x.openVoting(ctx, r.ID, false)
			m.mu.Lock()
			if res.OK {
				delete(m.voteRetry, r.ID)
			} else {
				m.voteRetry[r.ID] = now.Add(voteRetryCooldown)
			}
			m.mu.Unlock()
		case opSettle:
			res = x.settle(ctx, r.ID)
		}
		l.Unlock()
		what := map[string]string{opPublicity: "自荐截止 → 公示期", opVoting: "公示截止 → 开投票", opSettle: "投票截止 → 结算"}[op]
		rt.Log.Info("募选自动推进", "round", r.ID, "step", what, "ok", res.OK, "msg", res.Msg)
		_ = rt.Store.Log(ctx, core.NewID(), "", "election_auto", map[string]any{"round": r.ID, "step": what, "ok": res.OK, "result": res.Msg})
		icon := "✅"
		if !res.OK {
			icon = "⚠️"
		}
		rt.Audit(r.GuildID, fmt.Sprintf("%s 募选 #%d「%s」自动推进（%s）：%s", icon, r.ID, r.Title, what, res.Msg))
	}
}

// pollPools 候选池定时自动拉取：只对开了定时拉取的服务器，按各自间隔。测试模式下不拉，免得覆盖注入的候选池。
func (m *Module) pollPools(ctx context.Context, rt *core.Runtime, now time.Time) {
	if rt.Cfg.Election.TestMode {
		return
	}
	x := runnerOf(rt)
	for _, g := range rt.Cfg.Guilds {
		s, err := x.st.settings(ctx, g.ID)
		if err != nil || !s.PollEnabled {
			continue
		}
		every := time.Duration(max(MinPollMinutes, s.PollIntervalMinutes)) * time.Minute
		m.mu.Lock()
		last := m.lastPoll[g.ID]
		if now.Sub(last) < every {
			m.mu.Unlock()
			continue
		}
		m.lastPoll[g.ID] = now // 先占位，失败也等下个周期再试
		m.mu.Unlock()
		res, _ := x.syncViaAPI(ctx, g.ID, nil)
		if res.OK {
			rt.Log.Info("定时同步候选池", "guild", g.Key, "msg", res.Msg)
		} else {
			rt.Log.Warn("定时同步候选池跳过", "guild", g.Key, "msg", res.Msg)
		}
	}
}
