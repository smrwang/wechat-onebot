#!/usr/bin/env python3
"""A1 数据流锚定（阶段 2）：在进程内存里找"某段密文被复制到哪"

原理：recvfrom 拿到的帧头 4 字节是常量（17 F1 04 01），但紧随其后的
      16~32 字节是每帧唯一的随机内容 → 用它做指纹，扫描堆内存即可找到
      "接收缓冲区 → 内部结构" 的复制点。全程只读 /proc/<pid>/mem。

用法：
  a1_copyfind.py --pid 1234 --needle <hex 32~64 字符> [--rounds 3] [--gap 0.2]

输出：命中地址（模块内偏移）、命中时该区域的相邻可打印串（用于识别解析器对象）。
"""
import argparse
import os
import sys
import time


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
            hits.append((s + i, data, i))
            i = data.find(needle, i + 1)
    return hits


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--pid", type=int, required=True)
    ap.add_argument("--needle", required=True, help="十六进制指纹")
    ap.add_argument("--rounds", type=int, default=3)
    ap.add_argument("--gap", type=float, default=0.25)
    a = ap.parse_args()

    needle = bytes.fromhex(a.needle)
    regs = regions(a.pid)
    print(f"可写区 {len(regs)} 段，指纹 {len(needle)}B")

    seen = {}
    for r in range(a.rounds):
        hits = scan(a.pid, needle, regs)
        print(f"\n轮次 {r+1}: 命中 {len(hits)} 处")
        for addr, data, off in hits[:8]:
            ctx = data[max(0, off - 24): off + 64]
            printable = "".join(chr(c) if 32 <= c < 127 else "." for c in ctx)
            seen[addr] = printable
            print(f"  0x{addr:x}  ctx: {printable}")
        time.sleep(a.gap)

    print(f"\n去重后不同地址 {len(seen)} 个")
    if len(seen) > 1:
        print("→ 存在多份副本：说明接收缓冲区被复制（可继续跟踪哪个副本被就地解密）")


if __name__ == "__main__":
    sys.exit(main())
