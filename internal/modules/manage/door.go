package manage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// 关门 / 开门：暂停服务器邀请。Discord 一次最多暂停 24 小时，所以 bot 记下「这个服务器在关门」，
// 每 30 分钟看一眼，快到期就续上；到了预约的恢复时间（或有人 /管理 开门）就恢复邀请并停止续期。

const (
	kindPause  = "invites_pause"
	kindResume = "invites_resume"

	maxPause       = 24 * time.Hour   // Discord 的上限
	renewThreshold = time.Hour        // 离到期不到这么久就续
	renewInterval  = 30 * time.Minute // 多久检查一次续期
	dueInterval    = time.Minute      // 多久检查一次预约恢复
	minResumeLead  = time.Hour        // 预约恢复时间至少要在这么久之后
	alignTolerance = time.Second
)

var beijing = time.FixedZone("北京时间", 8*3600)

func init() {
	core.Register(kindPause, doorHandler{kind: kindPause})
	core.Register(kindResume, doorHandler{kind: kindResume})
}

var resumeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$`)

// parseResumeTime 解析「YYYY-MM-DD HH:mm」（北京时间）。要求至少在一小时之后。
func parseResumeTime(input string, now time.Time) (time.Time, error) {
	v := strings.TrimSpace(input)
	if !resumeRe.MatchString(v) {
		return time.Time{}, errors.New("恢复时间格式错误，请使用 YYYY-MM-DD HH:mm（北京时间）")
	}
	t, err := time.ParseInLocation("2006-01-02 15:04", v, beijing)
	if err != nil {
		return time.Time{}, errors.New("无效的恢复时间，请检查年月日和时分")
	}
	if t.Sub(now) < minResumeLead {
		return time.Time{}, errors.New("预约恢复时间必须至少提前 1 小时")
	}
	return t, nil
}

func formatBeijing(t time.Time) string { return t.In(beijing).Format("2006-01-02 15:04") }

// pauseUntil 这一次该让 Discord 暂停到什么时候：最多 24 小时，有预约就不超过预约时间。
func pauseUntil(now, resumeAt time.Time) (time.Time, error) {
	until := now.Add(maxPause)
	if !resumeAt.IsZero() && resumeAt.Before(until) {
		until = resumeAt
	}
	if !until.After(now) {
		return time.Time{}, errors.New("预约恢复时间必须晚于当前时间")
	}
	return until, nil
}

// needsRenew 现在要不要续期。current 是 Discord 上现在的暂停截止时间（零值＝没在暂停）。
func needsRenew(now, current, resumeAt time.Time) bool {
	if current.IsZero() || !current.After(now) {
		return true
	}
	if !resumeAt.IsZero() && !resumeAt.After(now.Add(maxPause)) {
		// 预约时间已经在 24 小时以内：把截止时间对齐到预约时间
		d := current.Sub(resumeAt)
		return d > alignTolerance || d < -alignTolerance
	}
	return current.Sub(now) <= renewThreshold
}

// inviteAPI 是和 Discord 打交道的那一小块，测试时换成假的。
type inviteAPI interface {
	// PausedUntil 现在邀请暂停到什么时候，没在暂停返回零值。
	PausedUntil(ctx context.Context, guildID string) (time.Time, error)
	// SetPause 设置暂停截止时间；until 为零值表示恢复邀请。
	SetPause(ctx context.Context, guildID string, until time.Time, reason string) error
}

type discordInvites struct{ s *discordgo.Session }

func (d discordInvites) PausedUntil(ctx context.Context, guildID string) (time.Time, error) {
	ep := discordgo.EndpointGuild(guildID)
	b, err := d.s.RequestWithBucketID("GET", ep, nil, ep, discordgo.WithContext(ctx))
	if err != nil {
		return time.Time{}, err
	}
	var g struct {
		Incidents *struct {
			InvitesDisabledUntil *time.Time `json:"invites_disabled_until"`
		} `json:"incidents_data"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		return time.Time{}, err
	}
	if g.Incidents == nil || g.Incidents.InvitesDisabledUntil == nil {
		return time.Time{}, nil
	}
	return *g.Incidents.InvitesDisabledUntil, nil
}

func (d discordInvites) SetPause(ctx context.Context, guildID string, until time.Time, reason string) error {
	// 只带 invites_disabled_until 这一项，不动「暂停私信」
	body := map[string]any{"invites_disabled_until": nil}
	if !until.IsZero() {
		body["invites_disabled_until"] = until.UTC().Format(time.RFC3339)
	}
	ep := discordgo.EndpointGuild(guildID) + "/incident-actions"
	_, err := d.s.RequestWithBucketID("PUT", ep, body, ep, discordgo.WithContext(ctx), core.AuditReason(reason))
	return err
}

// ---- 托管记录 ----

type pauseRecord struct {
	GuildID   string
	ResumeAt  time.Time // 零值＝无限期
	EnabledBy string
}

func scanPause(sc interface{ Scan(...any) error }) (*pauseRecord, error) {
	var r pauseRecord
	var resume int64
	if err := sc.Scan(&r.GuildID, &resume, &r.EnabledBy); err != nil {
		return nil, err
	}
	if resume > 0 {
		r.ResumeAt = time.Unix(resume, 0)
	}
	return &r, nil
}

func getPause(ctx context.Context, db *sql.DB, guildID string) (*pauseRecord, error) {
	r, err := scanPause(db.QueryRowContext(ctx, `SELECT guild_id,resume_at,enabled_by FROM manage_invite_pause WHERE guild_id=?`, guildID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func listPauses(ctx context.Context, db *sql.DB) ([]*pauseRecord, error) {
	rows, err := db.QueryContext(ctx, `SELECT guild_id,resume_at,enabled_by FROM manage_invite_pause ORDER BY guild_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*pauseRecord
	for rows.Next() {
		r, err := scanPause(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func upsertPause(ctx context.Context, db *sql.DB, r pauseRecord, actionID string, now time.Time) error {
	var resume int64
	if !r.ResumeAt.IsZero() {
		resume = r.ResumeAt.Unix()
	}
	_, err := db.ExecContext(ctx, `INSERT INTO manage_invite_pause(guild_id,resume_at,enabled_by,action_id,created_at,updated_at) VALUES(?,?,?,?,?,?)
	  ON CONFLICT(guild_id) DO UPDATE SET resume_at=excluded.resume_at, enabled_by=excluded.enabled_by, action_id=excluded.action_id, updated_at=excluded.updated_at`,
		r.GuildID, resume, r.EnabledBy, actionID, now.Unix(), now.Unix())
	return err
}

func deletePause(ctx context.Context, db *sql.DB, guildID string) (bool, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM manage_invite_pause WHERE guild_id=?`, guildID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// doorMu 同一时间只做一件关门/开门/续期的事，免得续期和开门撞车。
var doorMu sync.Mutex

// closeDoor 暂停邀请并记下托管。返回 Discord 这次暂停到什么时候。记录写不进去就把邀请状态改回去。
func closeDoor(ctx context.Context, db *sql.DB, api inviteAPI, guildID, actorID, actionID string, resumeAt, now time.Time) (time.Time, error) {
	doorMu.Lock()
	defer doorMu.Unlock()
	until, err := pauseUntil(now, resumeAt)
	if err != nil {
		return time.Time{}, err
	}
	prev, _ := api.PausedUntil(ctx, guildID)
	if err := api.SetPause(ctx, guildID, until, "关门 操作编号 "+actionID+" 发起人 "+actorID); err != nil {
		return time.Time{}, fmt.Errorf("暂停邀请失败，未启用自动托管：%s", doorError(err))
	}
	if err := upsertPause(ctx, db, pauseRecord{GuildID: guildID, ResumeAt: resumeAt, EnabledBy: actorID}, actionID, now); err != nil {
		back := time.Time{}
		if prev.After(now) {
			back = prev
		}
		if rerr := api.SetPause(ctx, guildID, back, "关门失败回滚 操作编号 "+actionID); rerr != nil {
			return time.Time{}, fmt.Errorf("保存托管状态失败，且无法恢复之前的邀请状态：%v；恢复失败：%s", err, doorError(rerr))
		}
		return time.Time{}, fmt.Errorf("暂停邀请失败，未启用自动托管：保存托管状态失败：%v", err)
	}
	return until, nil
}

// openDoor 停止托管并恢复邀请。managed 为假表示本来就没在托管，什么都没动。
func openDoor(ctx context.Context, db *sql.DB, api inviteAPI, guildID, why string) (managed bool, err error) {
	doorMu.Lock()
	defer doorMu.Unlock()
	had, err := deletePause(ctx, db, guildID)
	if err != nil || !had {
		return false, err
	}
	if err := api.SetPause(ctx, guildID, time.Time{}, why); err != nil {
		return true, errors.New("自动托管已停止，但 Discord 恢复邀请失败。Bot 不会再次续期；当前暂停将在 Discord 原截止时间自然结束。错误：" + doorError(err))
	}
	return true, nil
}

// renewSweep 给所有托管中的服务器续期。返回续了几个。
func renewSweep(ctx context.Context, db *sql.DB, api inviteAPI, now time.Time, logf func(string, ...any)) int {
	doorMu.Lock()
	defer doorMu.Unlock()
	list, err := listPauses(ctx, db)
	if err != nil {
		logf("读取托管服务器失败", "err", err)
		return 0
	}
	n := 0
	for _, r := range list {
		if !r.ResumeAt.IsZero() && !r.ResumeAt.After(now) {
			continue // 到点了，交给 dueSweep 恢复
		}
		cur, err := api.PausedUntil(ctx, r.GuildID)
		if err != nil {
			logf("查邀请暂停状态失败", "guild", r.GuildID, "err", err)
			continue
		}
		if !needsRenew(now, cur, r.ResumeAt) {
			continue
		}
		until, err := pauseUntil(now, r.ResumeAt)
		if err != nil {
			continue
		}
		if err := api.SetPause(ctx, r.GuildID, until, "关门自动续期"); err != nil {
			logf("续期邀请暂停失败", "guild", r.GuildID, "err", err)
			continue
		}
		n++
	}
	return n
}

// dueSweep 到了预约恢复时间的服务器：恢复邀请、停止托管。失败的下一轮再试。返回恢复了哪些服务器。
func dueSweep(ctx context.Context, db *sql.DB, api inviteAPI, now time.Time, logf func(string, ...any)) []string {
	doorMu.Lock()
	defer doorMu.Unlock()
	list, err := listPauses(ctx, db)
	if err != nil {
		logf("读取到期预约失败", "err", err)
		return nil
	}
	var done []string
	for _, r := range list {
		if r.ResumeAt.IsZero() || r.ResumeAt.After(now) {
			continue
		}
		cur, err := api.PausedUntil(ctx, r.GuildID)
		if err != nil {
			logf("查邀请暂停状态失败", "guild", r.GuildID, "err", err)
			continue
		}
		if cur.After(now) {
			if err := api.SetPause(ctx, r.GuildID, time.Time{}, "关门到预约时间，自动开门"); err != nil {
				logf("按预约恢复邀请失败，下一轮重试", "guild", r.GuildID, "err", err)
				continue
			}
		}
		if _, err := deletePause(ctx, db, r.GuildID); err == nil {
			done = append(done, r.GuildID)
		}
	}
	return done
}

func doorError(err error) string {
	var re *discordgo.RESTError
	if errors.As(err, &re) && re.Response != nil && re.Response.StatusCode == 403 {
		return "Bot 缺少“管理服务器（Manage Guild）”权限"
	}
	return core.ExplainError(err)
}

func doorLoop(ctx context.Context, rt *core.Runtime) {
	api := discordInvites{rt.S}
	db := rt.Store.DB()
	logf := func(msg string, args ...any) { rt.Log.Warn("关门："+msg, args...) }
	due := time.NewTicker(dueInterval)
	renew := time.NewTicker(renewInterval)
	defer due.Stop()
	defer renew.Stop()
	sweep := func(doRenew bool) {
		if rt.Paused(ctx) {
			return // bot 暂停时不做写操作
		}
		now := time.Now()
		for _, gid := range dueSweep(ctx, db, api, now, logf) {
			rt.Audit(gid, "**开门** · 到了预约的恢复时间，服务器邀请已自动恢复，自动托管已停止")
		}
		if doRenew {
			renewSweep(ctx, db, api, now, logf)
		}
	}
	sweep(true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-due.C:
			sweep(false)
		case <-renew.C:
			sweep(true)
		}
	}
}

// ---- 指令和动作 ----

func onCloseDoor(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, resumeInput string) {
	a := &core.Action{Kind: kindPause, Extra: map[string]string{}}
	if strings.TrimSpace(resumeInput) != "" {
		t, err := parseResumeTime(resumeInput, time.Now())
		if err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return
		}
		a.Extra["resume_at"] = strconv.FormatInt(t.Unix(), 10)
	}
	rt.Propose(ctx, i, a)
}

func resumeAtOf(a *core.Action) time.Time {
	n, err := strconv.ParseInt(a.Extra["resume_at"], 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

type doorHandler struct{ kind string }

func (doorHandler) Request(ctx context.Context, rt *core.Runtime, a *core.Action, _ policy.Subject) (policy.Request, error) {
	chain, _, err := rt.ChannelChain(ctx, a.ChannelID)
	if err != nil {
		return policy.Request{}, fmt.Errorf("查频道失败：%w", err)
	}
	return policy.Request{Channels: chain}, nil
}

func (h doorHandler) Describe(_ *core.Runtime, a *core.Action) []string {
	if h.kind == kindResume {
		return []string{"操作：开门（停止邀请暂停托管，恢复服务器邀请）"}
	}
	lines := []string{"操作：关门（暂停服务器邀请，由 bot 自动续期）"}
	if t := resumeAtOf(a); !t.IsZero() {
		lines = append(lines, fmt.Sprintf("恢复时间：%s（北京时间）", formatBeijing(t)))
	} else {
		lines = append(lines, "恢复时间：不自动恢复，直到执行 /管理 开门")
	}
	return lines
}

func (h doorHandler) Execute(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	db := rt.Store.DB()
	if err := ensureSchema(ctx, db); err != nil {
		return "", err
	}
	api := discordInvites{rt.S}
	if h.kind == kindResume {
		managed, err := openDoor(ctx, db, api, a.GuildID, "开门 操作编号 "+a.ID+" 发起人 "+a.ActorID)
		if err != nil {
			return "", err
		}
		if !managed {
			return "ℹ️ 当前服务器未由 Bot 托管，未修改 Discord 后台的安全措施。", nil
		}
		return "🔓 **已开门：自动托管已停止，服务器邀请已恢复。**", nil
	}
	resumeAt := resumeAtOf(a)
	until, err := closeDoor(ctx, db, api, a.GuildID, a.ActorID, a.ID, resumeAt, time.Now())
	if err != nil {
		return "", err
	}
	return closeDoorText(until, resumeAt), nil
}

func closeDoorText(until, resumeAt time.Time) string {
	mode := "已启用无限期托管，直到执行 `/管理 开门` 才恢复邀请。"
	if !resumeAt.IsZero() {
		mode = fmt.Sprintf("预约在 **%s（北京时间）** 自动恢复邀请。", formatBeijing(resumeAt))
	}
	return strings.Join([]string{
		"🔒 **已关门：服务器邀请已暂停**",
		"",
		mode,
		fmt.Sprintf("Discord 当前暂停截止：<t:%d:F>", until.Unix()),
		"Bot 会在 Discord 的 24 小时限制到期前自动续期。",
	}, "\n")
}
