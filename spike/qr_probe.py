#!/usr/bin/env python3
"""二维码 payload 提取（纯内存扫描，不看屏幕、不截图、不联网）

背景：微信 Linux 4.0 的二维码**不落盘**（M0 实测：无 png，全是 Qt 内嵌资源），
      所以只能从进程内存里取登录 payload，再本地渲染成 ASCII/PNG 给你扫。

用法：
  qr_probe.py --pid <wechat_pid> [--render] [--png /tmp/qr.png] [--top 10]

判定优先级（经验排序，实测后按 payload 真实形态校正）：
  100 形如 https://login.weixin.qq.com/l/<token>
   90 wxp:// 或 weixin:// 自定义 scheme
   60 出现在 getloginqrcode 附近的 22~40 位 base64url token（裸 uuid）
"""
import argparse
import os
import re
import subprocess
import sys

URL_RE = re.compile(rb"(?:https?://|wxp://|weixin://)[\x21-\x7e]{6,140}")
TOKEN_RE = re.compile(rb"(?<![A-Za-z0-9_-])[A-Za-z0-9_-]{22,40}(?![A-Za-z0-9_-])")
CGI_RE = re.compile(rb"(?:get|check)loginqrcode|pushloginurl")

JUNK = (
    b"channels.weixin.qq.com", b"weixin.qq.com/cgi-bin", b"qt-project.org",
    b"w3.org", b"schemas.", b"json-schema", b"openssl", b"example.com",
    b"//www.thawte", b"//www.geotrust", b"support.apple", b"crashpad",
)


def regions(pid: int):
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        if len(p) < 2 or "r" not in p[1]:
            continue
        s, e = (int(x, 16) for x in p[0].split("-"))
        if e - s <= 0 or e - s > (512 << 20):
            continue
        yield s, e - s


def looks_junk(b: bytes) -> bool:
    return any(j in b for j in JUNK)


def scan(pid: int):
    cands: dict[bytes, dict] = {}
    scanned = 0
    for start, size in regions(pid):
        try:
            fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
            data = os.pread(fd, size, start)
            os.close(fd)
        except OSError:
            continue                                   # EIO：读到洞，跳过
        scanned += len(data)

        for m in URL_RE.finditer(data):
            u = m.group(0)
            if looks_junk(u):
                continue
            score = 100 if b"login.weixin" in u or b"weixin.qq.com/l/" in u else (
                90 if u.startswith((b"wxp://", b"weixin://")) else 10)
            c = cands.setdefault(u, {"score": score, "hits": 0, "ctx": b""})
            c["hits"] += 1

        # 裸 uuid：仅在 cgi 名附近取，避免把 base64 密钥材料当 payload
        for m in CGI_RE.finditer(data):
            win = data[max(0, m.start() - 4096): m.start() + 4096]
            for t in TOKEN_RE.finditer(win):
                tok = t.group(0)
                if looks_junk(tok):
                    continue
                c = cands.setdefault(tok, {"score": 60, "hits": 0, "ctx": win[:60]})
                c["hits"] += 1
    return cands, scanned


def pick(cands: dict) -> list[bytes]:
    """去重：长候选中若包含短候选，则只保留长的"""
    keys = sorted(cands, key=lambda k: (-cands[k]["score"], -len(k), -cands[k]["hits"]))
    out: list[bytes] = []
    for k in keys:
        if any(k != o and k in o for o in out):
            continue
        out.append(k)
    return out


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--pid", type=int, required=True)
    ap.add_argument("--top", type=int, default=10)
    ap.add_argument("--render", action="store_true", help="渲染排名第一的候选")
    ap.add_argument("--png", default="/tmp/qr.png")
    a = ap.parse_args()

    cands, scanned = scan(a.pid)
    ranked = pick(cands)[: a.top]
    print(f"扫描 {scanned/1048576:.0f} MB，候选 {len(cands)} 个，去重后展示 {len(ranked)} 个：")
    for i, k in enumerate(ranked, 1):
        try:
            txt = k.decode()
        except UnicodeDecodeError:
            txt = k.hex()
        print(f"  {i:2d}. score={cands[k]['score']:3d} hits={cands[k]['hits']:3d}  {txt[:120]}")

    if not ranked:
        print("\n未找到候选。可能原因：① 尚未到二维码界面 ② payload 结构与预期不同（需按实际形态加正则）")
        return 2

    if a.render:
        payload = ranked[0].decode()
        print(f"\n渲染排名第一的候选（长度 {len(payload)}）...")
        js = os.path.join(os.path.dirname(os.path.abspath(__file__)), "qr_render.js")
        rc = subprocess.call(["node", js, payload, "--png", a.png])
        return rc
    return 0


if __name__ == "__main__":
    sys.exit(main())
