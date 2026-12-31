#!/usr/bin/env bash
# 填告警 webhook（备份失败、bot 异常退出时发消息）、备用网址和外部心跳网址（healthchecks.io 之类）。
# 在自己电脑上运行：  ssh -t odysseia-bot sudo /usr/local/sbin/odysseia-bot-set-alert
# 粘贴时不显示；直接回车＝这一项不改。
#   ALERT_WEBHOOK_URL → /etc/odysseia-bot/alert.env（只给告警脚本用，bot 进程拿不到）
#   ALERT_FALLBACK_URL → 同一个文件（webhook 发不出去时改走这里，healthchecks.io 单独一个检查）
#   HEARTBEAT_URL     → /etc/odysseia-bot/env（bot 每 5 分钟 GET 一次），写入后重启 bot
set -euo pipefail
[ "$(id -u)" -eq 0 ] || { echo "要用 sudo 运行"; exit 1; }

put() { # put 文件 变量名 值
  local f="$1" k="$2" v="$3" tmp
  touch "$f"
  tmp="$(mktemp)"
  grep -v "^$k=" "$f" > "$tmp" || true
  printf '%s=%s\n' "$k" "$v" >> "$tmp"
  install -m 600 -o root -g root "$tmp" "$f"
  rm -f "$tmp"
}

read -rsp "告警 webhook 网址（Discord 频道 → 整合 → Webhook → 复制网址；回车跳过）：" w; echo
w="$(printf '%s' "$w" | tr -d '[:space:]')"
if [ -n "$w" ]; then
  case "$w" in https://*) ;; *) echo "要以 https:// 开头，没有写入"; exit 1 ;; esac
  put /etc/odysseia-bot/alert.env ALERT_WEBHOOK_URL "$w"
  echo "告警 webhook 已写入。发一条测试："
  /usr/local/sbin/odysseia-bot-alert --msg "✅ odysseia-bot 告警测试（set-alert.sh）" "test-$(date +%s)" && echo "已发送，去频道里看看。"
fi
unset w

read -rsp "备用告警网址（healthchecks.io 另建一个检查，不要和心跳共用；回车跳过）：" b; echo
b="$(printf '%s' "$b" | tr -d '[:space:]')"
if [ -n "$b" ]; then
  case "$b" in https://*) ;; *) echo "要以 https:// 开头，没有写入"; exit 1 ;; esac
  put /etc/odysseia-bot/alert.env ALERT_FALLBACK_URL "$b"
  echo "备用告警网址已写入。"
fi
unset b

read -rsp "外部心跳网址（比如 https://hc-ping.com/xxxx；回车跳过）：" h; echo
h="$(printf '%s' "$h" | tr -d '[:space:]')"
if [ -n "$h" ]; then
  case "$h" in https://*) ;; *) echo "要以 https:// 开头，没有写入"; exit 1 ;; esac
  put /etc/odysseia-bot/env HEARTBEAT_URL "$h"
  systemctl restart odysseia-bot
  echo "心跳网址已写入，bot 已重启。"
fi
unset h
