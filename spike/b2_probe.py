#!/usr/bin/env python3
"""B2 验证：从运行中的微信进程内存里找回 xlog 的 TEA 密钥（只读，不注入）

依据（Mars 官方实现 mars/xlog/crypt/log_crypt.cc）：
    LogCrypt(const char* _pubkey) {
        uECC_make_key(client_pubkey_, client_pri, ...);
        ecdh_key = shared_secret(svr_pubkey, client_pri);
        memcpy(tea_key_, ecdh_key, sizeof(tea_key_));   // uint32_t tea_key_[4] = 16B
    }
    SetHeaderInfo(): 把 client_pubkey_(64B) 原样写进每个块的头
  → 只要 tea_key_ 作为成员留在对象里，就能用「文件头里的 64B 公钥」定位对象，
    再在对象邻域里找 16B 的 TEA 密钥。

用法：
  b2_probe.py --xlog <file.xlog> --pid <wechat_pid> [--window 256]

安全：只读 /proc/<pid>/mem；不改内存、不注入、不改 xlog；输出不含密钥明文。
"""
from __future__ import annotations

import argparse
import os
import re
import struct
import sys
import zlib

MAGIC_HDR = {0x06: 64, 0x07: 64}
TEA_ROUNDS = 16
DELTA = 0x9E3779B9

# Mars 日志行的样子（用于"结构合理"判定，而不是靠可打印率）
LOG_LINE_RE = re.compile(rb"\[\d+,\d+\]\[\d{4}-\d{2}-\d{2} [^\]]*\]")


def tea_decrypt_block(block: bytes, key: bytes) -> bytes:
    """Mars TEA：每 8 字节一块独立解密（ECB 式），余数不加密"""
    k = list(struct.unpack("<4I", key))
    out = bytearray(block)
    for i in range(len(block) // 8):
        v0, v1 = struct.unpack_from("<2I", out, i * 8)
        s = (DELTA * TEA_ROUNDS) & 0xFFFFFFFF
        for _ in range(TEA_ROUNDS):
            v1 = (v1 - (((v0 << 4) + k[2]) ^ (v0 + s) ^ ((v0 >> 5) + k[3]))) & 0xFFFFFFFF
            v0 = (v0 - (((v1 << 4) + k[0]) ^ (v1 + s) ^ ((v1 >> 5) + k[1]))) & 0xFFFFFFFF
            s = (s - DELTA) & 0xFFFFFFFF
        struct.pack_into("<2I", out, i * 8, v0, v1)
    return bytes(out)


def looks_like_zlib(b: bytes) -> bool:
    return len(b) >= 2 and b[0] == 0x78 and b[1] in (0x01, 0x5E, 0x9C, 0xDA)


def parse_blocks(path: str):
    d = open(path, "rb").read()
    off, out = 0, []
    while off < len(d):
        m = d[off]
        if m == 0:
            off += 1
            continue
        if m not in MAGIC_HDR:
            break
        hdr = 1 + 2 + 1 + 1 + 4 + MAGIC_HDR[m]
        ln = struct.unpack_from("<I", d, off + 5)[0]
        out.append({
            "off": off, "magic": m, "len": ln,
            "field": d[off + 9:off + 73],
            "payload": d[off + hdr:off + hdr + ln],
            "end_ok": off + hdr + ln < len(d) and d[off + hdr + ln] == 0,
        })
        off += hdr + ln + 1
    return out


def iter_regions(pid: int):
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        if len(p) < 2 or "r" not in p[1]:
            continue
        s, e = (int(x, 16) for x in p[0].split("-"))
        if 0 < e - s <= (512 << 20):
            yield s, e - s


def scan_for(pid: int, needles: dict[bytes, str]):
    """在可读内存里找 64B 公钥锚点；返回 [(addr, region_bytes, needle)]"""
    hits = []
    for start, size in iter_regions(pid):
        try:
            fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
            data = os.pread(fd, size, start)
            os.close(fd)
        except OSError:
            continue
        for needle, tag in needles.items():
            i = data.find(needle)
            while i != -1:
                hits.append((start, i, data, tag))   # 绝对基址, region 内偏移
                i = data.find(needle, i + 1)
    return hits


def try_key(payload: bytes, key: bytes):
    """返回 (ok, why, decoded)。先用首块做廉价判定，命中后再全量解。"""
    head = tea_decrypt_block(payload[:16], key) if len(payload) >= 16 else b""
    if not (looks_like_zlib(head) or head.startswith(b"[")
            or head[:4] == b"\x28\xb5\x2f\xfd"):
        return False, "首块不似 zlib/zstd/日志", None
    full = tea_decrypt_block(payload, key)
    for name in ("zlib", "raw-deflate", "rawtext"):
        if name == "rawtext":
            out = full
        else:
            try:
                out = (zlib.decompress(full) if name == "zlib"
                       else zlib.decompress(full, -15))
            except Exception:
                continue
        if LOG_LINE_RE.search(out):
            return True, f"{name} 成功 + 日志行结构匹配", out
    return False, "可解密但解压/结构不符", None


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--xlog", required=True)
    ap.add_argument("--pid", type=int, required=True)
    ap.add_argument("--window", type=int, default=4096, help="在锚点前后搜索密钥的字节半径")
    ap.add_argument("--dump", help="命中后把明文写入该文件（0600）")
    a = ap.parse_args()

    blocks = parse_blocks(a.xlog)
    enc = [b for b in blocks if b["magic"] == 0x07 and b["payload"]]
    print(f"xlog: {len(blocks)} 块，其中加密块 {len(enc)} 个")
    if not enc:
        print("没有加密块，无需 B2"); return 2

    # 1) 收集锚点（文件头里的 64B 字段）
    needles = {b["field"]: f"field@off{b['off']}" for b in enc if any(b["field"])}
    print(f"锚点（64B 公钥候选）: {len(needles)} 种")

    # 2) 内存扫描
    hits = scan_for(a.pid, needles)
    print(f"内存命中: {len(hits)} 处")
    for start, i, _d, tag in hits[:10]:
        print(f"  0x{start + i:x}  <- {tag}")
    if not hits:
        print("未找到公钥锚点（进程可能已重启或用了新实例）")
        return 3

    # 3) 邻域搜 16B 密钥：用首块快速判定，命中后全量验证
    for start, i, data, tag in hits:
        lo = max(0, i - a.window)
        hi = min(len(data), i + 64 + a.window)
        cand_zone = data[lo:hi]
        needles_key = next(k for k, v in needles.items() if v == tag)
        print(f"\n验证 {tag} @0x{start + i:x}: 邻域 {len(cand_zone)}B 内枚举 16B 候选…")
        found = 0
        for j in range(0, len(cand_zone) - 16):
            key = cand_zone[j:j + 16]
            if not any(key) or key == needles_key[:16]:
                continue
            ok_all = True
            why_all = []
            decoded = bytearray()
            for blk in enc:
                ok, why, out = try_key(blk["payload"], key)
                if not ok:
                    ok_all = False
                    break
                why_all.append(why)
                decoded += out
            if ok_all:
                found += 1
                print(f"  ✅ 候选 #{found}（偏移 +{lo + j - data.find(needles_key)}，不打印密钥）"
                      f" → {len(enc)}/{len(enc)} 个加密块全部解出，共 {len(decoded)}B")
                print(f"     判据: {why_all[0]}")
                if a.dump:
                    open(a.dump, "wb").write(bytes(decoded))
                    os.chmod(a.dump, 0o600)
                    print(f"     明文已写入 {a.dump}（0600）")
                return 0
        if not found:
            print("  ✘ 邻域内无有效密钥")
    return 4


if __name__ == "__main__":
    sys.exit(main())
