#!/usr/bin/env python3
"""A1 分析：按调用栈指纹分类 recvfrom 命中，并换算成模块内偏移

用法：a1_analyze.py /tmp/a1_recv.jsonl /tmp/a1_maps.txt
输出：按栈指纹分组的统计 + 每组代表栈（含模块名与偏移）
"""
import json
import re
import sys
from collections import defaultdict


def load_maps(path):
    """[(start, end, perms, offset, path)]"""
    out = []
    try:
        for line in open(path):
            p = line.split()
            if len(p) < 2:
                continue
            s, e = (int(x, 16) for x in p[0].split("-"))
            path = p[-1] if len(p) > 5 and p[-1].startswith("/") else ""
            out.append((s, e, p[1], path))
    except FileNotFoundError:
        pass
    return out


def module_of(addr, maps):
    for s, e, perms, path in maps:
        if s <= addr < e:
            return path.split("/")[-1] if path else "[anon]"
    return "?"


def base_of(mod, maps):
    """取该模块最小 start（近似基址）"""
    best = None
    for s, e, perms, path in maps:
        if path and path.endswith("/" + mod):
            if best is None or s < best:
                best = s
    return best


def main():
    if len(sys.argv) < 2:
        print("usage: a1_analyze.py <jsonl> [maps]")
        return 2
    recs = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
    maps = load_maps(sys.argv[2]) if len(sys.argv) > 2 else []
    print(f"记录数: {len(recs)}")

    groups = defaultdict(list)
    for r in recs:
        # 指纹 = 栈里前 6 帧（去掉最内层 libc 帧，用模块+偏移表示）
        key = []
        for a in r["stack"][:7]:
            addr = int(a, 16)
            mod = module_of(addr, maps)
            key.append(mod)
        groups[tuple(key)].append(r)

    print(f"按栈指纹分组: {len(groups)} 组\n")
    for i, (key, rs) in enumerate(sorted(groups.items(), key=lambda kv: -len(kv[1])), 1):
        fds = sorted({r["fd"] for r in rs})
        lens = [r["ret"] for r in rs if r["ret"] > 0]
        print(f"[组 {i}] 命中 {len(rs)} 次  fd={fds}  返回长度 min/max={min(lens) if lens else 0}/{max(lens) if lens else 0}")
        print(f"       模块链: {' <- '.join(key[:5])}")
        # 代表栈：换算成 模块+偏移
        rep = rs[0]
        for depth, a in enumerate(rep["stack"][:10]):
            addr = int(a, 16)
            mod = module_of(addr, maps)
            b = base_of(mod, maps) if maps else None
            off = f"+0x{addr - b:x}" if b and addr >= b else ""
            print(f"         #{depth} 0x{addr:x}  {mod}{off}")
        print()


if __name__ == "__main__":
    sys.exit(main())
