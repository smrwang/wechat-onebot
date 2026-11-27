#!/usr/bin/env python3
"""SQLite 页解析（相对整页绝对偏移，页1 的 b-tree 头在 byte 100）。

关键事实（实测确认）：
  - 页 1 前 100 字节是 SQLite 文件头，其 b-tree 页头从 byte 100 开始
  - **cell pointer array 中的偏移是相对整页起始（pg[0]）的绝对偏移**
    （页1 也一样，不是相对 byte 100）
  - cell 布局：[payload_len varint][rowid varint][payload]
"""
from __future__ import annotations
import struct

PAGE = 4096


def rv(buf, i):
    v = 0
    for k in range(9):
        if i + k >= len(buf):
            return None, i
        b = buf[i + k]
        v = (v << 7) | (b & 0x7F)
        if not b & 0x80:
            return v, i + k + 1
    return None, i


def bt_offset(pg: bytes) -> int:
    """b-tree 页头在页内的偏移：页1 = 100，其他 = 0。"""
    return 100 if pg[:16] == b"SQLite format 3\x00" else 0


def page_type(pg: bytes) -> int:
    o = bt_offset(pg)
    return pg[o] if len(pg) > o else -1


def cells(pg: bytes):
    """返回整页绝对偏移的 cell 指针列表。"""
    o = bt_offset(pg)
    if len(pg) < o + 8:
        return []
    ncell = struct.unpack(">H", pg[o + 3:o + 5])[0]
    out = []
    for c in range(ncell):
        p = o + 8 + c * 2
        if p + 2 > len(pg):
            break
        off = struct.unpack(">H", pg[p:p + 2])[0]
        if 0 < off < len(pg):
            out.append(off)
    return out


def leaf_rows(pg: bytes):
    """表叶子页（0x0d）：返回 [(rowid, payload)]。"""
    if page_type(pg) != 0x0D:
        return []
    out = []
    for off in cells(pg):
        plen, i = rv(pg, off)
        if plen is None:
            continue
        rowid, i = rv(pg, i)
        if rowid is None:
            continue
        payload = pg[i:i + plen]
        if len(payload) != plen:
            # overflow 页：本页只存前缀，标记 truncated
            payload = pg[i:]
            out.append((rowid, payload, True))
            continue
        out.append((rowid, payload, False))
    return out


def index_rows(pg: bytes):
    """索引叶子页（0x0a）：返回 [payload]。"""
    if page_type(pg) != 0x0A:
        return []
    out = []
    for off in cells(pg):
        plen, i = rv(pg, off)
        if plen is None:
            continue
        out.append(pg[i:i + plen])
    return out


def record(payload: bytes):
    """解析 record，返回 list；解析失败返回 None（不做猜测）。"""
    hlen, i = rv(payload, 0)
    if hlen is None or hlen > len(payload):
        return None
    types = []
    while i < hlen:
        t, i = rv(payload, i)
        if t is None:
            return None
        types.append(t)
    vals = []
    off = hlen
    for t in types:
        n = 0
        if t == 0:
            vals.append(None)
            continue
        if 1 <= t <= 4:
            n = t
            v = int.from_bytes(payload[off:off + n], "big", signed=True) if off + n <= len(payload) else None
            vals.append(v)
        elif t == 5:
            n = 6
            vals.append(int.from_bytes(payload[off:off + n], "big", signed=True) if off + n <= len(payload) else None)
        elif t == 6:
            n = 8
            vals.append(int.from_bytes(payload[off:off + n], "big", signed=True) if off + n <= len(payload) else None)
        elif t == 7:
            n = 8
            vals.append(struct.unpack(">d", payload[off:off + 8])[0] if off + n <= len(payload) else None)
        elif t == 8:
            vals.append(0)
        elif t == 9:
            vals.append(1)
        elif t >= 12:
            n = (t - 12) // 2
            vals.append(payload[off:off + n] if off + n <= len(payload) else None)
        else:
            return None
        off += n
    return vals


def as_text(v):
    if isinstance(v, bytes):
        return v.decode("utf-8", "replace")
    return v
