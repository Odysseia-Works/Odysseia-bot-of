package core

import (
	"context"

	"github.com/bwmarrin/discordgo"
)

// Module 是一个功能模块（处罚、身份组、帖子管理、自动归档……）。
type Module interface {
	Name() string
	// Commands 这个模块的斜杠命令和右键菜单。
	Commands() []*discordgo.ApplicationCommand
	// HandleCommand 处理斜杠命令、右键菜单、自动补全。不是自己的返回 false。
	HandleCommand(ctx context.Context, rt *Runtime, i *discordgo.InteractionCreate) bool
	// HandleComponent 处理按钮、下拉框、弹窗。不是自己的返回 false。
	// custom_id 请用「模块名:」开头，避免和别的模块冲突。
	HandleComponent(ctx context.Context, rt *Runtime, i *discordgo.InteractionCreate) bool
	// Start 启动后台任务、注册网关事件。ctx 结束时要退出。
	Start(ctx context.Context, rt *Runtime)
}

// Base 给模块提供默认的空实现。
type Base struct{}

func (Base) Commands() []*discordgo.ApplicationCommand { return nil }
func (Base) HandleCommand(context.Context, *Runtime, *discordgo.InteractionCreate) bool {
	return false
}
func (Base) HandleComponent(context.Context, *Runtime, *discordgo.InteractionCreate) bool {
	return false
}
func (Base) Start(context.Context, *Runtime) {}

// ---- 读取命令参数的小工具 ----

type Opts map[string]*discordgo.ApplicationCommandInteractionDataOption

// Options 把（可能带子命令的）参数摊平。返回子命令名和参数。
func Options(i *discordgo.InteractionCreate) (string, Opts) {
	data := i.ApplicationCommandData()
	out := Opts{}
	sub := ""
	opts := data.Options
	for len(opts) == 1 && (opts[0].Type == discordgo.ApplicationCommandOptionSubCommand || opts[0].Type == discordgo.ApplicationCommandOptionSubCommandGroup) {
		if sub != "" {
			sub += " "
		}
		sub += opts[0].Name
		opts = opts[0].Options
	}
	for _, o := range opts {
		out[o.Name] = o
	}
	return sub, out
}

func (o Opts) String(k string) string {
	if v, ok := o[k]; ok {
		if s, ok := v.Value.(string); ok {
			return s
		}
	}
	return ""
}

func (o Opts) Int(k string) int64 {
	if v, ok := o[k]; ok {
		if f, ok := v.Value.(float64); ok {
			return int64(f)
		}
	}
	return 0
}

func (o Opts) Bool(k string) bool {
	if v, ok := o[k]; ok {
		if b, ok := v.Value.(bool); ok {
			return b
		}
	}
	return false
}

// ID 读用户、身份组、频道类参数的 ID。
func (o Opts) ID(k string) string {
	if v, ok := o[k]; ok {
		if s, ok := v.Value.(string); ok {
			return s
		}
	}
	return ""
}

func (o Opts) Has(k string) bool { _, ok := o[k]; return ok }

// Perm 用于命令的默认权限位（只是 Discord 菜单里隐藏，真正的权限由能力表决定）。
func Perm(p int64) *int64 { return &p }

var False = false
