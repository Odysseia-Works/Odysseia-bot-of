package roles

// 荣誉组被人手摘掉的，本人不能再「找回我的荣誉」。
//
// 成员更新事件看不出是谁摘的，所以读 Discord 审核日志：荣誉组是别的真人摘的，就把这条永久记录标成资格已撤销；
// 之后又有人给他加回来，资格跟着恢复。退服不会留下「摘组」的条目，退服回来照旧能找回；
// 本人自己弄掉的、bot 摘的也不算（用 bot 的批量身份组摘时，会另外选要不要撤销资格）。
// 第一次读（往回最多 45 天）只把名单发到监控频道，admin 点了确认才取消这些人的资格。
// 配置 honor_self_restore 里的组不受这条限制，摘了照旧能找回。
// 每 honorAuditPeriod 读一次新条目，点「找回」时先再读一次，免得刚摘掉就能找回。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

const (
	honorAuditKey    = "honor_audit:" // 每个服务器读到审核日志的哪一条
	honorAuditPeriod = 10 * time.Minute
	honorAuditKeep   = 45 * 24 * time.Hour // Discord 只留 45 天
	honorAuditPages  = 300                 // 一次最多往回翻多少页（每页 100 条）
	honorAuditPace   = time.Second

	honorPastKey = "honor_audit_past:" // 第一次往回查到的、等 admin 确认的名单
	honorPastDo  = "rp:ha:"            // 确认按钮：rp:ha:<服务器ID>

	changeRoleAdd    = "$add"
	changeRoleRemove = "$remove"
)

var honorAuditMu sync.Mutex // 同时只有一个在读

// honorChange 审核日志里一次荣誉组的增减。
type honorChange struct {
	UserID, RoleID, ByID string
	Added                bool
	At                   time.Time
}

// honorChanges 从一条审核日志里取出荣誉组的增减。
func honorChanges(e *discordgo.AuditLogEntry, honor []string) []honorChange {
	var out []honorChange
	at, _ := discordgo.SnowflakeTimestamp(e.ID)
	for _, c := range e.Changes {
		if c == nil || c.Key == nil || (*c.Key != changeRoleAdd && *c.Key != changeRoleRemove) {
			continue
		}
		list, _ := c.NewValue.([]any)
		for _, v := range list {
			r, _ := v.(map[string]any)
			id, _ := r["id"].(string)
			if slices.Contains(honor, id) {
				out = append(out, honorChange{UserID: e.TargetID, RoleID: id, ByID: e.UserID, Added: *c.Key == changeRoleAdd, At: at})
			}
		}
	}
	return out
}

// newerID 比较两个 Discord ID 的先后。
func newerID(a, b string) bool {
	x, _ := strconv.ParseUint(a, 10, 64)
	y, _ := strconv.ParseUint(b, 10, 64)
	return x > y
}

// handLocked 被手动摘掉后不能自己找回的荣誉组（荣誉组去掉 honor_self_restore）。
func handLocked(ctx context.Context, rt *core.Runtime) []string {
	return slices.DeleteFunc(slices.Clone(rt.HonorRoles(ctx)), func(id string) bool {
		return slices.Contains(rt.Cfg.HonorSelfRestore, id)
	})
}

// honorAuditSync 把上次读到现在的审核日志过一遍。读到一半出错就不记进度，下次重来。
func honorAuditSync(ctx context.Context, rt *core.Runtime, guildID string) error {
	honor := handLocked(ctx, rt)
	if len(honor) == 0 {
		return nil
	}
	last, err := rt.Store.Get(ctx, honorAuditKey+guildID)
	if err != nil {
		return err
	}
	oldest := time.Now().Add(-honorAuditKeep)
	newest, before := "", ""
	seen := map[string]bool{} // 从新往旧读：同一个人同一个组只看最近一次
	var changes []honorChange
	bots := map[string]bool{}
pages:
	for n := 0; n < honorAuditPages; n++ {
		if n > 0 && !core.Sleep(ctx, honorAuditPace) {
			return ctx.Err()
		}
		page, err := rt.S.GuildAuditLog(guildID, "", before, int(discordgo.AuditLogActionMemberRoleUpdate), 100, discordgo.WithContext(ctx))
		if err != nil {
			return err
		}
		for _, u := range page.Users {
			if u != nil && u.Bot {
				bots[u.ID] = true
			}
		}
		for _, e := range page.AuditLogEntries {
			if newest == "" {
				newest = e.ID
			}
			if at, err := discordgo.SnowflakeTimestamp(e.ID); err != nil || at.Before(oldest) || (last != "" && !newerID(e.ID, last)) {
				break pages
			}
			before = e.ID
			for _, c := range honorChanges(e, honor) {
				if k := c.UserID + ":" + c.RoleID; !seen[k] {
					seen[k] = true
					changes = append(changes, c)
				}
			}
		}
		if len(page.AuditLogEntries) < 100 {
			break
		}
		if n == honorAuditPages-1 {
			rt.Log.Warn("荣誉组审核日志太多，更早的没读", "guild", guildID, "pages", honorAuditPages)
		}
	}
	if last == "" {
		if err := reportHonorPast(ctx, rt, guildID, changes, bots); err != nil {
			return err
		}
		changes = nil
	}
	for _, c := range changes {
		if err := applyHonorChange(ctx, rt, guildID, c, bots[c.ByID]); err != nil {
			return err
		}
	}
	if newest == "" {
		return nil
	}
	return rt.Store.Set(ctx, honorAuditKey+guildID, newest)
}

// applyHonorChange 按最近一次增减撤销或恢复找回资格。
func applyHonorChange(ctx context.Context, rt *core.Runtime, guildID string, c honorChange, byBot bool) error {
	rec, err := rt.Store.HonorRecordOf(ctx, guildID, c.UserID, c.RoleID)
	if err != nil {
		return err
	}
	if c.Added {
		// 撤销以后又发给他了：资格恢复
		if rec == nil || !rec.Revoked() || !c.At.After(rec.RevokedAt) {
			return nil
		}
		if err := rt.Store.SetHonorRevoked(ctx, guildID, c.UserID, c.RoleID, false, "", c.At); err != nil {
			return err
		}
		rt.Audit(guildID, fmt.Sprintf("🏅 <@%s> 重新拿到了 <@&%s>，找回资格已恢复", c.UserID, c.RoleID))
		return nil
	}
	if ok, err := removedByHand(ctx, rt, guildID, c, byBot); err != nil || !ok {
		return err
	}
	if err := revokeHonorOf(ctx, rt, guildID, c); err != nil {
		return err
	}
	rt.Audit(guildID, fmt.Sprintf("🏅 <@%s> 的 <@&%s> 被 <@%s> 摘掉，本人不能再自己找回；重新发给TA就恢复", c.UserID, c.RoleID, c.ByID))
	return nil
}

// removedByHand 这次摘组算不算别人手动摘的：bot 摘的、本人自己弄掉的、已经撤销过的、现在又有这个组的都不算。
func removedByHand(ctx context.Context, rt *core.Runtime, guildID string, c honorChange, byBot bool) (bool, error) {
	if c.Added || byBot || c.ByID == "" || c.ByID == c.UserID {
		return false, nil
	}
	rec, err := rt.Store.HonorRecordOf(ctx, guildID, c.UserID, c.RoleID)
	if err != nil || (rec != nil && rec.Revoked()) {
		return false, err
	}
	m, err := rt.Member(ctx, guildID, c.UserID)
	if err != nil {
		return false, err
	}
	return m == nil || !slices.Contains(m.Roles, c.RoleID), nil
}

func revokeHonorOf(ctx context.Context, rt *core.Runtime, guildID string, c honorChange) error {
	if err := rt.Store.SetHonorRevoked(ctx, guildID, c.UserID, c.RoleID, true, c.ByID, c.At); err != nil {
		return err
	}
	_ = rt.Store.Log(ctx, "", c.ByID, "honor_removed_by_hand", map[string]any{"guild_id": guildID, "user_id": c.UserID, "role_id": c.RoleID})
	return nil
}

// reportHonorPast 第一次往回查到的名单：存起来、发到监控频道，等 admin 确认，先不动任何人的资格。
func reportHonorPast(ctx context.Context, rt *core.Runtime, guildID string, changes []honorChange, bots map[string]bool) error {
	var past []honorChange
	for _, c := range changes {
		ok, err := removedByHand(ctx, rt, guildID, c, bots[c.ByID])
		if err != nil {
			return err
		}
		if ok {
			past = append(past, c)
		}
	}
	rt.Log.Info("荣誉组审核日志第一次往回查完", "guild", guildID, "changes", len(changes), "by_hand", len(past))
	if len(past) == 0 {
		return nil
	}
	b, err := json.Marshal(past)
	if err != nil {
		return err
	}
	if err := rt.Store.Set(ctx, honorPastKey+guildID, string(b)); err != nil {
		return err
	}
	g := rt.Cfg.Guild(guildID)
	if g == nil {
		return nil
	}
	ch := g.Channels[core.MonitorKey]
	if ch == "" {
		ch = g.Channels["log"]
	}
	if ch == "" {
		rt.Log.Warn("没有监控频道，以前被手动摘掉荣誉组的名单没发出去", "guild", guildID, "count", len(past))
		return nil
	}
	_, err = rt.S.ChannelMessageSendComplex(ch, honorPastCard(guildID, past), discordgo.WithContext(ctx))
	return err
}

func honorPastCard(guildID string, past []honorChange) *discordgo.MessageSend {
	const most = 30
	var b strings.Builder
	fmt.Fprintf(&b, "最近 45 天有 **%d** 条是别的管理手动摘掉的，现在本人还能自己找回（bot 摘的、后来又发回的不算在内）。\n点下面的按钮才会取消这些人的找回资格；不点就照旧。\n", len(past))
	for n, c := range past {
		if n == most {
			fmt.Fprintf(&b, "\n……还有 %d 条没列出来", len(past)-most)
			break
		}
		fmt.Fprintf(&b, "\n<@%s> · <@&%s> · <@%s> 摘的 · <t:%d:d>", c.UserID, c.RoleID, c.ByID, c.At.Unix())
	}
	return &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{{Title: "🏅 以前被手动摘掉的荣誉身份组", Description: b.String(), Color: 0xF1C40F}},
		Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "取消这些人的找回资格", Style: discordgo.DangerButton, CustomID: honorPastDo + guildID},
		}}},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
}

// onHonorPast admin 点了「取消这些人的找回资格」：逐个再查一遍，还符合的才撤销。
func onHonorPast(ctx context.Context, rt *core.Runtime, i *discordgo.InteractionCreate, guildID string) {
	if guildID != i.GuildID || !rt.HonorAdmin(core.SubjectOf(i.Member)) {
		respond(rt, i, "❌ 荣誉身份组只有 admin 能动。", nil)
		return
	}
	rt.DeferEphemeral(i)
	if rt.Paused(ctx) {
		rt.ReplyEphemeral(i, "⏸️ bot 现在暂停了写操作，请稍后再试。")
		return
	}
	raw, err := rt.Store.Get(ctx, honorPastKey+guildID)
	if err != nil {
		rt.ReplyEphemeral(i, "❌ 读名单失败，请稍后再试。")
		return
	}
	var past []honorChange
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &past)
	}
	// 名单发出去以后改成「摘了也能找回」的组，不再处理
	locked := handLocked(ctx, rt)
	past = slices.DeleteFunc(past, func(c honorChange) bool { return !slices.Contains(locked, c.RoleID) })
	if len(past) == 0 {
		if raw != "" {
			if err := rt.Store.Set(ctx, honorPastKey+guildID, ""); err != nil {
				rt.Log.Warn("保存荣誉名单失败", "err", err)
			}
			rt.ReplyEphemeral(i, "这份名单已经作废，没有改动任何人：名单上的身份组现在被摘掉后也能自己找回。要拦某个人请用 `/管理 身份组 禁止领取`。")
			return
		}
		rt.ReplyEphemeral(i, "这份名单已经处理过了。")
		return
	}
	done := 0
	var left []honorChange // 出错的留着，可以再点一次
	for _, c := range past {
		ok, err := removedByHand(ctx, rt, guildID, c, false)
		if err == nil && ok {
			if err = revokeHonorOf(ctx, rt, guildID, c); err == nil {
				done++
			}
		}
		if err != nil {
			rt.Log.Warn("取消荣誉找回资格失败", "user", c.UserID, "role", c.RoleID, "err", err)
			left = append(left, c)
		}
	}
	rest := ""
	if len(left) > 0 {
		b, _ := json.Marshal(left)
		rest = string(b)
	}
	if err := rt.Store.Set(ctx, honorPastKey+guildID, rest); err != nil {
		rt.Log.Warn("保存荣誉名单失败", "err", err)
	}
	msg := fmt.Sprintf("✅ 已取消 %d 条找回资格，%d 条已经不用处理", done, len(past)-done-len(left))
	if len(left) > 0 {
		msg += fmt.Sprintf("，%d 条出错了，可以再点一次", len(left))
	}
	rt.ReplyEphemeral(i, msg+"。")
	rt.Audit(guildID, fmt.Sprintf("🏅 <@%s> 确认取消以前被手动摘掉荣誉组的人的找回资格：%d 条", i.Member.User.ID, done))
}

func isForbidden(err error) bool {
	var e *discordgo.RESTError
	return errors.As(err, &e) && e.Response != nil && e.Response.StatusCode == http.StatusForbidden
}

// honorAuditBeforeRestore 找回之前先把审核日志读到最新。返回空串＝可以往下走，否则是给本人看的话。
func honorAuditBeforeRestore(ctx context.Context, rt *core.Runtime, guildID string) string {
	const later = "⏳ 正在核对身份组记录，请过几分钟再点一次。"
	if !honorAuditMu.TryLock() {
		return later
	}
	defer honorAuditMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch err := honorAuditSync(ctx, rt, guildID); {
	case err == nil:
	case isForbidden(err): // bot 没有「查看审核日志」：不能因此谁都找不回，照旧按记录来
		rt.Log.Warn("没有查看审核日志的权限，分不出荣誉组是不是被人手摘的", "guild", guildID)
	default:
		rt.Log.Warn("读荣誉组审核日志失败", "guild", guildID, "err", err)
		return later
	}
	return ""
}

func honorAuditLoop(ctx context.Context, rt *core.Runtime) {
	told := map[string]bool{}
	for {
		for _, g := range rt.Cfg.Guilds {
			if rt.Paused(ctx) {
				continue
			}
			err := func() error {
				defer rt.Recover("荣誉组审核日志")
				honorAuditMu.Lock()
				defer honorAuditMu.Unlock()
				return honorAuditSync(ctx, rt, g.ID)
			}()
			if err == nil || ctx.Err() != nil {
				continue
			}
			rt.Log.Warn("读荣誉组审核日志失败", "guild", g.ID, "err", err)
			if isForbidden(err) && !told[g.ID] {
				told[g.ID] = true
				rt.Audit(g.ID, "⚠️ bot 没有「查看审核日志」权限，分不出荣誉组是不是被人手摘的，被摘的人仍能自己找回。请给 bot 的身份组开这个权限。")
			}
		}
		if !core.Sleep(ctx, honorAuditPeriod) {
			return
		}
	}
}
