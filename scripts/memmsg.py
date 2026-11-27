#!/usr/bin/env python3
"""从微信进程内存提取明文 b-tree 叶子页，解析出消息记录。

关键洞察：SQLite 的**非首页**没有文件魔数，只有 b-tree 头：
  [0]      page type (0x0d=表叶子, 0x0a=索引叶子, 0x05=表内部, 0x02=索引内部)
  [1:3]    first freeblock
  [3:5]    cell count
  [5:7]    cell content area start
  [7]      fragmented free bytes
所以可以直接按 4096 对齐扫描，不需要魔数。
"""
from __future__ import annotations
import glob, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from mempages import read_all, page_info
from sqlpage import PAGE, leaf_rows, index_rows, record, as_text

def find_pid():
    for p in glob.glob("/proc/[0-9]*/cmdline"):
        try:
            c = open(p, "rb").read()
        except OSError:
            continue
        if c.startswith(b"/usr/bin/wechat\x00"):
            return int(p.split("/")[2])
    return 0

def plausible_page(pg: bytes) -> bool:
    """b-tree 页合理性检查（严格自洽，避免把填充数据误判成页）。"""
    if len(pg) != PAGE:
        return False
    t = pg[0]
    if t not in (0x02, 0x05, 0x0A, 0x0D):
        return False
    ncell = int.from_bytes(pg[3:5], "big")
    if ncell == 0 or ncell > 4096:
        return False
    content_start = int.from_bytes(pg[5:7], "big")
    if content_start == 0:
        content_start = 65536
    # cell pointer array 必须能装下 ncell 个指针，且不与 content 重叠
    if 8 + ncell * 2 > content_start:
        return False
    if not (8 <= content_start <= PAGE):
        return False
    # 每个 cell 指针必须在 [content_start, 4096)
    for c in range(ncell):
        p = 8 + c * 2
        off = int.from_bytes(pg[p:p + 2], "big")
        if not (content_start <= off < PAGE):
            return False
    # 页至少要有一个非零字节在 cell 区（防止全零/填充页）
    return any(pg[content_start:content_start + 32])

def scan_leaf_pages(pid=None, want_schemas=("Msg_", "SessionTable", "Name2Id")):
    pid = pid or find_pid()
    leaves = []
    for base, data, desc in read_all(pid):
        # 按 4096 相对偏移扫描：先对齐到 map 内首个 4096 边界
        start = (-base) % PAGE
        for i in range(start, len(data) - PAGE + 1, PAGE):
            pg = data[i:i + PAGE]
            if plausible_page(pg):
                leaves.append((base + i, pg, desc))
    return pid, leaves

if __name__ == "__main__":
    pid, leaves = scan_leaf_pages()
    print(f"[i] pid={pid} 合理 b-tree 页 = {len(leaves)}")
    from collections import Counter
    print("  类型:", Counter(hex(p[1][0]) for p in leaves))
    # 统计能解析出 Msg_ 表记录的页
    msgs = 0
    for addr, pg, desc in leaves:
        if pg[0] != 0x0D:
            continue
        rows = leaf_rows(pg)
        for rid, pl, tr in rows:
            v = record(pl)
            if v and len(v) >= 13:
                msgs += 1
    print(f"  可解析候选记录 = {msgs}")
