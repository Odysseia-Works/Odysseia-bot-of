package rolesync

import (
	"fmt"
	"strings"
	"time"
)

const (
	namesShown = 10   // 每个方向最多点名几个人
	msgBytes   = 1800 // Audit 一条最多 1900 字节，超过会被截断
)

func people(ids []string) string {
	if len(ids) == 0 || len(ids) > namesShown {
		return ""
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "<@" + id + ">"
	}
	return "（" + strings.Join(out, " ") + "）"
}

// reportLines 对照报告：对不上的逐组列，都对得上的只写一句。
func reportLines(res *result) []string {
	lines := []string{fmt.Sprintf("🔍 **主服和分服身份组对照** · 主服 %d 人 · 分服 %d 人 · 用时 %s", res.Main, res.Target, res.Took.Round(time.Second))}
	same := 0
	for i := range res.Diffs {
		d := &res.Diffs[i]
		if d.Missing != "" {
			lines = append(lines, fmt.Sprintf("⚠️ **%s**：%s，没有对照，请检查配置", d.Pair.Name, d.Missing))
			continue
		}
		var parts []string
		add := func(label string, ids []string) {
			if len(ids) > 0 {
				parts = append(parts, fmt.Sprintf("%s%d人%s", label, len(ids), people(ids)))
			}
		}
		add("分服少", d.Add)
		add("分服多", d.Remove)
		add("已退出主服但分服还有", d.Left)
		add("最近重进过主服、分服还有警告（请人工看）", d.Rejoin)
		if len(parts) == 0 {
			same++
			continue
		}
		lines = append(lines, fmt.Sprintf("· **%s**（一致%d人）：%s", d.Pair.Name, d.Same, strings.Join(parts, "；")))
	}
	if same > 0 {
		lines = append(lines, fmt.Sprintf("其余%d组两边一致。", same))
	}
	return lines
}

// hasDrift 有没有值得报告的：退出主服的人只在别的有问题时一起列，不单独触发。
func (r *result) hasDrift() bool {
	for i := range r.Diffs {
		if d := &r.Diffs[i]; d.Missing != "" || d.drift() > 0 || len(d.Rejoin) > 0 {
			return true
		}
	}
	return false
}

// chunk 按行拼成几条消息，每条不超过 limit 字节。
func chunk(lines []string, limit int) []string {
	var out []string
	cur := ""
	for _, l := range lines {
		if cur != "" && len(cur)+1+len(l) > limit {
			out = append(out, cur)
			cur = ""
		}
		if cur != "" {
			cur += "\n"
		}
		cur += l
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
