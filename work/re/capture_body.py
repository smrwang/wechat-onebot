#!/usr/bin/env python3
"""在微信进程内存里搜索 CGI 路径字符串，抓取附近的请求体结构。
纯只读，不注入、不修改。
"""
import sys, time

TARGETS = [b'/cgi-bin/micromsg-bin/newsendmsg',
           b'/cgi-bin/micromsg-bin/sendmsg',
           b'newsendmsg',
           b'/cgi-bin/micromsg-bin/']
def maps(pid):
    for line in open(f"/proc/{pid}/maps"):
        p=line.split()
        lo,hi=[int(x,16) for x in p[0].split('-')]
        yield lo,hi,p[1],(p[-1] if len(p)>5 else '')

def scan(pid, needles, ctx=96, maxhits=4):
    res={}
    try: f=open(f"/proc/{pid}/mem","rb",0)
    except PermissionError: return None
    for lo,hi,perm,name in maps(pid):
        if 'rw' not in perm: continue
        if hi-lo > 300*1024*1024: continue
        try:
            f.seek(lo); d=f.read(hi-lo)
        except Exception: continue
        for nd in needles:
            if res.get(nd): continue
            i=d.find(nd)
            if i<0: continue
            s=max(0,i-ctx); e=min(len(d),i+len(nd)+ctx)
            res[nd]=[(lo+s,d[s:e])]
    f.close()
    return res

def main():
    pid=int(sys.argv[1]); dur=float(sys.argv[2]) if len(sys.argv)>2 else 60
    print(f"pid={pid}  监视 {dur}s —— 现在请发一条微信消息\n")
    t0=time.time(); found={}
    while time.time()-t0<dur:
        r=scan(pid,TARGETS)
        if r is None: print("无权限"); return
        for nd,hits in r.items():
            if nd in found: continue
            found[nd]=hits
            addr,buf=hits[0]
            print(f"=== 命中 {nd.decode()} @ 0x{addr:x} ===")
            print(f"    前后 96 字节:")
            for k in range(0,len(buf),32):
                chunk=buf[k:k+32]
                hexs=' '.join(f'{b:02x}' for b in chunk)
                asc=''.join(chr(b) if 32<=b<127 else '.' for b in chunk)
                print(f"      {hexs:<96} |{asc}|")
            print()
        if len(found)==len(TARGETS): break
        time.sleep(0.2)
    print(f"共命中 {len(found)}/{len(TARGETS)} 个目标")

main()
