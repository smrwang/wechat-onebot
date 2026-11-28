#!/usr/bin/env python3
"""高频轮询：捕获 IlinkRequestInfo 实例，解出 cmdid/url/body。
纯只读 /proc/pid/mem，不 ptrace、不注入。
"""
import sys, struct, time

VT_OFF = 0x3b7850          # IlinkRequestInfo vtable (vaddr)
F_CMdid=0x10; F_URL=0x18; F_BODY=0x20

def maps(pid):
    for line in open(f"/proc/{pid}/maps"):
        p=line.split(); lo,hi=[int(x,16) for x in p[0].split('-')]
        yield lo,hi,p[1],(p[-1] if len(p)>5 else '')

def base_of(pid, name):
    for lo,hi,pm,n in maps(pid):
        if name in n: return lo
    return None

def read_at(f, addr, n):
    try:
        f.seek(addr); return f.read(n)
    except Exception:
        return None

def read_cstr(f, addr, maxlen=512):
    d=read_at(f,addr,maxlen)
    if not d: return None
    z=d.find(b'\0')
    if z<=0: return None
    try: return d[:z].decode('utf-8','replace')
    except: return None

def main():
    pid=int(sys.argv[1]); dur=float(sys.argv[2]) if len(sys.argv)>2 else 60
    base=base_of(pid,'libconfService.so')
    if not base: print("libconfService 未加载"); return
    vt=base+VT_OFF
    needle=struct.pack('<Q',vt)
    print(f"pid={pid} base=0x{base:x} vtable=0x{vt:x}")
    print(f"高频轮询 {dur}s —— 现在请发微信消息\n")
    try: f=open(f"/proc/{pid}/mem","rb",0)
    except PermissionError: print("无权限"); return
    t0=time.time(); seen=set(); n=0
    # 缓存 rw 区间
    regions=[(lo,hi) for lo,hi,pm,nm in maps(pid) if 'rw' in pm and hi-lo<=300*1024*1024]
    while time.time()-t0 < dur:
        for lo,hi in regions:
            d=read_at(f,lo,hi-lo)
            if not d: continue
            off=0
            while True:
                i=d.find(needle,off)
                if i<0: break
                addr=lo+i
                off=i+1
                if addr in seen: continue
                seen.add(addr); n+=1
                # 解析字段（string 布局: +0=ptr +8=len +0x10=cap/SSO）
                row=[f"  实例 @ 0x{addr:x}"]
                cmd=read_at(f,addr+F_CMdid,4)
                if cmd: row.append(f"cmdid={struct.unpack('<I',cmd)[0]}")
                for fname,foff in [("url",F_URL),("body",F_BODY)]:
                    hdr=read_at(f,addr+foff,32)
                    if not hdr: continue
                    ptr=struct.unpack_from('<Q',hdr,0)[0]
                    ln =struct.unpack_from('<Q',hdr,8)[0]
                    if ln==0 or ln>10_000_000: continue
                    # SSO: ptr 指向自身+0x10
                    pa = addr+foff+0x10 if ptr==addr+foff+0x10 else ptr
                    data=read_at(f,pa,min(ln,512))
                    if not data: continue
                    if fname=='url':
                        row.append(f"url='{data[:120].decode('utf-8','replace')}'")
                    else:
                        row.append(f"body[{ln}]={data[:64].hex()}")
                print(' '.join(row)); print()
        time.sleep(0.02)   # 20ms 高频
    print(f"共捕获 {n} 个实例")

main()
