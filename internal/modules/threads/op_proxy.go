package threads

// 给别的模块用的帖子操作、标注、恢复嵌入、改频道名：和 /帖子、/频道改名、右键标注、/嵌入恢复 是同一套动作，
// 在它自己的面板上由一位能力表里有这个动作的人确认后执行，权限、范围、上限、日志、帖内公示都一样。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/policy"
)

const (
	ProxyOpMax   = 5 // 一张面板最多几个帖子、几条消息
	proxyNameMax = 100
	opUnmute     = "thread_unmute"
)

// ProxyOpKind 一种操作。Kind 是它在能力表里的动作。
type ProxyOpKind struct {
	Op, Kind, Label string
	Message         bool // 对着一条消息做，不是对着频道、帖子
	User            bool // 要写对谁
}

// ProxyOps 能做的操作，按给人看的顺序。
var ProxyOps = []ProxyOpKind{
	{Op: "thread_lock", Kind: "thread_lock", Label: "锁帖"},
	{Op: "thread_unlock", Kind: "thread_unlock", Label: "解锁帖子"},
	{Op: "thread_archive", Kind: "thread_archive", Label: "归档帖子"},
	{Op: "thread_pin", Kind: "thread_pin", Label: "置顶帖子"},
	{Op: "thread_unpin", Kind: "thread_pin", Label: "取消置顶"},
	{Op: "thread_rename", Kind: "thread_rename", Label: "改帖名"},
	{Op: "slowmode", Kind: "slowmode", Label: "改慢速"},
	{Op: "thread_kick", Kind: "thread_kick", Label: "移出帖子", User: true},
	{Op: "thread_mute", Kind: "thread_mute", Label: "帖内禁言", User: true},
	{Op: opUnmute, Kind: "thread_mute", Label: "解除帖内禁言", User: true},
	{Op: "message_pin", Kind: "message_pin", Label: "标注消息", Message: true},
	{Op: "message_unpin", Kind: "message_pin", Label: "取消标注", Message: true},
	{Op: "embed_restore", Kind: kindEmbedRestore, Label: "恢复嵌入", Message: true},
	{Op: "channel_rename", Kind: "channel_rename", Label: "改频道名"},
}

// FindProxyOp 按名字找，没有返回 false。
func FindProxyOp(op string) (ProxyOpKind, bool) {
	i := slices.IndexFunc(ProxyOps, func(k ProxyOpKind) bool { return k.Op == op })
	if i < 0 {
		return ProxyOpKind{}, false
	}
	return ProxyOps[i], true
}

// ProxyTarget 对着哪个频道、帖子做；对着消息做的还有消息 ID。
type ProxyTarget struct{ Channel, Message string }

// ProxyOpForm 要做什么。用不到的必须留空，免得以为写了就算。
type ProxyOpForm struct {
	Op       string
	Targets  []ProxyTarget
	User     string
	Name     string
	Seconds  *int
	Duration string
	Archive  bool
	Reason   string
}

// ProxyOp 一次操作。能存成 JSON，点确认时原样拿来执行。
type ProxyOp struct {
	Op    string         `json:"op"`
	Items []*core.Action `json:"items"`
	Names []string       `json:"names"` // 每一个写结果时怎么称呼
}

// BuildProxyOp 核对参数和现在的状态，组出面板上写的内容。返回的错误是给人看的。
func BuildProxyOp(ctx context.Context, rt *core.Runtime, guildID string, f ProxyOpForm) (*ProxyOp, []string, error) {
	k, ok := FindProxyOp(f.Op)
	if !ok {
		return nil, nil, errors.New("没有这种操作")
	}
	base, err := f.check(k)
	if err != nil {
		return nil, nil, err
	}
	p := &ProxyOp{Op: k.Op}
	var lines []string
	for _, t := range f.Targets {
		ch, err := rt.Channel(ctx, t.Channel)
		if err != nil {
			return nil, nil, fmt.Errorf("查 %s 失败：%w", t.Channel, friendly(err))
		}
		if ch.GuildID != guildID {
			return nil, nil, fmt.Errorf("%s 不在这个服务器里", t.Channel)
		}
		a := *base
		a.GuildID, a.ChannelID, a.Extra = guildID, ch.ID, map[string]string{}
		for key, v := range base.Extra {
			a.Extra[key] = v
		}
		if k.Message {
			err = proxyMessage(ctx, rt, k, &a, t.Message)
		} else {
			err = proxyChannel(ctx, rt, k, &a, ch)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("「%s」：%w", ch.Name, err)
		}
		h, ok := core.HandlerFor(k.Kind)
		if !ok {
			return nil, nil, errors.New("这个功能还没做好")
		}
		name, about := "「"+ch.Name+"」", h.Describe(rt, &a)
		if k.Message {
			name = messageLink(guildID, ch.ID, t.Message)
		} else {
			// 归档了的帖子只写 <#ID> 有时显示不出名字
			about = append([]string{name + " https://discord.com/channels/" + guildID + "/" + ch.ID}, about[1:]...)
		}
		lines = append(lines, about...)
		p.Items, p.Names = append(p.Items, &a), append(p.Names, name)
	}
	return p, lines, nil
}

// check 只看填得对不对，返回每一个目标都一样的部分。
func (f ProxyOpForm) check(k ProxyOpKind) (*core.Action, error) {
	a := &core.Action{Kind: k.Kind, Reason: strings.TrimSpace(f.Reason), Extra: map[string]string{}}
	switch {
	case len(f.Targets) == 0:
		return nil, errors.New("没说是哪个帖子、频道或消息")
	case len(f.Targets) > ProxyOpMax:
		return nil, fmt.Errorf("一次最多%d个，更多的分几次说", ProxyOpMax)
	case utf8.RuneCountInString(a.Reason) > ModLockReasonMax:
		return nil, fmt.Errorf("理由最多%d个字", ModLockReasonMax)
	case k.User != (f.User != ""):
		if k.User {
			return nil, errors.New("没说是对谁")
		}
		return nil, errors.New("「" + k.Label + "」不用写对谁（target）")
	}
	name := strings.TrimSpace(f.Name)
	rename := k.Op == "thread_rename" || k.Op == "channel_rename"
	if !rename && name != "" || k.Op != "slowmode" && f.Seconds != nil || k.Op != "thread_mute" && f.Duration != "" || k.Op != "thread_lock" && f.Archive {
		return nil, errors.New("「" + k.Label + "」填了用不到的内容，name 只给改名、seconds 只给慢速、duration 只给帖内禁言、archive 只给锁帖")
	}
	switch k.Op {
	case "thread_lock":
		if a.Reason == "" {
			return nil, errors.New("锁帖要写原因，会在帖子里公示")
		}
		if f.Archive {
			a.Extra["archive"] = "1"
		}
	case "thread_pin", "message_pin":
		a.Extra["pin"] = "1"
	case "thread_unpin", "message_unpin":
		a.Extra["pin"] = "0"
	case "slowmode":
		if f.Seconds == nil || *f.Seconds < 0 || *f.Seconds > maxSlowmode {
			return nil, fmt.Errorf("没说慢速几秒，或者不在0～%d之间（0是关闭）", maxSlowmode)
		}
		a.Extra["seconds"] = strconv.Itoa(*f.Seconds)
	case "thread_mute":
		d, why := parseMuteDuration(f.Duration)
		if why != "" {
			return nil, errors.New(strings.TrimPrefix(why, "❌ "))
		}
		a.Duration = d
	case opUnmute:
		a.Extra["lift"] = "1"
	}
	if rename {
		if len(f.Targets) > 1 {
			return nil, errors.New("改名一次只能改一个")
		}
		if n := utf8.RuneCountInString(name); n < 1 || n > proxyNameMax {
			return nil, fmt.Errorf("没说改成什么名字，或者超过%d个字", proxyNameMax)
		}
		a.Extra["name"] = name
	}
	if k.User {
		a.Targets = []string{f.User}
	}
	return a, nil
}

// proxyChannel 对着帖子、频道做的：看类型对不对、是不是本来就这样。
func proxyChannel(ctx context.Context, rt *core.Runtime, k ProxyOpKind, a *core.Action, ch *discordgo.Channel) error {
	if k.Op == "channel_rename" {
		if ch.IsThread() {
			return errors.New("这是帖子或子区，改它的名字用 thread_rename")
		}
		if ch.Type == discordgo.ChannelTypeGuildCategory {
			return errors.New("分类的名字不能这样改")
		}
	} else if !ch.IsThread() {
		return errors.New("这不是帖子或子区")
	}
	var locked, archived bool
	if ch.ThreadMetadata != nil {
		locked, archived = ch.ThreadMetadata.Locked, ch.ThreadMetadata.Archived
	}
	pinned := ch.Flags&discordgo.ChannelFlagPinned != 0
	switch k.Op {
	case "thread_lock":
		if locked && (archived || a.Extra["archive"] == "") {
			return errors.New("本来就锁着")
		}
	case "thread_unlock":
		if !locked {
			return errors.New("本来就没有锁")
		}
	case "thread_archive":
		if archived {
			return errors.New("本来就归档了")
		}
	case "thread_pin", "thread_unpin":
		parent, err := rt.Channel(ctx, ch.ParentID)
		if err != nil {
			return fmt.Errorf("查论坛失败：%w", friendly(err))
		}
		if parent.Type != discordgo.ChannelTypeGuildForum && parent.Type != discordgo.ChannelTypeGuildMedia {
			return errors.New("只有论坛里的帖子才能置顶")
		}
		if want := k.Op == "thread_pin"; pinned == want {
			return errors.New(map[bool]string{true: "本来就置顶了", false: "本来就没有置顶"}[want])
		}
	case opUnmute:
		if _, on := mutes.active(ch.ID, a.Targets[0], time.Now()); !on {
			return errors.New("他在这个帖子里没有被禁言")
		}
	case "thread_rename", "channel_rename":
		if ch.Name == a.Extra["name"] {
			return errors.New("名字没有变化")
		}
		// 出面板前先看限速，免得点了才发现改不了
		if w := renameWaitNow(rt, ch.ID); w > maxLocalWait {
			return errors.New(renameWaitMessage(w))
		}
		a.Extra["old"] = ch.Name
	}
	return nil
}

// proxyMessage 对着消息做的：读一次那条消息。来说的人看不看得到那个频道，由调用方先查。
func proxyMessage(ctx context.Context, rt *core.Runtime, k ProxyOpKind, a *core.Action, id string) error {
	msg, err := rt.S.ChannelMessage(a.ChannelID, id, discordgo.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("找不到这条消息：%w", friendly(err))
	}
	switch {
	case k.Op == "embed_restore" && !embedSuppressed(msg):
		return errors.New(msgEmbedNotSuppressed)
	case k.Op == "message_pin" && msg.Pinned:
		return errors.New("这条本来就标注了")
	case k.Op == "message_unpin" && !msg.Pinned:
		return errors.New("这条本来就没有标注")
	}
	a.Messages = []string{id}
	a.Extra["preview"] = messageSummaryText(msg, 80)
	if k.Op == "embed_restore" && msg.Author != nil {
		a.Extra["author"] = "<@" + msg.Author.ID + ">"
	}
	return nil
}

func (p ProxyOp) action(i int, actorID string) *core.Action {
	a := *p.Items[i]
	a.ID, a.ActorID, a.Extra = core.NewID(), actorID, map[string]string{}
	for k, v := range p.Items[i].Extra {
		a.Extra[k] = v
	}
	return &a
}

// Problem 这个人现在能不能点确认，不能时返回原因。
func (p ProxyOp) Problem(ctx context.Context, rt *core.Runtime, userID string) (string, error) {
	for i, name := range p.Names {
		d, err := rt.CheckAction(ctx, p.action(i, userID))
		if err != nil {
			return "", fmt.Errorf("%s：%w", name, friendly(err))
		}
		if !d.Allowed {
			return name + "：" + d.Reason, nil
		}
		// RunApproved 不看要几个人同意，能力表改成要别的管理同意时这里得拦住
		if d.Approval == policy.Second {
			return "「" + config.ActionLabel(p.Items[i].Kind) + "」现在要别的管理同意，这张面板办不了，请用指令。", nil
		}
	}
	return "", nil
}

// Run 逐个执行，actorID 是点确认的人，算执行人。
func (p ProxyOp) Run(ctx context.Context, rt *core.Runtime, actorID, detail string) (bool, string) {
	all := true
	var out []string
	for i, name := range p.Names {
		a := p.action(i, actorID)
		a.Extra["detail"] = detail
		if len(a.Messages) > 0 {
			a.Extra["detail"] = name + "，" + detail
		}
		ok, res := rt.RunApproved(ctx, a, "")
		all = all && ok
		if !ok {
			res = "没做成：" + res
		}
		if len(p.Names) > 1 {
			res = name + "：" + res
		}
		out = append(out, res)
	}
	return all, strings.Join(out, "\n")
}
