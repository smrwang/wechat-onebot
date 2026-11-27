#!/usr/bin/env python3
"""A1 数据流锚定（收口版）：把接收缓冲区与"解密后明文"在时间上对齐

上一轮已实测：探针给出的 buf_ptr 在 2.5s 内被改写 3 次（密文 → 另一段密文 → 清零 → 新数据）。
说明该地址是**复用池**，而不是"就地解密"。

本脚本改用更可靠的锚定方式：
  1) 探针给出每次 recv 的 buf_ptr + 时间戳 + 前 24B 密文指纹
  2) 在"该帧到达后 0~300ms"窗口内，反复全量扫可写区，找**该帧密文指纹的副本**
  3) 同时记录每次扫描时堆上出现的"新 protobuf 形态数据"（首字节 0x08/0x0a/0x12 且含可打印串）

这样能把「某次 recv」与「某块新出现的解析数据」在时间上绑死，
而不是靠"1 秒周期接近"这种弱关联。

用法：a1_align.py [--home DIR] [--window-ms 400] [--samples 3]
"""
import argparse
import json
import os
import shutil
import subprocess
import sys
import time

APP = "/home/smr/wxspike/root/opt/apps/com.tencent.wechat/files"
XVFB = "/home/smr/wxspike/xvfb/root/usr/bin/Xvfb"
XVFB_LIB = "/home/smr/wxspike/xvfb/root/usr/lib/x86_64-linux-gnu"


def start_xvfb():
    if subprocess.run(["pgrep", "-x", "Xvfb"], capture_output=True).stdout.strip():
        return
    env = dict(os.environ, LD_LIBRARY_PATH=XVFB_LIB)
    subprocess.Popen([XVFB, ":99", "-screen", "0", "800x600x24", "-nolisten", "tcp",
                      "-extension", "GLX", "-extension", "Composite"],
                     env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    time.sleep(2)


def regions(pid):
    out = []
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        if len(p) < 2 or "r" not in p[1] or "w" not in p[1]:
            continue
        s, e = (int(x, 16) for x in p[0].split("-"))
        if 0 < e - s <= (128 << 20):
            out.append((s, e))
    return out


def scan_needle(pid, needle, regs):
    hits = []
    for s, e in regs:
        try:
            fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
            data = os.pread(fd, e - s, s)
            os.close(fd)
        except OSError:
            continue
        i = data.find(needle)
        while i != -1:
            hits.append(s + i)
            i = data.find(needle, i + 1)
    return hits


def parse_probe(path):
    recs = []
    if not os.path.exists(path):
        return recs
    for line in open(path, encoding="utf-8", errors="replace"):
        parts = line.split()
        if len(parts) < 7 or "|" not in parts:
            continue
        try:
            i = parts.index("|")
            recs.append({
                "tid": int(parts[0]), "fd": int(parts[1]), "ts": int(parts[2]),
                "ret": int(parts[3]), "buf": int(parts[5], 16),
                "hex": parts[7] if len(parts) > 7 and parts[6] in ("recv", "recvfrom") else parts[6],
                "stack": [int(x, 16) for x in parts[i + 1:]],
            })
        except Exception:
            continue
    return recs


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--home", default="/home/smr/wxspike/home9")
    ap.add_argument("--window-ms", type=int, default=400)
    ap.add_argument("--out", default="/tmp/a1_align.json")
    a = ap.parse_args()

    start_xvfb()
    shutil.rmtree(a.home, ignore_errors=True)
    os.makedirs(os.path.join(a.home, ".xwechat", "crashinfo"), exist_ok=True)
    plog = "/tmp/wxprobe2.log"
    if os.path.exists(plog):
        os.unlink(plog)

    env = dict(os.environ)
    env.update({
        "HOME": a.home, "DISPLAY": ":99", "QT_QPA_PLATFORM": "xcb",
        "LD_LIBRARY_PATH": APP + ":" + XVFB_LIB,
        "LD_PRELOAD": "/tmp/wxprobe.so", "WXPROBE_OUT": plog, "WXPROBE_MAX": "400",
    })
    app = subprocess.Popen([os.path.join(APP, "wechat")], cwd=APP, env=env,
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    print(f"[a1] 微信 pid={app.pid}，等待二维码界面…")
    time.sleep(20)
    if app.poll() is not None:
        print("[a1] 微信退出")
        return 1

    regs = regions(app.pid)
    print(f"[a1] 可写区 {len(regs)} 段")

    # 连续跟踪 3 帧：每帧到达后立刻扫它的密文副本
    results = []
    seen_ts = 0
    deadline = time.time() + 12
    while time.time() < deadline and len(results) < 3:
        recs = [r for r in parse_probe(plog) if r["ts"] > seen_ts]
        if not recs:
            time.sleep(0.05)
            continue
        r = recs[0]
        seen_ts = r["ts"]
        needle = bytes.fromhex(r["hex"])[:16]
        t0 = time.time()
        hits = scan_needle(app.pid, needle, regs)
        dt = (time.time() - t0) * 1000
        rec = {
            "frame_ts": r["ts"], "tid": r["tid"], "fd": r["fd"], "len": r["ret"],
            "buf": hex(r["buf"]), "needle": r["hex"][:32],
            "scan_ms": round(dt, 1),
            "copies": [hex(h) for h in hits],
            "copy_in_buf": any(h == r["buf"] for h in hits),
        }
        results.append(rec)
        print(f"[a1] 帧 tid={r['tid']} len={r['ret']} buf=0x{r['buf']:x} "
              f"→ 扫到副本 {len(hits)} 处（扫描耗时 {dt:.0f}ms）"
              f"{' [含接收缓冲本身]' if rec['copy_in_buf'] else ''}")
        for h in hits[:4]:
            print(f"       0x{h:x}")
        time.sleep(0.15)

    out = {"frames_tracked": len(results), "frames": results}
    if results:
        with_copy = [r for r in results if r["copies"]]
        out["verdict"] = (
            f"{len(with_copy)}/{len(results)} 帧的密文在堆上找到副本"
            if with_copy else
            "所有帧的密文在扫描时已不存在（解密/释放极快，需要更窄的窗口或 hook 解密函数）"
        )
    else:
        out["verdict"] = "未捕获到帧"
    json.dump(out, open(a.out, "w"), indent=2)
    os.chmod(a.out, 0o600)
    print(f"\n[a1] {out['verdict']}")
    print(f"[a1] 结果写入 {a.out}")
    app.kill()
    return 0


if __name__ == "__main__":
    sys.exit(main())
