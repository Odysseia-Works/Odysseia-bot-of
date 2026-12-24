#!/usr/bin/env bash
# 填或更换 issue 同步（模块 issuesync）用的 GitHub App：App ID 和私钥（.pem 文件的全部内容）。
# 两个 App 各填一次（权限分开，存图的 App 不能碰代码仓库）：
#   主 App（Issues 读写）：  ssh -t odysseia-bot sudo /opt/odysseia-bot/src/deploy/set-github-key.sh
#   存图 App（Contents 读写，只装在图片仓库）：  ssh -t odysseia-bot sudo /opt/odysseia-bot/src/deploy/set-github-key.sh assets
# 先输入 App ID（一串数字），再粘贴私钥：从 -----BEGIN 到 -----END 整段粘进来，最后单独一行输入 END 回车。
# 私钥粘贴时不显示，只检查格式，不打印内容。私钥走 systemd 凭据（不进进程环境），写入后重启 bot。
set -euo pipefail
envf=/etc/odysseia-bot/env
dropdir=/etc/systemd/system/odysseia-bot.service.d
case "${1:-}" in
  "")     name=github_app_key;        idvar=GITHUB_APP_ID;        drop=github-app.conf;        what="主 App（Issues 读写）" ;;
  assets) name=github_assets_app_key; idvar=GITHUB_ASSETS_APP_ID; drop=github-assets-app.conf; what="存图 App（Contents 读写）" ;;
  *) echo "参数只能不写或写 assets"; exit 1 ;;
esac
cred="/etc/odysseia-bot/$name"
echo "现在填的是：$what"
read -rp "GitHub App ID（App 设置页最上面的 App ID，纯数字）：" appid
appid="$(printf '%s' "$appid" | tr -d '[:space:]')"
case "$appid" in ''|*[!0-9]*) echo "App ID 应该是纯数字。没有写入。"; exit 1;; esac
echo "粘贴私钥（整段，含 BEGIN/END 两行），粘完单独一行输入 END 回车（不会显示）："
key=""
while IFS= read -rs line; do
  [ "$line" = "END" ] && break
  key+="$line"$'\n'
done
key="$(printf '%s' "$key" | tr -d '\r')"
if ! printf '%s\n' "$key" | grep -q -- '-----BEGIN .*PRIVATE KEY-----' || ! printf '%s\n' "$key" | grep -q -- '-----END .*PRIVATE KEY-----'; then
  echo "不像私钥（要有 -----BEGIN ... PRIVATE KEY----- 和 -----END ... PRIVATE KEY-----）。没有写入。"
  unset key; exit 1
fi
if ! printf '%s\n' "$key" | openssl pkey -noout 2>/dev/null; then
  echo "私钥格式不对（openssl 读不了）。没有写入。"
  unset key; exit 1
fi
( umask 077; printf '%s\n' "$key" > "$cred.new" ) && chown root:root "$cred.new" && mv "$cred.new" "$cred"
unset key
touch "$envf"
tmp="$(mktemp)"
grep -v "^$idvar=" "$envf" > "$tmp" || true
printf '%s=%s\n' "$idvar" "$appid" >> "$tmp"
install -m 600 -o root -g root "$tmp" "$envf"
rm -f "$tmp"
# 只有私钥文件在的时候才加这条（LoadCredential 指的文件不在，bot 会起不来），所以不写进主单元文件
mkdir -p "$dropdir"
printf '[Service]\nLoadCredential=%s:%s\n' "$name" "$cred" > "$dropdir/$drop"
systemctl daemon-reload
systemctl restart odysseia-bot
sleep 8
if systemctl is-active --quiet odysseia-bot; then
  echo "已写入并重启，bot 在线。最近的 issue 同步日志："
  journalctl -u odysseia-bot -n 200 --no-pager -o cat | grep -e 'issue 同步' | tail -5 || true
else
  echo "已写入，但 bot 没起来。最近日志："
  journalctl -u odysseia-bot -n 15 --no-pager -o cat | grep -v -i -e token -e key || true
fi
