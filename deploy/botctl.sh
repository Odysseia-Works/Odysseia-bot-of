#!/usr/bin/env bash
# 在 VPS 上以 bot 的身份跑一次命令行功能（读同一份配置、数据库和密钥）。
# 用法：
#   sudo /opt/odysseia-bot/src/deploy/botctl.sh -auth-url
#   sudo /opt/odysseia-bot/src/deploy/botctl.sh -auth-code '授权后浏览器地址栏的网址'
# 密钥只经环境变量传，不出现在命令行参数里（ps 看不到）。
set -euo pipefail
set -a
. /etc/odysseia-bot/env
set +a
# token 已经挪到 systemd 凭据文件的话从那里读（这个一次性进程照旧用环境变量传）
if [ -r /etc/odysseia-bot/discord_token ]; then
  DISCORD_TOKEN="$(cat /etc/odysseia-bot/discord_token)"; export DISCORD_TOKEN
fi
export BOT_CONFIG=/etc/odysseia-bot/config.yaml BOT_DB=/var/lib/odysseia-bot/bot.db
exec runuser -u odysseia-bot -- /opt/odysseia-bot/bin/odysseia-bot "$@"
