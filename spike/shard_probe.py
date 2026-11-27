#!/usr/bin/env python3
"""分片枚举与去重核查（S7）

在**已解密**的库目录上工作（先跑 keydump.py + wcdb_decrypt.py）。

用法：
  shard_probe.py --dir /tmp/wxdb            # 枚举所有 message_*.db / Msg_* 表 / 行数
  shard_probe.py --dir /tmp/wxdb --dedup    # 顺便查 svrId 跨分片重复（应接近 0）
  shard_probe.py --dir /tmp/wxdb --watch-plan   # 输出应被 inotify 监视的路径全集（对齐设计 §3.3.3）

说明：小号通常只有 message_0.db，甚至空库；分片轮转需要数据量，属 Tier-B。
"""
from __future__ import annotations

import argparse
import glob
import os
import sqlite3
import sys

SVRID_CANDIDATES = ("serverId", "msgSvrId", "svrid", "MsgSvrId", "SvrId", "server_id")


def db_files(root: str):
    pat = os.path.join(root, "**", "*.db")
    return sorted(glob.glob(pat, recursive=True))


def open_ro(p: str):
    return sqlite3.connect(f"file:{p}?mode=ro", uri=True)


def pick_col(cols, cands):
    low = {c.lower(): c for c in cols}
    for c in cands:
        if c.lower() in low:
            return low[c.lower()]
    return None


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--dir", required=True)
    ap.add_argument("--dedup", action="store_true")
    ap.add_argument("--watch-plan", action="store_true")
    a = ap.parse_args()

    files = db_files(a.dir)
    if not files:
        print(f"{a.dir} 下没有 .db（先跑 wcdb_decrypt.py）")
        return 2

    total_rows = 0
    shard_rows: list[tuple[str, int]] = []
    svr_seen: dict = {}
    dup = 0

    for f in files:
        try:
            con = open_ro(f)
        except Exception as e:
            print(f"  跳过 {f}: {e}")
            continue
        tabs = [r[0] for r in con.execute(
            "SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")]
        msgs = [t for t in tabs if t.lower().startswith("msg_")]
        rows = 0
        for t in msgs:
            try:
                n = con.execute(f'SELECT COUNT(*) FROM "{t}"').fetchone()[0]
            except Exception:
                n = -1
            rows += max(n, 0)
            if a.dedup:
                cols = [d[1] for d in con.execute(f'PRAGMA table_info("{t}")')]
                sc = pick_col(cols, SVRID_CANDIDATES)
                if sc:
                    for (v,) in con.execute(f'SELECT "{sc}" FROM "{t}"'):
                        if v in (None, 0, ""):
                            continue
                        if v in svr_seen:
                            dup += 1
                        else:
                            svr_seen[v] = (os.path.basename(f), t)
        total_rows += rows
        print(f"  {os.path.relpath(f, a.dir)}: tables={len(tabs)} msg_tables={len(msgs)} rows={rows}")
        if msgs:
            shard_rows.append((os.path.basename(f), rows))
        con.close()

    print(f"\n库文件 {len(files)} 个，消息总行数 {total_rows}")
    if shard_rows:
        shard_rows.sort(key=lambda kv: -kv[1])
        print("分片行数 Top:", shard_rows[:5])
        if len(shard_rows) > 1:
            print(f"⚠️ 检测到 {len(shard_rows)} 个含消息的分片（可验证跨分片）")
        else:
            print("ℹ️ 只有一个消息分片（小号正常）——分片轮转属 Tier-B，未验证")
    if a.dedup:
        print(f"svrId 跨分片重复: {dup}（应为 0；非 0 说明去重逻辑或游标有问题）")

    if a.watch_plan:
        print("\n应被 inotify 监视的路径（对齐设计 §3.3.3）：")
        msgdir = os.path.join(a.dir, "message")
        if os.path.isdir(msgdir):
            print(f"  W1 目录: {os.path.relpath(msgdir, a.dir)}/  (IN_CREATE|IN_MOVED_TO)")
            for f in sorted(glob.glob(os.path.join(msgdir, "message_*.db"))):
                print(f"  W2/W3: {os.path.relpath(f, a.dir)}-wal  (IN_MODIFY|IN_MOVE_SELF|IN_DELETE_SELF)")
                print(f"  W4   : {os.path.relpath(f, a.dir)}      (IN_MOVE_SELF|IN_DELETE_SELF)")
        else:
            print("  ⚠️ 未找到 message/ 子目录 —— 目录结构可能与假设不同，需按实际调整枚举规则")
    return 0


if __name__ == "__main__":
    sys.exit(main())
