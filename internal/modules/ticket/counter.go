package ticket

// 工单编号：和原工单 bot 用同一套记法，两个 bot 并行跑的时候不会各编各的。
//
// 编号记在归档频道里的消息「[投诉计数]已发布N」上：取号时读最近 100 条消息里最大的 N，
// 发一条「[投诉计数]已发布N+1」把号占住；建单失败就把这条消息删掉，号还回去。
// 归档频道里第一次用之前，要有人手动发一条「[投诉计数]已发布0」。
//
// 两个 bot 之间没有锁：发完占号消息后稍等一下再读一遍，发现别人也发了同一个号（不管谁先谁后，
// 对方不会让），就删掉自己的重新取。

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	counterPrefix = "[投诉计数]已发布"
	counterScan   = 100
	counterTries  = 4
)

var counterPattern = regexp.MustCompile(`\[投诉计数\]已发布(\d+)`)

// errNoCounter 归档频道最近 100 条里没有计数消息。
var errNoCounter = errors.New("没有找到计数消息")

func counterText(n int) string { return counterPrefix + strconv.Itoa(n) }

// parseCount 从一条消息里读出计数。
func parseCount(content string) (int, bool) {
	m := counterPattern.FindStringSubmatch(content)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return n, true
}

// latestCount 这些消息里最大的计数。
func latestCount(msgs []*discordgo.Message) (int, bool) {
	best, found := 0, false
	for _, m := range msgs {
		if n, ok := parseCount(m.Content); ok && (!found || n > best) {
			best, found = n, true
		}
	}
	return best, found
}

// taken 除了 ownID 这条，还有没有别的消息也占了 n 这个号。
func taken(msgs []*discordgo.Message, n int, ownID string) bool {
	for _, m := range msgs {
		if m.ID == ownID {
			continue
		}
		if got, ok := parseCount(m.Content); ok && got == n {
			return true
		}
	}
	return false
}

// counterAPI 取号要用到的三个 Discord 操作（测试里换成假的）。
type counterAPI interface {
	Recent(ctx context.Context, channelID string, limit int) ([]*discordgo.Message, error)
	Send(ctx context.Context, channelID, content string) (*discordgo.Message, error)
	Delete(ctx context.Context, channelID, messageID string) error
}

// reserved 占到的一个号，和占号用的那条消息（回滚时删掉它）。
type reserved struct {
	Number    int
	ChannelID string
	MessageID string
}

type counter struct {
	mu     sync.Mutex
	settle time.Duration // 发完占号消息后等多久再复查
}

// reserve 占一个号。同一个进程里一次只取一个。
func (c *counter) reserve(ctx context.Context, api counterAPI, channelID string) (*reserved, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for try := 0; try < counterTries; try++ {
		msgs, err := api.Recent(ctx, channelID, counterScan)
		if err != nil {
			return nil, err
		}
		latest, ok := latestCount(msgs)
		if !ok {
			return nil, errNoCounter
		}
		next := latest + 1
		sent, err := api.Send(ctx, channelID, counterText(next))
		if err != nil {
			return nil, err
		}
		if c.settle > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(c.settle):
			}
		}
		again, err := api.Recent(ctx, channelID, counterScan)
		if err != nil || !taken(again, next, sent.ID) {
			// 复查读不到就当没撞（号已经占住了，不能因为复查失败把它丢掉）
			return &reserved{Number: next, ChannelID: channelID, MessageID: sent.ID}, nil
		}
		// 别人也占了这个号：让给对方，删掉自己的再取
		_ = api.Delete(ctx, channelID, sent.ID)
	}
	return nil, fmt.Errorf("取工单编号时连续 %d 次和别的 bot 撞号，请稍后再试", counterTries)
}

// release 把号还回去：删掉占号的消息（编号按历史消息里最大的算，删了自然能再用）。
func (c *counter) release(ctx context.Context, api counterAPI, r *reserved) error {
	if r == nil || r.MessageID == "" {
		return nil
	}
	return api.Delete(ctx, r.ChannelID, r.MessageID)
}
