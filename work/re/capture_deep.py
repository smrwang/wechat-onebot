#!/usr/bin/env python3
"""深挖：围绕 newsendmsg 相关内存做更大范围 dump，找 protobuf 体。"""
import sys, time, re

def maps(pid):
    for line in open(f"/proc/{pid}/maps"):
        p=line.split(); lo,hi=[int(x,16) for x in p[0].split('-')]
        yield lo,hi,p[1],(p[-1] if len(p)>5 else '')

def dump_around(pid, needle, before=256, after=1024, maxhits=3):
    out=[]
    try: f=open(f"/proc/{pid}/mem","rb",0)
    except PermissionError: return None
    for lo,hi,perm,name in maps(pid):
        if 'rw' not in perm: continue
        if hi-lo>300*1024*1024: continue
        try:
            f.seek(lo); d=f.read(hi-lo)
        except Exception: continue
        off=0
        while len(out)<maxhits:
            i=d.find(needle,off)
            if i<0: break
            s=max(0,i-before); e=min(len(d),i+len(needle)+after)
            out.append((lo+s,d[s:e]))
            off=i+1
    f.close(); return out

def main():
    pid=int(sys.argv[1]); dur=float(sys.argv[2]) if len(sys.argv)>2 else 60
    # 搜 protobuf wire 特征 + newsendmsg 组合
    nd=b'newsendmsg'
    print(f"pid={pid} 监视 {dur}s\n")
    t0=time.time(); seen=set()
    while time.time()-t0<dur:
        hits=dump_around(pid,nd)
        if hits is None: print("无权限"); return
        for addr,buf in hits:
            if addr in seen: continue
            seen.add(addr)
            # 只在含二进制字节（非纯 ASCII 日志）时打印
            nonascii=sum(1 for b in buf if b<9 or (13<b<32) or b>126)
            print(f"=== 0x{addr:x}  非ASCII占比 {nonascii*100//len(buf)}% ===")
            for k in range(0,len(buf),32):
                c=buf[k:k+32]
                h=' '.join(f'{b:02x}' for b in c)
                a=''.join(chr(b) if 32<=b<127 else '.' for b in c)
                print(f"  {h:<96} |{a}|")
            print()
        time.sleep(0.2)
    print(f"共 {len(seen)} 处")

main()
