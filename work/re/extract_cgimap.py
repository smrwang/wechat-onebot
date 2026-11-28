#!/usr/bin/env python3
"""从微信内存提取完整的 CGI名→reqid 对照表。"""
import sys, re, time

def maps(pid):
    for line in open(f"/proc/{pid}/maps"):
        p=line.split(); lo,hi=[int(x,16) for x in p[0].split('-')]
        yield lo,hi,p[1],(p[-1] if len(p)>5 else '')

def grab(pid):
    blocks=[]
    try: f=open(f"/proc/{pid}/mem","rb",0)
    except PermissionError: return None
    for lo,hi,perm,name in maps(pid):
        if 'rw' not in perm: continue
        if hi-lo>300*1024*1024: continue
        try:
            f.seek(lo); d=f.read(hi-lo)
        except Exception: continue
        if b'reqid' in d and b'netchannel' in d:
            blocks.append((lo,d))
    f.close(); return blocks

# 内存里的格式：reqid\0"237" respid\0"1000000237" nettype\0"3" ... >newsendmsg\0/cgi
PAT = re.compile(
    rb'reqid\x00"(\d{1,6})"\s+respid\x00"\d+"\s+nettype\x00"[\d\-]*\s*netstrategy\x00"\d+"\s+'
    rb'netproto\x00"\d+"\s+netchannel\x00"\d+">\s*([A-Za-z0-9_]+)\x00/cgi')

def main():
    pid=int(sys.argv[1]); dur=float(sys.argv[2]) if len(sys.argv)>2 else 40
    print(f"pid={pid} 提取中（{dur}s）...\n")
    t0=time.time(); table={}
    while time.time()-t0<dur:
        bl=grab(pid)
        if bl is None: print("无权限"); return
        for addr,d in bl:
            for m in PAT.finditer(d):
                rid=int(m.group(1)); name=m.group(2).decode('latin1')
                table.setdefault(name, set()).add(rid)
        # 同时用宽松模式补漏
        for addr,d in bl:
            for m in re.finditer(rb'>([a-z][a-z0-9_]{4,40})\x00/cgi', d):
                name=m.group(1).decode('latin1')
                # 往前找最近的 reqid
                st=max(0,m.start()-260)
                seg=d[st:m.start()]
                rm=None
                for x in re.finditer(rb'reqid\x00"(\d{1,6})"', seg):
                    rm=x
                if rm: table.setdefault(name,set()).add(int(rm.group(1)))
        time.sleep(0.3)
    print(f"提取到 {len(table)} 个 CGI\n")
    rows=[]
    for name,ids in table.items():
        # 取最常见的；若多值取最小（通常 reqid 稳定，respid=1000000+reqid）
        rows.append((sorted(ids)[0] if len(ids)==1 else min(ids), name, sorted(ids)))
    rows.sort()
    print(f"{'reqid':>6}  {'hex':>6}  CGI 名")
    print("-"*50)
    for rid,name,allids in rows:
        note = f"  (多值: {allids})" if len(allids)>1 else ""
        print(f"{rid:>6}  0x{rid:02x}  {name}{note}")
    # 落盘
    with open('cgi_map.txt','w') as w:
        for rid,name,allids in rows:
            w.write(f"{rid}\t0x{rid:x}\t{name}\n")
    print(f"\n已写入 cgi_map.txt ({len(rows)} 条)")

main()
