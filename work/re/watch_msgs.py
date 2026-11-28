#!/usr/bin/env python3
"""观察微信发送消息时的内存中 protobuf 对象。
不注入代码，只读 /proc/<pid>/mem。
"""
import sys, struct, time

def maps(pid):
    for line in open(f"/proc/{pid}/maps"):
        p = line.split()
        lo, hi = [int(x,16) for x in p[0].split('-')]
        yield lo, hi, p[1], (p[-1] if len(p)>5 else '')

def find_base(pid, lib):
    for lo,hi,perm,name in maps(pid):
        if lib in name:
            return lo
    return None

def scan_rw(pid, needles, max_hits=6):
    """在可写段里找 needle，返回 {needle: [addr...]}"""
    out = {k: [] for k in needles}
    try:
        f = open(f"/proc/{pid}/mem", "rb", 0)
    except PermissionError:
        return None
    for lo,hi,perm,name in maps(pid):
        if 'rw' not in perm: continue
        if hi-lo > 200*1024*1024: continue
        try:
            f.seek(lo); d = f.read(hi-lo)
        except Exception:
            continue
        for k,nb in needles.items():
            if len(out[k]) >= max_hits: continue
            off = 0
            while len(out[k]) < max_hits:
                i = d.find(nb, off)
                if i < 0: break
                out[k].append(lo+i)
                off = i+1
    f.close()
    return out

def main():
    pid = int(sys.argv[1]); dur = float(sys.argv[2]) if len(sys.argv)>2 else 60
    b2 = find_base(pid, 'libilink2.so')
    bcs = find_base(pid, 'libconfService.so')
    print(f"pid={pid}")
    print(f"  libilink2     base=0x{b2:x}" if b2 else "  libilink2 未加载")
    print(f"  libconfService base=0x{bcs:x}" if bcs else "  libconfService 未加载")

    needles = {}
    # ilink::IlinkAddMsgCmd vtable+0x30 = 0x394a08
    if b2: needles['ilink::IlinkAddMsgCmd'] = struct.pack('<Q', b2+0x394a08)
    # 其他候选（若有 base 也算）
    print(f"\n监视 {dur}s —— 现在请用微信发一条消息\n")
    t0 = time.time(); seen = {k:set() for k in needles}
    while time.time()-t0 < dur:
        r = scan_rw(pid, needles)
        if r is None:
            print("无权限读内存"); return
        for k,addrs in r.items():
            for a in addrs:
                if a not in seen[k]:
                    seen[k].add(a)
                    print(f"  [+{time.time()-t0:6.2f}s] {k} @ 0x{a:x}")
        time.sleep(0.1)
    print("\n=== 汇总 ===")
    for k,v in seen.items():
        print(f"  {k}: {len(v)} 个实例")

main()
