#!/usr/bin/env bash
# 往告警 webhook 发一条消息。webhook 地址放在 /etc/odysseia-bot/alert.env 的 ALERT_WEBHOOK_URL
# （root 所有，600；用 deploy/set-alert.sh 填）。消息格式是 Discord webhook 的 {"content": ...}。
# 没配地址就只写系统日志。同一件事 15 分钟内只发一次，防止 bot 反复重启时刷屏。
# webhook 发不出去会重试；还是不行就改走 ALERT_FALLBACK_URL（healthchecks.io 单独建一个检查的 ping 网址，由它发邮件）。
#
# 安装：sudo install -m 755 -o root -g root /opt/odysseia-bot/src/deploy/alert.sh /usr/local/sbin/odysseia-bot-alert
# 用法：
#   odysseia-bot-alert --unit-failed 单元名     OnFailure= 用：单元进入失败状态（比如重启太频繁被 systemd 停下）
#   odysseia-bot-alert --stop 单元名            ExecStopPost= 用：单元非正常退出时告警（正常停止、重启不发）
#   odysseia-bot-alert --msg "文字" [去重键]     脚本里直接发
set -uo pipefail

[ -r /etc/odysseia-bot/alert.env ] && . /etc/odysseia-bot/alert.env
host=$(hostname -s 2>/dev/null || echo vps)
mode="${1:-}"; arg="${2:-}"; key="${3:-}"

case "$mode" in
  --unit-failed)
    # 模板实例 odysseia-bot@名字 的 OnFailure 传的是 instance-名字（实例名里不能再带 @）
    case "$arg" in instance-*) arg="odysseia-bot@${arg#instance-}.service" ;; esac
    key="failed-$arg"
    text="🚨 **$host：$arg 进入失败状态**（systemd 已停止重启，要人处理）
最近日志：
\`\`\`
$(journalctl -u "$arg" -n 12 --no-pager -o cat 2>/dev/null | grep -viE 'token|secret|webhook' | cut -c1-180)
\`\`\`" ;;
  --stop)
    # systemd 传进来的 SERVICE_RESULT / EXIT_CODE / EXIT_STATUS
    [ "${SERVICE_RESULT:-success}" = "success" ] && exit 0
    key="stop-$arg"
    text="⚠️ **$host：$arg 异常退出**（${SERVICE_RESULT:-?} · ${EXIT_CODE:-?} ${EXIT_STATUS:-?}），systemd 会自动重新拉起。15 分钟内同类告警只发这一条。" ;;
  --msg)
    text="$arg"; key="${key:-msg}" ;;
  *)
    echo "用法：$0 --unit-failed 单元 | --stop 单元 | --msg 文字 [去重键]" >&2; exit 2 ;;
esac

# 去重：同一个键 15 分钟内只发一次
state=/run/odysseia-bot-alert
mkdir -p -m 700 "$state"
f="$state/$(printf '%s' "$key" | tr -c 'A-Za-z0-9@._-' '_')"
if [ -e "$f" ] && [ -n "$(find "$f" -mmin -15 2>/dev/null)" ]; then
  exit 0
fi
touch "$f"

logger -t odysseia-bot-alert -- "$(printf '%s' "$text" | head -c 300)"
[ -n "${ALERT_WEBHOOK_URL:-}${ALERT_FALLBACK_URL:-}" ] || exit 0

# 网址都经标准输入交给 curl（-K -），不出现在进程列表里。两条通道的重试都有时间上限，不会拖住 systemd。
# curl 的错误信息不留：里面可能带网址。
send_webhook() {
  [ -n "${ALERT_WEBHOOK_URL:-}" ] || return 1
  local esc
  # JSON 转义：反斜杠、双引号、换行、制表符；其余控制字符去掉
  esc=$(printf '%s' "$text" | head -c 1900 | { iconv -c -f utf-8 -t utf-8 2>/dev/null || cat; } | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/\t/\\t/g' | tr -d '\000-\010\013-\037' | awk 'BEGIN{ORS="\\n"} {print}')
  printf 'url = "%s"\n' "$ALERT_WEBHOOK_URL" | curl -fsS -m 10 --retry 3 --retry-all-errors --retry-delay 3 --retry-max-time 30 \
    -o /dev/null -K - -H 'Content-Type: application/json' \
    --data-binary "{\"content\":\"$esc\",\"allowed_mentions\":{\"parse\":[]}}" 2>/dev/null
}

# 备用通道只带第一行，不带日志。先报一次正常再报失败：检查从正常变成失败时才会发通知，一直停在失败就不会再发。
ping_fallback() {
  printf 'url = "%s"\n' "${ALERT_FALLBACK_URL%/}$1" | curl -fsS -m 10 --retry 2 --retry-all-errors --retry-delay 2 --retry-max-time 15 \
    -o /dev/null -K - --data-binary "$2" 2>/dev/null
}
send_fallback() {
  [ -n "${ALERT_FALLBACK_URL:-}" ] || return 1
  ping_fallback "" "准备发备用告警" || true
  ping_fallback /fail "$(printf '%s' "$text" | head -n 1 | tr -d '*`')"
}

if send_webhook; then
  exit 0
fi
logger -t odysseia-bot-alert "告警 webhook 发送失败"
if send_fallback; then
  logger -t odysseia-bot-alert "已改走备用通道"
else
  logger -t odysseia-bot-alert "备用通道没配或也发送失败"
  touch -d '1 hour ago' "$f"   # 哪边都没发出去，下次同类告警不用等 15 分钟
fi
exit 0
