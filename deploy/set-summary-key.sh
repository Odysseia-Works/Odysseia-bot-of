#!/usr/bin/env bash
# 填或更换频道总结（/总结）用的 AI 接口密钥（OpenAI 兼容接口的 API Key）。
# 接口地址和模型写在配置文件的 summary 里；密钥只放在这里，不进配置、不进 git。
# 在自己电脑上运行：  ssh -t odysseia-bot sudo /opt/odysseia-bot/src/deploy/set-summary-key.sh
# 粘贴时不显示；只检查不是空的，不打印内容。写入后重启 bot。
set -euo pipefail
f=/etc/odysseia-bot/env
read -rsp "粘贴 AI 接口密钥后回车（不会显示）：" s
echo
s="$(printf '%s' "$s" | tr -d '[:space:]')"
s="${s#Bearer}"
if [ -z "$s" ]; then
  echo "没有读到内容。没有写入。"
  exit 1
fi
touch "$f"
tmp="$(mktemp)"
grep -v '^SUMMARY_API_KEY=' "$f" > "$tmp" || true
printf 'SUMMARY_API_KEY=%s\n' "$s" >> "$tmp"
install -m 600 -o root -g root "$tmp" "$f"
rm -f "$tmp"; unset s
systemctl restart odysseia-bot
sleep 8
if systemctl is-active --quiet odysseia-bot; then
  echo "已写入并重启，bot 在线。"
else
  echo "已写入，但 bot 没起来。最近日志："
  journalctl -u odysseia-bot -n 15 --no-pager -o cat | grep -v -i -e token -e key || true
fi
