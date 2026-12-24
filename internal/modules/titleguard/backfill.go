package titleguard

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard/engine"
)

// 存量帖子的全量扫描和整改队列。
// 扫描本身不调模型（几万个帖子一个个问太慢也太贵）；入队之后由调度器按限速一个个走完整检测。

const (
	archivePage     = 100
	maxArchivePages = 1000
)

type collectResult struct {
	threads    []*discordgo.Channel
	active     int
	archived   int
	pages      int
	incomplete bool
	reason     string
}

// collectThreads 取一个论坛的全部帖子：活跃帖 + 翻页取归档帖
func (s *service) collectThreads(ctx context.Context, forum *discordgo.Channel) collectResult {
	var r collectResult
	seen := map[string]bool{}
	add := func(t *discordgo.Channel) bool {
		if seen[t.ID] {
			return false
		}
		seen[t.ID] = true
		r.threads = append(r.threads, t)
		return true
	}
	if list, err := s.api.ActiveThreads(ctx, forum.GuildID); err != nil {
		r.incomplete, r.reason = true, "活跃帖读取失败："+err.Error()
	} else {
		for _, t := range list {
			if t.ParentID == forum.ID {
				add(t)
			}
		}
	}
	r.active = len(r.threads)
	var before *time.Time
	page := 0
	for ; page < maxArchivePages; page++ {
		if ctx.Err() != nil {
			r.incomplete, r.reason = true, "扫描被中断"
			break
		}
		list, err := s.api.ArchivedThreads(ctx, forum.ID, before, archivePage)
		if err != nil {
			r.incomplete, r.reason = true, fmt.Sprintf("归档帖翻到第 %d 页时失败：%s", page+1, err.Error())
			break
		}
		if list == nil || len(list.Threads) == 0 {
			break
		}
		var oldest *time.Time
		for _, t := range list.Threads {
			add(t)
			if t.ThreadMetadata != nil && !t.ThreadMetadata.ArchiveTimestamp.IsZero() {
				ts := t.ThreadMetadata.ArchiveTimestamp
				if oldest == nil || ts.Before(*oldest) {
					oldest = &ts
				}
			}
		}
		if !list.HasMore && len(list.Threads) < archivePage {
			page++
			break
		}
		if oldest == nil {
			r.incomplete, r.reason = true, fmt.Sprintf("归档帖翻到第 %d 页时拿不到归档时间，没法继续翻页", page+1)
			break
		}
		if before != nil && !oldest.Before(*before) {
			r.incomplete, r.reason = true, fmt.Sprintf("归档帖翻页卡在第 %d 页，游标不再前进", page+1)
			break
		}
		before = oldest
	}
	if page >= maxArchivePages {
		r.incomplete, r.reason = true, fmt.Sprintf("归档帖超过 %d 个，只取了这么多", maxArchivePages*archivePage)
	}
	r.pages = page
	r.archived = len(r.threads) - r.active
	return r
}

func (s *service) activityOf(th *discordgo.Channel, inactiveHours int) string {
	if !isArchived(th) {
		return "活跃"
	}
	if s.isOldPost(th, inactiveHours) {
		return "老帖"
	}
	return "近期归档"
}

type scanRow struct {
	forumName, threadID, threadURL, title, tags, authorID string
	activity, disposition, rules, detail                  string
	suggestedTitle, removeTags, blockedReason             string
}

type scanProgress struct{ scanned, flagged, skipped int }

type scanResult struct {
	rows       []scanRow
	progress   scanProgress
	failed     []string
	incomplete []string // 「<#id> — 原因」
	active     int
	archived   int
}

// scanForums 扫描若干论坛。dryRun=true 只出报表；false 时合格的记为已核查、违规的按活跃度入快/慢队列。
func (s *service) scanForums(ctx context.Context, guildID string, forumIDs []string, dryRun bool, progress func(scanProgress)) scanResult {
	var res scanResult
	settings, _ := s.st.Settings(ctx, guildID)
	for _, fid := range forumIDs {
		forum, err := s.api.Channel(ctx, fid)
		if err != nil || !isForum(forum) {
			res.failed = append(res.failed, fid)
			continue
		}
		col := s.collectThreads(ctx, forum)
		res.active += col.active
		res.archived += col.archived
		if col.incomplete {
			res.incomplete = append(res.incomplete, fmt.Sprintf("<#%s> — %s", fid, col.reason))
		}
		var clean []string
		for _, th := range col.threads {
			res.progress.scanned++
			if progress != nil && res.progress.scanned%500 == 0 {
				progress(res.progress)
			}
			ins, err := s.inspect(ctx, th, forum, inspectOpts{dryRun: true})
			if err != nil || ins.skipped != "" {
				res.progress.skipped++
				continue
			}
			vs := effectiveViolations(ins)
			if len(vs) == 0 {
				clean = append(clean, th.ID)
				continue
			}
			res.progress.flagged++
			plan := ins.plan
			act := s.activityOf(th, settings.OldPostInactiveHours)
			disp := "转人工"
			switch {
			case ins.llmPending:
				disp = "需模型定性"
			case plan != nil && plan.AutoFixable:
				disp = "可自动整改"
			}
			row := scanRow{forumName: forum.Name, threadID: th.ID,
				threadURL: fmt.Sprintf("https://discord.com/channels/%s/%s", guildID, th.ID),
				title:     th.Name, authorID: th.OwnerID, activity: act, disposition: disp}
			var tn, rules, msgs []string
			for _, t := range ins.tags {
				tn = append(tn, t.TagName)
			}
			for _, v := range vs {
				rules = append(rules, v.Rule)
				msgs = append(msgs, v.Message)
			}
			row.tags, row.rules, row.detail = strings.Join(tn, " | "), strings.Join(uniq(rules), " "), strings.Join(msgs, "；")
			if plan != nil {
				if plan.NewTitle != plan.OriginalTitle {
					row.suggestedTitle = plan.NewTitle
				}
				rm := map[string]bool{}
				for _, id := range plan.RemoveTagIDs {
					rm[id] = true
				}
				var rn []string
				for _, t := range ins.tags {
					if rm[t.TagID] {
						rn = append(rn, t.TagName)
					}
				}
				row.removeTags, row.blockedReason = strings.Join(rn, " | "), plan.BlockedReason
			}
			res.rows = append(res.rows, row)
			if !dryRun {
				lane := "fast"
				if act == "老帖" {
					lane = "slow"
				}
				_ = s.st.Enqueue(ctx, guildID, forum.ID, th.ID, lane)
			}
		}
		if !dryRun && len(clean) > 0 {
			_ = s.st.MarkClean(ctx, guildID, forum.ID, clean)
		}
	}
	if progress != nil {
		progress(res.progress)
	}
	return res
}

// scanCSV 扫描结果导成 CSV（带 BOM，Excel 直接打开不乱码）
func scanCSV(rows []scanRow) []byte {
	var buf bytes.Buffer
	buf.WriteString("\uFEFF")
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"论坛", "标题", "TAG", "活跃状态", "处置", "命中规则", "说明", "建议新标题", "建议摘除TAG", "不能自动改的原因", "作者ID", "链接"})
	for _, r := range rows {
		_ = w.Write([]string{r.forumName, r.title, r.tags, r.activity, r.disposition, r.rules, r.detail, r.suggestedTitle,
			r.removeTags, r.blockedReason, r.authorID, r.threadURL})
	}
	w.Flush()
	return buf.Bytes()
}

type autoMapResult struct{ total, guessed, mapped int }

// autoMapTags 用 TAG 名去词典里猜分类组，不覆盖已人工配置的
func (s *service) autoMapTags(ctx context.Context, guildID string, forum *discordgo.Channel) (autoMapResult, error) {
	dict, err := s.st.Dict(ctx, guildID)
	if err != nil {
		return autoMapResult{}, err
	}
	byWord := map[string]string{}
	for _, d := range dict {
		if d.Enabled && d.Group != "" {
			byWord[d.Word] = d.Group
		}
	}
	existing := map[string]string{}
	if list, err := s.st.TagMap(ctx, guildID, forum.ID); err == nil {
		for _, m := range list {
			existing[m.TagID] = m.Group
		}
	}
	r := autoMapResult{total: len(forum.AvailableTags)}
	for _, t := range forum.AvailableTags {
		if g := existing[t.ID]; g != "" {
			_ = s.st.TouchTagName(ctx, guildID, forum.ID, t.ID, t.Name)
			r.mapped++
			continue
		}
		guess := byWord[engine.TrimJS(engine.NormText(t.Name))]
		if err := s.st.SetTagMapping(ctx, guildID, forum.ID, t.ID, t.Name, guess); err != nil {
			return r, err
		}
		if guess != "" {
			r.guessed++
			r.mapped++
		}
	}
	return r, nil
}
