#!/usr/bin/env bash
# 在 VPS 上更新 bot：拉最新代码 → 比对配置 → 编译 → 检查配置 → 备份数据库 → 替换程序 → 重启。失败会自动换回旧程序。
#
# 安装（一次；这个脚本以后改了也要人看过再重新 install，见 deploy/README.md）：
#   sudo install -m 755 -o root -g root /opt/odysseia-bot/src/deploy/update.sh /usr/local/sbin/odysseia-bot-update
# 用法：
#   sudo odysseia-bot-update [--sync-config] [分支，默认 main]
#   --sync-config  仓库里的配置和 /etc 下的不一样时，用仓库的覆盖（旧的另存为 .bak-时间）。不加就只打印差异并停下。
#
# 权限划分：拉代码、编译都用非特权用户 odysseia-build（src 目录归它）；新程序的 -check 用 odysseia-bot 跑；
# root 只做 install 新程序、改 /etc 下的配置（要加 --sync-config）、备份数据库和 systemctl restart。
set -euo pipefail

SYNC_CONFIG=0
BRANCH=main
for arg in "$@"; do
  case "$arg" in
    --sync-config) SYNC_CONFIG=1 ;;
    -*) echo "不认识的参数：$arg"; exit 2 ;;
    *) BRANCH="$arg" ;;
  esac
done

SRC=/opt/odysseia-bot/src
BIN=/opt/odysseia-bot/bin/odysseia-bot
BUILDER=odysseia-build
BUILD_HOME=/var/lib/odysseia-build
RUNUSER=odysseia-bot
ETC=/etc/odysseia-bot
DATA=/var/lib/odysseia-bot
BACKUPS=/var/backups/odysseia-bot
GO=/usr/local/go/bin/go

[ "$(id -u)" -eq 0 ] || { echo "要用 sudo 运行"; exit 1; }
# 不要直接从 src 里运行：src 归编译用户，里面的脚本谁都能通过 PR 改，root 跑它就等于把 root 交出去。
case "$(readlink -f "$0")" in
  "$SRC"/*) echo "请运行已安装的 /usr/local/sbin/odysseia-bot-update（见 deploy/README.md 的安装步骤）"; exit 1 ;;
esac
id "$BUILDER" >/dev/null 2>&1 || { echo "没有编译用户 $BUILDER，先按 deploy/README.md 的安装步骤建好"; exit 1; }
[ "$(stat -c %U "$SRC")" = "$BUILDER" ] || { echo "$SRC 不归 $BUILDER 所有，先按 deploy/README.md 的安装步骤处理"; exit 1; }

# 以编译用户身份跑命令（环境只给编译要用的）
as_builder() {
  runuser -u "$BUILDER" -- env -i PATH=/usr/local/go/bin:/usr/bin:/bin HOME="$BUILD_HOME" \
    GOCACHE="$BUILD_HOME/.cache/go-build" GOPATH="$BUILD_HOME/go" GOTOOLCHAIN=auto "$@"
}

cd /
as_builder git -C "$SRC" fetch --quiet origin "$BRANCH"
as_builder git -C "$SRC" checkout --quiet -B "$BRANCH" "origin/$BRANCH"
echo "版本：$(as_builder git -C "$SRC" log -1 --format='%h %s')"

# ---- 配置比对：线上配置要跟着 git 走 ----
# 可选：线上配置也放进仓库的 private/config/ 下，更新时比对：
# 主配置 ↔ private/config/config.yaml；实例 /etc/odysseia-bot/instances/<名字>.yaml ↔ private/config/<名字>.main.yaml
# 没有 private/config/ 时跳过比对（config/ 下只有示例，和线上本来就不一样），只做下面的 -check。
CONF="$SRC/private/config"
ts=$(date +%Y%m%d-%H%M%S)
drift=0
synced=()   # 这次被覆盖的线上配置；后面检查没过就换回去
compare() { # compare 仓库文件 线上文件
  local repo="$1" live="$2"
  if [ ! -f "$repo" ]; then
    echo "⚠️ 仓库里没有 ${repo#"$SRC"/}，$live 不做比对"
    return
  fi
  if [ ! -f "$live" ] || ! cmp -s "$repo" "$live"; then
    if [ "$SYNC_CONFIG" -eq 1 ]; then
      if [ -f "$live" ]; then
        cp -p "$live" "$live.bak-$ts"
        cat "$repo" > "$live"          # 用 cat 覆盖，保留原文件的属主和权限
        synced+=("$live")
      else
        install -m 640 -o root -g "$RUNUSER" "$repo" "$live"
      fi
      echo "已用 ${repo#"$SRC"/} 覆盖 $live（旧的在 $live.bak-$ts）"
    else
      echo "===== $live 和仓库的 ${repo#"$SRC"/} 不一样 ====="
      diff -u "$live" "$repo" || true
      drift=1
    fi
  fi
}
if [ -d "$CONF" ]; then
  compare "$CONF/config.yaml" "$ETC/config.yaml"
  for c in "$ETC"/instances/*.yaml; do
    [ -e "$c" ] || continue
    name=$(basename "$c" .yaml)
    compare "$CONF/$name.main.yaml" "$c"
  done
else
  echo "⚠️ 仓库里没有 private/config/，不比对线上配置；配置以 $ETC 下的为准，照样会用新程序 -check。"
  if [ "$SYNC_CONFIG" -eq 1 ]; then echo "⚠️ --sync-config 没有效果：没有可以拿来覆盖的真实配置。"; fi
fi
if [ "$drift" -eq 1 ]; then
  echo
  echo "线上配置和仓库不一致，已停下（上面是差异：- 是线上，+ 是仓库）。"
  echo "要用仓库的覆盖：sudo odysseia-bot-update --sync-config $BRANCH"
  echo "线上有意不同的地方，请先提交进仓库的配置文件。"
  exit 1
fi
# systemd 单元和部署脚本只提醒，不自动换（要人看过再装）
for pair in "deploy/odysseia-bot.service:/etc/systemd/system/odysseia-bot.service" \
            "deploy/odysseia-bot@.service:/etc/systemd/system/odysseia-bot@.service" \
            "deploy/update.sh:/usr/local/sbin/odysseia-bot-update" \
            "deploy/backup.sh:/usr/local/sbin/odysseia-bot-backup" \
            "deploy/alert.sh:/usr/local/sbin/odysseia-bot-alert"; do
  r="$SRC/${pair%%:*}"; l="${pair#*:}"
  if [ -f "$r" ] && [ -f "$l" ] && ! cmp -s "$r" "$l"; then
    echo "提醒：仓库的 ${pair%%:*} 和已安装的 $l 不一样，看过差异后按 deploy/README.md 手动安装。"
  fi
done

# ---- 编译（编译用户）----
out="$BUILD_HOME/out"
as_builder mkdir -p "$out"
as_builder sh -c "cd '$SRC' && go version && CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' -o '$out/odysseia-bot' ./cmd/odysseia-bot"
install -m 755 -o root -g root "$out/odysseia-bot" "$BIN.new"
echo "新程序：$(runuser -u "$RUNUSER" -- "$BIN.new" -version 2>/dev/null || echo 未知)"

# ---- 检查配置（odysseia-bot 用户，不用 root 跑新程序）----
check() { runuser -u "$RUNUSER" -- env -i BOT_CONFIG="$1" "$BIN.new" -check; }
check_failed() {
  echo "新程序检查 $1 没通过，中止更新（程序没有替换）"
  for f in "${synced[@]}"; do
    cat "$f.bak-$ts" > "$f" && echo "已把 $f 换回原来的"
  done
  rm -f "$BIN.new"
  exit 1
}
check "$ETC/config.yaml" || check_failed "$ETC/config.yaml"
for c in "$ETC"/instances/*.yaml; do
  [ -e "$c" ] || continue
  echo "检查实例配置 $c"
  check "$c" || check_failed "$c"
done

# ---- 备份数据库（失败就中止，不再退回 cp；目录 700、文件 600）----
# sqlite3 用 odysseia-bot 身份跑（root 打开 WAL 库可能留下 root 所有的 -wal/-shm，bot 就打不开了），
# 先备份到 bot 数据目录里的临时目录，再由 root 挪进 700 的备份目录。
umask 077
install -d -m 700 -o root -g root "$BACKUPS"
chmod 700 "$BACKUPS"
find "$BACKUPS" -maxdepth 1 -type f -name '*.db' -exec chmod 600 {} +   # 以前的备份可能是 644
work="$DATA/.backup-work"
runuser -u "$RUNUSER" -- mkdir -p -m 700 "$work"
for db in "$DATA"/*.db; do
  [ -e "$db" ] || continue
  name=$(basename "$db" .db)
  rm -f "$work/$name.db"
  if ! runuser -u "$RUNUSER" -- sqlite3 "$db" ".backup '$work/$name.db'"; then
    echo "备份 $db 失败，中止更新（程序没有替换）"
    rm -f "$BIN.new" "$work/$name.db"
    exit 1
  fi
  install -m 600 -o root -g root "$work/$name.db" "$BACKUPS/$name-$ts.db"
  rm -f "$work/$name.db"
done
# 部署前的备份没有加密，只留最近 3 份（每个库分开算）；定时备份另见 odysseia-bot-backup.timer
for db in "$DATA"/*.db; do
  [ -e "$db" ] || continue
  name=$(basename "$db" .db)
  { ls -1t "$BACKUPS/$name"-[0-9]*.db 2>/dev/null || true; } | tail -n +4 | xargs -r rm -f
done

# ---- 替换程序、重启 ----
[ -f "$BIN" ] && cp -p "$BIN" "$BIN.prev"
mv "$BIN.new" "$BIN"
systemctl restart odysseia-bot
sleep 8
if ! systemctl is-active --quiet odysseia-bot; then
  echo "新版本没跑起来，换回旧版本"
  journalctl -u odysseia-bot -n 30 --no-pager || true
  [ -f "$BIN.prev" ] && mv "$BIN.prev" "$BIN" && systemctl restart odysseia-bot
  exit 1
fi
# 正在跑的其他实例也换上新程序
for u in $(systemctl list-units 'odysseia-bot@*' --state=active --plain --no-legend | awk '{print $1}'); do
  systemctl restart "$u"
  sleep 5
  systemctl is-active --quiet "$u" && echo "$u 已重启" || { echo "$u 没跑起来："; journalctl -u "$u" -n 20 --no-pager || true; }
done
echo "更新完成。"
