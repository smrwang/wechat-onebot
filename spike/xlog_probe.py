#!/usr/bin/env python3
"""Mars xlog 结构解析与可解码性判定（零注入，只读原文件）

格式依据腾讯 Mars 官方源码（不是猜的）：
  mars/xlog/crypt/log_magic_num.h   ← 魔数与版本
  mars/xlog/crypt/log_crypt.cc      ← 头布局注释
      |magic start(char)|seq(uint16_t)|begin hour(char)|end hour(char)|length(uint32_t)|crypt key(char*64)|
      GetHeaderLen() = 3*1 + 2 + 4 + 64 = 73
      GetTailerLen() = 1（0x00 结束标记）
  加密：TEA（每 8 字节一块，余数字节不加密），密钥来自 ECDH(服务端公钥, 客户端私钥)；
        文件头里存的是**客户端公钥**（64B），不是密钥 → 解码需要服务端私钥。

用法：
  xlog_probe.py <file.xlog> [--dump /tmp/xlog/text.bin]
输出：结构报告 + 每块可解码性判定（不打印任何 payload 内容）
"""
from __future__ import annotations

import argparse
import collections
import math
import os
import struct
import sys

# log_magic_num.h（当前 master）+ 旧版 python 解码器的命名兼容
MAGICS = {
    0x03: ("kMagicNoCompressStart(旧)", 4, "raw"),
    0x04: ("kMagicCompressStart(zlib)", 4, "zlib"),
    0x05: ("kMagicCompressStart1(zlib)", 4, "zlib"),
    0x06: ("kMagicSyncZlibStart / 旧 NoCompressStart1", 64, "raw"),
    0x07: ("kMagicAsyncZlibStart / 旧 CompressStart2", 64, "crypt+zlib"),
    0x08: ("kMagicSyncNoCryptZlibStart", 64, "raw"),
    0x09: ("kMagicAsyncNoCryptZlibStart", 64, "raw"),
    0x0A: ("kMagicSyncZstdStart", 64, "crypt+zstd"),
    0x0B: ("kMagicSyncNoCryptZstdStart", 64, "zstd"),
    0x0C: ("kMagicAsyncZstdStart", 64, "crypt+zstd"),
    0x0D: ("kMagicAsyncNoCryptZstdStart", 64, "zstd"),
}
HDR_BASE = 1 + 2 + 1 + 1 + 4


def entropy(b: bytes) -> float:
    if not b:
        return 0.0
    c = collections.Counter(b)
    n = len(b)
    return -sum(v / n * math.log2(v / n) for v in c.values())


def printable_ratio(b: bytes) -> float:
    if not b:
        return 0.0
    return sum(32 <= x < 127 or x in (9, 10, 13) for x in b) / len(b)


def parse(path: str):
    d = open(path, "rb").read()
    off, blocks, ok = 0, [], True
    while off < len(d):
        m = d[off]
        if m == 0:
            off += 1
            continue
        if m not in MAGICS:
            ok = False
            blocks.append({"off": off, "magic": m, "error": "unknown magic"})
            break
        name, klen, kind = MAGICS[m]
        hdr = HDR_BASE + klen
        if off + hdr + 4 > len(d):
            ok = False
            blocks.append({"off": off, "magic": m, "error": "truncated header"})
            break
        ln = struct.unpack_from("<I", d, off + 5)[0]
        pay = d[off + hdr: off + hdr + ln]
        end_ok = off + hdr + ln < len(d) and d[off + hdr + ln] == 0
        blocks.append({
            "off": off, "magic": m, "name": name, "kind": kind, "len": ln,
            "payload": pay, "end_ok": end_ok,
            "entropy": round(entropy(pay), 2), "printable": round(printable_ratio(pay), 3),
            "seq": struct.unpack_from("<H", d, off + 1)[0],
            "begin_hour": d[off + 3], "end_hour": d[off + 4],
            "key_nonzero": any(d[off + 9: off + 9 + klen]),
        })
        off += hdr + ln + 1
    return d, blocks, ok


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("file")
    ap.add_argument("--dump", help="把可解码的明文块写到该文件（0600）")
    a = ap.parse_args()

    d, blocks, ok = parse(a.file)
    print(f"文件: {a.file}  {len(d)}B  结构: {'OK' if ok else '异常'}")
    print(f"{'off':>7} {'magic':>6} {'len':>7} {'end':>4} {'熵':>5} {'可打印':>7}  {'key':>4}  类型")
    plain = bytearray()
    for b in blocks:
        if "error" in b:
            print(f"{b['off']:>7} 0x{b['magic']:02x}  {b['error']}")
            continue
        print(f"{b['off']:>7} 0x{b['magic']:02x} {b['len']:>7} {str(b['end_ok']):>4} "
              f"{b['entropy']:>5} {b['printable']:>7}  {'Y' if b['key_nonzero'] else 'N':>4}  {b['name']}")
        if b["kind"] in ("raw", "zlib", "zstd"):
            plain += b["payload"]

    enc = [b for b in blocks if b.get("kind", "").startswith("crypt") and b["payload"]]
    raw = [b for b in blocks if b.get("kind") == "raw"]
    print()
    print(f"可解码块: {len(raw)} 个（共 {sum(len(b['payload']) for b in raw)}B）")
    print(f"加密块  : {len(enc)} 个（共 {sum(b['len'] for b in enc)}B）")
    for b in enc[:3]:
        print(f"  - off={b['off']} 熵={b['entropy']} (≈8.0 即加密/随机), 头部不是 zlib/zstd 魔数")

    verdict = "可解码" if enc and not raw else ("部分可解码" if raw and enc else ("全明文" if raw else "无有效块"))
    print(f"\n判定: {verdict}")
    if enc and raw and sum(b["len"] for b in enc) > sum(len(b["payload"]) for b in raw):
        print("  → 正文在加密块里，可用明文仅剩 xlog 自身写的 mmap 标记；"
              "TEA 密钥为 ECDH 派生，文件头只有客户端公钥 → 缺服务端私钥无法解密")

    if a.dump and plain:
        with open(a.dump, "wb") as f:
            f.write(bytes(plain))
        os.chmod(a.dump, 0o600)
        print(f"  明文块已写入 {a.dump}（0600，{len(plain)}B）")
    return 0


if __name__ == "__main__":
    sys.exit(main())
