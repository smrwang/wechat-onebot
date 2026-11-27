#!/usr/bin/env python3
"""A1 数据流锚定（一体化）：启动微信 → strace 取密文 → 内存扫描找副本 → 观察副本变化

全部在一个进程里完成，避免"脚本被 kill 导致 app 被带走"的问题。
不注入、不改内存、不读屏。

阶段产出（写 /tmp/a1_dataflow.json）：
  frames        —— 抓到多少业务帧、周期、长度
  copies        —— 密文在堆上的副本地址（含是否稳定）
  verdict       —— 一句话结论（脚本给出证据，不替人下结论）

用法：a1_dataflow.py [--app-dir DIR] [--home DIR] [--seconds 12]
"""
import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import time

APP_DEFAULT = "/home/smr/wxspike/root/opt/apps/com.tencent.wechat/files"
XVFB = "/home/smr/wxspike/xvfb/root/usr/bin/Xvfb"
XVFB_LIB = "/home/smr/wxspike/xvfb/root/usr/lib/x86_64-linux-gnu"

RECV_RE = re.compile(r"recvfrom\((\d+), (\"(?:[^\"\\]|\\.)*\")", re.S)


def start_xvfb(display=":99"):
    # 已有则复用
    out = subprocess.run(["pgrep", "-x", "Xvfb"], capture_output=True, text=True)
    if out.stdout.strip():
        return None
    env = dict(os.environ, LD_LIBRARY_PATH=XVFB_LIB)
    p = subprocess.Popen(
        [XVFB, display, "-screen", "0", "800x600x24", "-nolisten", "tcp",
         "-extension", "GLX", "-extension", "Composite"],
        env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    time.sleep(2)
    return p


def parse_frames(trace_path):
    txt = open(trace_path, encoding="utf-8", errors="replace").read()
    frames = []
    for m in RECV_RE.finditer(txt):
        fd = int(m.group(1))
        lit = m.group(2)
        try:
            raw = lit[1:-1].encode("latin-1").decode("unicode_escape").encode("latin-1")
        except Exception:
            continue
        frames.append({"fd": fd, "raw": raw})
    return frames


def regions(pid):
    out = []
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        if len(p) < 2 or "r" not in p[1] or "w" not in p[1]:
            continue
        s, e = (int(x, 16) for x in p[0].split("-"))
        if 0 < e - s <= (256 << 20):
            out.append((s, e))
    return out


def scan(pid, needle, regs):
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


def read_at(pid, addr, n):
    try:
        fd = os.open(f"/proc/{pid}/mem", os.O_RDONLY)
        d = os.pread(fd, n, addr)
        os.close(fd)
        return d
    except OSError:
        return b""


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--app-dir", default=APP_DEFAULT)
    ap.add_argument("--home", default="/home/smr/wxspike/home7")
    ap.add_argument("--seconds", type=int, default=12)
    ap.add_argument("--rounds", type=int, default=5)
    ap.add_argument("--gap", type=float, default=0.4)
    ap.add_argument("--out", default="/tmp/a1_dataflow.json")
    a = ap.parse_args()

    xv = start_xvfb()
    shutil.rmtree(a.home, ignore_errors=True)
    os.makedirs(os.path.join(a.home, ".xwechat", "crashinfo"), exist_ok=True)

    env = dict(os.environ)
    env.update({
        "HOME": a.home,
        "DISPLAY": ":99",
        "QT_QPA_PLATFORM": "xcb",
        "LD_LIBRARY_PATH": a.app_dir + ":" + XVFB_LIB,
    })
    app = subprocess.Popen([os.path.join(a.app_dir, "wechat")], cwd=a.app_dir, env=env,
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    print(f"[a1] 微信 pid={app.pid}，等待进入二维码界面…")
    time.sleep(18)
    if app.poll() is not None:
        print(f"[a1] 微信已退出 rc={app.returncode}")
        return 1

    trace = "/tmp/a1_trace2.txt"
    if os.path.exists(trace):
        os.unlink(trace)
    print(f"[a1] strace {a.seconds}s …")
    # strace 是"跑 N 秒再停"，超时属正常收尾（不能当异常）
    st = subprocess.Popen(["strace", "-f", "-tt", "-x", "-s", "512",
                           "-e", "trace=recvfrom", "-p", str(app.pid), "-o", trace],
                          stderr=subprocess.DEVNULL)
    try:
        st.wait(timeout=a.seconds)
    except subprocess.TimeoutExpired:
        st.terminate()
        try:
            st.wait(timeout=3)
        except subprocess.TimeoutExpired:
            st.kill()

    frames = parse_frames(trace)
    biz = [f for f in frames if f["raw"][:4] == b"\x17\xf1\x04\x01" and len(f["raw"]) > 100]
    print(f"[a1] recvfrom 帧 {len(frames)}，业务帧 {len(biz)}")
    result = {"frames": len(frames), "biz_frames": len(biz)}

    if not biz:
        result["verdict"] = "未抓到业务帧（可能尚未进入轮询阶段）"
        json.dump(result, open(a.out, "w"), indent=2)
        app.kill()
        return 2

    lens = sorted({len(f["raw"]) for f in biz})
    fds = sorted({f["fd"] for f in biz})
    result["frame_lens"] = lens
    result["fds"] = fds
    print(f"[a1] 业务帧长度集合={lens} fd={fds}")

    needle = biz[-1]["raw"][4:24]
    result["needle_hex"] = needle.hex()
    regs = regions(app.pid)
    print(f"[a1] 指纹 {needle.hex()[:16]}…，可写区 {len(regs)} 段")

    rounds = []
    prev = set()
    for r in range(a.rounds):
        hits = set(scan(app.pid, needle, regs))
        rounds.append({"round": r + 1, "hits": sorted(hits), "new": sorted(hits - prev),
                       "gone": sorted(prev - hits)})
        print(f"[a1] 轮次{r+1}: 命中 {len(hits)}（新增 {len(hits - prev)}，消失 {len(prev - hits)}）")
        prev = hits
        time.sleep(a.gap)

    result["rounds"] = rounds
    # 稳定性分析
    all_hits = set().union(*[set(x["hits"]) for x in rounds]) if rounds else set()
    stable = set.intersection(*[set(x["hits"]) for x in rounds]) if rounds else set()
    result["distinct_addrs"] = len(all_hits)
    result["stable_addrs"] = len(stable)
    result["verdict"] = (
        f"密文副本：出现 {len(all_hits)} 个地址，其中 {len(stable)} 个跨轮次稳定"
        if all_hits else "未在堆上找到密文副本（可能已被解密/释放，或落在非可写区）"
    )
    print(f"[a1] {result['verdict']}")

    # 对稳定副本读一次内容，确认仍是密文
    for addr in list(stable)[:3]:
        cur = read_at(app.pid, addr, 24)
        same = cur[:20] == needle[:20]
        print(f"[a1] 0x{addr:x} 内容是否仍为原密文: {same}")

    json.dump(result, open(a.out, "w"), indent=2)
    os.chmod(a.out, 0o600)
    print(f"[a1] 结果写入 {a.out}")
    app.kill()
    return 0


if __name__ == "__main__":
    sys.exit(main())
