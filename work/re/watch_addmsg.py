#!/usr/bin/env python3
"""监视微信进程内存中 IlinkAddMsgCmd 实例的出现。
用法: watch_addmsg.py <pid> <duration_sec>
"""
import sys, struct, time, os

def find_base(pid, lib):
    for line in open(f"/proc/{pid}/maps"):
        if lib in line:
            lo = int(line.split('-')[0], 16)
            return lo
    return None

def scan(pid, needle, max_hits=8):
    hits = []
    try:
        f = open(f"/proc/{pid}/mem", "rb", 0)
    except PermissionError:
        return None
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        if 'rw' not in p[1]:
            continue
        lo, hi = [int(x, 16) for x in p[0].split('-')]
        if hi - lo > 256 * 1024 * 1024:
            continue
        try:
            f.seek(lo)
            d = f.read(hi - lo)
        except Exception:
            continue
        off = 0
        while True:
            i = d.find(needle, off)
            if i < 0:
                break
            hits.append(lo + i)
            off = i + 1
            if len(hits) >= max_hits:
                f.close()
                return hits
    f.close()
    return hits

def main():
    pid = int(sys.argv[1])
    dur = float(sys.argv[2]) if len(sys.argv) > 2 else 60
    base = find_base(pid, "libilink2.so")
    if not base:
        print("libilink2.so 未加载"); return
    vt = base + 0x394a08   # 构造函数设置的 vtable
    needle = struct.pack('<Q', vt)
    print(f"pid={pid} base=0x{base:x} vtable=0x{vt:x}")
    print(f"监视 {dur}s ... 现在请发送一条微信消息")
    t0 = time.time()
    seen = set()
    n = 0
    while time.time() - t0 < dur:
        hits = scan(pid, needle)
        if hits is None:
            print("无权限读取内存"); return
        for h in hits:
            if h not in seen:
                seen.add(h)
                n += 1
                print(f"  [+{time.time()-t0:6.2f}s] 发现实例 @ 0x{h:x}")
        time.sleep(0.15)
    print(f"\n扫描结束，共发现 {n} 个不同实例")
    if n == 0:
        print("未发现 IlinkAddMsgCmd 实例")

main()
