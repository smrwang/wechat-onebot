#!/usr/bin/env python3
"""从微信进程内存提取所有明文 SQLite 页并重建可查询视图。"""
from __future__ import annotations
import glob, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from mempages import read_all, page_info
from sqlpage import (PAGE, leaf_rows, record, as_text, page_type,
                     bt_offset, cells, rv, index_rows)

def find_db_pid():
    for p in glob.glob("/proc/[0-9]*/cmdline"):
        try:
            c = open(p, "rb").read()
        except OSError:
            continue
        if c.startswith(b"/usr/bin/wechat\x00") or c.startswith(b"/opt/wechat/wechat\x00"):
            return int(p.split("/")[2])
    return 0

def collect(pg_find=(b"SQLite format 3\x00",)):
    pid = int(os.environ.get("WX_PID") or 0) or find_db_pid()
    dbs = {}   # (cc, npages) -> {'schema':[...], 'pages':[pg...], ...}
    nones = 0
    for base, data, desc in read_all(pid):
        i = 0
        while True:
            i = data.find(pg_find[0], i)
            if i < 0:
                break
            pg = data[i:i + PAGE]
            if len(pg) == PAGE:
                try:
                    info = page_info(pg)
                except Exception:
                    info = None
                if info and info["page_size"] == PAGE and 0 < info["page_count"] < 100000:
                    key = (info["change_counter"], info["page_count"])
                    e = dbs.setdefault(key, {"info": info, "pages": [], "addr": base + i})
                    e["pages"].append(pg)
            i += 1
    return pid, dbs

if __name__ == "__main__":
    pid, dbs = collect()
    print(f"[i] pid={pid} 库数={len(dbs)}")
    for (cc, np_), e in sorted(dbs.items(), key=lambda kv: -kv[1]["info"]["page_count"])[:15]:
        info = e["info"]
        print(f"  cc={cc} npages={np_} 抓到 {len(e['pages'])} 页  @0x{e['addr']:x}")
