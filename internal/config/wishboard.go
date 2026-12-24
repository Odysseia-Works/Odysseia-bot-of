package config

// WishBoard 许愿区（模块 wishboard）。
//
// 成员在入口面板填表许愿，bot 在许愿论坛里替他发帖（一愿一帖，不预审、不投票）。
// 认领前帖子里只有 bot 和有 wish_manage 的人能发言（其他消息自动删）；有人认领后开放讨论；许愿人结愿后锁帖归档。不写 enabled＝不启用。
type WishBoard struct {
	Enabled bool `yaml:"enabled"`
	// Forum 许愿论坛频道（ID 或 aliases 里的名字）。频道本身要对成员关掉「发帖」，只由本 bot 发。
	Forum string `yaml:"forum"`
	// CoopChannel 交流合作区：创作合作、其他合作不收，入口面板上指到这里。可不写。
	CoopChannel string `yaml:"coop_channel"`
	// MaxOpen 每人同时能占用几个许愿名额（待认领、执行中都算），不写＝3。
	MaxOpen int `yaml:"max_open"`
}

// MaxOpenOrDefault 每人同时占用的许愿名额。
func (w *WishBoard) MaxOpenOrDefault() int {
	if w.MaxOpen > 0 {
		return w.MaxOpen
	}
	return 3
}

func (c *Config) resolveWishBoard(errs *[]string) {
	w := &c.WishBoard
	if !w.Enabled {
		return
	}
	if w.Forum == "" {
		*errs = append(*errs, "wish_board.forum：启用时必须写")
	} else {
		w.Forum = c.id(w.Forum, errs, "wish_board.forum")
	}
	if w.CoopChannel != "" {
		w.CoopChannel = c.id(w.CoopChannel, errs, "wish_board.coop_channel")
	}
	if w.MaxOpen < 0 {
		*errs = append(*errs, "wish_board.max_open：不能是负数")
	}
}
