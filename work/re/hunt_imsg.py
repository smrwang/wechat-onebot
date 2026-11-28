#!/usr/bin/env python3
"""猎取 ImApiSendMsgParams 实例（IM SDK 发送参数）"""
import sys, struct, time
VT_OFF=0x3b56d8     # vtable for ImApiSendMsgParams
F={'cliMsgid':0x10,'toIlinkImId':0x18,'content':0x20,'type':0x28}

def maps(pid):
    for line in open(f"/proc/{pid}/maps"):
        p=line.split(); lo,hi=[int(x,16) for x in p[0].split('-')]
        yield lo,hi,p[1],(p[-1] if len(p)>5 else '')

def main():
    pid=int(sys.argv[1]); dur=float(sys.argv[2]) if len(sys.argv)>2 else 60
    base=None
    for lo,hi,pm,n in maps(pid):
        if 'libconfService.so' in n and pm.startswith('r--'):
            base=lo; break
    if not base:
        print("libconfService 未找到"); return
    vt=base+VT_OFF
    needle=struct.pack('<Q',vt)
    print(f"pid={pid} base=0x{base:x} vtable=0x{vt:x}\n监视 {dur}s\n")
    f=open(f"/proc/{pid}/mem","rb",0)
    regions=[(lo,hi) for lo,hi,pm,nm in maps(pid) if 'rw' in pm and hi-lo<=300*1024*1024]
    t0=time.time(); seen=set(); n=0
    while time.time()-t0<dur:
        for lo,hi in regions:
            try: f.seek(lo); d=f.read(hi-lo)
            except: continue
            off=0
            while True:
                i=d.find(needle,off)
                if i<0: break
                addr=lo+i; off=i+1
                if addr in seen: continue
                seen.add(addr); n+=1
                parts=[f"@0x{addr:x}"]
                for name,foff in F.items():
                    try:
                        f.seek(addr+foff); hdr=f.read(32)
                        ptr=struct.unpack_from('<Q',hdr,0)[0]; ln=struct.unpack_from('<Q',hdr,8)[0]
                        if ln==0 or ln>100000: continue
                        pa=addr+foff+0x10 if ptr==addr+foff+0x10 else ptr
                        f.seek(pa); s=f.read(min(ln,200))
                        parts.append(f"{name}='{s[:60].decode('utf-8','replace')}'")
                    except: pass
                print(' '.join(parts))
        time.sleep(0.02)
    print(f"\n共 {n} 个实例")

main()
