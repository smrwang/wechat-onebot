#!/usr/bin/env python3
"""SQLite b-tree 页解析（只读，纯结构解析，不做任何猜测）。"""
from __future__ import annotations
import struct


def varint(buf: bytes, i: int):
    v = 0
    for k in range(9):
        if i + k >= len(buf):
            return None, i
        c = buf[i + k]
        v = (v << 7) | (c & 0x7F)
        if not c & 0x80:
            return v, i + k + 1
    return None, i


def page_type(pg: bytes) -> int:
    return pg[0] if pg else -1


def parse_leaf(pg: bytes):
    """解析表叶子页（0x0d），返回 [(rowid, payload)]。"""
    if page_type(pg) != 0x0D:
        return []
    ncell = struct.unpack(">H", pg[3:5])[0]
    out = []
    for c in range(ncell):
        off_pos = 8 + c * 2
        if off_pos + 2 > len(pg):
            break
        cell = struct.unpack(">H", pg[off_pos:off_pos + 2])[0]
        if cell >= len(pg):
            continue
        plen, p = varint(pg, cell)
        if plen is None:
            continue
        rowid, p = varint(pg, p)
        if rowid is None:
            continue
        payload = pg[p:p + plen]
        out.append((rowid, payload))
    return out


def parse_leaf_index(pg: bytes):
    """解析索引叶子页（0x0a），返回 [(payload_len, payload)]。"""
    if page_type(pg) != 0x0A:
        return []
    ncell = struct.unpack(">H", pg[3:5])[0]
    out = []
    for c in range(ncell):
        off_pos = 8 + c * 2
        if off_pos + 2 > len(pg):
            break
        cell = struct.unpack(">H", pg[off_pos:off_pos + 2])[0]
        if cell >= len(pg):
            continue
        plen, p = varint(pg, cell)
        if plen is None:
            continue
        out.append((plen, pg[p:p + plen]))
    return out


def record(payload: bytes):
    """解析 SQLite record，返回字段列表（bytes / int / float / None）。"""
    hlen, i = varint(payload, 0)
    if hlen is None or hlen > len(payload):
        return None
    types = []
    while i < hlen:
        t, i = varint(payload, i)
        if t is None:
            return None
        types.append(t)
    vals = []
    off = hlen
    for t in types:
        if t == 0:
            vals.append(None)
        elif t <= 4:
            n = (1, 2, 3, 4)[t - 1]
            if off + n > len(payload):
                return None
            vals.append(int.from_bytes(payload[off:off + n], "big", signed=True))
            off += n
        elif t == 5:
            n = 6
            if off + n > len(payload):
                return None
            vals.append(int.from_bytes(payload[off:off + n], "big", signed=True))
            off += n
        elif t == 6:
            n = 8
            if off + n > len(payload):
                return None
            vals.append(int.from_bytes(payload[off:off + n], "big", signed=True))
            off += n
        elif t == 7:
            if off + 8 > len(payload):
                return None
            vals.append(struct.unpack(">d", payload[off:off + 8])[0])
            off += 8
        elif t == 8:
            vals.append(0)
        elif t == 9:
            vals.append(1)
        elif t >= 12:
            n = (t - 12) // 2
            if off + n > len(payload):
                return None
            vals.append(payload[off:off + n])
            off += n
        else:
            return None
    return vals


def schema_rows(pg: bytes):
    """页 1 的 sqlite_master。"""
    if page_type(pg) != 0x0D:
        return []
    out = []
    for rowid, payload in parse_leaf(pg):
        v = record(payload)
        if v and len(v) >= 5:
            out.append(v)
    return out
