// Package core 是所有写操作都要走的流程：
//
//	提出 → 查权限 → 确认卡（本人点确认）→ [第二人批准] → 再查一次权限 → 执行 → 记录、公示
//
// 各功能模块只负责两件事：把命令参数整理成 Action，以及真正去调 Discord 执行。
// 权限检查、确认、审批、日志都在这里统一做，模块绕不过去。
package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

// Action 是一次结构化的操作：谁、对谁、做什么、多久。确认卡上显示的就是它。
type Action struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	GuildID   string            `json:"guild_id"`
	ChannelID string            `json:"channel_id"`
	ActorID   string            `json:"actor_id"`
	Targets   []string          `json:"targets,omitempty"`
	RoleID    string            `json:"role_id,omitempty"`
	Duration  time.Duration     `json:"duration,omitempty"`
	Reason    string            `json:"reason,omitempty"`
	Ref       string            `json:"ref,omitempty"`
	Messages  []string          `json:"messages,omitempty"`
	Extra     map[string]string `json:"extra,omitempty"`

	// 提出时的权限判断结果（确认方式、批准人）。执行前会重新判断，这里只用于显示和找批准人。
	Approval  string   `json:"approval,omitempty"`
	Approvers []string `json:"approvers,omitempty"`
	Need      int      `json:"need,omitempty"` // 要几位批准（second 时），0 当 1
}

func NewID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Handler 是一个动作的具体实现。
type Handler interface {
	// Request 根据 Action 和发起人「现在」的身份组，组出权限检查要的请求。
	// 实现里要实时查对象的身份组、频道上级，不能用缓存或参数里带来的值。
	Request(ctx context.Context, rt *Runtime, a *Action, actor policy.Subject) (policy.Request, error)
	// Describe 返回确认卡上的一行行说明（由代码根据 Action 生成，不是 AI 写的）。
	Describe(rt *Runtime, a *Action) []string
	// Execute 真正执行。返回给发起人看的结果。
	Execute(ctx context.Context, rt *Runtime, a *Action) (string, error)
}

var handlers = map[string]Handler{}

// Register 注册一个动作。模块在 init 或 Setup 里调用。
func Register(kind string, h Handler) {
	if _, dup := handlers[kind]; dup {
		panic("重复注册动作 " + kind)
	}
	handlers[kind] = h
}

func HandlerFor(kind string) (Handler, bool) {
	h, ok := handlers[kind]
	return h, ok
}
