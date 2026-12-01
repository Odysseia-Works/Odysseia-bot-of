// Package tpbselfrole 把 TPB（旧 bot）的自助身份组申请和创作者审核数据离线导入到本 bot 的数据库。
//
// 导入这些（都可以重复跑，不会重复写）：
//
//	申请面板      sr_panels 里还在用的成员面板 → role_panels（旧面板按钮点了才知道能申请哪些组）
//	发放记录      sr_grants 里现任的 → role_grants（名额按它算；source=tpb，任期从 TPB 的发放时间算，没有就从导入时算）
//	冷却期        role_cooldowns 里还没到期的 → role_cooldowns
//	进行中的申请  sr_applications_v2 里 pending 且没过期的 → role_applications，票 → role_votes
//	活跃度        user_activity / daily_user_activity → activity_total / activity_daily（只导一次）
//	创作者审核    creator_review_approvals → creator_approvals（只导一次）
//
// 不导：已经结束的申请和发放记录、留任询问（TPB 线上全关着）、告警。它们留在 TPB 的数据文件里备查。
package tpbselfrole

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// Report 是一次导入的结果（各项新写入了多少条）。
type Report struct {
	Panels, Grants, Cooldowns    int
	Applications, Votes          int
	ActivityTotal, ActivityDaily int
	CreatorApprovals             int
	ActivitySkipped, CreatorSkip bool // 以前导过，这次跳过
	Notes                        []string
}

func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "申请面板 %d 个\n现任发放记录 %d 条\n冷却期 %d 条\n进行中的申请 %d 份（票 %d 张）\n", r.Panels, r.Grants, r.Cooldowns, r.Applications, r.Votes)
	if r.ActivitySkipped {
		b.WriteString("活跃度：以前导过，跳过\n")
	} else {
		fmt.Fprintf(&b, "活跃度：累计 %d 行，按天 %d 行\n", r.ActivityTotal, r.ActivityDaily)
	}
	if r.CreatorSkip {
		b.WriteString("创作者审核记录：以前导过，跳过\n")
	} else {
		fmt.Fprintf(&b, "创作者审核记录 %d 条\n", r.CreatorApprovals)
	}
	for _, n := range r.Notes {
		b.WriteString("注意：" + n + "\n")
	}
	return b.String()
}

const (
	markActivity = "tpb_import_selfrole_activity"
	markCreator  = "tpb_import_creator_review"
)

func openRO(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	return sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
}

// Import 从 dataDir（TPB 的 data 目录，里面有 selfRole.sqlite、creatorReview.sqlite）导入。
// 哪个文件不在就跳过哪一部分。now 用来判断冷却、申请有没有过期。
func Import(ctx context.Context, dataDir string, st *store.Store, now time.Time) (Report, error) {
	var rep Report
	if err := st.EnsureSelfRoleTables(); err != nil {
		return rep, err
	}
	if src, err := openRO(filepath.Join(dataDir, "selfRole.sqlite")); err != nil {
		rep.Notes = append(rep.Notes, "没有找到 selfRole.sqlite，自助身份组申请的数据没有导："+err.Error())
	} else {
		defer src.Close()
		if err := importSelfRole(ctx, src, st, now, &rep); err != nil {
			return rep, fmt.Errorf("导入自助身份组申请：%w", err)
		}
	}
	if src, err := openRO(filepath.Join(dataDir, "creatorReview.sqlite")); err != nil {
		rep.Notes = append(rep.Notes, "没有找到 creatorReview.sqlite，创作者审核记录没有导："+err.Error())
	} else {
		defer src.Close()
		if err := importCreator(ctx, src, st, &rep); err != nil {
			return rep, fmt.Errorf("导入创作者审核记录：%w", err)
		}
	}
	return rep, nil
}

func ms(n sql.NullInt64) int64 {
	if !n.Valid {
		return 0
	}
	return n.Int64 / 1000
}

func affected(res sql.Result) int {
	n, _ := res.RowsAffected()
	return int(n)
}

func importSelfRole(ctx context.Context, src *sql.DB, st *store.Store, now time.Time, rep *Report) error {
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	nowMs := now.UnixMilli()

	// 1. 还在用的成员申请面板
	rows, err := src.QueryContext(ctx, `SELECT message_id, guild_id, channel_id, role_ids, created_at FROM sr_panels WHERE panel_type='user' AND is_active=1`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var mid, gid, cid string
		var roleIDs sql.NullString
		var created sql.NullInt64
		if err := rows.Scan(&mid, &gid, &cid, &roleIDs, &created); err != nil {
			rows.Close()
			return err
		}
		var ids []string
		if roleIDs.Valid {
			_ = json.Unmarshal([]byte(roleIDs.String), &ids)
		}
		if len(ids) == 0 {
			ids = []string{"*"} // TPB 没限定范围的面板：能申请全部配了 role_apply 的组
		}
		b, _ := json.Marshal(ids)
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_panels(message_id,guild_id,channel_id,role_ids,created_by,created_at) VALUES(?,?,?,?,?,?)`,
			mid, gid, cid, string(b), "tpb-import", ms(created))
		if err != nil {
			rows.Close()
			return err
		}
		rep.Panels += affected(res)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// 2. 现任发放记录（配套身份组一起带上）
	bundles := map[string][]string{}
	rows, err = src.QueryContext(ctx, `SELECT grant_id, role_id FROM sr_grant_roles WHERE role_kind<>'primary' ORDER BY grant_id, role_id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var gid, rid string
		if err := rows.Scan(&gid, &rid); err != nil {
			rows.Close()
			return err
		}
		bundles[gid] = append(bundles[gid], rid)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	rows, err = src.QueryContext(ctx, `SELECT grant_id, guild_id, user_id, primary_role_id, application_id, granted_at FROM sr_grants WHERE status='active'`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var grantID, gid, uid, rid string
		var appID sql.NullString
		var at sql.NullInt64
		if err := rows.Scan(&grantID, &gid, &uid, &rid, &appID, &at); err != nil {
			rows.Close()
			return err
		}
		bundle := bundles[grantID]
		if bundle == nil {
			bundle = []string{}
		}
		b, _ := json.Marshal(bundle)
		// 任期从切换那天（导入这一刻）重新算，不沿用 TPB 的发放时间。
		_ = at
		start := now.Unix()
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_grants(guild_id,user_id,role_id,bundle,app_id,granted_at,status,source) VALUES(?,?,?,?,?,?,'active','tpb')`,
			gid, uid, rid, string(b), appID.String, start)
		if err != nil {
			rows.Close()
			return err
		}
		rep.Grants += affected(res)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// 3. 还没到期的冷却
	rows, err = src.QueryContext(ctx, `SELECT guild_id, role_id, user_id, expires_at FROM role_cooldowns WHERE expires_at>?`, nowMs)
	if err != nil {
		return err
	}
	for rows.Next() {
		var gid, rid, uid string
		var exp int64
		if err := rows.Scan(&gid, &rid, &uid, &exp); err != nil {
			rows.Close()
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_cooldowns(guild_id,role_id,user_id,expires_at) VALUES(?,?,?,?)`, gid, rid, uid, exp/1000)
		if err != nil {
			rows.Close()
			return err
		}
		rep.Cooldowns += affected(res)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// 4. 进行中的申请和它们的票
	type pend struct {
		id, gid, uid, rid, reason, msg, ch string
		created, exp                       int64
	}
	var pends []pend
	rows, err = src.QueryContext(ctx, `SELECT application_id, guild_id, applicant_id, role_id, reason, review_message_id, review_channel_id, created_at, reserved_until
FROM sr_applications_v2 WHERE status='pending' AND (reserved_until IS NULL OR reserved_until>?)`, nowMs)
	if err != nil {
		return err
	}
	for rows.Next() {
		var p pend
		var reason, msg, ch sql.NullString
		var created, exp sql.NullInt64
		if err := rows.Scan(&p.id, &p.gid, &p.uid, &p.rid, &reason, &msg, &ch, &created, &exp); err != nil {
			rows.Close()
			return err
		}
		p.reason, p.msg, p.ch, p.created, p.exp = reason.String, msg.String, ch.String, ms(created), ms(exp)
		if p.exp == 0 {
			p.exp = p.created + 7*24*3600
		}
		pends = append(pends, p)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, p := range pends {
		if p.msg == "" || p.ch == "" {
			rep.Notes = append(rep.Notes, fmt.Sprintf("申请 %s 没有记下投票面板在哪，没有导（申请人要重新申请）", p.id))
			continue
		}
		// channel_id 填审核频道：原来在哪个频道提交的 TPB 没记
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_applications(id,guild_id,channel_id,user_id,role_id,reason,status,created_at,expires_at,review_channel_id,review_message_id) VALUES(?,?,?,?,?,?,'pending',?,?,?,?)`,
			p.id, p.gid, p.ch, p.uid, p.rid, p.reason, p.created, p.exp, p.ch, p.msg)
		if err != nil {
			return err
		}
		if affected(res) == 0 {
			continue // 以前导过，票也不再动
		}
		rep.Applications++
		votes, err := legacyVotes(ctx, src, p.id, p.msg)
		if err != nil {
			return err
		}
		for _, v := range votes {
			res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_votes(app_id,voter_id,vote,reason,updated_at) VALUES(?,?,?,?,?)`, p.id, v.VoterID, v.Vote, v.Reason, now.Unix())
			if err != nil {
				return err
			}
			rep.Votes += affected(res)
		}
	}

	// 5. 活跃度：加到现有数字上，所以只能导一次
	var done string
	err = tx.QueryRowContext(ctx, `SELECT v FROM kv WHERE k=?`, markActivity).Scan(&done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if done != "" {
		rep.ActivitySkipped = true
	} else {
		n, err := copyActivity(ctx, src, tx, `SELECT guild_id, channel_id, user_id, '' , message_count, mentioned_count, mentioning_count FROM user_activity`,
			`INSERT INTO activity_total(guild_id,channel_id,user_id,messages,mentioned,mentioning) VALUES(?,?,?,?,?,?)
ON CONFLICT(guild_id,channel_id,user_id) DO UPDATE SET messages=messages+excluded.messages, mentioned=mentioned+excluded.mentioned, mentioning=mentioning+excluded.mentioning`, false)
		if err != nil {
			return err
		}
		rep.ActivityTotal = n
		n, err = copyActivity(ctx, src, tx, `SELECT guild_id, channel_id, user_id, date, message_count, mentioned_count, mentioning_count FROM daily_user_activity`,
			`INSERT INTO activity_daily(guild_id,channel_id,user_id,date,messages,mentioned,mentioning) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(guild_id,channel_id,user_id,date) DO UPDATE SET messages=messages+excluded.messages, mentioned=mentioned+excluded.mentioned, mentioning=mentioning+excluded.mentioning`, true)
		if err != nil {
			return err
		}
		rep.ActivityDaily = n
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO kv(k,v) VALUES(?,?)`, markActivity, now.UTC().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func copyActivity(ctx context.Context, src *sql.DB, tx *sql.Tx, q, ins string, withDate bool) (int, error) {
	rows, err := src.QueryContext(ctx, q)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	stmt, err := tx.PrepareContext(ctx, ins)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	n := 0
	for rows.Next() {
		var gid, cid, uid, date string
		var a, b, c sql.NullInt64
		if err := rows.Scan(&gid, &cid, &uid, &date, &a, &b, &c); err != nil {
			return n, err
		}
		args := []any{gid, cid, uid}
		if withDate {
			args = append(args, date)
		}
		args = append(args, a.Int64, b.Int64, c.Int64)
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// legacyVotes 读一份进行中申请的票：先看 sr_application_votes，没有再看旧的 role_applications（按投票面板消息 ID）。
func legacyVotes(ctx context.Context, src *sql.DB, appID, messageID string) ([]store.Vote, error) {
	var out []store.Vote
	rows, err := src.QueryContext(ctx, `SELECT voter_id, vote, reason FROM sr_application_votes WHERE application_id=?`, appID)
	if err == nil {
		for rows.Next() {
			var v store.Vote
			var reason sql.NullString
			if err := rows.Scan(&v.VoterID, &v.Vote, &reason); err != nil {
				rows.Close()
				return nil, err
			}
			v.Vote, v.Reason = normVote(v.Vote), reason.String
			if v.Vote != "" {
				out = append(out, v)
			}
		}
		rows.Close()
	}
	if len(out) > 0 {
		return out, nil
	}
	var approvers, rejecters, reasons sql.NullString
	err = src.QueryRowContext(ctx, `SELECT approvers, rejecters, reject_reasons FROM role_applications WHERE message_id=?`, messageID).Scan(&approvers, &rejecters, &reasons)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseLegacyVotes(approvers.String, rejecters.String, reasons.String), nil
}

func normVote(v string) string {
	switch strings.ToLower(v) {
	case "yes", "approve", "approved", "support":
		return store.VoteYes
	case "no", "reject", "rejected", "oppose":
		return store.VoteNo
	}
	return ""
}

// ParseLegacyVotes 把 TPB 旧表里的 approvers / rejecters（JSON 数组）和 reject_reasons（投票人 → 理由）换成票。
func ParseLegacyVotes(approvers, rejecters, reasons string) []store.Vote {
	var yes, no []string
	_ = json.Unmarshal([]byte(approvers), &yes)
	_ = json.Unmarshal([]byte(rejecters), &no)
	why := map[string]json.RawMessage{}
	_ = json.Unmarshal([]byte(reasons), &why)
	reasonOf := func(id string) string {
		raw, ok := why[id]
		if !ok {
			return ""
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
		var o struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(raw, &o)
		return strings.TrimSpace(o.Reason)
	}
	var out []store.Vote
	seen := map[string]bool{}
	for _, id := range no {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, store.Vote{VoterID: id, Vote: store.VoteNo, Reason: reasonOf(id)})
		}
	}
	for _, id := range yes {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, store.Vote{VoterID: id, Vote: store.VoteYes})
		}
	}
	return out
}

func importCreator(ctx context.Context, src *sql.DB, st *store.Store, rep *Report) error {
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done string
	err = tx.QueryRowContext(ctx, `SELECT v FROM kv WHERE k=?`, markCreator).Scan(&done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if done != "" {
		rep.CreatorSkip = true
		return nil
	}
	rows, err := src.QueryContext(ctx, `SELECT id, guild_id, user_id, user_tag, role_id, source_guild_id, forum_channel_id, thread_id, thread_name, post_link, unique_reactions, required_reactions, thread_created_at, approved_at FROM creator_review_approvals ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var gid, uid, rid, sgid, fid, tid, link string
		var tag, tname, created, approved sql.NullString
		var got, need int
		if err := rows.Scan(&id, &gid, &uid, &tag, &rid, &sgid, &fid, &tid, &tname, &link, &got, &need, &created, &approved); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO creator_approvals(guild_id,user_id,user_tag,role_id,source_guild_id,forum_channel_id,thread_id,thread_name,post_link,unique_reactions,required_reactions,thread_created_at,approved_at,action_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			gid, uid, tag.String, rid, sgid, fid, tid, tname.String, link, got, need, isoUnix(created.String), isoUnix(approved.String), fmt.Sprintf("tpb#%d", id)); err != nil {
			return err
		}
		rep.CreatorApprovals++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO kv(k,v) VALUES(?,?)`, markCreator, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}

func isoUnix(s string) int64 {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0
	}
	return t.Unix()
}
