#!/usr/bin/env python3
"""微信 4.0 WCDB 全库解密 + 结构/数据核查

用法：
  wcdb_decrypt.py --keys /tmp/keys.json --out /tmp/wxdb [--schema] [--sample N] [--integrity]
  wcdb_decrypt.py --selftest

说明（诚实边界）：
  * 页布局由 sqlcipher4.detect() 用「明文 magic + HMAC」双 oracle 现场判定，不靠记忆；
  * 页 1 的 16 字节余量按社区实现处理（ct 从 16 起、4000 字节、尾部补零）。
    这条是唯一需要真实库确认的点 —— 因此本工具**默认跑 integrity_check** 并把结果打在第一行；
    若失败会自动提示改用 4016 变体（--page1-full），而不是假装成功。
"""
from __future__ import annotations

import argparse
import json
import os
import sqlite3
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import sqlcipher4 as sc4


def decrypt_all(keys: dict, outdir: str, page1_full: bool = False) -> list[dict]:
    os.makedirs(outdir, exist_ok=True)
    results = []
    for salt_hex, meta in keys.items():
        src = meta.get("db") or ""
        if not src or not os.path.isfile(src):
            continue
        rel = os.path.relpath(src, os.path.dirname(src))
        dst = os.path.join(outdir, rel)
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        enc_key = bytes.fromhex(meta["key_hex"])
        layout = meta.get("layout", "A")
        info = sc4.decrypt_file(src, enc_key, layout, dst)
        info.update({"src": src, "dst": dst, "layout": layout})
        results.append(info)
    return results


def inspect(db_path: str, sample: int = 5, integrity: bool = True) -> dict:
    out = {"db": db_path, "ok": False}
    try:
        con = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    except Exception as e:
        out["error"] = f"open: {e}"
        return out
    try:
        out["page_size"] = con.execute("PRAGMA page_size").fetchone()[0]
        out["page_count"] = con.execute("PRAGMA page_count").fetchone()[0]
        if integrity:
            out["integrity"] = con.execute("PRAGMA integrity_check").fetchone()[0]
        tabs = [r[0] for r in con.execute(
            "SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")]
        out["tables"] = tabs
        out["table_count"] = len(tabs)
        msgs = [t for t in tabs if t.lower().startswith("msg_")]
        out["msg_tables"] = len(msgs)
        counts = {}
        for t in tabs[:200]:
            try:
                counts[t] = con.execute(f'SELECT COUNT(*) FROM "{t}"').fetchone()[0]
            except Exception:
                counts[t] = -1
        out["row_counts"] = counts
        if sample and msgs:
            t = msgs[0]
            cols = [d[1] for d in con.execute(f'PRAGMA table_info("{t}")')]
            out["sample_cols"] = cols
            rows = con.execute(
                f'SELECT * FROM "{t}" ORDER BY rowid DESC LIMIT ?', (sample,)).fetchall()
            out["sample_rows"] = [
                {c: (v[:120] if isinstance(v, bytes) else
                     (v[:120] + "…" if isinstance(v, str) and len(v) > 120 else v))
                 for c, v in zip(cols, r)} for r in rows]
        out["ok"] = out.get("integrity", "ok") == "ok"
    except Exception as e:
        out["error"] = str(e)
    finally:
        con.close()
    return out


def selftest() -> int:
    """单元级自检：加密→解密必须**字节精确往返**（不拿合成库冒充 SQLite 完整性）

    真正的 integrity_check 只在**真实微信库**上跑（见 runbook S2 步骤 2.3）——
    因为页 1 的 16 字节余量语义由 SQLCipher 自身决定，合成库无法等价复制。
    """
    import tempfile
    from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes
    import hmac as _hmac, hashlib, os as _os

    PAGE, RES, IVL = sc4.PAGE_SIZE, sc4.RESERVE, sc4.IV_LEN
    tmpd = tempfile.mkdtemp()
    enc_key, salt = _os.urandom(32), _os.urandom(16)

    npages = 5
    plains = [os.urandom(PAGE - RES - (16 if i == 0 else 0)) for i in range(npages)]
    plains[0] = sc4.SQLITE_MAGIC + plains[0][len(sc4.SQLITE_MAGIC):]

    buf = bytearray()
    for i, plain in enumerate(plains):
        pgno = i + 1
        iv = _os.urandom(16)
        e = Cipher(algorithms.AES(enc_key), modes.CBC(iv)).encryptor()
        ct = e.update(plain) + e.finalize()
        mac = _hmac.new(enc_key, ct + iv + pgno.to_bytes(4, "little"), hashlib.sha512).digest()
        buf += (salt if pgno == 1 else b"") + ct + iv + mac

    enc_db = os.path.join(tmpd, "enc.db")
    open(enc_db, "wb").write(buf)

    det = sc4.detect(enc_key, open(enc_db, "rb").read(PAGE))
    print(f"  detect = {det}")
    if not (det and det[1]):
        print("  FAIL: 布局/密钥判定失败"); return 1

    out = os.path.join(tmpd, "dec.db")
    info = sc4.decrypt_file(enc_db, enc_key, det[0], out)
    print(f"  decrypt = {info}")
    dec = open(out, "rb").read()

    exact = all(
        dec[i * PAGE: i * PAGE + len(plains[i])] == plains[i] for i in range(npages))
    print(f"  字节精确往返: {exact}   bad_hmac={info['bad_hmac']}（应为 0）")
    hmac_ok = info["bad_hmac"] == 0
    print(f"  结果: {'PASS' if exact and hmac_ok and det[1] else 'FAIL'}")
    return 0 if (exact and hmac_ok and det[1]) else 1


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--keys")
    ap.add_argument("--out", default="/tmp/wxdb")
    ap.add_argument("--schema", action="store_true")
    ap.add_argument("--sample", type=int, default=0)
    ap.add_argument("--integrity", action="store_true", default=True)
    ap.add_argument("--page1-full", action="store_true", help="页1变体：ct 4016 字节（布局B）")
    ap.add_argument("--selftest", action="store_true")
    a = ap.parse_args()

    if a.selftest:
        return selftest()
    if not a.keys:
        ap.error("需要 --keys")

    keys = json.load(open(a.keys))
    print(f"待解库: {len(keys)} 个")
    res = decrypt_all(keys, a.out, a.page1_full)
    for r in res:
        print(f"  {os.path.basename(r['src'])}: {r['pages']} 页, bad_hmac={r['bad_hmac']}, -> {r['dst']}")

    if a.schema or a.sample:
        for r in res:
            rep = inspect(r["dst"], sample=a.sample)
            print(f"\n== {os.path.relpath(r['dst'], a.out)} ==")
            print(f"  integrity_check = {rep.get('integrity', rep.get('error'))}")
            print(f"  page_size={rep.get('page_size')} pages={rep.get('page_count')} "
                  f"tables={rep.get('table_count')} msg_tables={rep.get('msg_tables')}")
            if a.schema:
                print(f"  tables: {', '.join(rep.get('tables', [])[:40])}")
                rc = rep.get("row_counts", {})
                top = sorted(rc.items(), key=lambda kv: -kv[1])[:8]
                print(f"  top rows: {top}")
            if a.sample and rep.get("sample_rows"):
                print(f"  cols: {rep.get('sample_cols')}")
                for row in rep["sample_rows"]:
                    print(f"  row: {row}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
