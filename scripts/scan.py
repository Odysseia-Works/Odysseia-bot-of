#!/usr/bin/env python3
"""内容检查：防止把真实 Discord ID、token、私人邮箱、服务器地址写进仓库。

用法（仓库根目录）：python3 scripts/scan.py
  扫 git ls-files 里的文本文件；发现问题打印「文件:行: 类别: 内容」并以 1 退出。CI 每次推送和 PR 都会跑。

测试和示例配置里用占位 ID：含连续 6 个以上 0（例如 100000000000000001），或同一个数字重复。
可选：private/ 目录（放自己服务器的真实配置）不检查；private/scan-extra.txt 里每行一个正则，作为额外的检查规则。
"""
import re
import subprocess
import sys

SKIP_PREFIX = ("private/",)
SKIP_FILES = {"scripts/scan.py", "go.sum", ".github/workflows/public-sync.yml"}
BINARY_EXT = (".gz", ".png", ".jpg", ".db", ".sqlite")

SNOWFLAKE = re.compile(r"(?<![0-9])[0-9]{17,19}(?![0-9])")
PLACEHOLDER = re.compile(r"0{6,}")
REPDIGIT = re.compile(r"^(\d)\1+$")
# Discord 官方文档里的示例 ID
KNOWN_FAKE = {"175928847299117063", "175928847298985984"}

CHECKS = [
    ("工单号", re.compile(r"工单 ?#?\d{3,}")),
    ("私人邮箱", re.compile(r"[A-Za-z0-9._%+-]+@(?:gmail|qq|163|126|outlook|hotmail|yahoo|icloud)\.[a-z.]+", re.I)),
    ("IP 地址", re.compile(r"(?<![0-9.])(?:\d{1,3}\.){3}\d{1,3}(?![0-9.])")),
    ("Discord token", re.compile(r"[MN][A-Za-z0-9_-]{23,25}\.[A-Za-z0-9_-]{6}\.[A-Za-z0-9_-]{27,38}")),
    ("密钥", re.compile(r"ghp_[A-Za-z0-9]{30,}|github_pat_\w{30,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]*PRIVATE KEY-----|xox[bp]-[\w-]+|sk-[A-Za-z0-9]{20,}")),
]
ALLOW_IP = {"127.0.0.1", "0.0.0.0"}


EXTRA = "private/scan-extra.txt"


def extra_checks():
    try:
        lines = open(EXTRA, encoding="utf-8").read().splitlines()
    except FileNotFoundError:
        return []
    return [("自定义规则", re.compile(l, re.I)) for l in lines if l.strip() and not l.startswith("#")]


def files():
    out = subprocess.run(["git", "ls-files", "-z"], check=True, capture_output=True).stdout.decode()
    for f in out.split("\0"):
        if f and not f.startswith(SKIP_PREFIX) and f not in SKIP_FILES and not f.endswith(BINARY_EXT):
            yield f


def main():
    problems = []
    checks = CHECKS + extra_checks()
    for f in files():
        try:
            text = open(f, encoding="utf-8").read()
        except (UnicodeDecodeError, FileNotFoundError):
            continue
        for n, line in enumerate(text.splitlines(), 1):
            for s in SNOWFLAKE.findall(line):
                if s not in KNOWN_FAKE and not PLACEHOLDER.search(s) and not REPDIGIT.match(s):
                    problems.append(f"{f}:{n}: 真实 ID: {s}")
            for label, pat in checks:
                for m in pat.finditer(line):
                    if label == "IP 地址" and (m.group(0) in ALLOW_IP or not all(int(p) < 256 for p in m.group(0).split("."))):
                        continue
                    problems.append(f"{f}:{n}: {label}: {m.group(0)}")
    if problems:
        print("\n".join(problems))
        print(f"\n共 {len(problems)} 处。测试和示例里用占位 ID（含连续 6 个 0）。", file=sys.stderr)
        sys.exit(1)
    print("内容检查通过。")


if __name__ == "__main__":
    main()
