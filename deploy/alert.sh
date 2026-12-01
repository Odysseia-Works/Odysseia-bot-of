#!/usr/bin/env bash
# 往告警 webhook 发一条消息（体检 M1、H1）。webhook 地址放在 /etc/odysseia-bot/alert.env 的 ALERT_WEBHOOK_URL
# （root 所有，600；用 deploy/set-alert.sh 填）。消息格式是 Discord webhook 的 {"content": ...}。
# 没配地址就只写系统日志。同一件事 15 分钟内只发一次，防止 bot 反复重启时刷屏。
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
[ -n "${ALERT_WEBHOOK_URL:-}" ] || exit 0

# JSON 转义：反斜杠、双引号、换行、制表符；其余控制字符去掉
esc=$(printf '%s' "$text" | head -c 1900 | { iconv -c -f utf-8 -t utf-8 2>/dev/null || cat; } | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/\t/\\t/g' | tr -d '\000-\010\013-\037' | awk 'BEGIN{ORS="\\n"} {print}')
# 网址经标准输入交给 curl（-K -），不出现在进程列表里
printf 'url = "%s"\n' "$ALERT_WEBHOOK_URL" | curl -fsS -m 15 -o /dev/null -K - -H 'Content-Type: application/json' \
  --data-binary "{\"content\":\"$esc\",\"allowed_mentions\":{\"parse\":[]}}" \
  || logger -t odysseia-bot-alert "告警 webhook 发送失败"
exit 0
