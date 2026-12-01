package modules

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// AlwaysOn 每个进程都带、也不占锁的模块（/bot 暂停、恢复只管本进程）。
var AlwaysOn = map[string]bool{"system": true}

// Retired 停用了的模块：配置的 modules 里还写着也不报错，只是不跑（免得改代码和改配置必须同时上线）。
// summary：/总结 11-25 停用，11-27 代码已删除（git 历史里有）。配置 modules 里还写着也不报错。
var Retired = map[string]bool{"summary": true}

// Select 按配置的 modules 挑出这个进程要跑的模块。modules 没写就全部。
// 写了不存在的模块名报错。
func Select(cfg *config.Config) ([]core.Module, error) {
	all := All(cfg)
	if len(cfg.Modules) == 0 {
		return all, nil
	}
	want := map[string]bool{}
	for _, n := range cfg.Modules {
		want[strings.TrimSpace(n)] = true
	}
	known := map[string]bool{}
	var out []core.Module
	for _, m := range all {
		known[m.Name()] = true
		if want[m.Name()] || AlwaysOn[m.Name()] {
			out = append(out, m)
		}
	}
	var bad []string
	for n := range want {
		if !known[n] && !Retired[n] {
			bad = append(bad, n)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		names := make([]string, 0, len(known))
		for n := range known {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("配置的 modules 里有不存在的模块：%s（可用：%s）", strings.Join(bad, "、"), strings.Join(names, "、"))
	}
	return out, nil
}
