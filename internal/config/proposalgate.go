package config

import (
	"fmt"
	"time"
)

// ProposalGate 提案入口通行（模块 proposalgate）。
//
// 提案提交面板（StellariaPact 的）放在一个平时成员看不到的单独频道 entry_channel 里。
// 想发起提案的人先开「提案沟通」工单找管理组（工单还是工单 bot 开的，本 bot 不改工单 bot），
// 管理在那个工单频道里用 /提案许可 发放 给当事人发一张许可；
// 当事人在本 bot 的提案入口面板上填工单号，核对通过就单独给他 entry_channel 的查看权限。
// 当事人的新提案出现在 watch_channels（提案预审频道）里，bot 就把权限收回，这张许可作废（一张许可只能进一次）。
// 不写 enabled＝不启用。
type ProposalGate struct {
	Enabled bool `yaml:"enabled"`
	// EntryChannel 提案提交面板所在的单独频道（ID 或 aliases 里的名字）。频道本身要对 @everyone 关掉查看。
	EntryChannel string `yaml:"entry_channel"`
	// WatchChannels 提案预审频道（论坛或文字频道）：当事人的新提案出现在这里（或这里的帖子里）就收回通行。
	WatchChannels []string `yaml:"watch_channels"`
	// PermitTTL 发出的许可多久不用就作废，不写＝7 天。
	PermitTTL Duration `yaml:"permit_ttl"`
	// AccessTTL 进了入口频道多久还没发提案就自动收回权限（许可也作废），不写＝24 小时。
	AccessTTL Duration `yaml:"access_ttl"`
	// TicketCategories 只能在这些类别下的工单频道里发许可（ID 或 aliases 里的名字）。不写＝不限类别，
	// 只要频道名是「工单-编号」就行。
	TicketCategories []string `yaml:"ticket_categories"`
}

const (
	defaultPermitTTL = 7 * 24 * time.Hour
	defaultAccessTTL = 24 * time.Hour
)

// PermitTTLOrDefault 许可有效期。
func (p *ProposalGate) PermitTTLOrDefault() time.Duration {
	if p.PermitTTL > 0 {
		return p.PermitTTL.D()
	}
	return defaultPermitTTL
}

// AccessTTLOrDefault 入口频道权限最长保留多久。
func (p *ProposalGate) AccessTTLOrDefault() time.Duration {
	if p.AccessTTL > 0 {
		return p.AccessTTL.D()
	}
	return defaultAccessTTL
}

func (c *Config) resolveProposalGate(errs *[]string) {
	p := &c.ProposalGate
	if !p.Enabled {
		return
	}
	if p.EntryChannel == "" {
		*errs = append(*errs, "proposal_gate.entry_channel：启用时必须写")
	} else {
		p.EntryChannel = c.id(p.EntryChannel, errs, "proposal_gate.entry_channel")
	}
	if len(p.WatchChannels) == 0 {
		*errs = append(*errs, "proposal_gate.watch_channels：启用时至少写一个提案预审频道")
	}
	p.WatchChannels = c.ids(p.WatchChannels, errs, "proposal_gate.watch_channels")
	p.TicketCategories = c.ids(p.TicketCategories, errs, "proposal_gate.ticket_categories")
	for i, w := range p.WatchChannels {
		if w != "" && w == p.EntryChannel {
			*errs = append(*errs, fmt.Sprintf("proposal_gate.watch_channels[%d]：不能和 entry_channel 是同一个频道", i))
		}
	}
}
