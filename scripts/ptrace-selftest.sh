#!/usr/bin/env bash
# ptrace 权限专项自检（只读，不改任何 sysctl）
#
# 用途：在任何机器上判定「适配器按 supervisor 模型能否读取微信内存」。
# 判定逻辑与内核 Yama 的关系约束对齐：
#   scope 0 : 同 uid 即可（无关系约束）
#   scope 1 : 仅祖先进程 / 有 PR_SET_PTRACER 授权 / 有 CAP_SYS_PTRACE
#   scope 2 : 仅 CAP_SYS_PTRACE
#   scope 3 : 几乎全禁（除已授权关系）
#
# 注意：在 scope=0 的机器上，本脚本的「非祖先读取通过」**不能**当作 scope=1 通过。
set -u

SCOPE=$(cat /proc/sys/kernel/yama/ptrace_scope 2>/dev/null || echo "no-yama")
CAPEFF=$(awk '/^CapEff/{print $2}' /proc/self/status)
HAS_CAP=$(python3 -c "print('yes' if int('$CAPEFF',16) & (1<<19) else 'no')")

cat <<EOF
== 环境 ==
  kernel.yama.ptrace_scope = $SCOPE
  CapEff                    = $CAPEFF  (CAP_SYS_PTRACE: $HAS_CAP)
  内核                       = $(uname -r)
EOF

python3 - "$SCOPE" <<'PY'
import ctypes, os, subprocess, sys, time

scope = sys.argv[1]

def first_readable(pid):
    """取第一个可读映射的起始地址。/proc/<pid>/mem 的 offset 必须是合法映射地址，
    偏移 0 不在任何映射内 → 必然 EIO（这是最容易误判成「权限不足」的坑）。"""
    for line in open(f"/proc/{pid}/maps"):
        parts = line.split()
        if len(parts) < 2 or "r" not in parts[1]:
            continue
        start, end = (int(x, 16) for x in parts[0].split("-"))
        if end > start:
            return start
    raise RuntimeError("无可用映射")

def can_read(pid):
    """生产路径：open+pread /proc/<pid>/mem（与适配器实现一致）"""
    try:
        addr = first_readable(pid)
        with open(f"/proc/{pid}/mem", "rb", 0) as m:
            data = os.pread(m.fileno(), 16, addr)
        return True, f"maps+mem 可读（{len(data)}B @0x{addr:x}）"
    except Exception as e:
        return False, f"{type(e).__name__}: {e}"

def can_attach(pid):
    """逆向期路径：PTRACE_ATTACH（gdb 用）"""
    libc = ctypes.CDLL("libc.so.6", use_errno=True)
    r = libc.ptrace(16, pid, None, None)  # PTRACE_ATTACH = 16
    if r == 0:
        libc.ptrace(17, pid, None, None)  # PTRACE_DETACH
        return True, "PTRACE_ATTACH 成功"
    return False, f"EPERM(errno={ctypes.get_errno()})"

print("\n== 用例 A：祖先读取子进程（生产模型的真实关系）==")
child = subprocess.Popen(["sleep", "20"])
time.sleep(0.3)
ok, why = can_read(child.pid)
print(f"  parent -> child(pid={child.pid}): {'PASS' if ok else 'FAIL'}  ({why})")
a_ok = ok
ok2, why2 = can_attach(child.pid)
print(f"  parent -> child PTRACE_ATTACH:   {'PASS' if ok2 else 'FAIL'}  ({why2})")
child.kill()

print("\n== 用例 B：非祖先读取（scope>=1 时应被拒）==")
# 双 fork：让目标 reparent 到 init，确保与当前进程无祖先关系
r, w = os.pipe()
pid = os.fork()
if pid == 0:
    if os.fork() == 0:
        os.close(r); os.write(w, str(os.getpid()).encode()); os.close(w)
        time.sleep(20); os._exit(0)
    os._exit(0)
os.close(w)
orphan = int(os.read(r, 32).decode()); os.close(r)
os.waitpid(pid, 0)
time.sleep(0.3)
ok, why = can_read(orphan)
print(f"  unrelated -> target(pid={orphan}): {'PASS' if ok else 'FAIL'}  ({why})")
b_ok = ok
ok2, why2 = can_attach(orphan)
print(f"  unrelated -> target PTRACE_ATTACH: {'PASS' if ok2 else 'FAIL'}  ({why2})")
try: os.kill(orphan, 9)
except Exception: pass

print("\n== 判定 ==")
if scope == "0":
    print("  scope=0：A/B 都通过属预期，**不构成 scope=1 的结论**。")
    print("  生产验收必须在 scope=1 的机器上重跑：A 必须 PASS、B 必须 FAIL。")
elif scope == "1":
    if a_ok and not b_ok:
        print("  scope=1 且 A=PASS / B=FAIL —— supervisor 模型成立，生产要求满足 ✅")
    else:
        print(f"  scope=1 但结果不符合预期（A={a_ok}, B={b_ok}）→ 需改用 CAP_SYS_PTRACE ❌")
else:
    print(f"  scope={scope}：supervisor 模型不成立，需 CAP_SYS_PTRACE 或改宿主配置 ❌")
PY
