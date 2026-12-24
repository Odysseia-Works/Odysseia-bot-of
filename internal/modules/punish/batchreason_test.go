package punish

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

// msgDiscord 记住发出去的消息，GET 能读回来，PATCH 会改掉，用来测批量永封公示的改理由。
type msgDiscord struct {
	fakeDiscord
	mu2     sync.Mutex
	next    int
	msgs    map[string]*discordgo.Message
	threads map[string]string // 子区 ID → 名字
	renames []string
}

func (f *msgDiscord) RoundTrip(r *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion)
	parts := strings.Split(path, "/") // "", "channels", ch, "messages", id, ...
	f.mu2.Lock()
	defer f.mu2.Unlock()
	if f.msgs == nil {
		f.msgs, f.threads = map[string]*discordgo.Message{}, map[string]string{}
	}
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	resp := func(v any) (*http.Response, error) {
		b, _ := json.Marshal(v)
		return &http.Response{StatusCode: 200, Status: "OK", Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, nil
	}
	switch {
	case len(parts) == 4 && parts[1] == "channels" && parts[3] == "messages" && r.Method == "POST":
		var m discordgo.Message
		_ = json.Unmarshal(body, &m)
		f.next++
		m.ID, m.ChannelID = "m"+strconv.Itoa(f.next), parts[2]
		f.msgs[m.ID] = &m
		return resp(m)
	case len(parts) == 6 && parts[3] == "messages" && parts[5] == "threads" && r.Method == "POST":
		var ts discordgo.ThreadStart
		_ = json.Unmarshal(body, &ts)
		f.threads[parts[4]] = ts.Name
		return resp(discordgo.Channel{ID: parts[4], Name: ts.Name})
	case len(parts) == 5 && parts[3] == "messages" && r.Method == "GET":
		return resp(f.msgs[parts[4]])
	case len(parts) == 5 && parts[3] == "messages" && r.Method == "PATCH":
		var m discordgo.Message
		_ = json.Unmarshal(body, &m)
		old := f.msgs[parts[4]]
		old.Embeds = m.Embeds
		return resp(old)
	case len(parts) == 3 && parts[1] == "channels" && r.Method == "GET":
		return resp(discordgo.Channel{ID: parts[2], Name: f.threads[parts[2]]})
	case len(parts) == 3 && parts[1] == "channels" && r.Method == "PATCH":
		var c discordgo.ChannelEdit
		_ = json.Unmarshal(body, &c)
		f.threads[parts[2]] = c.Name
		f.renames = append(f.renames, c.Name)
		return resp(discordgo.Channel{ID: parts[2], Name: c.Name})
	}
	f.mu2.Unlock()
	defer f.mu2.Lock()
	return f.fakeDiscord.RoundTrip(r)
}

// 批量永封：公示（汇总+子区里的卡）都记下来；改其中一条的理由，同批理由一样的一起改，汇总、子区名、每张卡都换成新理由。
func TestBatchBanReasonEdit(t *testing.T) {
	ctx := context.Background()
	rt, _ := revokeRuntime(t)
	rt.Cfg.SuperUsers = []string{"boss"}
	md := &msgDiscord{}
	rt.S.Client = &http.Client{Transport: md}
	a := &core.Action{ID: "act1", GuildID: "g1", ActorID: "mod1", Reason: "商业化", Kind: KindBanBatch}

	var cards []*discordgo.MessageEmbed
	var pids []int64
	var users []string
	for k := 0; k < 12; k++ { // 12 人：子区里两条消息（10+2）
		uid := "u" + strconv.Itoa(k)
		p := insPunishment(t, rt, store.Punishment{ActionID: a.ID, GuildID: "g1", UserID: uid, Kind: "ban", ActorID: "mod1", Reason: a.Reason})
		pids = append(pids, p.ID)
		users = append(users, uid)
		cards = append(cards, PublicEmbed(Announcement{Kind: "ban", UserID: uid, ActorID: "mod1", Reason: a.Reason, PunishmentID: p.ID}))
	}
	announceBatch(rt, a, []string{"g1"}, cards, pids, users, nil, pids[0], pids[len(pids)-1])

	msgs, _ := rt.Store.PunishmentMessages(ctx, pids[11])
	if len(msgs) != 2 {
		t.Fatalf("最后一个人应记下汇总和子区里的卡：%+v", msgs)
	}

	res, err := editReason(ctx, rt, "g1", policySubject("boss"), pids[3], "意图商业化", "按工单改")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "3 条消息") {
		t.Fatalf("汇总+两条卡消息都要改：%s", res)
	}
	for id, m := range md.msgs {
		for _, e := range m.Embeds {
			if strings.Contains(e.Description, "商业化") && !strings.Contains(e.Description, "**原因：** 意图商业化") {
				t.Fatalf("汇总 %s 没换：%s", id, e.Description)
			}
			for _, f := range e.Fields {
				if f.Name == "原因" && f.Value != "意图商业化" {
					t.Fatalf("卡 %s 没换：%+v", id, f)
				}
			}
		}
	}
	if len(md.renames) != 1 || md.renames[0] != "批量永封 12 人 · 意图商业化" {
		t.Fatalf("子区名：%v", md.renames)
	}

}

// 改版前漏记公示的处罚：理由已经改了，补记消息后再提交同样的理由，只把公示换过来。
func TestReasonResyncSameReason(t *testing.T) {
	ctx := context.Background()
	rt, _ := revokeRuntime(t)
	rt.Cfg.SuperUsers = []string{"boss"}
	md := &msgDiscord{}
	rt.S.Client = &http.Client{Transport: md}
	p := insPunishment(t, rt, store.Punishment{ActionID: "a9", GuildID: "g1", UserID: "u1", Kind: "ban", ActorID: "mod1", Reason: "意图商业化"})
	m, _ := rt.S.ChannelMessageSendEmbeds("ann1", []*discordgo.MessageEmbed{
		PublicEmbed(Announcement{Kind: "ban", UserID: "u9", ActorID: "mod1", Reason: "别人", PunishmentID: p.ID + 100}),
		PublicEmbed(Announcement{Kind: "ban", UserID: "u1", ActorID: "mod1", Reason: "商业化", PunishmentID: p.ID}),
	})
	_ = rt.Store.AddPunishmentMessage(ctx, store.PunishmentMessage{PunishmentID: p.ID, Kind: "announce", ChannelID: m.ChannelID, MessageID: m.ID})

	res, err := editReason(ctx, rt, "g1", policySubject("boss"), p.ID, "意图商业化", "")
	if err != nil || !strings.Contains(res, "1 条消息") {
		t.Fatalf("应补换公示：%s %v", res, err)
	}
	got := md.msgs[m.ID].Embeds
	if got[0].Fields[3].Value != "别人" || got[1].Fields[3].Value != "意图商业化" {
		t.Fatalf("只换编号对上的那张卡：%q %q", got[0].Fields[3].Value, got[1].Fields[3].Value)
	}
	if _, err := editReason(ctx, rt, "g1", policySubject("boss"), p.ID, "意图商业化", ""); err == nil {
		t.Fatal("已经都换过来了，再提交同样的理由应报「没有改」")
	}
}
