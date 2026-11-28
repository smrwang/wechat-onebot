#!/usr/bin/env python3
"""发消息时，检查各 .so 的页面是否被写入（通过 /proc/pid/pagemap 不行，改看 smaps 脏页）"""
import sys, time, re

def smaps_private_dirty(pid):
    res={}
    cur=None
    try:
        for line in open(f"/proc/{pid}/smaps"):
            m=re.match(r'^([0-9a-f]+)-([0-9a-f]+)\s+\S+\s+\S+\s+\S+\s+\S+\s*(.*)$', line)
            if m:
                path=m.group(3).strip()
                cur=path if path else None
                continue
            if cur and line.startswith('Private_Dirty:'):
                kb=int(line.split()[1])
                res[cur]=res.get(cur,0)+kb
    except: pass
    return res

def main():
    pid=int(sys.argv[1]); dur=float(sys.argv[2]) if len(sys.argv)>2 else 40
    print(f"pid={pid} 基线采样...")
    base=smaps_private_dirty(pid)
    print(f"监视 {dur}s —— 请发消息\n")
    t0=time.time(); prev=dict(base)
    changed=set()
    while time.time()-t0<dur:
        cur=smaps_private_dirty(pid)
        for k,v in cur.items():
            if prev.get(k,0)!=v: changed.add(k)
        prev=cur
        time.sleep(0.15)
    print("=== 活动过的内存区域（发消息期间）===")
    for k in sorted(changed):
        b=prev.get(k,0)
        print(f"  {k or '(anon)':55s} dirty={b:7d}KB")
    print(f"\n共 {len(changed)} 个区域变化")

main()
