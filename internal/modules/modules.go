// Package modules 汇总所有功能模块。新模块在这里加一行。
package modules

import (
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/archive"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/autodelete"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/backtop"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/botmsg"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/contest"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/creator"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/election"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/forumtitle"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/fourword"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/invite"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/manage"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/midtier"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/punish"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/roles"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/rotation"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/selfmod"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/stats"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/system"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/threadclean"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/threads"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/titleguard"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/verify"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/voting"
)

func All(cfg *config.Config) []core.Module {
	return []core.Module{
		system.New(),
		punish.New(),
		roles.New(),
		threads.New(),
		archive.New(),
		backtop.New().WithConfig(cfg),
		manage.New(),
		fourword.New(),
		creator.New(),
		voting.New(),
		botmsg.New(),
		stats.New(),
		verify.New(),
		invite.New(),
		autodelete.New(),
		selfmod.New(),
		midtier.New(),
		threadclean.New(),
		contest.New(),
		forumtitle.New(),
		rotation.New(),
		election.New().WithConfig(cfg),
		titleguard.New(cfg),
	}
}
