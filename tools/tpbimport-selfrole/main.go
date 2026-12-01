// tpbimport-selfrole：把 TPB（旧 bot）的自助身份组申请和创作者审核数据离线导入到本 bot 的数据库。
//
//	tpbimport-selfrole -tpb /path/to/TPB/data -db data/bot.db [-dry-run]
//	tpbimport-selfrole -holders 现任名单.csv -guild 主服ID -db data/bot.db [-dry-run]
//
// -holders：把切换当天 Discord 上实际持有身份组的人登记成现任（CSV 每行 身份组ID,成员ID），
// 任期从这一刻算。别的 bot 发的、TPB 里没记录的现任靠这个进入留任问询和轮换。
// 可以和 -tpb 一起用（先导 TPB，再补登记），已有现任记录的不重复写。
//
// 要在 TPB 和本 bot 都停着的时候跑（切换当天：停 TPB → 跑这个 → 启动本 bot）。不连 Discord。
// TPB 的数据文件只读不写；建议先把 data 目录整个复制一份，对着副本跑。可以重复跑，不会重复写。
// -dry-run 只报会导入多少条：把本 bot 的数据库复制一份到临时目录，对着副本导，跑完删掉，原库不动。
// 导什么、不导什么见 internal/tpbselfrole。
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/tpbselfrole"
)

func main() {
	tpb := flag.String("tpb", "", "TPB 的 data 目录（里面有 selfRole.sqlite、creatorReview.sqlite）")
	db := flag.String("db", "data/bot.db", "本 bot 的数据库")
	dry := flag.Bool("dry-run", false, "只报条数，不写本 bot 的数据库")
	holders := flag.String("holders", "", "现任名单 CSV（身份组ID,成员ID），登记成现任，任期从现在算")
	guild := flag.String("guild", "", "配合 -holders：名单是哪个服务器的（服务器 ID，必填）")
	flag.Parse()
	if *tpb == "" && *holders == "" {
		fmt.Fprintln(os.Stderr, "要用 -tpb 指定 TPB 的 data 目录，或用 -holders 指定现任名单")
		os.Exit(2)
	}
	if *holders != "" && *guild == "" {
		fmt.Fprintln(os.Stderr, "用 -holders 时要用 -guild 指定名单是哪个服务器的（服务器 ID）")
		os.Exit(2)
	}
	target := *db
	if *dry {
		tmp, err := os.MkdirTemp("", "tpbimport-dry-")
		if err != nil {
			fmt.Fprintln(os.Stderr, "建临时目录失败：", err)
			os.Exit(1)
		}
		defer os.RemoveAll(tmp)
		target = filepath.Join(tmp, "bot.db")
		if err := snapshot(*db, target); err != nil {
			fmt.Fprintln(os.Stderr, "复制数据库失败：", err)
			os.Exit(1)
		}
		fmt.Println("（试运行：对着数据库副本导入，原库不动）")
	}
	if err := run(*tpb, *holders, *guild, target); err != nil {
		fmt.Fprintln(os.Stderr, "导入失败（这一部分没有写进去）：", err)
		if *dry {
			return
		}
		os.Exit(1)
	}
	if *dry {
		fmt.Println("试运行完成，没有写入。")
		return
	}
	fmt.Println("导入完成。")
}

func run(tpb, holders, guild, target string) error {
	st, err := store.Open(target)
	if err != nil {
		return fmt.Errorf("打开数据库失败：%w", err)
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	now := time.Now()
	if tpb != "" {
		rep, err := tpbselfrole.Import(ctx, tpb, st, now)
		fmt.Print(rep)
		if err != nil {
			return err
		}
	}
	if holders != "" {
		f, err := os.Open(holders)
		if err != nil {
			return fmt.Errorf("打开现任名单失败：%w", err)
		}
		defer f.Close()
		n, err := tpbselfrole.ImportHolders(ctx, f, guild, nil, st, now)
		fmt.Printf("现任名单：新登记 %d 条\n", n)
		if err != nil {
			return err
		}
	}
	return nil
}

// snapshot 把 src（本 bot 的数据库）只读地复制到 dst。src 还不存在就什么都不做（从空库开始）。
func snapshot(src, dst string) error {
	if _, err := os.Stat(src); os.IsNotExist(err) {
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+src+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(`VACUUM INTO ?`, dst)
	return err
}
