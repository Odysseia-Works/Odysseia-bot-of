#!/usr/bin/env bash
# 定时备份 bot 数据（体检 H1）。由 odysseia-bot-backup.timer 每 6 小时跑一次，失败由 OnFailure 发告警。
#
# 备份什么：/var/lib/odysseia-bot 下所有 *.db（用 sqlite3 .backup，bot 运行中也是一致的快照，并做 integrity_check），
#           以及 tpb-data 目录（TPB 旧数据，基本不变：内容有变化才重新打包，最新一份一直保留）。
# 放在哪：  /var/backups/odysseia-bot/auto（root，700；文件 600），用 age 加密（公钥 BACKUP_AGE_RECIPIENT），本地留 7 天。
#           没配公钥时先留未加密的本地备份（并告警一次），不推异地。
# 异地：    配了 BACKUP_RCLONE_REMOTE 就用 rclone 推过去（只推加密后的文件），远端留 BACKUP_REMOTE_KEEP_DAYS 天（默认 30）；
#           设 0 时远端不删（推到开了对象锁定的冷备份桶，密钥没有删除权限，由桶的生命周期规则清理）。
#           没配远端时只留本地，并告警一次。
#
# 配置：/etc/odysseia-bot/backup.env（root 所有，600），例子见 deploy/backup.env.example。
# 安装：见 deploy/README.md「定时备份」。手动跑一次：sudo systemctl start odysseia-bot-backup && journalctl -u odysseia-bot-backup -n 30
# 恢复：age -d -i 私钥文件 文件.tar.age | tar -x -C 某个空目录   （私钥不放在 VPS 上）
set -euo pipefail
umask 077

[ -r /etc/odysseia-bot/backup.env ] && . /etc/odysseia-bot/backup.env
DATA="${BACKUP_DATA_DIR:-/var/lib/odysseia-bot}"
DEST="${BACKUP_DIR:-/var/backups/odysseia-bot/auto}"
RUNUSER="${BACKUP_DB_USER:-odysseia-bot}"
KEEP_DAYS="${BACKUP_KEEP_DAYS:-7}"
REMOTE="${BACKUP_RCLONE_REMOTE:-}"
REMOTE_KEEP_DAYS="${BACKUP_REMOTE_KEEP_DAYS:-30}"
RECIPIENT="${BACKUP_AGE_RECIPIENT:-}"
ALERT=/usr/local/sbin/odysseia-bot-alert

alert() { [ -x "$ALERT" ] && "$ALERT" --msg "$1" "${2:-backup}" || true; }

[ "$(id -u)" -eq 0 ] || { echo "要用 root 运行"; exit 1; }
for cmd in sqlite3 tar; do
  command -v "$cmd" >/dev/null || { echo "缺少命令 $cmd（apt install sqlite3）"; exit 1; }
done
if [ -n "$RECIPIENT" ] && ! command -v age >/dev/null; then
  echo "配置了 BACKUP_AGE_RECIPIENT 但没装 age（apt install age）"; exit 1
fi
# 加密：配了公钥就用 age；没配就只在本机留未加密的（目录 700、文件 600），不推异地，并告警一次。
seal() { # seal 输出文件：标准输入 → 加密（或原样）写到文件
  if [ -n "$RECIPIENT" ]; then age -r "$RECIPIENT" -o "$1"; else cat > "$1"; fi
}
ext=""; [ -n "$RECIPIENT" ] && ext=".age"

install -d -m 700 -o root -g root "$(dirname "$DEST")" "$DEST"
ts=$(date +%Y%m%d-%H%M%S)
host=$(hostname -s 2>/dev/null || echo vps)

# 临时目录放在 bot 数据目录里，归 bot 用户：sqlite3 用 bot 的身份打开库，
# 避免 root 打开 WAL 库时留下 root 所有的 -wal/-shm 文件让 bot 打不开。
work="$DATA/.backup-work"
runuser -u "$RUNUSER" -- mkdir -p -m 700 "$work"
stage=$(mktemp -d "$DEST/.stage.XXXXXX")
cleanup() { rm -rf "$stage"; rm -f "$work"/*.db; }
trap cleanup EXIT

n=0
for db in "$DATA"/*.db; do
  [ -e "$db" ] || continue
  name=$(basename "$db")
  rm -f "$work/$name"
  runuser -u "$RUNUSER" -- sqlite3 "$db" ".backup '$work/$name'"
  ok=$(runuser -u "$RUNUSER" -- sqlite3 "$work/$name" 'PRAGMA integrity_check;' | head -1)
  if [ "$ok" != "ok" ]; then
    echo "$name 备份后 integrity_check 不通过：$ok"
    exit 1
  fi
  mv "$work/$name" "$stage/$name"
  chown root:root "$stage/$name"
  n=$((n + 1))
done
[ "$n" -gt 0 ] || { echo "$DATA 下没有找到 *.db"; exit 1; }

out="$DEST/odysseia-db-$host-$ts.tar$ext"
tar -C "$stage" -cf - . | seal "$out.part"
mv "$out.part" "$out"
echo "数据库备份：$out（$n 个库，$(du -h "$out" | cut -f1)）"
new_files=("$out")

# tpb-data：内容有变化才重新打包
if [ -d "$DATA/tpb-data" ]; then
  fp=$(cd "$DATA" && find tpb-data -printf '%p %s %T@\n' | sort | sha256sum | cut -c1-16)
  if ! ls "$DEST"/odysseia-tpb-data-*-"$fp".tar.gz"$ext" >/dev/null 2>&1; then
    tout="$DEST/odysseia-tpb-data-$ts-$fp.tar.gz$ext"
    tar -C "$DATA" -czf - tpb-data | seal "$tout.part"
    mv "$tout.part" "$tout"
    echo "tpb-data 有变化，已打包：$tout（$(du -h "$tout" | cut -f1)）"
    new_files+=("$tout")
  fi
fi

# 本地只留 KEEP_DAYS 天的数据库备份；tpb-data 只留最新一份
find "$DEST" -maxdepth 1 -name 'odysseia-db-*.tar*' -mtime +"$KEEP_DAYS" -delete
{ ls -1t "$DEST"/odysseia-tpb-data-*.tar.gz* 2>/dev/null || true; } | tail -n +2 | xargs -r rm -f

if [ -z "$RECIPIENT" ]; then
  flag="$DEST/.warned-no-key"
  if [ ! -e "$flag" ]; then
    alert "⚠️ **$host：bot 备份没有加密、也不会推异地**（没有配置 BACKUP_AGE_RECIPIENT）。请生成 age 密钥并填公钥。此提醒只发一次。" backup-no-key
    touch "$flag"
  fi
  echo "没有配置 age 公钥（BACKUP_AGE_RECIPIENT）：只在本机留未加密备份，不推异地"
  exit 0
fi

# 异地
if [ -z "$REMOTE" ]; then
  flag="$DEST/.warned-no-remote"
  if [ ! -e "$flag" ]; then
    alert "⚠️ **$host：bot 数据只备份在本机**（没有配置 BACKUP_RCLONE_REMOTE）。硬盘坏了会全丢，请配置异地备份。此提醒只发一次。" backup-no-remote
    touch "$flag"
  fi
  echo "没有配置异地（BACKUP_RCLONE_REMOTE），只留本地"
  exit 0
fi
command -v rclone >/dev/null || { echo "配置了 BACKUP_RCLONE_REMOTE 但没装 rclone"; exit 1; }
# 最新一份 tpb-data 每次都交给 rclone（远端已有同样的文件会跳过），这样后配的远端也能补上
latest_tpb=$({ ls -1t "$DEST"/odysseia-tpb-data-*.tar.gz.age 2>/dev/null || true; } | head -1)
[ -n "$latest_tpb" ] && new_files+=("$latest_tpb")
for f in $(printf '%s\n' "${new_files[@]}" | sort -u); do
  rclone copy --no-traverse "$f" "$REMOTE"
done
# BACKUP_REMOTE_KEEP_DAYS=0：远端不删（冷备份桶开了对象锁定、密钥没有删除权限，过期由桶的生命周期规则清理）
if [ "$REMOTE_KEEP_DAYS" = 0 ]; then
  echo "已推到异地 $REMOTE（远端由桶的生命周期规则清理）"
  exit 0
fi
rclone delete --min-age "${REMOTE_KEEP_DAYS}d" --include 'odysseia-db-*.tar.age' "$REMOTE"
# 远端的 tpb-data 只留最新一份（文件名带时间，按名字排序）
{ rclone lsf --include 'odysseia-tpb-data-*.tar.gz.age' "$REMOTE" || true; } | sort | head -n -1 | while read -r old; do
  rclone deletefile "$REMOTE/$old"
done
echo "已推到异地 $REMOTE（远端留 $REMOTE_KEEP_DAYS 天）"
