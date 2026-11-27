#!/usr/bin/env python3
"""A1：把探针记录的 backtrace 换算成 模块+偏移，定位"消费接收缓冲区的那个函数"

探针在 recv/recvfrom 返回点记录 backtrace（12 帧）。本脚本：
  1) 启动微信（只读探针）
  2) 抓 /proc/<pid>/maps
  3) 解析探针日志里的栈，逐帧换算成 模块 + 文件内偏移（VA）
  4) 对主程序内的帧做反汇编，判断哪一帧是 recv 调用点、哪一帧是它的调用者

输出：/tmp/a1_stack.json + 控制台报告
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


def load_maps(pid):
    out = []
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        if len(p) < 2:
            continue
        s, e = (int(x, 16) for x in p[0].split("-"))
        off = int(p[2], 16) if len(p) > 2 else 0
        path = p[-1] if len(p) > 5 and p[-1].startswith("/") else ""
        out.append({"start": s, "end": e, "off": off, "path": path, "perms": p[1]})
    return out


def module_base(maps, path):
    """取该文件 offset=0 的那段的 start，作为加载基址"""
    for m in maps:
        if m["path"].endswith(path) and m["off"] == 0:
            return m["start"]
    return None


def parse_probe(path):
    recs = []
    if not os.path.exists(path):
        return recs
    for line in open(path, encoding="utf-8", errors="replace"):
        parts = line.split()
        if len(parts) < 8 or "|" not in parts:
            continue
        i = parts.index("|")
        try:
            recs.append({
                "tid": int(parts[0]), "fd": int(parts[1]), "ts": int(parts[2]),
                "ret": int(parts[3]), "buf": int(parts[5], 16),
                "hex": parts[7],
                "stack": [int(x, 16) for x in parts[i + 1:]],
            })
        except Exception:
            continue
    return recs


def resolve(addr, maps):
    for m in maps:
        if m["start"] <= addr < m["end"]:
            name = os.path.basename(m["path"]) if m["path"] else "[anon]"
            if m["path"]:
                base = module_base(maps, name)
                if base is not None:
                    return name, addr - base
            return name, None
    return "?", None


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--home", default="/home/smr/wxspike/homeB")
    ap.add_argument("--out", default="/tmp/a1_stack.json")
    a = ap.parse_args()

    start_xvfb()
    shutil.rmtree(a.home, ignore_errors=True)
    os.makedirs(os.path.join(a.home, ".xwechat", "crashinfo"), exist_ok=True)
    plog = "/tmp/wxprobe4.log"
    if os.path.exists(plog):
        os.unlink(plog)

    env = dict(os.environ)
    env.update({
        "HOME": a.home, "DISPLAY": ":99", "QT_QPA_PLATFORM": "xcb",
        "LD_LIBRARY_PATH": APP + ":" + XVFB_LIB,
        "LD_PRELOAD": "/tmp/wxprobe.so", "WXPROBE_OUT": plog, "WXPROBE_MAX": "200",
    })
    app = subprocess.Popen([os.path.join(APP, "wechat")], cwd=APP, env=env,
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    print(f"[a1] 微信 pid={app.pid}")
    time.sleep(20)
    if app.poll() is not None:
        print("[a1] 微信退出")
        return 1

    maps = load_maps(app.pid)
    recs = parse_probe(plog)
    print(f"[a1] 探针记录 {len(recs)} 条")
    if not recs:
        app.kill()
        return 2

    # 取最后一条，解析完整栈
    r = recs[-1]
    resolved = []
    for depth, addr in enumerate(r["stack"]):
        mod, off = resolve(addr, maps)
        resolved.append({"depth": depth, "addr": hex(addr), "module": mod,
                         "va": hex(off) if off is not None else None})
    print(f"\n[a1] 帧 tid={r['tid']} fd={r['fd']} len={r['ret']} buf=0x{r['buf']:x}")
    for x in resolved:
        print(f"   #{x['depth']:<2} {x['addr']:>14}  {x['module']:<24} {x['va'] or ''}")

    json.dump({"frames": resolved, "buf": hex(r["buf"]), "len": r["ret"]},
              open(a.out, "w"), indent=2)
    os.chmod(a.out, 0o600)
    print(f"\n[a1] 写入 {a.out}")
    app.kill()
    return 0


if __name__ == "__main__":
    sys.exit(main())
