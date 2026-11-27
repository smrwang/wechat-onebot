#!/usr/bin/env python3
"""SQLCipher 4 页解密/校验（微信 4.0 WCDB 用）

参数（社区已验证，与 Windows 4.0 同源）：
  AES-256-CBC，HMAC-SHA512，page_size 4096，reserve 80（IV 16 + MAC 64）

页布局：不靠记忆，靠**两个密码学/结构 oracle 现场判定**
  1) 解密后第 1 页必须以 b"SQLite format 3\\x00" 开头  → 确定 IV 位置
  2) HMAC-SHA512(ct || iv || pgno_le32) == 页尾 64B     → 确定密钥正确

支持两种候选布局：
  A（SQLCipher4 默认）: [ct][iv16][mac64]     page1 的 ct 从 16 开始（前 16B 是 salt）
  B（旧式）:            [iv16][ct][mac64]
"""
from __future__ import annotations

import hashlib
import hmac

from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes

PAGE_SIZE = 4096
RESERVE = 80
IV_LEN = 16
MAC_LEN = 64
SQLITE_MAGIC = b"SQLite format 3\x00"


def _split(page: bytes, layout: str, pgno: int):
    """返回 (iv, ct, mac)；page 为该页完整 4096B（page1 含 16B salt 前缀）"""
    off = 16 if pgno == 1 else 0          # page1 前 16B 是 salt
    body = page[off:PAGE_SIZE]
    if layout == "A":                      # ct | iv | mac
        usable = PAGE_SIZE - RESERVE       # 4016
        ct = page[off:usable]
        iv = page[usable:usable + IV_LEN]
        mac = page[usable + IV_LEN:usable + IV_LEN + MAC_LEN]
    elif layout == "B":                    # iv | ct | mac
        iv = page[off:off + IV_LEN]
        ct = page[off + IV_LEN:PAGE_SIZE - MAC_LEN]
        mac = page[PAGE_SIZE - MAC_LEN:PAGE_SIZE]
    else:
        raise ValueError(layout)
    return iv, ct, mac


def verify_hmac(enc_key: bytes, iv: bytes, ct: bytes, mac: bytes, pgno: int) -> bool:
    h = hmac.new(enc_key, ct + iv + pgno.to_bytes(4, "little"), hashlib.sha512).digest()
    return hmac.compare_digest(h, mac)


def decrypt_page(enc_key: bytes, page: bytes, pgno: int, layout: str = "A") -> bytes:
    """返回明文页内容（长度 = 4016 或 page1 的 4000），不含 reserve"""
    iv, ct, _mac = _split(page, layout, pgno)
    if len(ct) % 16:
        ct = ct[:len(ct) - (len(ct) % 16)]
    d = Cipher(algorithms.AES(enc_key), modes.CBC(iv)).decryptor()
    return d.update(ct) + d.finalize()


def detect(enc_key: bytes, page1: bytes) -> tuple[str, bool] | None:
    """对第 1 页判定布局与密钥。返回 (layout, hmac_ok) 或 None"""
    if len(page1) < PAGE_SIZE:
        return None
    for layout in ("A", "B"):
        try:
            plain = decrypt_page(enc_key, page1, 1, layout)
        except Exception:
            continue
        if not plain.startswith(SQLITE_MAGIC):
            continue
        iv, ct, mac = _split(page1, layout, 1)
        return layout, verify_hmac(enc_key, iv, ct, mac, 1)
    return None


def decrypt_file(path: str, enc_key: bytes, layout: str = "A", out_path: str | None = None) -> dict:
    """整库解密成可直接用 sqlite3 打开的明文库（reserve 区补零）"""
    info = {"pages": 0, "bad_hmac": 0, "out": out_path}
    with open(path, "rb") as f:
        data = f.read()
    total = len(data) // PAGE_SIZE
    buf = bytearray()
    for i in range(total):
        pgno = i + 1
        page = data[i * PAGE_SIZE:(i + 1) * PAGE_SIZE]
        iv, ct, mac = _split(page, layout, pgno)
        if not verify_hmac(enc_key, iv, ct, mac, pgno):
            info["bad_hmac"] += 1
        plain = decrypt_page(enc_key, page, pgno, layout)
        buf += plain + b"\x00" * (PAGE_SIZE - len(plain))
        info["pages"] += 1
    if out_path:
        with open(out_path, "wb") as f:
            f.write(buf)
    info["bytes"] = len(buf)
    return info
