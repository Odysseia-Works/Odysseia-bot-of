package tpbselfrole

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// 照 TPB 线上的表结构造一份很小的假数据（只有导入会读的列）。
const tpbSelfRoleSchema = `
CREATE TABLE sr_panels (panel_id TEXT PRIMARY KEY, guild_id TEXT, channel_id TEXT, message_id TEXT, panel_type TEXT, is_active INTEGER, created_at INTEGER, last_rendered_at INTEGER, role_ids TEXT);
CREATE TABLE sr_grants (grant_id TEXT PRIMARY KEY, guild_id TEXT, user_id TEXT, primary_role_id TEXT, application_id TEXT, granted_at INTEGER, status TEXT);
CREATE TABLE sr_grant_roles (grant_id TEXT, role_id TEXT, role_kind TEXT);
CREATE TABLE role_cooldowns (guild_id TEXT, role_id TEXT, user_id TEXT, expires_at INTEGER);
CREATE TABLE sr_applications_v2 (application_id TEXT PRIMARY KEY, guild_id TEXT, applicant_id TEXT, role_id TEXT, status TEXT, reason TEXT, review_message_id TEXT, review_channel_id TEXT, slot_reserved INTEGER, reserved_until INTEGER, created_at INTEGER, resolved_at INTEGER, resolution_reason TEXT);
CREATE TABLE sr_application_votes (application_id TEXT, voter_id TEXT, vote TEXT, reason TEXT, updated_at INTEGER);
CREATE TABLE role_applications (message_id TEXT PRIMARY KEY, applicant_id TEXT, role_id TEXT, status TEXT, approvers TEXT, rejecters TEXT, reason TEXT, reject_reasons TEXT);
CREATE TABLE user_activity (guild_id TEXT, channel_id TEXT, user_id TEXT, message_count INTEGER, mentioned_count INTEGER, mentioning_count INTEGER);
CREATE TABLE daily_user_activity (guild_id TEXT, channel_id TEXT, user_id TEXT, date TEXT, message_count INTEGER, mentioned_count INTEGER, mentioning_count INTEGER);
`

const tpbCreatorSchema = `
CREATE TABLE creator_review_approvals (id INTEGER PRIMARY KEY AUTOINCREMENT, guild_id TEXT, user_id TEXT, user_tag TEXT, role_id TEXT, source_guild_id TEXT, forum_channel_id TEXT, thread_id TEXT, thread_name TEXT, post_link TEXT, unique_reactions INTEGER, required_reactions INTEGER, thread_created_at TEXT, approved_at TEXT);
`

func mkdb(t *testing.T, path, schema string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range append([]string{schema}, stmts...) {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
}

func TestImport(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	ms := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).UnixMilli(), 10) }
	mkdb(t, filepath.Join(dir, "selfRole.sqlite"), tpbSelfRoleSchema,
		// 面板：一个限定了组、一个没限定（全部）、一个停用了、一个管理面板
		`INSERT INTO sr_panels VALUES('p1','g','c','m1','user',1,`+ms(-time.Hour)+`,0,'["r1","r2"]')`,
		`INSERT INTO sr_panels VALUES('p2','g','c','m2','user',1,`+ms(-time.Hour)+`,0,NULL)`,
		`INSERT INTO sr_panels VALUES('p3','g','c','m3','user',0,`+ms(-time.Hour)+`,0,'["r1"]')`,
		`INSERT INTO sr_panels VALUES('p4','g','c','m4','admin',1,`+ms(-time.Hour)+`,0,NULL)`,
		// 发放：一个现任带配套组、一个已结束
		`INSERT INTO sr_grants VALUES('g1','g','u1','r1','a1',`+ms(-48*time.Hour)+`,'active')`,
		`INSERT INTO sr_grants VALUES('g2','g','u2','r1','a2',`+ms(-48*time.Hour)+`,'ended')`,
		// 没记发放时间的现任：任期从导入时算
		`INSERT INTO sr_grants VALUES('g3','g','u9','r9',NULL,NULL,'active')`,
		`INSERT INTO sr_grant_roles VALUES('g1','r1','primary'),('g1','b1','bundle'),('g2','r1','primary')`,
		// 冷却：一个没到期、一个过期
		`INSERT INTO role_cooldowns VALUES('g','r1','u3',`+ms(24*time.Hour)+`),('g','r1','u4',`+ms(-time.Minute)+`)`,
		// 申请：进行中（旧表里有票）、进行中但没有投票面板、已过期、已结束
		`INSERT INTO sr_applications_v2 VALUES('a3','g','u5','r2','pending','想帮忙','vm1','vc',1,`+ms(24*time.Hour)+`,`+ms(-time.Hour)+`,NULL,NULL)`,
		`INSERT INTO sr_applications_v2 VALUES('a4','g','u6','r2','pending',NULL,NULL,NULL,1,`+ms(24*time.Hour)+`,`+ms(-time.Hour)+`,NULL,NULL)`,
		`INSERT INTO sr_applications_v2 VALUES('a5','g','u7','r2','pending',NULL,'vm2','vc',1,`+ms(-time.Hour)+`,`+ms(-200*time.Hour)+`,NULL,NULL)`,
		`INSERT INTO sr_applications_v2 VALUES('a6','g','u8','r2','approved',NULL,'vm3','vc',1,0,`+ms(-time.Hour)+`,NULL,NULL)`,
		`INSERT INTO role_applications VALUES('vm1','u5','r2','pending','["v1","v2"]','["v3"]',NULL,'{"v3":{"reason":"  不够活跃 ","updatedAt":"x"}}')`,
		`INSERT INTO user_activity VALUES('g','c','u1',10,2,3)`,
		`INSERT INTO daily_user_activity VALUES('g','c','u1','2026-11-19',6,1,1),('g','c','u1','2026-11-20',4,1,2)`,
	)
	mkdb(t, filepath.Join(dir, "creatorReview.sqlite"), tpbCreatorSchema,
		`INSERT INTO creator_review_approvals(guild_id,user_id,user_tag,role_id,source_guild_id,forum_channel_id,thread_id,thread_name,post_link,unique_reactions,required_reactions,thread_created_at,approved_at)
VALUES('g','u1','tag','cr','g','f','t','帖子','https://discord.com/channels/g/t',6,5,'2026-11-01T08:00:00.000Z','2026-11-05T09:30:00.123Z')`,
	)

	st, err := store.Open(filepath.Join(dir, "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	rep, err := Import(ctx, dir, st, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Panels != 2 || rep.Grants != 2 || rep.Cooldowns != 1 || rep.Applications != 1 || rep.Votes != 3 ||
		rep.ActivityTotal != 1 || rep.ActivityDaily != 2 || rep.CreatorApprovals != 1 || len(rep.Notes) != 1 {
		t.Fatalf("条数不对：%+v", rep)
	}

	if ids, _ := st.RolePanel(ctx, "m1"); strings.Join(ids, ",") != "r1,r2" {
		t.Errorf("限定范围的面板：%v", ids)
	}
	if ids, _ := st.RolePanel(ctx, "m2"); strings.Join(ids, ",") != "*" {
		t.Errorf("没限定范围的面板应登记成全部：%v", ids)
	}
	if n, _ := st.CountGrants(ctx, "g", "r1"); n != 1 {
		t.Errorf("r1 现任：%d", n)
	}
	if n, _ := st.CountGrants(ctx, "g", "b1"); n != 1 {
		t.Errorf("配套组 b1 现任：%d", n)
	}
	gl, _ := st.GrantsOfRoles(ctx, "g", []string{"r1", "r9"})
	if len(gl) != 2 || gl[0].Source != "tpb" || gl[0].GrantedAt.Unix() != now.Unix() || gl[1].GrantedAt.Unix() != now.Unix() {
		t.Errorf("导入的现任（来源、任期起点）：%+v", gl)
	}
	if until, _ := st.Cooldown(ctx, "g", "r1", "u3", now); until.IsZero() {
		t.Error("没到期的冷却应导入")
	}
	if until, _ := st.Cooldown(ctx, "g", "r1", "u4", now); !until.IsZero() {
		t.Error("过期的冷却不该导入")
	}
	app, err := st.GetApplication(ctx, "a3")
	if err != nil || app.Status != store.AppPending || app.ReviewMessageID != "vm1" || app.Reason != "想帮忙" || app.ExpiresAt.Unix() != now.Add(24*time.Hour).Unix() {
		t.Fatalf("进行中的申请：%+v %v", app, err)
	}
	votes, _ := st.Votes(ctx, "a3")
	yes, no, reason := 0, 0, ""
	for _, v := range votes {
		if v.Vote == store.VoteYes {
			yes++
		} else {
			no++
			reason = v.Reason
		}
	}
	if yes != 2 || no != 1 || reason != "不够活跃" {
		t.Errorf("票：%+v", votes)
	}
	if a, _ := st.ActivityOf(ctx, store.ActivityKey{GuildID: "g", ChannelID: "c", UserID: "u1"}); a.Messages != 10 || a.Mentioned != 2 || a.Mentioning != 3 {
		t.Errorf("累计活跃度：%+v", a)
	}
	if n, _ := st.ActiveDays(ctx, store.ActivityKey{GuildID: "g", ChannelID: "c", UserID: "u1"}, 5); n != 1 {
		t.Errorf("每天发 5 条以上的天数：%d", n)
	}
	var created, approved int64
	if err := st.DB().QueryRow(`SELECT thread_created_at, approved_at FROM creator_approvals WHERE action_id='tpb#1'`).Scan(&created, &approved); err != nil ||
		created != time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC).Unix() || approved != time.Date(2026, 11, 5, 9, 30, 0, 0, time.UTC).Unix() {
		t.Errorf("创作者审核记录的时间：%d %d %v", created, approved, err)
	}

	// 再跑一次：什么都不重复写
	rep, err = Import(ctx, dir, st, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Panels+rep.Grants+rep.Cooldowns+rep.Applications+rep.Votes+rep.CreatorApprovals != 0 || !rep.ActivitySkipped || !rep.CreatorSkip {
		t.Fatalf("重复导入应该什么都不写：%+v", rep)
	}
	if a, _ := st.ActivityOf(ctx, store.ActivityKey{GuildID: "g", ChannelID: "c", UserID: "u1"}); a.Messages != 10 {
		t.Errorf("活跃度不该重复累计：%+v", a)
	}
	if !strings.Contains(rep.String(), "以前导过，跳过") {
		t.Errorf("报告：%s", rep)
	}
}

func TestImportMissingFiles(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rep, err := Import(context.Background(), dir, st, time.Now())
	if err != nil || len(rep.Notes) != 2 {
		t.Fatalf("文件不在应该跳过并说明：%+v %v", rep, err)
	}
}

func TestParseLegacyVotes(t *testing.T) {
	// 同一人既在支持又在反对里，以反对为准（TPB 改票时会从另一边删掉，这里兜底）；理由两种写法都认
	got := ParseLegacyVotes(`["a","b",""]`, `["b","c"]`, `{"b":"太新","c":{"reason":" 不活跃 "}}`)
	want := map[string]string{"b": "no:太新", "c": "no:不活跃", "a": "yes:"}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for _, v := range got {
		if want[v.VoterID] != v.Vote+":"+v.Reason {
			t.Errorf("%s → %s:%s", v.VoterID, v.Vote, v.Reason)
		}
	}
	if len(ParseLegacyVotes("", "null", "")) != 0 {
		t.Error("空的应该没有票")
	}
	if normVote("Approve") != store.VoteYes || normVote("reject") != store.VoteNo || normVote("?") != "" {
		t.Error("normVote")
	}
	if isoUnix("bad") != 0 {
		t.Error("isoUnix 认不出的应返回 0")
	}
}
