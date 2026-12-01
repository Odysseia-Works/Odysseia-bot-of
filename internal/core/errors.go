package core

import (
	"errors"
	"fmt"

	"github.com/bwmarrin/discordgo"
)

// ExplainError 把 Discord 的报错换成人看得懂的话；不是 Discord 的报错就原样返回。
func ExplainError(err error) string {
	if err == nil {
		return ""
	}
	var re *discordgo.RESTError
	if !errors.As(err, &re) || re.Message == nil {
		return err.Error()
	}
	var hint string
	switch re.Message.Code {
	case 50013:
		hint = "bot 没有权限做这件事。最常见的原因是 bot 的身份组排得不够高：它必须排在对方的最高身份组、以及要加减的身份组上面。也可能是 bot 缺了对应的权限"
	case 50001:
		hint = "Discord 拒绝了 bot（Missing Access）。如果服务器开了「管理操作需要两步验证」，创建这个 bot 应用的账号必须开两步验证，否则加减身份组、禁言、踢人、封禁、删消息都会这样失败。其他可能：bot 看不到这个频道，或者身份组排得不够高"
	case 10007:
		hint = "对方已经不在服务器里了"
	case 10011:
		hint = "这个身份组已经不存在了"
	case 10008:
		hint = "这条消息已经不存在了"
	case 10003:
		hint = "这个频道或帖子已经不存在了"
	case 10026:
		hint = "这个人没有被封禁"
	case 50007:
		hint = "对方关闭了私信"
	case 50035:
		hint = "提交的内容不符合 Discord 的要求（比如名字太长）"
	case 30005:
		hint = "服务器的身份组数量已经满了"
	default:
		return err.Error()
	}
	return fmt.Sprintf("%s（Discord 错误 %d）", hint, re.Message.Code)
}
