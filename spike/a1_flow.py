#!/usr/bin/env python3
"""A1 数据流锚定（最终版）：探针记录 recv 边界 → 按地址轮询观察缓冲区变化

链路：
  1) 启动微信（LD_PRELOAD=wxprobe.so，100% pass-through 只读探针）
  2) 探针记录：tid / fd / ts / ret / buf_ptr / 前 24B 指纹 / 调用栈
  3) 取最新一条业务帧的 buf_ptr，**按地址**每 5ms 轮询一次（单次 pread，开销极小）
  4) 观察该缓冲区从"密文"变成什么：解密后明文 / 被清空 / 被复用
     → 这是"解密发生在接收缓冲区上"的直接证据

不注入业务逻辑、不修改内存、不读屏。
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


def read_at(pid, addr, n):
    try:
        fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
        d = os.pread(fd, n, addr)
        os.close(fd)
        return d
    except OSError:
        return b""


def parse_probe(path):
    """每行: tid fd ts ret buf_hex 24B | frame frame ..."""
    recs = []
    if not os.path.exists(path):
        return recs
    for line in open(path, encoding="utf-8", errors="replace"):
        parts = line.split()
        if len(parts) < 7 or "|" not in parts:
            continue
        try:
            i = parts.index("|")
            tid = int(parts[0]); fd = int(parts[1]); ts = int(parts[2])
            ret = int(parts[3]); buf = int(parts[5], 16)
            hexs = parts[7] if len(parts) > 7 and parts[6] in ("recv", "recvfrom") else parts[6]
            stack = [int(x, 16) for x in parts[i + 1:]]
        except Exception:
            continue
        recs.append({"tid": tid, "fd": fd, "ts": ts, "ret": ret,
                     "buf": buf, "hex": hexs, "stack": stack})
    return recs


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--home", default="/home/smr/wxspike/home8")
    ap.add_argument("--out", default="/tmp/a1_flow.json")
    ap.add_argument("--poll-ms", type=int, default=5)
    ap.add_argument("--poll-sec", type=float, default=2.5)
    a = ap.parse_args()

    start_xvfb()
    shutil.rmtree(a.home, ignore_errors=True)
    os.makedirs(os.path.join(a.home, ".xwechat", "crashinfo"), exist_ok=True)

    probe = "/tmp/wxprobe.so"
    plog = "/tmp/wxprobe.log"
    if os.path.exists(plog):
        os.unlink(plog)

    env = dict(os.environ)
    env.update({
        "HOME": a.home, "DISPLAY": ":99", "QT_QPA_PLATFORM": "xcb",
        "LD_LIBRARY_PATH": APP + ":" + XVFB_LIB,
        "LD_PRELOAD": probe, "WXPROBE_OUT": plog, "WXPROBE_MAX": "400",
    })
    app = subprocess.Popen([os.path.join(APP, "wechat")], cwd=APP, env=env,
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    print(f"[a1] 微信 pid={app.pid}，等待二维码界面…")
    time.sleep(20)
    if app.poll() is not None:
        print(f"[a1] 微信退出 rc={app.returncode}")
        return 1

    recs = parse_probe(plog)
    print(f"[a1] 探针记录 {len(recs)} 条业务帧")
    if not recs:
        print("[a1] 无业务帧 —— 探针未生效或尚未进入轮询")
        app.kill()
        return 2

    # 按 fd + 栈指纹分组
    groups = {}
    for r in recs:
        key = (r["fd"], tuple(r["stack"][:4]))
        groups.setdefault(key, []).append(r)
    print(f"[a1] 分组 {len(groups)} 组（按 fd + 栈指纹前 4 帧）")
    for k, v in sorted(groups.items(), key=lambda kv: -len(kv[1]))[:4]:
        print(f"     fd={k[0]} 栈={['0x%x' % x for x in k[1][:3]]} 命中 {len(v)} 次 "
              f"len={sorted({x['ret'] for x in v})}")

    # 取最新一条，按地址轮询
    last = recs[-1]
    addr, length = last["buf"], last["ret"]
    print(f"\n[a1] 跟踪最新帧: buf=0x{addr:x} len={length} tid={last['tid']}")
    base = read_at(app.pid, addr, length)
    print(f"[a1] 初始内容前 16B: {base[:16].hex()}")

    timeline = []
    t0 = time.time()
    while time.time() - t0 < a.poll_sec:
        cur = read_at(app.pid, addr, min(length, 64))
        timeline.append((round((time.time() - t0) * 1000, 1), cur[:24].hex()))
        time.sleep(a.poll_ms / 1000.0)

    # 归并相同快照
    merged = []
    for ts, hx in timeline:
        if not merged or merged[-1][1] != hx:
            merged.append((ts, hx))
    print(f"[a1] 采样 {len(timeline)} 次，内容变化 {len(merged) - 1} 次：")
    for ts, hx in merged[:8]:
        print(f"     +{ts:7.1f}ms  {hx}")

    changed = len(merged) > 1
    plain = any(b"\x08" in bytes.fromhex(hx[:24]) or bytes.fromhex(hx[:2])[0:1] < b"\x10"
                for _, hx in merged[1:]) if changed else False
    result = {
        "frames": len(recs),
        "groups": len(groups),
        "tracked": {"buf": hex(addr), "len": length, "tid": last["tid"]},
        "initial_hex": base[:16].hex(),
        "samples": len(timeline),
        "changes": len(merged) - 1,
        "timeline": [{"t_ms": ts, "hex": hx} for ts, hx in merged[:20]],
        "verdict": ("接收缓冲区内容在跟踪窗口内发生变化 → 就地解密/复用的直接证据"
                    if changed else
                    "接收缓冲区内容在 2.5s 内未变化 → 解密不在该缓冲区上发生（或缓冲区已复用为其它用途）"),
    }
    json.dump(result, open(a.out, "w"), indent=2)
    os.chmod(a.out, 0o600)
    print(f"\n[a1] {result['verdict']}")
    print(f"[a1] 结果写入 {a.out}")
    app.kill()
    return 0


if __name__ == "__main__":
    sys.exit(main())
