package selfmod

// 搬石公投的可改设置：能用的频道、三种冷却、消息时间限制。
//
// 这几项存在数据库（selfmod_settings），管理组在 /管理 搬石公投 配置 的面板里改，马上生效，
// 每次改动在 BOT监控室留一条（改前 → 改后）。配置文件里的值只是初始值：
//   - 数据库里还没有时，启动时用配置文件的值写进去；
//   - 还没在 Discord 里改过（来源是配置文件）时，每次启动都按配置文件刷新，改配置文件照样有效；
//   - 在 Discord 里改过以后，以数据库为准，配置文件里的频道、冷却、时限不再起作用。
//
// 频道：能力表里 selfmod_delete / selfmod_mute「写了 scope」的条目，范围换成这里的名单（policy.SetScope），
// 发起、右键、投票通过后执行前的复查都按它算。名单删空＝哪个频道都不能用（不会变成全服）。
// 谁能发起（身份组）、票数门槛、禁言时长仍然只在配置文件和代码里，不能在 Discord 里改。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const settingsSchema = `
CREATE TABLE IF NOT EXISTS selfmod_settings (
  guild_id   TEXT PRIMARY KEY,
  data       TEXT NOT NULL,                   -- Settings 的 JSON
  updated_at INTEGER NOT NULL DEFAULT 0
);
`

// Settings.Source
const (
	fromConfig = "config" // 配置文件的初始值（还没在 Discord 里改过）
	fromEdited = "edited" // 管理在 Discord 里改过
)

// 上限：防手滑填出离谱的值。
const (
	maxChannels    = 60 // 配置面板一条消息 2000 字，60 个频道提及正好放得下
	maxCooldown    = 7 * 24 * time.Hour
	maxMessageAge  = 30 * 24 * time.Hour
	opSettings     = "settings" // Action.Extra["op"]：保存设置
	idCfg          = "selfmod:cfg:"
	idCfgAdd       = idCfg + "add" // 加频道（频道选择器）
	idCfgRemove    = idCfg + "rm"  // 移除频道（频道选择器）
	idCfgTimes     = idCfg + "t"   // 「改冷却和时限」按钮
	idCfgTimesForm = idCfg + "tf"  // 冷却和时限表单
	idCfgReset     = idCfg + "rs"  // 恢复配置文件的值
	idCfgClose     = idCfg + "x"
	fDelete        = "cd_delete"
	fMute          = "cd_mute"
	fSerious       = "cd_serious"
	fMaxAge        = "max_age"
)

// Settings 搬石公投在 Discord 里能改的那几项。时长都是秒。
type Settings struct {
	Channels  []string `json:"channels"`
	Delete    int64    `json:"cooldown_delete"`
	Mute      int64    `json:"cooldown_mute"`
	Serious   int64    `json:"cooldown_serious"`
	MaxAge    int64    `json:"message_max_age"`
	Source    string   `json:"source"`
	UpdatedBy string   `json:"updated_by,omitempty"`
	UpdatedAt int64    `json:"updated_at,omitempty"`
}

func secs(d time.Duration) int64 { return int64(d / time.Second) }
func dur(s int64) time.Duration  { return time.Duration(s) * time.Second }

// Cooldowns 换成配置文件里的结构，方便沿用 cooldownOf。
func (s Settings) Cooldowns() config.SelfModCooldowns {
	return config.SelfModCooldowns{Delete: config.Duration(dur(s.Delete)), Mute: config.Duration(dur(s.Mute)), SeriousMute: config.Duration(dur(s.Serious))}
}

func (s Settings) MessageMaxAge() time.Duration { return dur(s.MaxAge) }

// sameValues 只比可改的值，不比来源、谁改的。
func (s Settings) sameValues(o Settings) bool {
	return slices.Equal(s.Channels, o.Channels) && s.Delete == o.Delete && s.Mute == o.Mute && s.Serious == o.Serious && s.MaxAge == o.MaxAge
}

// configScope 能力表里 selfmod_delete、selfmod_mute 写了 scope 的条目的频道（合在一起，去重，按出现顺序）。
func configScope(cfg *config.Config) []string {
	var out []string
	for _, k := range []string{kindDelete, kindMute} {
		_, scope := grantSummary(cfg, k)
		for _, c := range scope {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

// settingsFromConfig 配置文件里的初始值。
func settingsFromConfig(cfg *config.Config) Settings {
	s := cfg.SelfMod
	ch := configScope(cfg)
	if ch == nil {
		ch = []string{}
	}
	return Settings{Channels: ch, Delete: secs(s.Cooldowns.Delete.D()), Mute: secs(s.Cooldowns.Mute.D()),
		Serious: secs(s.Cooldowns.SeriousMute.D()), MaxAge: secs(s.MessageMaxAge.D()), Source: fromConfig}
}

// ---- 存取 ----

// settingsCache 内存里的当前设置（权限检查每次都要用，不能每次查库）。
type settingsCache struct {
	mu  sync.RWMutex
	set map[string]Settings // 服务器 → 设置
}

func (s *db) cache() *settingsCache {
	s.cacheOnce.Do(func() { s.settings = &settingsCache{set: map[string]Settings{}} })
	return s.settings
}

func (s *db) initSettings() error {
	if err := s.init(); err != nil {
		return err
	}
	s.settingsOnce.Do(func() { _, s.settingsErr = s.db.Exec(settingsSchema) })
	return s.settingsErr
}

func (s *db) loadSettings(ctx context.Context, guildID string) (*Settings, error) {
	if err := s.initSettings(); err != nil {
		return nil, err
	}
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM selfmod_settings WHERE guild_id=?`, guildID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out Settings
	if err := json.Unmarshal([]byte(data), &out); err != nil {
		return nil, err
	}
	if out.Channels == nil {
		out.Channels = []string{}
	}
	return &out, nil
}

// saveSettings 写库并更新内存。
func (s *db) saveSettings(ctx context.Context, guildID string, v Settings) error {
	if err := s.initSettings(); err != nil {
		return err
	}
	if v.Channels == nil {
		v.Channels = []string{}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO selfmod_settings(guild_id,data,updated_at) VALUES(?,?,?)`,
		guildID, string(b), time.Now().Unix()); err != nil {
		return err
	}
	c := s.cache()
	c.mu.Lock()
	c.set[guildID] = v
	c.mu.Unlock()
	return nil
}

// cached 内存里的设置；没加载过返回 false。
func (s *db) cached(guildID string) (Settings, bool) {
	c := s.cache()
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.set[guildID]
	return v, ok
}

// seedSettings 启动时：数据库没有就写配置文件的值；来源还是配置文件就按配置文件刷新；改过的不动。
// 返回现在生效的设置和做了什么（日志用）。
func (s *db) seedSettings(ctx context.Context, guildID string, seed Settings) (Settings, string, error) {
	cur, err := s.loadSettings(ctx, guildID)
	if err != nil {
		return seed, "", err
	}
	switch {
	case cur == nil:
		return seed, "数据库里还没有，写入配置文件的值", s.saveSettings(ctx, guildID, seed)
	case cur.Source == fromConfig && !cur.sameValues(seed):
		return seed, "还没在 Discord 里改过，按配置文件刷新", s.saveSettings(ctx, guildID, seed)
	}
	c := s.cache()
	c.mu.Lock()
	c.set[guildID] = *cur
	c.mu.Unlock()
	return *cur, "", nil
}

// settingsOf 现在生效的设置：内存里有就用内存的，没有（还没启动完、没开搬石公投）就用配置文件的。
func settingsOf(rt *core.Runtime, guildID string) Settings {
	if v, ok := storeOf(rt).cached(guildID); ok {
		return v
	}
	return settingsFromConfig(rt.Cfg)
}

// startSettings Start 里调用：写初始值、把频道名单接到权限检查上。
func startSettings(ctx context.Context, rt *core.Runtime) {
	g := rt.Cfg.SelfMod.Guild
	if g == "" {
		return
	}
	st := storeOf(rt)
	cur, what, err := st.seedSettings(ctx, g, settingsFromConfig(rt.Cfg))
	if err != nil {
		rt.Log.Error("读写搬石公投设置失败，先用配置文件的值", "err", err)
	} else if what != "" {
		rt.Log.Info("搬石公投设置："+what, "channels", len(cur.Channels))
	}
	scope := func() []string { return settingsOf(rt, g).Channels }
	rt.Policy.SetScope(kindDelete, scope)
	rt.Policy.SetScope(kindMute, scope)
}

// ---- 改动 ----

// withChannels 加或移除频道。返回新设置和实际变化的频道（已经在的不重复加，不在的移除不了）。
func withChannels(cur Settings, picked []string, add bool) (Settings, []string, error) {
	out := cur
	out.Channels = slices.Clone(cur.Channels)
	var changed []string
	for _, id := range picked {
		has := slices.Contains(out.Channels, id)
		switch {
		case add && !has:
			out.Channels = append(out.Channels, id)
			changed = append(changed, id)
		case !add && has:
			out.Channels = slices.DeleteFunc(out.Channels, func(c string) bool { return c == id })
			changed = append(changed, id)
		}
	}
	if len(out.Channels) > maxChannels {
		return cur, nil, fmt.Errorf("最多 %d 个频道，加完会有 %d 个", maxChannels, len(out.Channels))
	}
	return out, changed, nil
}

// parseLimit 表单里的时长：0、无、不限、空＝没有；其余按 5m、30m、1d 这样解析。
func parseLimit(s string, max time.Duration, label string) (int64, error) {
	s = strings.TrimSpace(s)
	switch s {
	case "", "0", "无", "没有", "不限":
		return 0, nil
	}
	d, err := config.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("「%s」格式不对，可以写成 `5m`（5 分钟）、`2h`、`1d`，不要就填 0", label)
	}
	if d > max {
		return 0, fmt.Errorf("「%s」最长 %s", label, config.HumanDuration(max))
	}
	if d < time.Minute {
		return 0, fmt.Errorf("「%s」至少 1 分钟（不要就填 0）", label)
	}
	return secs(d), nil
}

// withTimes 按表单改冷却和时限。
func withTimes(cur Settings, f map[string]string) (Settings, error) {
	out := cur
	var err error
	if out.Delete, err = parseLimit(f[fDelete], maxCooldown, "删除冷却"); err != nil {
		return cur, err
	}
	if out.Mute, err = parseLimit(f[fMute], maxCooldown, "禁言冷却"); err != nil {
		return cur, err
	}
	if out.Serious, err = parseLimit(f[fSerious], maxCooldown, "严肃禁言冷却"); err != nil {
		return cur, err
	}
	if out.MaxAge, err = parseLimit(f[fMaxAge], maxMessageAge, "消息时间限制"); err != nil {
		return cur, err
	}
	return out, nil
}

func limitShort(sec int64) string {
	if sec <= 0 {
		return "无"
	}
	return config.HumanDuration(dur(sec))
}

// settingsDiff 改前 → 改后，一行一项。
func settingsDiff(before, after Settings) []string {
	var out []string
	var added, removed []string
	for _, c := range after.Channels {
		if !slices.Contains(before.Channels, c) {
			added = append(added, c)
		}
	}
	for _, c := range before.Channels {
		if !slices.Contains(after.Channels, c) {
			removed = append(removed, c)
		}
	}
	if len(added) > 0 {
		out = append(out, "加频道："+orNone(added, "<#%s>"))
	}
	if len(removed) > 0 {
		out = append(out, "移除频道："+orNone(removed, "<#%s>"))
	}
	for _, x := range []struct {
		label string
		a, b  int64
	}{{"删除冷却", before.Delete, after.Delete}, {"禁言冷却", before.Mute, after.Mute},
		{"严肃禁言冷却", before.Serious, after.Serious}, {"消息时间限制", before.MaxAge, after.MaxAge}} {
		if x.a != x.b {
			out = append(out, fmt.Sprintf("%s：%s → %s", x.label, limitShort(x.a), limitShort(x.b)))
		}
	}
	return out
}

// proposeSettings 改动走统一流程（动作 selfmod_config，能力表里是 direct：马上生效，BOT监控室留一条）。
func proposeSettings(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, before, after Settings) {
	d := settingsDiff(before, after)
	if len(d) == 0 {
		rt.ReplyEphemeral(i, "ℹ️ 和现在的设置一样，没有要改的。")
		return
	}
	b, err := json.Marshal(after)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 出错了，稍后再试。")
		return
	}
	rt.Propose(ctx, i, &core.Action{Kind: kindConfig, Extra: map[string]string{
		"op":     opSettings,
		"after":  string(b),
		"diff":   strings.Join(d, "\n"),
		"detail": truncRunes(strings.Join(d, "；"), 900),
	}})
}

// execSettings 保存设置。
func execSettings(ctx context.Context, rt *core.Runtime, a *core.Action) (string, error) {
	if a.GuildID != rt.Cfg.SelfMod.Guild {
		return "", errors.New("这个服务器没开搬石公投")
	}
	var after Settings
	if err := json.Unmarshal([]byte(a.Extra["after"]), &after); err != nil {
		return "", errors.New("读不出要改的设置")
	}
	if len(after.Channels) > maxChannels {
		return "", fmt.Errorf("最多 %d 个频道", maxChannels)
	}
	if after.Source != fromConfig { // 「恢复配置文件的值」保持来源是配置文件
		after.Source = fromEdited
	}
	after.UpdatedBy, after.UpdatedAt = a.ActorID, time.Now().Unix()
	if err := storeOf(rt).saveSettings(ctx, a.GuildID, after); err != nil {
		return "", err
	}
	return "已更新搬石公投设置，马上生效：" + strings.ReplaceAll(a.Extra["diff"], "\n", "；"), nil
}

// ---- 面板 ----

func sourceText(s Settings) string {
	t := "配置文件的值"
	if s.Source == fromEdited {
		t = "管理在 Discord 里改过"
	}
	if s.UpdatedBy != "" {
		t += fmt.Sprintf("（<@%s>，<t:%d:f>）", s.UpdatedBy, s.UpdatedAt)
	}
	return t
}

// settingsComponents 配置面板下面的选择器和按钮。
func settingsComponents() []discordgo.MessageComponent {
	types := []discordgo.ChannelType{discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews, discordgo.ChannelTypeGuildForum,
		discordgo.ChannelTypeGuildCategory, discordgo.ChannelTypeGuildVoice, discordgo.ChannelTypeGuildMedia}
	one := 1
	sel := func(id, ph string) discordgo.ActionsRow {
		return discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{MenuType: discordgo.ChannelSelectMenu,
			CustomID: id, Placeholder: ph, ChannelTypes: types, MinValues: &one, MaxValues: 25}}}
	}
	return []discordgo.MessageComponent{
		sel(idCfgAdd, "➕ 加频道（可多选，选完马上生效）"),
		sel(idCfgRemove, "➖ 移除频道（可多选，选完马上生效）"),
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "改冷却和时限", Style: discordgo.PrimaryButton, CustomID: idCfgTimes},
			discordgo.Button{Label: "恢复配置文件的值", Style: discordgo.SecondaryButton, CustomID: idCfgReset},
			discordgo.Button{Label: "关闭", Style: discordgo.SecondaryButton, CustomID: idCfgClose},
		}},
	}
}

// openSettings /搬石公投 配置：看设置，有 selfmod_config 的人可以直接在面板里改。
func openSettings(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate) {
	if !rt.CheckOnly(ctx, i, &core.Action{ID: core.NewID(), Kind: kindConfig}) {
		return
	}
	if !rt.Cfg.SelfMod.Enabled() || rt.Cfg.SelfMod.Guild != i.GuildID {
		rt.ReplyEphemeral(i, "❌ 这个服务器还没开搬石公投。")
		return
	}
	text := configText(rt.Cfg, settingsOf(rt, i.GuildID), time.Now())
	comps := settingsComponents()
	if _, err := rt.S.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Components: &comps,
		AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		rt.Log.Warn("发搬石公投配置面板失败", "err", core.ExplainError(err))
	}
}

// handleSettings 配置面板上的选择器、按钮、表单。
func handleSettings(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, id string) {
	if !rt.Policy.Can(core.SubjectOf(i.Member), kindConfig) {
		rt.ReplyEphemeral(i, "❌ 你没有权限改搬石公投的设置。")
		return
	}
	if rt.Cfg.SelfMod.Guild != i.GuildID {
		rt.ReplyEphemeral(i, "❌ 这个服务器还没开搬石公投。")
		return
	}
	before := settingsOf(rt, i.GuildID)
	switch id {
	case idCfgAdd, idCfgRemove:
		add := id == idCfgAdd
		after, changed, err := withChannels(before, i.MessageComponentData().Values, add)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return
		}
		if len(changed) == 0 {
			if add {
				rt.ReplyEphemeral(i, "ℹ️ 选的频道都已经在名单里了。")
			} else {
				rt.ReplyEphemeral(i, "ℹ️ 选的频道都不在名单里，没有要移除的。")
			}
			return
		}
		proposeSettings(ctx, rt, i, before, after)
	case idCfgTimes:
		input := func(id, label, val, ph string) discordgo.ActionsRow {
			return discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.TextInput{CustomID: id, Label: label,
				Style: discordgo.TextInputShort, Required: false, MaxLength: 20, Value: val, Placeholder: ph}}}
		}
		respond(rt, i, discordgo.InteractionResponseModal, &discordgo.InteractionResponseData{CustomID: idCfgTimesForm, Title: "改搬石公投的冷却和时限",
			Components: []discordgo.MessageComponent{
				input(fDelete, "删除冷却（0＝没有冷却）", compact(before.Delete), "如 5m、30m、1h"),
				input(fMute, "禁言冷却（0＝没有冷却）", compact(before.Mute), "如 30m、1h"),
				input(fSerious, "严肃禁言冷却（0＝没有冷却）", compact(before.Serious), "如 30m、1h"),
				input(fMaxAge, "只能投多久以内的消息（0＝不限）", compact(before.MaxAge), "如 24h、3d"),
			}})
	case idCfgTimesForm:
		f := map[string]string{}
		for _, row := range i.ModalSubmitData().Components {
			if r, ok := row.(*discordgo.ActionsRow); ok {
				for _, c := range r.Components {
					if ti, ok := c.(*discordgo.TextInput); ok {
						f[ti.CustomID] = ti.Value
					}
				}
			}
		}
		after, err := withTimes(before, f)
		if err != nil {
			rt.ReplyEphemeral(i, "❌ "+err.Error())
			return
		}
		proposeSettings(ctx, rt, i, before, after)
	case idCfgReset:
		seed := settingsFromConfig(rt.Cfg)
		seed.UpdatedBy, seed.UpdatedAt = before.UpdatedBy, before.UpdatedAt
		if before.Source == fromConfig && before.sameValues(seed) {
			rt.ReplyEphemeral(i, "ℹ️ 现在用的就是配置文件的值。")
			return
		}
		proposeSettings(ctx, rt, i, before, seed)
	case idCfgClose:
		respond(rt, i, discordgo.InteractionResponseUpdateMessage, &discordgo.InteractionResponseData{Content: "已关闭。",
			Components: []discordgo.MessageComponent{}, Embeds: []*discordgo.MessageEmbed{}})
	default:
		rt.ReplyEphemeral(i, "这个面板已经失效了，请重新打开。")
	}
}

// compact 表单里预填的时长，如 5m、24h、1d；0 填 0。
func compact(sec int64) string {
	d := dur(sec)
	switch {
	case d <= 0:
		return "0"
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}
