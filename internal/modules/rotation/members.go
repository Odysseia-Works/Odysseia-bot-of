package rotation

// 被轮替身份组的现任名单。
//
// bot 不缓存全服成员（人太多），所以只记「被轮替身份组」
// 的现任（一般几十人）：内存里一份、数据库里一份（重启不丢），由成员更新、成员离开事件实时维护，
// bot 自己发组、摘组时也立刻更新。另外每隔 role_rotation.resync_every（默认 24 小时）、以及每次
// 定时问询之前，把全服成员分页列一遍重新核对（和前置组补扫一样，每页 1000 人，页间停 1 秒）。
// 人数、空位、问询快照都按这份名单算，不计 Bot。

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	resyncPageSize = 1000
	resyncPagePace = time.Second
	resyncRetries  = 3
)

type memberChange struct {
	RoleID, UserID string
	IsBot, Has     bool
}

type members struct {
	mu      sync.Mutex
	sets    map[string]map[string]bool // memberKey → 用户 → 是不是 Bot
	managed map[string][]string        // 服务器 → 被轮替的身份组
	syncing map[string][]memberChange  // 正在全服核对的服务器 → 核对期间收到的变动（核对完再补上）
}

func newMembers() *members {
	return &members{sets: map[string]map[string]bool{}, managed: map[string][]string{}, syncing: map[string][]memberChange{}}
}

func (m *members) setManaged(byGuild map[string][]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.managed = byGuild
}

func (m *members) managedRoles(guildID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.managed[guildID])
}

func (m *members) load(sets map[string]map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets = sets
}

// set 改内存里的一条，返回有没有变化。
func (m *members) set(guildID, roleID, userID string, isBot, has bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := memberKey(guildID, roleID)
	_, had := m.sets[k][userID]
	// 核对期间的变动记下来，核对完补上（没有这个组、也没听说过这个人的不用记，事件太多）
	if p, ok := m.syncing[guildID]; ok && (has || had) {
		m.syncing[guildID] = append(p, memberChange{roleID, userID, isBot, has})
	}
	if has == had {
		return false
	}
	if has {
		if m.sets[k] == nil {
			m.sets[k] = map[string]bool{}
		}
		m.sets[k][userID] = isBot
	} else {
		delete(m.sets[k], userID)
	}
	return true
}

func (m *members) has(guildID, roleID, userID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.sets[memberKey(guildID, roleID)][userID]
	return ok
}

// nonBots 现任的非 Bot 成员，按 ID 排好。
func (m *members) nonBots(guildID, roleID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for u, bot := range m.sets[memberKey(guildID, roleID)] {
		if !bot {
			out = append(out, u)
		}
	}
	slices.Sort(out)
	return out
}

func (m *members) counts(guildID, roleID string) (nonBot, bots int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, bot := range m.sets[memberKey(guildID, roleID)] {
		if bot {
			bots++
		} else {
			nonBot++
		}
	}
	return
}

func (m *members) beginSync(guildID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, busy := m.syncing[guildID]; busy {
		return false
	}
	m.syncing[guildID] = []memberChange{}
	return true
}

// finishSync 用核对结果替换整个服务器的名单，再补上核对期间收到的变动。返回最终名单（写数据库用）。
// roles 是这次核对扫的组（核对期间新加的组不在里面，不动它）。
func (m *members) finishSync(guildID string, roles []string, found map[string]map[string]bool) map[string]map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	pending := m.syncing[guildID]
	delete(m.syncing, guildID)
	for _, role := range roles {
		set := found[role]
		if set == nil {
			set = map[string]bool{}
		}
		m.sets[memberKey(guildID, role)] = set
	}
	for _, c := range pending {
		k := memberKey(guildID, c.RoleID)
		if m.sets[k] == nil {
			m.sets[k] = map[string]bool{}
		}
		if c.Has {
			m.sets[k][c.UserID] = c.IsBot
		} else {
			delete(m.sets[k], c.UserID)
		}
	}
	out := map[string]map[string]bool{}
	for _, role := range roles {
		out[role] = map[string]bool{}
		for u, b := range m.sets[memberKey(guildID, role)] {
			out[role][u] = b
		}
	}
	return out
}

func (m *members) abortSync(guildID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.syncing, guildID)
}

// ---- 事件和核对（要用 Discord） ----

// refreshManaged 从数据库重读被轮替的身份组（配置有增删时调用）。
func (s *service) refreshManaged(ctx context.Context) {
	cfgs, err := s.st.listConfigs(ctx, "", false)
	if err != nil {
		s.rt.Log.Warn("分管轮替：读配置失败", "err", err)
		return
	}
	by := map[string][]string{}
	for _, c := range cfgs {
		by[c.GuildID] = append(by[c.GuildID], c.RoleID)
	}
	s.mem.setManaged(by)
}

// track 记下一条现任变动（内存 + 数据库）。
func (s *service) track(ctx context.Context, guildID, roleID, userID string, isBot, has bool) bool {
	if !s.mem.set(guildID, roleID, userID, isBot, has) {
		return false
	}
	if err := s.st.setMember(context.WithoutCancel(ctx), guildID, roleID, userID, isBot, has); err != nil {
		s.rt.Log.Warn("分管轮替：写现任名单失败", "err", err)
	}
	return true
}

func (s *service) onMemberUpdate(ctx context.Context, ev *discordgo.GuildMemberUpdate) {
	if ev == nil || ev.Member == nil || ev.User == nil {
		return
	}
	for _, role := range s.mem.managedRoles(ev.GuildID) {
		has := slices.Contains(ev.Roles, role)
		if !s.track(ctx, ev.GuildID, role, ev.User.ID, ev.User.Bot, has) {
			continue
		}
		event := "membership_removed_detected"
		if has {
			event = "membership_added_detected"
		}
		s.audit(ctx, ev.GuildID, AuditRow{ConfigID: s.configIDOf(ctx, ev.GuildID, role), UserID: ev.User.ID, Event: event, Detail: "Discord GuildMemberUpdate"})
	}
}

func (s *service) onMemberRemove(ctx context.Context, ev *discordgo.GuildMemberRemove) {
	if ev == nil || ev.Member == nil || ev.User == nil {
		return
	}
	for _, role := range s.mem.managedRoles(ev.GuildID) {
		if s.track(ctx, ev.GuildID, role, ev.User.ID, ev.User.Bot, false) {
			s.audit(ctx, ev.GuildID, AuditRow{ConfigID: s.configIDOf(ctx, ev.GuildID, role), UserID: ev.User.ID,
				Event: "membership_removed_detected", Detail: "GuildMemberRemove"})
		}
	}
}

func (s *service) configIDOf(ctx context.Context, guildID, roleID string) int64 {
	if c, err := s.st.configByRole(ctx, guildID, roleID); err == nil {
		return c.ID
	}
	return 0
}

func lastSyncKey(guildID string) string { return "rotation:lastsync:" + guildID }

func (s *service) lastSync(ctx context.Context, guildID string) time.Time {
	v, _ := s.rt.Store.Get(ctx, lastSyncKey(guildID))
	n, _ := strconv.ParseInt(v, 10, 64)
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// resync 把全服成员分页列一遍，重新核对这个服务器所有被轮替身份组的现任。返回是否完整核对完。
func (s *service) resync(ctx context.Context, guildID string) bool {
	roles := s.mem.managedRoles(guildID)
	if len(roles) == 0 {
		return true
	}
	if !s.mem.beginSync(guildID) {
		return false
	}
	found := map[string]map[string]bool{}
	after := ""
	scanned := 0
	start := time.Now()
	for {
		if ctx.Err() != nil {
			s.mem.abortSync(guildID)
			return false
		}
		page, err := s.listPage(ctx, guildID, after)
		if err != nil {
			s.mem.abortSync(guildID)
			s.rt.Log.Warn("分管轮替：核对现任名单时列成员失败", "guild", guildID, "err", err)
			return false
		}
		scanned += len(page)
		for _, mem := range page {
			if mem == nil || mem.User == nil {
				continue
			}
			for _, r := range roles {
				if slices.Contains(mem.Roles, r) {
					if found[r] == nil {
						found[r] = map[string]bool{}
					}
					found[r][mem.User.ID] = mem.User.Bot
				}
			}
		}
		if len(page) < resyncPageSize || page[len(page)-1].User == nil {
			break
		}
		after = page[len(page)-1].User.ID
		if !sleepCtx(ctx, resyncPagePace) {
			s.mem.abortSync(guildID)
			return false
		}
	}
	final := s.mem.finishSync(guildID, roles, found)
	for role, set := range final {
		if err := s.st.replaceMembers(context.WithoutCancel(ctx), guildID, role, set); err != nil {
			s.rt.Log.Warn("分管轮替：保存现任名单失败", "role", role, "err", err)
		}
	}
	_ = s.rt.Store.Set(context.WithoutCancel(ctx), lastSyncKey(guildID), strconv.FormatInt(time.Now().Unix(), 10))
	s.rt.Log.Info("分管轮替：现任名单已核对", "guild", guildID, "scanned", scanned, "took", time.Since(start).Round(time.Second))
	return true
}

func (s *service) listPage(ctx context.Context, guildID, after string) ([]*discordgo.Member, error) {
	var err error
	for try := 0; try <= resyncRetries; try++ {
		if try > 0 && !sleepCtx(ctx, time.Duration(try)*5*time.Second) {
			return nil, ctx.Err()
		}
		var page []*discordgo.Member
		page, err = s.rt.S.GuildMembers(guildID, after, resyncPageSize, discordgo.WithContext(ctx))
		if err == nil {
			return page, nil
		}
	}
	return nil, err
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
