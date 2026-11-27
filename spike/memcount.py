#!/usr/bin/env python3
"""统计某字符串在目标进程可读内存中出现的区段数（数据级证据，不读屏）"""
import os
import sys

pid = int(sys.argv[1])
needle = sys.argv[2].encode() if len(sys.argv) > 2 else b"checkloginqrcode"
hits = 0
total = 0
for line in open(f"/proc/{pid}/maps"):
    p = line.split()
    if len(p) < 2 or "r" not in p[1]:
        continue
    s, e = (int(x, 16) for x in p[0].split("-"))
    if e - s > (128 << 20) or e - s <= 0:
        continue
    try:
        fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
        d = os.pread(fd, e - s, s)
        os.close(fd)
    except OSError:
        continue
    total += len(d)
    if needle in d:
        hits += 1
print(f"scanned={total/1048576:.0f}MB needle={needle.decode()} regions_hit={hits}")
