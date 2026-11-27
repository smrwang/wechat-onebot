#!/usr/bin/env python3
"""A1 数据流锚定（阶段 1）：在 recvfrom **系统调用边界**记录完整元数据 + 调用栈

关键点（踩过的坑）：
  * 不能 break 在 `recvfrom@plt`（那是主程序的 PLT 桩，rax 不是 -ENOSYS，
    方向判定会失效 → 一条记录都写不出来）。必须用 `catch syscall recvfrom`，
    它停在真正的 syscall 指令上，入口 rax = -ENOSYS(-38)、出口 rax = 实际返回值。
  * 不按 fd 分类（fd 是每次运行的偶然值），按调用栈指纹分类。

记录字段：ts, tid, fd, buf_ptr, buf_len, ret, dt_ms, stack[]
"""
import gdb
import json
import os
import time

OUT = os.environ.get("A1_OUT", "/tmp/a1_recv.jsonl")
MAX_HITS = int(os.environ.get("A1_MAX", "40"))
MIN_LEN = int(os.environ.get("A1_MIN_LEN", "100"))  # 小于此长度不记录（过滤 X11 小包）

_state = {}
_hits = 0
_f = None


def _tid():
    try:
        return gdb.selected_thread().ptid[1]
    except Exception:
        return 0


def _reg(name):
    try:
        return int(gdb.parse_and_eval("$" + name))
    except Exception:
        return 0


def _stack(limit=16):
    out = []
    try:
        fr = gdb.newest_frame()
        n = 0
        while fr is not None and n < limit:
            pc = fr.pc()
            out.append(int(pc) if pc else 0)
            fr = fr.older()
            n += 1
    except Exception:
        pass
    return out


def _emit(rec):
    global _hits
    if _f is None:
        _f = open(OUT, "a")
    _f.write(json.dumps(rec) + "\n")
    _f.flush()
    _hits += 1
    if _hits >= MAX_HITS:
        try:
            _f.close()
        except Exception:
            pass
        gdb.execute("detach")
        gdb.execute("quit")


def on_stop(event):
    if not isinstance(event, gdb.SignalEvent) and not isinstance(event, gdb.BreakpointEvent):
        return
    tid = _tid()
    rax = _reg("rax")
    now = time.time()
    if (rax & 0xFFFFFFFF) == 0xFFFFFFDA:  # -ENOSYS → 系统调用入口
        _state[tid] = {"ts": now, "fd": _reg("rdi"), "buf": _reg("rsi"), "len": _reg("rdx")}
        return
    st = _state.pop(tid, None)
    if st is None:
        return
    if rax < MIN_LEN:  # 负值(errno)或小包
        return
    _emit({
        "ts": round(st["ts"], 6),
        "dt_ms": round((now - st["ts"]) * 1000, 3),
        "tid": tid,
        "fd": st["fd"],
        "buf": st["buf"],
        "len": st["len"],
        "ret": rax,
        "stack": ["0x%x" % a for a in _stack()],
    })


gdb.execute("set pagination off")
gdb.execute("set confirm off")
gdb.execute("catch syscall recvfrom")
gdb.events.stop.connect(on_stop)
gdb.execute("run")
