package punish

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// roleFail 摘 g2 的身份组时回 403，其余照 fakeDiscord。
type roleFail struct {
	*fakeDiscord
	on bool
}

func (f *roleFail) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := f.fakeDiscord.RoundTrip(r)
	if f.on && r.Method == "DELETE" && strings.Contains(r.URL.Path, "/guilds/g2/") {
		resp.StatusCode = http.StatusForbidden
	}
	return resp, err
}

// 警告到期时有一边摘失败：不能标记已解除，下一轮要再试；超过重试时限才放弃并提醒。
func TestExpireWarningsRetries(t *testing.T) {
	ctx := context.Background()
	rt, fd := revokeRuntime(t)
	rf := &roleFail{fakeDiscord: fd, on: true}
	rt.S.Client = &http.Client{Transport: rf}
	lifted := func(id int64) bool {
		p, err := rt.Store.GetPunishment(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return !p.LiftedAt.IsZero()
	}
	p := insPunishment(t, rt, store.Punishment{ActionID: "a", GuildID: "g1", UserID: "u1", Kind: "warn", ExpiresAt: time.Now().Add(-time.Minute)})
	expireWarnings(ctx, rt)
	if lifted(p.ID) {
		t.Fatal("卡区没摘掉就标记已解除，以后不会再试")
	}
	rf.on = false
	expireWarnings(ctx, rt)
	if !lifted(p.ID) || fd.count("DELETE /guilds/g2/members/u1/roles/w2") != 2 {
		t.Fatal("恢复后应该再试一次并标记已解除")
	}
	rf.on = true
	old := insPunishment(t, rt, store.Punishment{ActionID: "b", GuildID: "g1", UserID: "u2", Kind: "warn", ExpiresAt: time.Now().Add(-2 * warnLiftRetry)})
	expireWarnings(ctx, rt)
	if !lifted(old.ID) || fd.count("POST /channels/log1/messages") != 1 {
		t.Fatal("超过重试时限应该放弃并往日志频道提醒")
	}
}
