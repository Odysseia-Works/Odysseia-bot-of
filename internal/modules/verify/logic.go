package verify

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
)

// pickQuestions 从题库里不重复地随机抽 n 道（Main 的 random.sample）。题不够返回 nil。
func pickQuestions(bank []config.Question, n int, r *rand.Rand) []config.Question {
	if n <= 0 || len(bank) < n {
		return nil
	}
	idx := r.Perm(len(bank))[:n]
	out := make([]config.Question, n)
	for i, k := range idx {
		out[i] = bank[k]
	}
	return out
}

// correct 判断一道题答对没有（Main 的 _process_quiz_submission）：
// 单选不分大小写；多选把字母排序后比较；填空去掉首尾空格后原样比较。
func correct(q config.Question, ans *string) bool {
	if ans == nil {
		return false
	}
	a, want := strings.TrimSpace(*ans), strings.TrimSpace(q.Answer)
	switch q.QType() {
	case config.QSingle:
		return strings.EqualFold(a, want)
	case config.QMultiple:
		return sortedUpper(a) == sortedUpper(want)
	case config.QFill:
		return a == want
	}
	return false
}

func sortedUpper(s string) string {
	r := []rune(strings.ToUpper(s))
	slices.Sort(r)
	return string(r)
}

// countCorrect 答对了几道。
func countCorrect(qs []config.Question, answers []*string) int {
	n := 0
	for i, q := range qs {
		if i < len(answers) && correct(q, answers[i]) {
			n++
		}
	}
	return n
}

// toggleChoice 多选题点一个选项：没选就加上，选了就去掉，结果按字母排好（Main 的 multichoice 回调）。
func toggleChoice(cur, id string) string {
	set := map[string]bool{}
	for _, r := range cur {
		set[string(r)] = true
	}
	if set[id] {
		delete(set, id)
	} else {
		set[id] = true
	}
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, "")
}

// countFailStreak 从最新一次往回数连续答错几次（seq 最新的在前）。
func countFailStreak(seq []bool) int {
	n := 0
	for _, ok := range seq {
		if ok {
			break
		}
		n++
	}
	return n
}

// failCooldown 连续答错 failed 次后要冷却多久（Main：正好到上限用第一个时长，再错用第二个）。
// 没到上限返回 0 和还剩几次机会。
func failCooldown(failed, max int, cds []config.Duration) (time.Duration, int) {
	if failed < max {
		return 0, max - failed
	}
	if len(cds) == 0 {
		return 0, 0
	}
	if failed == max || len(cds) == 1 {
		return cds[0].D(), 0
	}
	return cds[1].D(), 0
}

// minutesLeft 冷却还剩几分钟（Main：整分钟数 + 1）。
func minutesLeft(until, now time.Time) int {
	if !now.Before(until) {
		return 0
	}
	return int(until.Sub(now).Seconds()/60) + 1
}

// minutes 把冷却时长写成分钟数（不足一分钟按一分钟）。
func minutes(d time.Duration) int {
	m := int((d + time.Minute - 1) / time.Minute)
	return max(m, 1)
}

// formatTD 把时长写成「X天 Y小时 Z分钟」「Y小时 Z分钟」「Z分钟」。
func formatTD(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	days := int(d / (24 * time.Hour))
	rest := d % (24 * time.Hour)
	hours := int(rest / time.Hour)
	mins := int((rest % time.Hour) / time.Minute)
	switch {
	case days > 0:
		return fmt.Sprintf("%d天 %d小时 %d分钟", days, hours, mins)
	case hours > 0:
		return fmt.Sprintf("%d小时 %d分钟", hours, mins)
	}
	return fmt.Sprintf("%d分钟", mins)
}

// days 把时长写成「N天」用在标题里（如「缓冲区剩余时间（8天）」）。
func days(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d天", int(d/(24*time.Hour)))
	}
	return config.HumanDuration(d)
}

// upgradeCheck 看一个人现在该不该从缓冲区升级（Main 的 _process_auto_upgrade）：
// 有高级缓冲区的按高级缓冲区的期限算，只有缓冲区的按缓冲区的期限算。
// inBuffer 是他现在有没有任何一个缓冲区身份组；due 是期限到了没有。
func upgradeCheck(v *config.Verify, roles []string, since time.Duration) (inBuffer, due bool) {
	hasUpper := v.UpperBufferRole != "" && slices.Contains(roles, v.UpperBufferRole)
	hasBuf := v.BufferRole != "" && slices.Contains(roles, v.BufferRole)
	switch {
	case hasUpper:
		return true, since >= v.UpperBufferUpgradeAfter.D()
	case hasBuf:
		return true, since >= v.BufferUpgradeAfter.D()
	}
	return false, false
}

// hasAnyRole 有没有已验证、缓冲区、高级缓冲区里的任何一个（有就不用再答题）。
func hasAnyRole(v *config.Verify, roles []string) bool {
	for _, r := range []string{v.VerifiedRole, v.BufferRole, v.UpperBufferRole} {
		if r != "" && slices.Contains(roles, r) {
			return true
		}
	}
	return false
}

// minUpgradeAfter 两种缓冲区里较短的期限（找待升级的人时用）。
func minUpgradeAfter(v *config.Verify) time.Duration {
	d := v.BufferUpgradeAfter.D()
	if v.UpperBufferRole != "" && v.UpperBufferUpgradeAfter.D() < d {
		d = v.UpperBufferUpgradeAfter.D()
	}
	return d
}

// tr 按语言选文案。
func tr(lang, zh, en string) string {
	if lang == config.LangEN {
		return en
	}
	return zh
}
