package ticket

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 归档之后真人补发的消息要数出来（不删频道）；bot 的消息和系统消息不算。
func TestNewSince(t *testing.T) {
	at := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	s, _ := discordgo.New("Bot test")
	s.Client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		after, err := discordgo.SnowflakeTimestamp(r.URL.Query().Get("after"))
		if err != nil || !after.Equal(at) {
			t.Errorf("要从归档时间往后查：%v %v", after, err)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(
			`[{"id":"3","type":0,"author":{"id":"u"}},{"id":"2","type":0,"author":{"id":"b","bot":true}},{"id":"1","type":6,"author":{"id":"u"}}]`))}, nil
	})}
	n, err := newSince(context.Background(), &core.Runtime{S: s}, "1", at)
	if err != nil || n != 1 {
		t.Fatalf("应只数到 1 条真人消息：%d %v", n, err)
	}
}
