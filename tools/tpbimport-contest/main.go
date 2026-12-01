// tpbimport-contest：把 TPB（旧 bot）赛事模块的数据（data/contest*.json）离线导入到本 bot 的数据库。
//
//	tpbimport-contest -tpb /var/lib/odysseia-bot/tpb-data -db data/bot.db [-dry-run]
//
// -tpb 是 TPB 的 data 目录（里面有 contestSettings.json、contestApplications.json、contestChannels.json、
// contestSubmissions.json、contestSyncExclusions.json），也可以直接给到某个文件所在的目录。不连 Discord。
// TPB 的文件只读不写。可以重复跑：TPB 导入的记录会用新数据覆盖，本 bot 改过、删过的不动。
// 要在本 bot 开始接受新投稿之前跑（切换后第一次启用赛事模块前），否则新投稿的编号可能和 TPB 的撞。
// -dry-run 只报会导入多少条：把本 bot 的数据库复制一份到临时目录，对着副本导，跑完删掉，原库不动。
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

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/contest"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
)

func main() {
	tpb := flag.String("tpb", "", "TPB 的 data 目录")
	db := flag.String("db", "data/bot.db", "本 bot 的数据库")
	dry := flag.Bool("dry-run", false, "只报条数，不写本 bot 的数据库")
	flag.Parse()
	if *tpb == "" {
		fmt.Fprintln(os.Stderr, "要用 -tpb 指定 TPB 的 data 目录")
		os.Exit(2)
	}
	dir := *tpb
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		fmt.Fprintln(os.Stderr, "-tpb 要是一个目录：", dir)
		os.Exit(2)
	}
	if _, err := os.Stat(filepath.Join(dir, "contestChannels.json")); err != nil {
		if _, err2 := os.Stat(filepath.Join(dir, "data", "contestChannels.json")); err2 == nil {
			dir = filepath.Join(dir, "data")
		}
	}
	target := *db
	if *dry {
		tmp, err := os.MkdirTemp("", "tpbimport-contest-dry-")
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
	if err := run(dir, target); err != nil {
		fmt.Fprintln(os.Stderr, "导入失败（没有写进去）：", err)
		os.Exit(1)
	}
	if *dry {
		fmt.Println("试运行完成，没有写入。")
		return
	}
	fmt.Println("导入完成。")
}

func run(dir, target string) error {
	st, err := store.Open(target)
	if err != nil {
		return fmt.Errorf("打开数据库失败：%w", err)
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rep, err := contest.ImportTPB(ctx, dir, contest.NewStore(st.DB()))
	if rep != nil {
		fmt.Print(rep)
	}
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
