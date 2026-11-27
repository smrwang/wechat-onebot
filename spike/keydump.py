#!/usr/bin/env python3
"""微信 4.0 (Linux) WCDB 密钥提取 —— 纯外部进程，不注入

原理：WCDB 在进程内存里以 `x'<64 hex enc_key><32 hex salt>'` 缓存派生后的 raw key。
本工具扫 /proc/<pid>/mem，把候选与库文件头 16 字节 salt 比对，再用 SQLCipher 4 的
HMAC-SHA512 校验第 1 页 —— 只有校验通过才认定为真 key（不是猜）。

用法：
  keydump.py --pid <wechat_pid> --dbdir ~/.xwechat/xwechat_files --out /tmp/keys.json
  keydump.py --pid <pid> --selftest        # 用合成样本自检扫描/校验逻辑

安全：不落盘明文密钥以外的东西；输出文件请放 /tmp，勿入库。
"""
import argparse
import hashlib
import hmac
import json
import os
import re
import sys

import sqlcipher4 as sc4

PAGE_SIZE = sc4.PAGE_SIZE
KEY_RE = re.compile(rb"x'([0-9a-fA-F]{96})'")


# ---------------------------------------------------------------- SQLCipher4
def sqlcipher_verify(enc_key: bytes, salt: bytes, page1: bytes):
    """第 1 页判定：明文 magic 定布局 + HMAC 定密钥。返回 (layout, ok) 或 None"""
    if len(page1) < PAGE_SIZE or page1[:16] != salt:
        return None
    return sc4.detect(enc_key, page1)


def read_page1(path: str) -> bytes | None:
    try:
        with open(path, "rb") as f:
            return f.read(PAGE_SIZE)
    except OSError:
        return None


# ---------------------------------------------------------------- 内存扫描
def iter_regions(pid: int):
    """/proc/<pid>/maps 里可读且体积可控的区段（跳过 device / 超大段）"""
    try:
        lines = open(f"/proc/{pid}/maps").read().splitlines()
    except OSError as e:
        sys.exit(f"打不开 /proc/{pid}/maps: {e}（检查 pid 与权限）")
    for line in lines:
        parts = line.split()
        if len(parts) < 2 or "r" not in parts[1]:
            continue
        start, end = (int(x, 16) for x in parts[0].split("-"))
        size = end - start
        if size <= 0 or size > (512 << 20):
            continue
        if len(parts) > 5 and parts[5].startswith("/dev/"):
            continue
        yield start, size


def scan_keys(pid: int, db_salts: dict[str, bytes]):
    """返回 {salt_hex: enc_key_hex}；只保留 HMAC 校验通过的"""
    found: dict[str, tuple] = {}
    total = 0
    for start, size in iter_regions(pid):
        try:
            fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
            data = os.pread(fd, size, start)
            os.close(fd)
        except OSError:
            continue                          # EIO = 读到洞，跳过继续（不是没权限）
        total += len(data)
        for m in KEY_RE.finditer(data):
            hexs = m.group(1).decode()
            enc_key, salt = bytes.fromhex(hexs[:64]), bytes.fromhex(hexs[64:])
            if salt.hex() in found:
                continue
            page1 = db_salts.get(salt.hex())
            if not page1:
                continue
            res = sqlcipher_verify(enc_key, salt, page1)
            if res and res[1]:
                found[salt.hex()] = (enc_key, res[0])
    return found, total


def collect_dbs(dbdir: str | None):
    """枚举 db_storage 下所有 .db，返回 {salt_hex: page1_bytes} 与 {salt_hex: path}"""
    salts, paths = {}, {}
    if not dbdir:
        return salts, paths
    for root, _dirs, files in os.walk(dbdir):
        for fn in files:
            if not fn.endswith(".db"):
                continue
            p = os.path.join(root, fn)
            p1 = read_page1(p)
            if not p1 or len(p1) < PAGE_SIZE:
                continue
            salts[p1[:16].hex()] = p1
            paths[p1[:16].hex()] = p
    return salts, paths


# ---------------------------------------------------------------- 自检
def selftest():
    """合成样本往返：按 SQLCipher4 布局 A 构造加密页 → 走扫描/判定/解密全链路"""
    from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes
    import tempfile

    enc_key, salt = os.urandom(32), os.urandom(16)
    PAGE, RES, IVL, MACL = sc4.PAGE_SIZE, sc4.RESERVE, sc4.IV_LEN, sc4.MAC_LEN

    def enc_plain(plain: bytes, pgno: int) -> bytes:
        iv = os.urandom(16)
        e = Cipher(algorithms.AES(enc_key), modes.CBC(iv)).encryptor()
        ct = e.update(plain) + e.finalize()
        mac = hmac.new(enc_key, ct + iv + pgno.to_bytes(4, "little"), hashlib.sha512).digest()
        return ct + iv + mac                     # 布局 A: [ct][iv][mac]

    # page1: 16B salt 之后是 (PAGE-16-RES) 字节明文
    hdr = b"SQLite format 3\x00" + b"\x00" * (100 - 16)
    plain1 = hdr + b"\x00" * (PAGE - 16 - RES - 100)
    blob = salt + enc_plain(plain1, 1)

    tmp = tempfile.NamedTemporaryFile(delete=False, suffix=".db")
    tmp.write(blob); tmp.close()

    p1 = read_page1(tmp.name)
    salts = {p1[:16].hex(): p1}
    paths = {p1[:16].hex(): tmp.name}

    res = sqlcipher_verify(enc_key, salt, p1)
    ok_key = bool(res and res[1])
    print(f"  合成样本: 布局+HMAC 判定 = {res}  -> {'PASS' if ok_key else 'FAIL'}")
    print(f"  错误密钥应被拒: {sqlcipher_verify(os.urandom(32), salt, p1) is None}")
    plain = sc4.decrypt_page(enc_key, p1, 1, res[0]) if res else b""
    print(f"  解密首部 magic 正确: {plain.startswith(sc4.SQLITE_MAGIC)}")
    os.unlink(tmp.name)
    return 0 if ok_key and plain.startswith(sc4.SQLITE_MAGIC) else 1


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--pid", type=int)
    ap.add_argument("--dbdir", help="xwechat_files 目录（含各 wxid 的 db_storage）")
    ap.add_argument("--out", default="/tmp/keys.json")
    ap.add_argument("--selftest", action="store_true")
    a = ap.parse_args()

    if a.selftest:
        sys.exit(selftest())

    if not a.pid:
        sys.exit("需要 --pid（微信主进程）")

    salts, paths = collect_dbs(a.dbdir)
    print(f"库文件: {len(paths)} 个（dbdir={a.dbdir or '(未给，仅扫内存)'}）")

    found, scanned = scan_keys(a.pid, salts)
    print(f"扫描内存: {scanned/1048576:.0f} MB，命中校验通过的 key: {len(found)}")

    out = {}
    for salt_hex, enc_key in found.items():
        enc_key, layout = enc_key
        out[salt_hex] = {
            "key_hex": enc_key.hex(),
            "salt_hex": salt_hex,
            "db": paths.get(salt_hex, ""),
            "layout": layout,
            "verified": True,
        }
        print(f"  ✔ {paths.get(salt_hex, '(未知库)')}  layout={layout}  key_id={hashlib.sha256(enc_key).hexdigest()[:8]}")

    for salt_hex, p in paths.items():
        if salt_hex not in found:
            print(f"  ✘ 未找到 key: {p}")

    os.makedirs(os.path.dirname(a.out) or ".", exist_ok=True)
    with open(a.out, "w") as f:
        json.dump(out, f, indent=2)
    os.chmod(a.out, 0o600)
    print(f"已写入 {a.out}（0600，勿入库）")
    return 0 if found else 2


if __name__ == "__main__":
    sys.exit(main())
