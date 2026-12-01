package config

import (
	"fmt"
	"time"
)

// Election 是募选模块（/募选管理、/募选测试）的固定设置。
//
// 频道、投票资格身份组、通知身份组、权重、候选池对接这些和旧 bot 一样存在数据库里，用 /募选管理 配置 改，
// 这里只放旧 bot 写在环境变量里的开关。谁能用 /募选管理、/募选测试 只看能力表（election_*）。
// 候选池 API 的 Token 只从环境变量 ELECTION_APPROVED_API_TOKEN 读（和旧 bot 的 .env 同名），不写在这里也不存数据库。
type Election struct {
	// TestMode 打开 /募选测试（造假候选池、假自荐、假票，跑通整条流程），同时停掉候选池的自动拉取，
	// 免得覆盖手动注入的候选池。对应旧 bot 的 ELECTION_TEST_MODE。只在测试服开。
	TestMode bool `yaml:"test_mode"`
	// CheckEvery 多久查一次到点的场次（自荐截止 → 公示，公示截止 → 投票，投票截止 → 结算）。不写＝30s（旧 bot 的值），最少 10s。
	CheckEvery Duration `yaml:"check_every"`
}

// DefaultElectionCheck 调度器默认检查间隔（旧 bot 生产环境是 0.5 分钟）。
const DefaultElectionCheck = 30 * time.Second

// CheckInterval 调度器检查间隔，没写用默认。
func (e Election) CheckInterval() time.Duration {
	if e.CheckEvery <= 0 {
		return DefaultElectionCheck
	}
	return e.CheckEvery.D()
}

func (e Election) problems() []string {
	var errs []string
	if e.CheckEvery < 0 {
		errs = append(errs, "election.check_every 不能是负数")
	}
	if e.CheckEvery > 0 && e.CheckEvery.D() < 10*time.Second {
		errs = append(errs, fmt.Sprintf("election.check_every 至少 10s（现在是 %s）", HumanDuration(e.CheckEvery.D())))
	}
	return errs
}
