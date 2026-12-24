// tpbimport-summary：把 TPB 的频道总结预设离线导入到本 bot 的数据库。
//
//	tpbimport-summary -tpb /path/to/TPB/data -db data/bot.db [-dry-run]
//
// 读 TPB data 目录里的 channelSummaryPresets.sqlite 和 discussionSummaryPresets.sqlite（只读）。
// 只导预设名称、时间、模型、额外提示词这些；预设里的接口地址和 API 密钥不读、不导。
// 可以重复跑，已经有的同名预设不覆盖。-dry-run 在事务里导完再回滚，只报条数，数据库不变。不连 Discord。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/summary"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func main() {
	tpb := flag.String("tpb", "", "TPB 的 data 目录（里面有 channelSummaryPresets.sqlite、discussionSummaryPresets.sqlite）")
	db := flag.String("db", "data/bot.db", "本 bot 的数据库")
	dry := flag.Bool("dry-run", false, "只报条数，不写本 bot 的数据库")
	flag.Parse()
	if *tpb == "" {
		fmt.Fprintln(os.Stderr, "要用 -tpb 指定 TPB 的 data 目录")
		os.Exit(2)
	}
	target := *db
	if _, err := os.Stat(target); *dry && os.IsNotExist(err) {
		// 试运行又还没有数据库：对着临时的空库跑，不在原处留下文件
		tmp, err := os.MkdirTemp("", "tpbimport-summary-")
		if err != nil {
			fmt.Fprintln(os.Stderr, "建临时目录失败：", err)
			os.Exit(1)
		}
		defer os.RemoveAll(tmp)
		target = filepath.Join(tmp, "bot.db")
	}
	_ = os.MkdirAll(filepath.Dir(target), 0o700)
	st, err := store.Open(target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开数据库失败：", err)
		os.Exit(1)
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	rep, err := summary.ImportTPB(ctx, *tpb, st.DB(), *dry)
	if err != nil {
		st.Close()
		fmt.Fprintln(os.Stderr, "导入失败，数据库没有改动：", err)
		os.Exit(1)
	}
	if *dry {
		fmt.Println("（试运行：没有写数据库）")
	}
	fmt.Print(rep)
}
