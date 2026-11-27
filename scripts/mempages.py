#!/usr/bin/env python3
"""从微信进程内存中提取明文 SQLite 页并重建可读数据库。

原理：微信运行时会把自己解密后的数据库页以明文形式留在堆/缓存中。
      这些页是本进程真实数据的权威副本，无需破解 SQLCipher 密钥。
"""
from __future__ import annotations
import os, re, struct, sys, glob

SQLITE_MAGIC = b"SQLite format 3\x00"
PAGE_SIZE = 4096

def iter_maps(pid):
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        if p[1][0] != "r":
            continue
        a, b = [int(x, 16) for x in p[0].split("-")]
        yield a, b, line.strip()

def read_all(pid, chunk=1 << 20):
    """按 map 边界读取；失败按 64KB 细分，绝不静默丢弃。"""
    fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
    skipped = []
    try:
        for a, b, desc in iter_maps(pid):
            off = 0
            while off < b - a:
                want = min(chunk, b - a - off)
                try:
                    d = os.pread(fd, want, a + off)
                except OSError:
                    for k in range(0, want, 65536):
                        try:
                            d2 = os.pread(fd, min(65536, want - k), a + off + k)
                            if d2:
                                yield a + off + k, d2, desc
                        except OSError:
                            skipped.append(a + off + k)
                    off += want
                    continue
                if d:
                    yield a + off, d, desc
                off += want
    finally:
        os.close(fd)
    if skipped:
        print(f"[warn] {len(skipped)} 段不可读（EIO）", file=sys.stderr)

def find_pages(pid):
    """返回 [(addr, page_bytes, map_desc)]，page 长度固定 4096。"""
    pages = []
    for base, data, desc in read_all(pid):
        i = 0
        while True:
            i = data.find(SQLITE_MAGIC, i)
            if i < 0:
                break
            # 页可能不从魔数开始：魔数总在页首 byte0
            # 判定：该位置必须是 4096 对齐的页起点
            if (base + i) % PAGE_SIZE != 0:
                i += 1
                continue
            pg = data[i:i + PAGE_SIZE]
            if len(pg) == PAGE_SIZE:
                pages.append((base + i, pg, desc))
            i += 1
    return pages

def page_info(pg):
    if len(pg) < 100 or pg[:16] != SQLITE_MAGIC:
        return None
    psz = struct.unpack(">H", pg[16:18])[0]
    if psz == 1:
        psz = 65536
    wver, rver = pg[18], pg[19]
    cc = struct.unpack(">I", pg[24:28])[0]
    npages = struct.unpack(">I", pg[28:32])[0]
    trunk, cnt = struct.unpack(">II", pg[32:40])
    cookie = struct.unpack(">I", pg[40:44])[0]
    fmt = struct.unpack(">I", pg[44:48])[0]
    return dict(page_size=psz, wver=wver, rver=rver, change_counter=cc,
                page_count=npages, freelist_trunk=trunk, freelist_count=cnt,
                schema_cookie=cookie, schema_format=fmt)

if __name__ == "__main__":
    pid = int(sys.argv[1]) if len(sys.argv) > 1 else int(os.environ.get("WX_PID", "0"))
    if not pid:
        for p in glob.glob("/proc/[0-9]*/cmdline"):
            try:
                c = open(p, "rb").read()
            except OSError:
                continue
            if b"/wechat\x00" in c or c.startswith(b"/usr/bin/wechat"):
                pid = int(p.split("/")[2])
                break
    pages = find_pages(pid)
    print(f"[i] pid={pid} 明文页 = {len(pages)}")
    seen = {}
    for addr, pg, desc in pages:
        info = page_info(pg)
        if info:
            key = (info["change_counter"], info["page_count"])
            seen.setdefault(key, []).append((addr, pg, desc, info))
    print(f"[i] 不同 (cc,pages) 组合 = {len(seen)}")
    for key, items in sorted(seen.items(), key=lambda kv: -len(kv[1]))[:10]:
        info = items[0][3]
        print(f"  cc={key[0]} pages={key[1]} ×{len(items)}  "
              f"psz={info['page_size']} fmt={info['schema_format']}")
