#!/usr/bin/env python3
"""从内存自洽 b-tree 叶子页提取微信消息记录（内容驱动，不依赖对齐）。"""
from __future__ import annotations
import glob, os, sys, datetime
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from mempages import read_all
from sqlpage import PAGE, leaf_rows, record, as_text

def find_pid():
    for p in glob.glob("/proc/[0-9]*/cmdline"):
        try:
            c = open(p, "rb").read()
        except OSError:
            continue
        if c.startswith(b"/usr/bin/wechat\x00"):
            return int(p.split("/")[2])
    return 0

def selfconsistent(pg: bytes) -> bool:
    if len(pg) != PAGE or pg[0] != 0x0D:
        return False
    ncell = int.from_bytes(pg[3:5], "big")
    if not (0 < ncell < 600):
        return False
    cs = int.from_bytes(pg[5:7], "big") or 65536
    if not (8 + ncell * 2 <= cs <= PAGE):
        return False
    for c in range(ncell):
        off = int.from_bytes(pg[8 + 2 * c:10 + 2 * c], "big")
        if not (cs <= off < PAGE):
            return False
    return True

def find_leaves(pid=None, limit=2000):
    pid = pid or find_pid()
    out = []
    for base, data, desc in read_all(pid):
        n = len(data)
        i = data.find(b"\x0d")
        while 0 <= i <= n - PAGE:
            pg = data[i:i + PAGE]
            if selfconsistent(pg):
                rows = leaf_rows(pg)
                good = [r for r in rows if record(r[1])]
                if len(good) >= 2:
                    out.append((base + i, pg, rows))
            i = data.find(b"\x0d", i + 1)
        if len(out) >= limit:
            break
    return pid, out

# Msg_ 表列序（实测 DDL）
MSG_COLS = ["local_id", "server_id", "local_type", "sort_seq",
            "real_sender_id", "create_time", "status", "upload_status",
            "download_status", "server_seq", "origin_source",
            "source", "message_content", "compress_content",
            "packed_info_data"]

def as_msg(v):
    """把 15 列 record 识别成消息；不像就返回 None。"""
    if not v or len(v) < 13:
        return None
    ct = v[5]
    if not isinstance(ct, int) or not (1500000000 < ct < 2000000000):
        return None
    mc = v[12]
    if not isinstance(mc, bytes):
        return None
    return dict(
        local_id=v[0], server_id=v[1], local_type=v[2], sort_seq=v[3],
        real_sender_id=v[4], create_time=ct,
        source=as_text(v[11]) if isinstance(v[11], bytes) else v[11],
        content=mc.decode("utf-8", "replace"),
    )

if __name__ == "__main__":
    pid, leaves = find_leaves()
    print(f"[i] pid={pid} 自洽叶子页 = {len(leaves)}")
    msgs = {}
    for addr, pg, rows in leaves:
        for rid, pl, tr in rows:
            m = as_msg(record(pl))
            if m:
                msgs[(m["server_id"], m["local_id"])] = m
    print(f"[i] 去重后消息 = {len(msgs)}")
    for m in sorted(msgs.values(), key=lambda x: x["create_time"])[:30]:
        ts = datetime.datetime.fromtimestamp(m["create_time"]).strftime("%m-%d %H:%M")
        print(f"  {ts} type={m['local_type']:>3} sid={m['server_id']} "
              f"{m['content'][:50]!r}")
