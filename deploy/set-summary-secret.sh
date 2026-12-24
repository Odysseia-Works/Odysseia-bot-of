#!/usr/bin/env bash
# 生成频道总结的加密钥匙 SUMMARY_SECRET_KEY（只要跑一次）。
# 有了它，有 summary_api 的身份组才能在 DC 里用「/总结 接口 设置」自己填 AI 接口密钥：密钥用这把钥匙加密后才存进数据库。
# 钥匙放在 /etc/odysseia-bot/env（root 600），不在数据目录里，所以数据库备份里只有密文。
# 在自己电脑上运行：  ssh -t odysseia-bot sudo /opt/odysseia-bot/src/deploy/set-summary-secret.sh
# 已经有钥匙时不会覆盖（换钥匙会让已经存的密钥解不开）；真要换，加 --rotate，换完要在 DC 里重新填一次密钥。
set -euo pipefail
f=/etc/odysseia-bot/env
touch "$f"
if grep -q '^SUMMARY_SECRET_KEY=' "$f" && [ "${1:-}" != "--rotate" ]; then
  echo "已经有 SUMMARY_SECRET_KEY 了，没有改。要换钥匙请加 --rotate（换完要在 DC 里用 /总结 接口 设置 重新填密钥）。"
  exit 0
fi
k="$(head -c 32 /dev/urandom | base64 -w0)"
tmp="$(mktemp)"
grep -v '^SUMMARY_SECRET_KEY=' "$f" > "$tmp" || true
printf 'SUMMARY_SECRET_KEY=%s\n' "$k" >> "$tmp"
install -m 600 -o root -g root "$tmp" "$f"
rm -f "$tmp"; unset k
systemctl restart odysseia-bot
sleep 8
if systemctl is-active --quiet odysseia-bot; then
  echo "已生成并重启，bot 在线。现在可以在 DC 里用 /总结 接口 设置 了。"
else
  echo "已生成，但 bot 没起来。最近日志："
  journalctl -u odysseia-bot -n 15 --no-pager -o cat | grep -v -i -e token -e key || true
fi
