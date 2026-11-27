#!/usr/bin/env python3
"""A1 数据流锚定：strace 取密文 → 内存扫描找副本（全程不注入、不改进程）

为什么不用 gdb：
  gdb Python 在每个 syscall 停点都要跑一次解释器，1 秒 1 次的轮询也会被拖成
  几十秒一轮，且方向判定（入口/出口）容易错。strace 的 `-x -s` 直接把
  recvfrom 的缓冲区内容以十六进制打出来，成本低一个数量级，且天然带 TID/时间戳。

流程：
  1) strace -f -tt -x -s 512 -e trace=recvfrom,writev  → 拿到每帧密文
  2) 取"帧头之后 16 字节"作指纹（帧头 17 F1 04 01 是常量，不能当指纹）
  3) 立刻扫 /proc/<pid>/mem 找该指纹 → 得到副本地址
  4) 再隔一段时间重扫同一指纹 → 若原地址内容变了（被就地解密）、
     或出现新地址，即可判定"解密发生在这个副本上"

用法：
  a1_strace_scan.py --pid PID --trace /tmp/trace.txt [--scan-rounds 4]
"""
import argparse
import os
import re
import sys
import time

RECV_RE = re.compile(r"^(\d+)\s+(\d+:\d+:\d+\.\d+)\s+recvfrom\((\d+), (\"(?:[^\"\\]|\\.)*\")", re.M)


def parse_trace(path):
    """从 strace 输出里取 (tid, ts, fd, raw_bytes)"""
    out = []
    txt = open(path, encoding="utf-8", errors="replace").read()
    for m in RECV_RE.finditer(txt):
        tid, ts, fd, lit = m.group(1), m.group(2), int(m.group(3)), m.group(4)
        # strace -x 会把不可打印字节输出成 \xNN，可打印字符原样
        try:
            raw = lit[1:-1].encode("latin-1").decode("unicode_escape").encode("latin-1")
        except Exception:
            continue
        out.append({"tid": int(tid), "ts": ts, "fd": fd, "raw": raw})
    return out


def regions(pid, want_write=True):
    out = []
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        if len(p) < 2 or "r" not in p[1]:
            continue
        if want_write and "w" not in p[1]:
            continue
        s, e = (int(x, 16) for x in p[0].split("-"))
        if 0 < e - s <= (256 << 20):
            out.append((s, e))
    return out


def scan(pid, needle, regs):
    hits = []
    for s, e in regs:
        try:
            fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
            data = os.pread(fd, e - s, s)
            os.close(fd)
        except OSError:
            continue
        i = data.find(needle)
        while i != -1:
            hits.append(s + i)
            i = data.find(needle, i + 1)
    return hits


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--pid", type=int, required=True)
    ap.add_argument("--trace", required=True)
    ap.add_argument("--scan-rounds", type=int, default=4)
    ap.add_argument("--gap", type=float, default=0.3)
    a = ap.parse_args()

    frames = parse_trace(a.trace)
    print(f"trace 中 recvfrom 帧: {len(frames)}")
    # 只保留像业务帧的（首 4 字节 17 F1 04 01 且长度 >100）
    biz = [f for f in frames if f["raw"][:4] == b"\x17\xf1\x04\x01" and len(f["raw"]) > 100]
    print(f"业务帧（17 F1 04 01 且 >100B）: {len(biz)}")
    if not biz:
        print("未找到业务帧指纹，无法继续")
        return 2

    # 取最后一帧（最新，最可能还在内存里）
    f = biz[-1]
    needle = f["raw"][4:24]
    print(f"指纹帧: tid={f['tid']} ts={f['ts']} fd={f['fd']} len={len(f['raw'])}")
    print(f"指纹(hex): {needle.hex()}")

    regs = regions(a.pid)
    print(f"可写区 {len(regs)} 段")
    prev = set()
    for r in range(a.scan_rounds):
        hits = scan(a.pid, needle, regs)
        new = set(hits) - prev
        gone = prev - set(hits)
        print(f"\n轮次 {r+1}: 命中 {len(hits)} 处，新增 {len(new)}，消失 {len(gone)}")
        for h in sorted(hits)[:6]:
            print(f"  0x{h:x}")
        prev = set(hits)
        time.sleep(a.gap)

    print("\n结论口径：")
    print("  * 命中 ≥1 → 该密文在堆上存在副本（接收缓冲被复制）")
    print("  * 同一地址在后续轮次消失/内容变化 → 该处发生过解密或释放")
    print("  * 仅命中 1 处且位置稳定 → 可能只是 socket 缓冲区本身")
    return 0


if __name__ == "__main__":
    sys.exit(main())
