#!/usr/bin/env bash
# 填或更换 bot token（Discord 开发者后台 → Bot → Reset Token）。
# 在自己电脑上运行：  ssh -t odysseia-bot sudo /opt/odysseia-bot/src/deploy/set-token.sh [实例名]
# 不写实例名＝主程序（odysseia-bot）；写了就是 odysseia-bot@实例名（比如 archive）。
# 粘贴时不显示；只检查格式，不打印内容。写入后用新 token 重启 bot。
set -euo pipefail
inst="${1:-}"
if [ -n "$inst" ]; then
  case "$inst" in *[!a-z0-9_-]*) echo "实例名只能用小写字母、数字、- 和 _"; exit 1;; esac
  mkdir -p /etc/odysseia-bot/instances
  f="/etc/odysseia-bot/instances/$inst.env"
  cred="/etc/odysseia-bot/instances/$inst.token"
  unit="odysseia-bot@$inst"
else
  f=/etc/odysseia-bot/env
  cred=/etc/odysseia-bot/discord_token
  unit=odysseia-bot
fi
read -rsp "粘贴 bot token 后回车（不会显示）：" s
echo
s="$(printf '%s' "$s" | tr -d '[:space:]')"
s="${s#Bot}"
dots="$(printf '%s' "$s" | tr -cd '.' | wc -c)"
if [ "$dots" -ne 2 ] || [ "${#s}" -lt 50 ]; then
  echo "格式不像 bot token（应该是三段用点隔开、五十多到七十多个字符）。没有写入。是不是复制成了 Client Secret 或应用 ID？"
  exit 1
fi
touch "$f"
tmp="$(mktemp)"
grep -v '^DISCORD_TOKEN=' "$f" > "$tmp" || true
if systemctl cat "$unit" 2>/dev/null | grep -q '^LoadCredential=discord_token:'; then
  # 已装新单元：token 写进凭据文件，并从环境变量文件里去掉（体检 L4）
  ( umask 077; printf '%s\n' "$s" > "$cred.new" ) && chown root:root "$cred.new" && mv "$cred.new" "$cred"
else
  # 还是旧单元：照旧写进环境变量文件
  printf 'DISCORD_TOKEN=%s\n' "$s" >> "$tmp"
fi
install -m 600 -o root -g root "$tmp" "$f"
rm -f "$tmp"; unset s
systemctl restart "$unit"
sleep 8
if systemctl is-active --quiet "$unit"; then
  echo "已写入并重启，bot 在线。"
else
  echo "已写入，但 bot 没起来。最近日志："
  journalctl -u "$unit" -n 15 --no-pager -o cat | grep -v -i token || true
fi
