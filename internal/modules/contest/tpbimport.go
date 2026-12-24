package contest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ImportTPB 把 TPB 的赛事数据（data 目录下的 contestSettings.json、contestApplications.json、contestChannels.json、
// contestSubmissions.json、contestSyncExclusions.json）导进本 bot 的数据库。
//
// 可以重复跑：TPB 导入的行会用新数据覆盖；本 bot 已经改过的行（source=bot）不覆盖，记为「本 bot 已改，跳过」；
// 本 bot 拒稿删掉的投稿（墓碑）不会被导回来。文件不存在的跳过。整个导入在一个事务里，出错什么都不写。
func ImportTPB(ctx context.Context, dir string, st *Store) (*ImportReport, error) {
	if err := st.Init(ctx); err != nil {
		return nil, err
	}
	rep := &ImportReport{}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// 设置
	var settings map[string]*Settings
	if ok, err := readJSON(dir, "contestSettings.json", &settings, rep); err != nil {
		return rep, err
	} else if ok {
		for _, gid := range sortedKeys(settings) {
			s := settings[gid]
			if s.GuildID == "" {
				s.GuildID = gid
			}
			s.normalize()
			rep.Settings.add(upsert(ctx, tx, "contest_settings", "guild_id", gid, s, nil))
		}
	}
	// 申请
	var apps map[string]*Application
	if ok, err := readJSON(dir, "contestApplications.json", &apps, rep); err != nil {
		return rep, err
	} else if ok {
		for _, k := range sortedKeys(apps) {
			a := apps[k]
			if a.ID == 0 {
				n, err := strconv.ParseInt(k, 10, 64)
				if err != nil {
					rep.Problems = append(rep.Problems, fmt.Sprintf("申请 %q 没有编号，跳过", k))
					continue
				}
				a.ID = n
			}
			rep.Applications.add(upsert(ctx, tx, "contest_applications", "id", a.ID, a, map[string]any{
				"guild_id": a.GuildID, "thread_id": a.ThreadID, "applicant_id": a.ApplicantID, "status": a.Status}))
		}
	}
	// 赛事频道
	var chans map[string]*Channel
	if ok, err := readJSON(dir, "contestChannels.json", &chans, rep); err != nil {
		return rep, err
	} else if ok {
		for _, k := range sortedKeys(chans) {
			c := chans[k]
			if c.ChannelID == "" {
				c.ChannelID = k
			}
			rep.Channels.add(upsert(ctx, tx, "contest_channels", "channel_id", c.ChannelID, c, map[string]any{
				"guild_id": c.GuildID, "applicant_id": c.ApplicantID}))
		}
	}
	// 投稿
	var subs map[string]*Submission
	if ok, err := readJSON(dir, "contestSubmissions.json", &subs, rep); err != nil {
		return rep, err
	} else if ok {
		for _, k := range sortedKeys(subs) {
			s := subs[k]
			if s.GlobalID == 0 {
				n, err := strconv.ParseInt(k, 10, 64)
				if err != nil {
					rep.Problems = append(rep.Problems, fmt.Sprintf("投稿 %q 没有全局编号，跳过", k))
					continue
				}
				s.GlobalID = n
			}
			var dead int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM contest_tombstones WHERE kind = 'submission' AND key = ?`,
				strconv.FormatInt(s.GlobalID, 10)).Scan(&dead); err != nil {
				return rep, err
			}
			if dead > 0 {
				rep.Submissions.Tombstoned++
				continue
			}
			if s.IsValid {
				rep.ValidSubmissions++
			}
			if s.HasAward() {
				rep.Awarded++
			}
			rep.Submissions.add(upsert(ctx, tx, "contest_submissions", "global_id", s.GlobalID, s, map[string]any{
				"channel_id": s.ContestChannelID, "contest_sub_id": s.ContestSubmissionID, "submitter_id": s.SubmitterID}))
		}
	}
	// 书单同步排除名单 { guildId: [channelId...] }
	var excl map[string][]json.Number
	if ok, err := readJSON(dir, "contestSyncExclusions.json", &excl, rep); err != nil {
		return rep, err
	} else if ok {
		for _, gid := range sortedKeys(excl) {
			for _, ch := range excl[gid] {
				r, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO contest_sync_exclusions(guild_id, channel_id) VALUES(?, ?)`, gid, ch.String())
				if err != nil {
					return rep, err
				}
				if n, _ := r.RowsAffected(); n > 0 {
					rep.Exclusions.Inserted++
				} else {
					rep.Exclusions.Unchanged++
				}
			}
		}
	}
	for _, c := range []*importCount{&rep.Settings, &rep.Applications, &rep.Channels, &rep.Submissions} {
		if c.err != nil {
			return rep, c.err
		}
	}
	if err := tx.Commit(); err != nil {
		return rep, err
	}
	return rep, nil
}

// ImportReport 导入统计。
type ImportReport struct {
	Files                                         []string
	Settings, Applications, Channels, Submissions importCount
	Exclusions                                    importCount
	ValidSubmissions, Awarded                     int
	Problems                                      []string
}

type importCount struct {
	Inserted, Updated, Unchanged, BotOwned, Tombstoned int
	err                                                error
}

type upsertResult int

const (
	upInserted upsertResult = iota
	upUpdated
	upUnchanged
	upBotOwned
)

func (c *importCount) add(r upsertResult, err error) {
	if err != nil {
		if c.err == nil {
			c.err = err
		}
		return
	}
	switch r {
	case upInserted:
		c.Inserted++
	case upUpdated:
		c.Updated++
	case upUnchanged:
		c.Unchanged++
	case upBotOwned:
		c.BotOwned++
	}
}

func (c importCount) String() string {
	s := fmt.Sprintf("新增 %d，更新 %d，没变 %d", c.Inserted, c.Updated, c.Unchanged)
	if c.BotOwned > 0 {
		s += fmt.Sprintf("，本 bot 已改过跳过 %d", c.BotOwned)
	}
	if c.Tombstoned > 0 {
		s += fmt.Sprintf("，本 bot 已删除跳过 %d", c.Tombstoned)
	}
	return s
}

func (r *ImportReport) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "读到的文件：%s\n", strings.Join(r.Files, "、"))
	fmt.Fprintf(&b, "赛事设置（服务器）：%s\n", r.Settings)
	fmt.Fprintf(&b, "赛事申请：%s\n", r.Applications)
	fmt.Fprintf(&b, "赛事频道：%s\n", r.Channels)
	fmt.Fprintf(&b, "投稿：%s（其中有效 %d、获奖 %d）\n", r.Submissions, r.ValidSubmissions, r.Awarded)
	fmt.Fprintf(&b, "书单同步排除：新增 %d，已有 %d\n", r.Exclusions.Inserted, r.Exclusions.Unchanged)
	for _, p := range r.Problems {
		fmt.Fprintf(&b, "注意：%s\n", p)
	}
	return b.String()
}

func readJSON(dir, name string, v any, rep *ImportReport) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		rep.Problems = append(rep.Problems, name+" 不存在，跳过")
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("%s 解析失败：%w", name, err)
	}
	rep.Files = append(rep.Files, name)
	return true, nil
}

// upsert 写一行：没有就插入，TPB 导入的就覆盖，本 bot 改过的不动。cols 是除主键、data、source 外的列。
func upsert(ctx context.Context, tx *sql.Tx, table, pk string, key any, v any, cols map[string]any) (upsertResult, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return 0, err
	}
	data := string(b)
	var old, src string
	err = tx.QueryRowContext(ctx, `SELECT data, source FROM `+table+` WHERE `+pk+` = ?`, key).Scan(&old, &src)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return 0, err
	case src != srcTPB:
		return upBotOwned, nil
	case old == data:
		return upUnchanged, nil
	}
	names := []string{pk, "data", "source"}
	args := []any{key, data, srcTPB}
	for _, c := range sortedKeys(cols) {
		names = append(names, c)
		args = append(args, cols[c])
	}
	ph := strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO `+table+`(`+strings.Join(names, ", ")+`) VALUES(`+ph+`)`, args...); err != nil {
		return 0, err
	}
	if old == "" && src == "" {
		return upInserted, nil
	}
	return upUpdated, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		a, ea := strconv.ParseInt(out[i], 10, 64)
		b, eb := strconv.ParseInt(out[j], 10, 64)
		if ea == nil && eb == nil {
			return a < b
		}
		return out[i] < out[j]
	})
	return out
}
