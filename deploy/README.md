# 部署（VPS）

目录：代码 `/opt/odysseia-bot/src`，程序 `/opt/odysseia-bot/bin/odysseia-bot`，配置和密钥 `/etc/odysseia-bot/`，
数据 `/var/lib/odysseia-bot/`（`bot.db`、各实例的 `<名字>.db`、`tpb-data/`），备份 `/var/backups/odysseia-bot/`。

| 文件 | 装到哪 | 作用 |
| --- | --- | --- |
| `update.sh` | `/usr/local/sbin/odysseia-bot-update` | 更新 bot（拉代码、比对配置、编译、检查、备份、替换、重启） |
| `backup.sh` | `/usr/local/sbin/odysseia-bot-backup` | 定时备份（由 timer 调用） |
| `alert.sh` | `/usr/local/sbin/odysseia-bot-alert` | 往告警 webhook 发消息 |
| `set-alert.sh` | `/usr/local/sbin/odysseia-bot-set-alert` | 填告警 webhook 和心跳网址 |
| `odysseia-bot.service`、`odysseia-bot@.service` | `/etc/systemd/system/` | bot 主程序和其他实例 |
| `odysseia-bot-backup.service`、`.timer` | `/etc/systemd/system/` | 每 6 小时备份 |
| `odysseia-bot-alert@.service` | `/etc/systemd/system/` | 单元失败时告警（OnFailure） |
| `backup.env.example` | `/etc/odysseia-bot/backup.env`（600） | 备份的 age 公钥、rclone 远端 |

**脚本都是先装到 root 所有的位置再用，不直接从 src 里运行。** src 归编译用户，仓库里的东西谁都能通过 PR 改；
root 直接跑 src 里的脚本，就等于把 root 交给了下一个合进 main 的 PR。所以 `deploy/` 下的脚本和单元改了以后，
`odysseia-bot-update` 只会提醒「和已安装的不一样」，要人看过差异再手动 install。

## 一、安装

拉代码和编译用专门的非特权用户 `odysseia-build`，bot 用 `odysseia-bot` 跑，root 只负责 install 新程序、改 `/etc` 下的配置和 restart。

```bash
# 1. 用户和目录
sudo useradd --system --home-dir /var/lib/odysseia-bot --shell /usr/sbin/nologin odysseia-bot
sudo useradd --system --home-dir /var/lib/odysseia-build --create-home --shell /usr/sbin/nologin odysseia-build
sudo chmod 700 /var/lib/odysseia-build
sudo install -d -m 700 -o odysseia-bot -g odysseia-bot /var/lib/odysseia-bot
sudo install -d -m 755 -o root -g root /opt/odysseia-bot /opt/odysseia-bot/bin
sudo install -d -m 750 -o root -g odysseia-bot /etc/odysseia-bot /etc/odysseia-bot/instances
sudo apt install -y git sqlite3      # Go 装到 /usr/local/go（见下面「Go 版本」）

# 2. 代码：src 归编译用户（bin 目录仍归 root）
sudo install -d -m 755 -o odysseia-build -g odysseia-build /opt/odysseia-bot/src
sudo -u odysseia-build git clone <仓库地址> /opt/odysseia-bot/src
#    私有仓库：把只读的部署密钥放到 /var/lib/odysseia-build/.ssh/（700 目录、600 文件，归 odysseia-build），
#    再用 git@github.com:… 地址 clone。

# 3. 配置、systemd 单元、更新脚本
sudo install -m 640 -o root -g odysseia-bot /opt/odysseia-bot/src/config/config.example.yaml /etc/odysseia-bot/config.yaml
sudo nano /etc/odysseia-bot/config.yaml   # 换成自己服务器的 ID
sudo install -m 600 -o root -g root /dev/null /etc/odysseia-bot/env   # 其他密钥（可以先空着）
sudo install -m 644 -o root -g root /opt/odysseia-bot/src/deploy/odysseia-bot.service /opt/odysseia-bot/src/deploy/odysseia-bot@.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable odysseia-bot
sudo install -m 755 -o root -g root /opt/odysseia-bot/src/deploy/update.sh /usr/local/sbin/odysseia-bot-update

# 4. token（单元装好后再填，才会写成 systemd 凭据；这时还没有程序，提示「bot 没起来」是正常的）
sudo /opt/odysseia-bot/src/deploy/set-token.sh

# 5. 第一次编译、检查配置并启动
sudo odysseia-bot-update
```

其他实例（比如单独的归档 bot，示例见 `config/archive.example.yaml`）：配置放 `/etc/odysseia-bot/instances/<名字>.yaml`，
token 用 `sudo deploy/set-token.sh <名字>` 填，`sudo systemctl enable --now odysseia-bot@<名字>`，数据库是 `/var/lib/odysseia-bot/<名字>.db`。

Go 版本：`go.mod` 写了 `toolchain`。`/usr/local/go` 低于这个版本时，编译用户第一次编译会自动下载对应版本
到 `/var/lib/odysseia-build/go`（要能访问 proxy.golang.org）。也可以直接把 `/usr/local/go` 升上去。
更新时脚本会打印 `go version`，新程序的版本用 `odysseia-bot -version` 看（提交号 + Go 版本）。

## 二、更新

```bash
sudo odysseia-bot-update              # 更新到 main
sudo odysseia-bot-update --sync-config  # 线上配置和仓库不一致时，用仓库的覆盖（旧的另存 .bak-时间）
```

**配置比对**（可选）：如果你把线上配置也放进自己的 git 仓库，放在 `private/config/` 下：`/etc/odysseia-bot/config.yaml` 对应
`private/config/config.yaml`，`/etc/odysseia-bot/instances/<名字>.yaml` 对应 `private/config/<名字>.main.yaml`
（比如 archive ↔ `archive.main.yaml`）。不一致时脚本打印 diff（`-` 是线上，`+` 是仓库）并停下，什么都不改。
线上有意不同的地方，先提交进仓库的配置文件，再用 `--sync-config` 更新。
仓库里没有 `private/config/` 时不做比对，配置以 `/etc/odysseia-bot/` 下的为准，`--sync-config` 没有效果；
新程序照样会对线上配置跑 `-check`，没过就不替换。

更新前会把所有 `*.db` 用 `sqlite3 .backup` 备份到 `/var/backups/odysseia-bot/`（目录 700、文件 600），
备份失败就中止更新。这些备份没有加密，每个库只留最近 3 份；更早的用第四节加密的定时备份。

## 三、告警和心跳

- bot 每次连上 Discord，在配了 `bot_monitor` 的服务器的 BOT监控室 发一条上线消息，带实例名和版本号。
- 环境变量 `HEARTBEAT_URL`（可选，比如 healthchecks.io 的 ping 网址）：网关连着时每 5 分钟 GET 一次。
  在 healthchecks.io 上把周期设 5 分钟、宽限 10 分钟，超时它会通知你（邮件、Discord 等在它那边设）。
- 网关连续断开 10 分钟，bot 自己退出，由 systemd 拉起。
- bot 每次非正常退出（`ExecStopPost`），以及 10 分钟内起不来 5 次被 systemd 停下（`OnFailure`），都往告警 webhook 发消息。
  备份失败也走同一个 webhook。
- webhook 发不出去会重试几次；还不行就改走备用通道 `ALERT_FALLBACK_URL`（可选）。在 healthchecks.io 另建一个检查
  （不要和心跳共用，周期设到最长），把它的 ping 网址填进来，由它发邮件。

bot token 走 systemd 凭据（`LoadCredential=`）：token 不在进程初始环境里，`/proc/<pid>/environ` 读不到。
凭据文件（`/etc/odysseia-bot/discord_token`、实例的 `instances/<名字>.token`）不存在时单元起不来，用 `set-token.sh` 填。

```bash
cd /opt/odysseia-bot/src/deploy
sudo install -m 755 -o root -g root alert.sh /usr/local/sbin/odysseia-bot-alert
sudo install -m 755 -o root -g root set-alert.sh /usr/local/sbin/odysseia-bot-set-alert
sudo install -m 644 -o root -g root odysseia-bot.service odysseia-bot@.service odysseia-bot-alert@.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl restart odysseia-bot && sleep 10 && systemctl is-active odysseia-bot   # 实例：sudo systemctl restart odysseia-bot@archive
sudo odysseia-bot-set-alert   # 粘贴告警 webhook 网址（建一个只有管理看得到的频道的 webhook）、备用网址和心跳网址，会发一条测试消息
```

webhook 网址和备用网址只存在 `/etc/odysseia-bot/alert.env`（root，600），bot 进程拿不到。

## 四、定时备份

每 6 小时把 `/var/lib/odysseia-bot` 下所有 `*.db` 用 `sqlite3 .backup` 做快照（bot 运行中也一致，并做 `integrity_check`），
`tpb-data/` 有变化才重新打包；用 age 公钥加密后放 `/var/backups/odysseia-bot/auto/`（本地留 7 天），
配了 rclone 远端就推到异地（远端留 30 天）。没配远端只留本地，并告警一次。失败走告警 webhook。

```bash
# 1. 装工具
sudo apt install -y sqlite3 age rclone

# 2. 在自己电脑上（不是 VPS）生成 age 密钥，私钥自己保管好（丢了备份就解不开）：
#      age-keygen -o odysseia-backup.key      输出里的 Public key（age1 开头）填到下一步

# 3. 配置
cd /opt/odysseia-bot/src/deploy
sudo install -m 600 -o root -g root backup.env.example /etc/odysseia-bot/backup.env
sudo nano /etc/odysseia-bot/backup.env     # 填 BACKUP_AGE_RECIPIENT；有异地就填 BACKUP_RCLONE_REMOTE
#    异地（可选）：sudo rclone config 建一个远端（比如 Cloudflare R2 的私有桶，只给这个桶的读写权限），
#    远端写成「远端名:桶/目录」。

# 4. 装脚本和定时器
sudo install -m 755 -o root -g root backup.sh /usr/local/sbin/odysseia-bot-backup
sudo install -m 644 -o root -g root odysseia-bot-backup.service odysseia-bot-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now odysseia-bot-backup.timer

# 5. 马上跑一次看结果
sudo systemctl start odysseia-bot-backup && sudo journalctl -u odysseia-bot-backup -n 20 --no-pager -o cat
systemctl list-timers odysseia-bot-backup.timer --no-pager
```

**恢复演练（建议每月一次）**：把一份备份拷回自己电脑，

```bash
mkdir restore && age -d -i odysseia-backup.key odysseia-db-*.tar.age | tar -x -C restore
sqlite3 restore/bot.db 'PRAGMA integrity_check; SELECT count(*) FROM oplog; SELECT max(ts) FROM oplog;'
```

真要恢复时：先 `sudo systemctl stop odysseia-bot`，把解出来的 `bot.db` 放回 `/var/lib/odysseia-bot/`
（`chown odysseia-bot:odysseia-bot`、`chmod 600`，删掉旧的 `bot.db-wal`、`bot.db-shm`），再启动。

## 五、其他脚本

`set-token.sh`、`set-secret.sh`、`set-summary-secret.sh`（频道总结的加密钥匙，跑一次即可）、`set-summary-key.sh`、`auth.sh`、`botctl.sh` 仍按各自开头的说明用。它们也是 root 运行的，
用之前确认 src 里的这几个文件没有被改过（`sudo -u odysseia-build git -C /opt/odysseia-bot/src log -3 -- deploy/`），
或者像上面一样先 install 到 `/usr/local/sbin/` 再用。
