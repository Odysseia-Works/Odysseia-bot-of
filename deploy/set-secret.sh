#!/usr/bin/env bash
# 填或更换 Client Secret（Discord 开发者后台 → OAuth2 → 客户端密钥）。
# 在自己电脑上运行：  ssh -t odysseia-bot sudo /opt/odysseia-bot/src/deploy/set-secret.sh
# 粘贴时不显示；只检查长度，不打印内容。
set -euo pipefail
f=/etc/odysseia-bot/env
read -rsp "粘贴 Client Secret 后回车（不会显示）：" s
echo
s="$(printf '%s' "$s" | tr -d '[:space:]')"
if [ "${#s}" -ne 32 ]; then
  echo "长度是 ${#s}，Client Secret 应该是 32 个字符。没有写入。是不是复制成了 bot token 或别的东西？"
  exit 1
fi
tmp="$(mktemp)"
grep -v '^DISCORD_CLIENT_SECRET=' "$f" > "$tmp" || true
printf 'DISCORD_CLIENT_SECRET=%s\n' "$s" >> "$tmp"
install -m 600 -o root -g root "$tmp" "$f"
rm -f "$tmp"; unset s
systemctl restart odysseia-bot
echo "已写入并重启。"
