package manage

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	idA = "111111111111111111"
	idB = "222222222222222222"
	idC = "333333333333333333"
	idD = "444444444444444444"
)

func TestParseIDs(t *testing.T) {
	ids, n, err := parseIDs(idA + ", " + idB + "," + idA)
	if err != nil || n != 3 || len(ids) != 2 || ids[0] != idA || ids[1] != idB {
		t.Fatalf("去重不对：%v %d %v", ids, n, err)
	}
	for in, want := range map[string]string{
		"   ":                     "你还没填用户 ID。",
		idA + ",":                 "第 2 个不是有效的用户 ID",
		idA + "，" + idB:           "第 1 个不是有效的用户 ID",
		"12345":                   "第 1 个不是有效的用户 ID",
		"99999999999999999999":    "第 1 个不是有效的用户 ID", // 超过 64 位
		"<@" + idA + ">":          "第 1 个不是有效的用户 ID",
		strings.Repeat("1", 6001): "最多 6000 个字符",
		idA + "," + "0" + idB[1:]: "第 2 个不是有效的用户 ID",
	} {
		if _, _, err := parseIDs(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.30q：得到 %v，应含 %s", in, err, want)
		}
	}
	var many []string
	for n := 0; n < 201; n++ {
		many = append(many, "1000000000000000"+string(rune('0'+n/100))+string(rune('0'+n/10%10))+string(rune('0'+n%10)))
	}
	if _, _, err := parseIDs(strings.Join(many, ",")); err == nil || err.Error() != "去掉重复后还有 201 人，一次最多 200 人。" {
		t.Errorf("超过 200 人应拒绝：%v", err)
	}
	if ids, _, err := parseIDs(strings.Join(many[:200], ",")); err != nil || len(ids) != 200 {
		t.Errorf("200 人应通过：%v", err)
	}
}

func TestRoleProblem(t *testing.T) {
	role := func(mod func(*discordgo.Role)) *discordgo.Role {
		r := &discordgo.Role{ID: "r1", Position: 5}
		if mod != nil {
			mod(r)
		}
		return r
	}
	reserved := map[string]string{"warned": "这是处罚用的警告身份组，不能批量操作。"}
	cases := []struct {
		name             string
		role             *discordgo.Role
		botTop, actorTop int
		want             string
	}{
		{"正常", role(nil), 10, 10, ""},
		{"不存在", nil, 10, 10, "找不到这个身份组。"},
		{"everyone", role(func(r *discordgo.Role) { r.ID = "g" }), 10, 10, "不能对 @everyone 操作。"},
		{"托管", role(func(r *discordgo.Role) { r.Managed = true }), 10, 10, "这是 Discord 托管的身份组，不能操作。"},
		{"管理员", role(func(r *discordgo.Role) { r.Permissions = discordgo.PermissionAdministrator }), 10, 10, "这个身份组带管理员（Administrator）权限，不能操作。"},
		{"警告组", role(func(r *discordgo.Role) { r.ID = "warned" }), 10, 10, "这是处罚用的警告身份组，不能批量操作。"},
		{"不比操作者低", role(nil), 10, 5, "这个身份组不比你的最高身份组低，不能操作（服主也一样）。"},
		{"不比 bot 低", role(nil), 5, 10, "这个身份组不比 bot 的最高身份组低，bot 改不了。"},
	}
	for _, c := range cases {
		if got := roleProblem(c.role, "g", c.botTop, c.actorTop, reserved); got != c.want {
			t.Errorf("%s：得到 %q", c.name, got)
		}
	}
}

func TestMemberProblem(t *testing.T) {
	cfg := &config.Config{
		Ranks: []config.Rank{{Name: "管理", Roles: []string{"admin"}}, {Name: "中层", Roles: []string{"mid"}}},
		Offices: config.Offices{
			Exclusive:     [][]string{{"x", "y"}},
			Prerequisites: map[string][]string{"x": {"pre"}},
		},
	}
	p := policy.New(cfg)
	actor := policy.Subject{UserID: "a", RoleIDs: []string{"mid"}}
	cases := []struct {
		name   string
		target policy.Subject
		op     string
		role   string
		ok     bool
	}{
		{"普通成员", policy.Subject{UserID: "t"}, opAdd, "r", true},
		{"bot", policy.Subject{UserID: "t", IsBot: true}, opAdd, "r", false},
		{"自己", policy.Subject{UserID: "a"}, opRemove, "r", false},
		{"同级", policy.Subject{UserID: "t", RoleIDs: []string{"mid"}}, opRemove, "r", false},
		{"上级", policy.Subject{UserID: "t", RoleIDs: []string{"admin"}}, opRemove, "r", false},
		{"缺前置组", policy.Subject{UserID: "t"}, opAdd, "x", false},
		{"有前置组", policy.Subject{UserID: "t", RoleIDs: []string{"pre"}}, opAdd, "x", true},
		{"不能兼任", policy.Subject{UserID: "t", RoleIDs: []string{"pre", "y"}}, opAdd, "x", false},
		{"减组不看任职规则", policy.Subject{UserID: "t", RoleIDs: []string{"y"}}, opRemove, "x", true},
	}
	for _, c := range cases {
		if got := memberProblem(p, actor, c.target, c.op, c.role); (got == "") != c.ok {
			t.Errorf("%s：得到 %q", c.name, got)
		}
	}
	// 没有排位的人动不了有排位的人
	if memberProblem(p, policy.Subject{UserID: "n"}, policy.Subject{UserID: "t", RoleIDs: []string{"mid"}}, opRemove, "r") == "" {
		t.Error("没有排位的发起人不该能动中层")
	}
}

// fakeEnv 假的 Discord：members 是每个人现在的身份组（不在表里＝不在服务器）。
type fakeEnv struct {
	members   map[string][]string
	paused    bool
	authErr   error
	memberErr map[string]error
	changeErr map[string][]error // 每次调用依次返回
	changes   []string
	onChange  func(userID string)
	blocked   map[string]string
}

func (f *fakeEnv) Paused(context.Context) bool               { return f.paused }
func (f *fakeEnv) Authorize(context.Context, *bulkJob) error { return f.authErr }
func (f *fakeEnv) Wait(context.Context, time.Duration)       {}
func (f *fakeEnv) Eligible(_ context.Context, _ *bulkJob, m *discordgo.Member) string {
	return f.blocked[m.User.ID]
}

func (f *fakeEnv) Member(_ context.Context, _, uid string) (*discordgo.Member, error) {
	if err := f.memberErr[uid]; err != nil {
		return nil, err
	}
	roles, ok := f.members[uid]
	if !ok {
		return nil, nil
	}
	return &discordgo.Member{User: &discordgo.User{ID: uid}, Roles: roles}, nil
}

func (f *fakeEnv) Change(_ context.Context, j *bulkJob, uid string) error {
	if list := f.changeErr[uid]; len(list) > 0 {
		err := list[0]
		f.changeErr[uid] = list[1:]
		if err != nil {
			return err
		}
	}
	f.changes = append(f.changes, uid)
	if j.Action == opAdd {
		f.members[uid] = append(f.members[uid], j.RoleID)
	} else {
		f.members[uid] = nil
	}
	if f.onChange != nil {
		f.onChange(uid)
	}
	return nil
}

func restErr(status, code int) error {
	return &discordgo.RESTError{Response: &http.Response{StatusCode: status}, Message: &discordgo.APIErrorMessage{Code: code}}
}

func statuses(t *testing.T, rows []bulkRow) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, r := range rows {
		out[r.UserID] = r.Status
	}
	return out
}

func TestBulkJobRun(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	clock := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	env := &fakeEnv{
		members: map[string][]string{idA: nil, idB: {"role"}, idD: nil},
		blocked: map[string]string{idD: "对方的职务不比发起人低"},
	}
	job := bulkJob{ID: "job1", GuildID: "g", ActorID: "actor", RoleID: "role", Action: opAdd}
	if err := createJob(ctx, db, job, []string{idA, idB, idC, idD}, clock); err != nil {
		t.Fatal(err)
	}
	// 同一个服务器不能同时有两个任务
	if err := createJob(ctx, db, bulkJob{ID: "job2", GuildID: "g", ActorID: "x", RoleID: "r", Action: opAdd}, []string{idA}, clock); !errors.Is(err, errActiveJob) {
		t.Fatalf("应拒绝第二个任务：%v", err)
	}
	var finished []*bulkJob
	if err := drain(ctx, db, env, now, func(j *bulkJob) { finished = append(finished, j) }); err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0].Status != jobCompleted {
		t.Fatalf("任务应完成：%+v", finished)
	}
	rows, _ := jobRows(ctx, db, "job1")
	got := statuses(t, rows)
	if got[idA] != rowSuccess || got[idB] != rowAlready || got[idC] != rowAbsent || got[idD] != rowFailed {
		t.Errorf("结果不对：%v", got)
	}
	if len(env.changes) != 1 || env.changes[0] != idA {
		t.Errorf("只该改一个人：%v", env.changes)
	}
	sum := jobSummary(finished[0], rows)
	for _, want := range []string{"任务 `job1` · 已结束", "添加 <@&role>", "共 4 人，成功 1 人（Discord 已确认）",
		"跳过 2 人：本来就是这样 1，不在服务器 1", "失败 1 人，没执行 0 人", "不能动（对方的职务不比发起人低）：1"} {
		if !strings.Contains(sum, want) {
			t.Errorf("结果文字缺少 %q：\n%s", want, sum)
		}
	}
	if _, files := jobReport(finished[0], rows); len(files) != 1 || files[0].Name != "failed-job1.txt" {
		t.Errorf("结束后应附失败名单：%v", files)
	}
	// 任务结束后可以建新的
	if err := createJob(ctx, db, bulkJob{ID: "job2", GuildID: "g", ActorID: "actor", RoleID: "role", Action: opRemove}, []string{idA, idB}, clock.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if j, _ := latestJob(ctx, db, "g", "actor"); j == nil || j.ID != "job2" {
		t.Errorf("最近的任务应是 job2：%+v", j)
	}
}

func TestBulkJobCancelAndResume(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	clock := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	env := &fakeEnv{members: map[string][]string{idA: nil, idB: nil, idC: nil}}
	_ = createJob(ctx, db, bulkJob{ID: "j", GuildID: "g", ActorID: "a", RoleID: "role", Action: opAdd}, []string{idA, idB, idC}, clock)

	// bot 暂停：什么都不改，任务留着
	env.paused = true
	j, _ := nextJob(ctx, db, clock)
	if fin, err := runJob(ctx, db, env, j, now); fin || err != nil || len(env.changes) != 0 {
		t.Fatalf("暂停时不该动：%v %v %v", fin, err, env.changes)
	}
	if j, _ := nextJob(ctx, db, clock); j != nil {
		t.Error("暂停后应过一会儿再看，不该马上又被取出来")
	}
	env.paused = false
	clock = clock.Add(time.Minute)

	// 进程中途退出（ctx 取消）：做完第一个人后停下，重启后接着做，不重复
	runCtx, cancel := context.WithCancel(ctx)
	env.onChange = func(string) { cancel() }
	j, _ = nextJob(ctx, db, clock)
	if fin, _ := runJob(runCtx, db, env, j, now); fin {
		t.Fatal("中断的任务不该算结束")
	}
	if cur, _ := getJob(ctx, db, "j"); cur.Status != jobRunning {
		t.Fatalf("中断后应保持进行中：%s", cur.Status)
	}
	// 重启后：第二个人做完时有人点了取消
	env.onChange = func(string) { _, _ = requestCancel(ctx, db, "j", clock) }
	j, _ = nextJob(ctx, db, clock)
	if fin, err := runJob(ctx, db, env, j, now); !fin || err != nil {
		t.Fatalf("取消后应结束：%v %v", fin, err)
	}
	cur, _ := getJob(ctx, db, "j")
	rows, _ := jobRows(ctx, db, "j")
	got := statuses(t, rows)
	if cur.Status != jobCancelled || got[idA] != rowSuccess || got[idB] != rowSuccess || got[idC] != rowPending {
		t.Errorf("取消只停没做的：%s %v", cur.Status, got)
	}
	if len(env.changes) != 2 {
		t.Errorf("每人只该改一次：%v", env.changes)
	}
	if _, files := jobReport(cur, rows); len(files) != 1 || files[0].Name != "unexecuted-j.txt" {
		t.Errorf("取消后应附未执行名单：%v", files)
	}
	if ok, _ := requestCancel(ctx, db, "j", clock); ok {
		t.Error("已结束的任务不能再取消")
	}
}

func TestBulkJobErrors(t *testing.T) {
	ctx := context.Background()
	clock := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }

	t.Run("发起人没权限了就停", func(t *testing.T) {
		db := testDB(t)
		env := &fakeEnv{members: map[string][]string{idA: nil}, authErr: errors.New("发起人现在不能做这个操作")}
		_ = createJob(ctx, db, bulkJob{ID: "j", GuildID: "g", ActorID: "a", RoleID: "r", Action: opAdd}, []string{idA}, clock)
		_ = drain(ctx, db, env, now, nil)
		if cur, _ := getJob(ctx, db, "j"); cur.Status != jobStopped || cur.Reason != "发起人现在不能做这个操作" || len(env.changes) != 0 {
			t.Errorf("应安全停止：%+v", cur)
		}
	})

	t.Run("Discord 拒绝就停，后面的不做", func(t *testing.T) {
		db := testDB(t)
		env := &fakeEnv{members: map[string][]string{idA: nil, idB: nil}, changeErr: map[string][]error{idA: {restErr(403, 50013)}}}
		_ = createJob(ctx, db, bulkJob{ID: "j", GuildID: "g", ActorID: "a", RoleID: "r", Action: opAdd}, []string{idA, idB}, clock)
		_ = drain(ctx, db, env, now, nil)
		cur, _ := getJob(ctx, db, "j")
		rows, _ := jobRows(ctx, db, "j")
		got := statuses(t, rows)
		if cur.Status != jobStopped || cur.Reason != "write_forbidden" || got[idA] != rowFailed || got[idB] != rowPending {
			t.Errorf("应停在第一个人：%+v %v", cur, got)
		}
		if !strings.Contains(jobSummary(cur, rows), "备注：没权限改身份组（权限或层级不够）") {
			t.Errorf("任务说明不对：\n%s", jobSummary(cur, rows))
		}
	})

	t.Run("临时错误过一会儿重试，试够次数算失败", func(t *testing.T) {
		db := testDB(t)
		boom := restErr(502, 0)
		env := &fakeEnv{members: map[string][]string{idA: nil, idB: nil},
			changeErr: map[string][]error{idA: {boom, nil}, idB: {boom, boom, boom, boom, boom}}}
		_ = createJob(ctx, db, bulkJob{ID: "j", GuildID: "g", ActorID: "a", RoleID: "r", Action: opAdd}, []string{idA, idB}, clock)
		for n := 0; n < 20; n++ {
			_ = drain(ctx, db, env, now, nil)
			if cur, _ := getJob(ctx, db, "j"); !cur.active() {
				break
			}
			if j, _ := nextJob(ctx, db, clock); j != nil {
				t.Fatal("临时错误后应等一会儿，不该马上重试")
			}
			clock = clock.Add(time.Minute)
		}
		cur, _ := getJob(ctx, db, "j")
		rows, _ := jobRows(ctx, db, "j")
		got := statuses(t, rows)
		if cur.Status != jobCompleted || got[idA] != rowSuccess || got[idB] != rowFailed {
			t.Errorf("结果不对：%s %v", cur.Status, got)
		}
		if rows[1].Reason != "write_server" && rows[1].Reason != "retry_exhausted" {
			t.Errorf("失败原因不对：%s", rows[1].Reason)
		}
	})

	t.Run("操作时对方退群算不在服务器", func(t *testing.T) {
		db := testDB(t)
		env := &fakeEnv{members: map[string][]string{idA: nil}, changeErr: map[string][]error{idA: {restErr(404, 10007)}}}
		_ = createJob(ctx, db, bulkJob{ID: "j", GuildID: "g", ActorID: "a", RoleID: "r", Action: opAdd}, []string{idA}, clock)
		_ = drain(ctx, db, env, now, nil)
		rows, _ := jobRows(ctx, db, "j")
		if cur, _ := getJob(ctx, db, "j"); cur.Status != jobCompleted || rows[0].Status != rowAbsent {
			t.Errorf("结果不对：%s %v", cur.Status, rows)
		}
	})
}

func TestClassify(t *testing.T) {
	for want, err := range map[string]error{
		"absent": restErr(404, 10007), "role_deleted": restErr(404, 10011), "forbidden": restErr(403, 0),
		"rate_limit": restErr(429, 0), "server": restErr(503, 0), "api_error": restErr(400, 50035), "network": errors.New("connection reset"),
	} {
		if got := classify(err); got != want {
			t.Errorf("%v → %s，应为 %s", err, got, want)
		}
	}
	if retryDelay(0) != time.Second || retryDelay(2) != 4*time.Second || retryDelay(10) != 30*time.Second {
		t.Error("重试间隔不对")
	}
}
