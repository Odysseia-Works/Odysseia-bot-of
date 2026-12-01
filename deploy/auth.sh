#!/usr/bin/env bash
# 让指令只对能用的身份组可见：用服主账号授权一次。
# 在自己电脑上运行：  ssh -t odysseia-bot sudo /opt/odysseia-bot/src/deploy/auth.sh
# 全程不需要在自己电脑的命令里写任何变量或密钥；粘贴的网址不显示，也不出现在进程列表里。
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
"$here/botctl.sh" -auth-url
echo
read -rsp "把授权后浏览器地址栏的整个网址粘贴到这里，然后回车（不会显示）：" url
echo
if [ -z "$url" ]; then echo "没有输入，已取消。"; exit 1; fi
printf '%s\n' "$url" | "$here/botctl.sh" -auth-code -
unset url
systemctl restart odysseia-bot
echo "已重启 bot。十几秒后用下面的命令看结果："
echo "  sudo journalctl -u odysseia-bot -n 30 --no-pager -o cat | grep 可见范围"
