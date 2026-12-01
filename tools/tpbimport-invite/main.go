// tpbimport-invite：把 TPB（旧 bot）分服受控邀请的数据（data/controlledInvite.sqlite）离线导入到本 bot 的数据库。
//
//	tpbimport-invite -tpb /path/to/TPB/data/controlledInvite.sqlite -db data/bot.db [-dry-run]
//
// 要在 TPB 和本 bot 都停着的时候跑（切换当天：停 TPB → 跑这个 → 启动本 bot）。不连 Discord。
// TPB 的数据文件只读不写；建议先把 data 目录整个复制一份，对着副本跑。可以重复跑，不会重复写。
// -dry-run 只报会导入多少条：把本 bot 的数据库复制一份到临时目录，对着副本导，跑完删掉，原库不动。
// 导什么、不导什么见 invite.ImportTPB。
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/invite"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func main() {
	tpb := flag.String("tpb", "", "TPB 的 controlledInvite.sqlite")
	db := flag.String("db", "data/bot.db", "本 bot 的数据库")
	dry := flag.Bool("dry-run", false, "只报条数，不写本 bot 的数据库")
	flag.Parse()
	if *tpb == "" {
		fmt.Fprintln(os.Stderr, "要用 -tpb 指定 TPB 的 controlledInvite.sqlite")
		os.Exit(2)
	}
	target := *db
	if *dry {
		tmp, err := os.MkdirTemp("", "tpbimport-invite-dry-")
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
	if err := run(*tpb, target); err != nil {
		fmt.Fprintln(os.Stderr, "导入失败（没有写进去）：", err)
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

func run(tpb, target string) error {
	st, err := store.Open(target)
	if err != nil {
		return fmt.Errorf("打开数据库失败：%w", err)
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rep, err := invite.ImportTPB(ctx, tpb, st, time.Now())
	fmt.Print(rep)
	return err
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
