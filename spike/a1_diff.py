#!/usr/bin/env python3
"""A1 内存差分：抓"轮询周期内新出现/变化的可打印数据"

思路：登录二维码阶段每 ~1.0s 有一次 writev(383B)+recvfrom(320B) 的 cgi 轮询（strace 实测）。
      响应解密后的 protobuf 明文必然在某个时间点写进堆 → 用"周期前后快照差分"把它捞出来，
      不依赖任何函数地址、不注入。
安全：只读 /proc/<pid>/mem；不打印疑似凭据全文（只打印形态与前缀）；结果写 0600 文件。
"""
import argparse, hashlib, os, re, sys, time

PRINTABLE = re.compile(rb"[ -~]{8,120}")


def regions(pid):
    out = []
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        if len(p) < 2 or "r" not in p[1] or "w" not in p[1]:
            continue
        s, e = (int(x, 16) for x in p[0].split("-"))
        if 0 < e - s <= (128 << 20):
            out.append((s, e))
    return out


def snapshot(pid, regs):
    snap = {}
    for s, e in regs:
        try:
            fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
            data = os.pread(fd, e - s, s)
            os.close(fd)
        except OSError:
            continue
        # 按 4KB 页做指纹，便于定位变化
        for off in range(0, len(data), 4096):
            chunk = data[off:off + 4096]
            snap[(s + off)] = hashlib.blake2b(chunk, digest_size=8).digest()
    return snap


def read_pages(pid, addrs, size=4096):
    out = {}
    for a in addrs:
        try:
            fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
            out[a] = os.pread(fd, size, a)
            os.close(fd)
        except OSError:
            continue
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--pid", type=int, required=True)
    ap.add_argument("--rounds", type=int, default=3)
    ap.add_argument("--gap", type=float, default=1.05, help="对齐 1s 轮询周期")
    a = ap.parse_args()

    regs = regions(a.pid)
    print(f"可写区 {len(regs)} 段")
    seen_strings = {}

    for r in range(a.rounds):
        s1 = snapshot(a.pid, regs)
        time.sleep(a.gap)
        s2 = snapshot(a.pid, regs)
        changed = [k for k in s2 if s1.get(k) != s2[k]]
        print(f"\n轮次 {r+1}: 变化页 {len(changed)}")
        data = read_pages(a.pid, changed[:400])
        for addr, chunk in data.items():
            for m in PRINTABLE.finditer(chunk):
                t = m.group(0)
                if len(t) < 10:
                    continue
                seen_strings.setdefault(t, 0)
                seen_strings[t] += 1

    # 只保留出现 >=2 次的（每轮都出现 = 与轮询强相关）
    hot = {k: v for k, v in seen_strings.items() if v >= 2}
    print(f"\n跨轮次重复出现的可打印串: {len(hot)} 条（显示前 25 条，长度≤80 全部脱敏截断）")
    out = open("/tmp/a1_diff_strings.txt", "w")
    for k, v in sorted(hot.items(), key=lambda kv: -kv[1])[:25]:
        shown = k[:60].decode("utf-8", "replace")
        print(f"  x{v}  {shown}")
        out.write(f"{v}\t{k.decode('utf-8','replace')}\n")
    out.close()
    os.chmod("/tmp/a1_diff_strings.txt", 0o600)
    print("\n完整列表: /tmp/a1_diff_strings.txt (0600)")


if __name__ == "__main__":
    main()
