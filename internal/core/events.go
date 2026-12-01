package core

import (
	"runtime/debug"

	"github.com/bwmarrin/discordgo"
)

// On 注册一个网关事件处理函数，并兜住里面的 panic：discordgo 的事件回调各自跑在新 goroutine 里，
// 本身不 recover，一次 panic 就会让整个进程（所有模块）退出重启。所有模块注册网关事件都走这里。
// name 用来在日志里认出是哪个处理函数。返回值和 AddHandler 一样，调用即注销。
func On[T any](rt *Runtime, name string, h func(*discordgo.Session, T)) func() {
	return rt.S.AddHandler(func(s *discordgo.Session, ev T) {
		defer rt.Recover(name)
		h(s, ev)
	})
}

// Go 起一个兜住 panic 的 goroutine（事件处理里再开的 goroutine 用它，否则 On 兜不住）。
func (rt *Runtime) Go(name string, fn func()) {
	go func() {
		defer rt.Recover(name)
		fn()
	}()
}

// Recover 在 defer 里调用：有 panic 就记日志（带调用栈），不再往上抛。
func (rt *Runtime) Recover(name string) {
	if r := recover(); r != nil {
		rt.Log.Error("处理事件时崩溃，已拦下", "handler", name, "panic", r, "stack", string(debug.Stack()))
	}
}
