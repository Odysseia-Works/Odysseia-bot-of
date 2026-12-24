// odysseia-bot：Discord 社区服务器的管理 bot。
//
// 环境变量：
//
//	DISCORD_TOKEN   bot token（必填）。systemd 下优先从 LoadCredential 的 discord_token 读（$CREDENTIALS_DIRECTORY/discord_token），
//	                这样 token 不在进程初始环境里，/proc/<pid>/environ 读不到；没有才读环境变量。
//	BOT_CONFIG      配置文件路径，默认 config/config.yaml
//	BOT_DB          数据库路径，默认 data/bot.db
//	BOT_LOCK_DIR    模块锁目录（同一台机器上多个进程共用），默认数据库所在目录下的 locks
//	LOG_LEVEL       debug / info（默认）
//	DISCORD_CLIENT_SECRET  应用的 Client Secret（可选）。有了它 bot 才能按能力表设置指令的可见范围。
//	HEARTBEAT_URL   外部心跳网址（可选，healthchecks.io 风格）。网关连着时每 5 分钟 GET 一次。
//
// 授权（让指令只对能用的身份组可见）：
//
//	odysseia-bot -auth-url            打印授权链接
//	odysseia-bot -auth-code '网址'     把授权后浏览器地址栏的网址交给 bot
//
// 从 TPB 导入数据（离线，先停 bot 或在 bot 没启动时做；可以重复执行）：
//
//	odysseia-bot -import-tpb-punish <TPB 的 data/punishment.sqlite> [-dry-run]
//	（同时导入中层配置：punishment_settings 的 discipline_allowed_roles、discipline_limits，/中层配置 改过的不覆盖）
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/bot"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/cmdperm"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/config"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/modules/punish"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/store"
	"github.com/Odysseia-Works/Odysseia-bot-of/internal/tpbimport"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// credential 读一个密钥：先看 systemd 的凭据目录（LoadCredential=名字:文件），没有再读环境变量 envKey。
func credential(name, envKey string) string {
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			if v := strings.TrimSpace(string(b)); v != "" {
				return v
			}
		}
	}
	return strings.TrimSpace(os.Getenv(envKey))
}

func main() {
	check := flag.Bool("check", false, "只检查配置文件，不连 Discord")
	version := flag.Bool("version", false, "打印编译时的 git 提交和 Go 版本")
	authURL := flag.Bool("auth-url", false, "打印指令可见范围的授权链接")
	authCode := flag.String("auth-code", "", "授权后浏览器地址栏里的整个网址（或其中的 code）；写 - 表示从标准输入读，不留在命令行里")
	importPunish := flag.String("import-tpb-punish", "", "把 TPB 的 punishment.sqlite 里的处罚记录导进本库（离线，不连 Discord，可重复执行）")
	dryRun := flag.Bool("dry-run", false, "配合 -import-tpb-punish：只统计，不写数据库")
	resyncReason := flag.Int64("resync-reason", 0, "把这条处罚（连同同一次操作、理由相同的几条）记下的公示和留痕消息换成记录里现在的理由，不改记录（补记旧消息后用）")
	flag.Parse()
	if *version {
		fmt.Println(bot.Version())
		return
	}

	level := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	cfgPath := env("BOT_CONFIG", "config/config.yaml")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := refusePlaceholderIDs(cfgPath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	mods, err := modules.Select(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	// 能力表给了会删消息的动作，却没写要几位别的管理同意：多半是漏写，提醒但不拦启动
	for _, w := range cfg.EscalateGaps() {
		log.Warn("⚠️ 配置提醒：" + w)
	}
	if *check {
		fmt.Println("配置文件没有问题。")
		return
	}

	if *importPunish != "" {
		os.Exit(runImportPunish(cfg, *importPunish, *dryRun))
	}

	token := credential("discord_token", "DISCORD_TOKEN")
	if token == "" {
		fmt.Fprintln(os.Stderr, "没有设置 DISCORD_TOKEN（或 systemd 凭据 discord_token）")
		os.Exit(2)
	}
	os.Unsetenv("DISCORD_TOKEN") // 读完就从环境里去掉，子进程拿不到
	secret := os.Getenv("DISCORD_CLIENT_SECRET")
	os.Unsetenv("DISCORD_CLIENT_SECRET")
	heartbeatURL := os.Getenv("HEARTBEAT_URL") // 网址里带检查 ID，也不留给子进程
	os.Unsetenv("HEARTBEAT_URL")

	dbPath := env("BOT_DB", "data/bot.db")
	_ = os.MkdirAll(filepath.Dir(dbPath), 0o700)
	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开数据库失败：", err)
		os.Exit(1)
	}
	defer st.Close()

	oauth := &cmdperm.OAuth{ClientID: cmdperm.AppIDFromToken(token), Secret: secret, Redirect: strings.TrimSpace(os.Getenv("DISCORD_OAUTH_REDIRECT_URI")), KV: st}
	if *authURL {
		fmt.Println("用服务器管理员的账号（服主）打开这个链接，点授权：")
		gid := ""
		if g := cfg.PrimaryGuild(); g != nil {
			gid = g.ID
		}
		fmt.Println(oauth.AuthURL(gid))
		fmt.Println()
		fmt.Println("授权后浏览器会跳到一个打不开的 localhost 网址，这是正常的。把地址栏里的整个网址复制下来备用。")
		return
	}
	if *authCode != "" {
		if secret == "" {
			fmt.Fprintln(os.Stderr, "没有设置 DISCORD_CLIENT_SECRET")
			os.Exit(2)
		}
		code := *authCode
		if code == "-" {
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			code = strings.TrimSpace(line)
		}
		if code == "" {
			fmt.Fprintln(os.Stderr, "没有读到网址")
			os.Exit(2)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := oauth.Exchange(ctx, code); err != nil {
			fmt.Fprintln(os.Stderr, "授权失败：", err)
			os.Exit(1)
		}
		fmt.Println("授权成功。重启 bot（sudo systemctl restart odysseia-bot）后会自动设置指令的可见范围。")
		return
	}

	if *resyncReason > 0 {
		s, err := discordgo.New("Bot " + token)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		res, err := punish.ResyncReason(ctx, core.NewRuntime(s, cfg, st, log), *resyncReason)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(res)
		return
	}

	instance := cfg.Instance
	if instance == "" {
		instance = "default"
	}
	locks, err := modules.Acquire(env("BOT_LOCK_DIR", filepath.Join(filepath.Dir(dbPath), "locks")), instance, mods)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer locks.Release()

	s, err := discordgo.New("Bot " + token)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	rt := core.NewRuntime(s, cfg, st, log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Info("本进程负责的模块", "instance", instance, "count", len(mods))
	b := bot.New(rt, mods...)
	b.Perms = oauth
	b.HeartbeatURL = heartbeatURL
	if err := b.Run(ctx); err != nil {
		log.Error("bot 退出", "err", err)
		os.Exit(1)
	}
	log.Info("已退出")
}

// runImportPunish 导入 TPB 的处罚记录，返回进程退出码。不需要 token。
func runImportPunish(cfg *config.Config, path string, dryRun bool) int {
	if _, err := os.Stat(path); err != nil {
		fmt.Fprintln(os.Stderr, "找不到 TPB 的数据库：", err)
		return 2
	}
	dbPath := env("BOT_DB", "data/bot.db")
	_ = os.MkdirAll(filepath.Dir(dbPath), 0o700)
	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开数据库失败：", err)
		return 1
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := tpbimport.ImportPunishments(ctx, st.DB(), path, dryRun)
	if err != nil {
		fmt.Fprintln(os.Stderr, "导入失败，数据库没有改动：", err)
		return 1
	}
	if dryRun {
		fmt.Println("（试运行，没有写数据库）")
	}
	fmt.Print(res)
	for gid := range res.Guilds {
		if cfg.Guild(gid) == nil {
			fmt.Printf("注意：服务器 %s 不在配置文件的 guilds 里，它的记录能查到，但警告到期时 bot 摘不了那边的身份组。\n", gid)
		}
	}
	mres, err := tpbimport.ImportMidTier(ctx, st.DB(), path, dryRun)
	if err != nil {
		fmt.Fprintln(os.Stderr, "导入中层配置失败（处罚记录已经导好）：", err)
		return 1
	}
	fmt.Print(mres)
	return 0
}

// snowflakeLike 匹配配置里 17～19 位的数字（Discord ID）。
var snowflakeLike = regexp.MustCompile(`\b\d{17,19}\b`)

// refusePlaceholderIDs 防止拿示例配置当线上配置跑：配置里一半以上的 ID 是占位 ID（含连续 6 个 0）
// 就拒绝启动（-check 也不过）。线上配置里个别还没定的占位不算。
// 只检查示例配置时设 BOT_ALLOW_PLACEHOLDER_IDS=1（make check 和 CI 会设）。
func refusePlaceholderIDs(path string) error {
	if os.Getenv("BOT_ALLOW_PLACEHOLDER_IDS") == "1" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	total, fake := 0, 0
	for _, m := range snowflakeLike.FindAll(raw, -1) {
		total++
		if strings.Contains(string(m), "000000") {
			fake++
		}
	}
	if fake > 0 && fake*2 >= total {
		return fmt.Errorf("%s 里 %d 个 ID 中有 %d 个是占位 ID（含连续 6 个 0），像是示例配置，拒绝使用。请换成自己服务器的 ID；只想检查示例配置时设 BOT_ALLOW_PLACEHOLDER_IDS=1", path, total, fake)
	}
	return nil
}
