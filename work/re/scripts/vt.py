import struct,sys
f=open('/opt/wechat/libilink2.so','rb').read()
DRO_A,DRO_O,DRO_S=0x38bc00,0x18bc00,0xaa58
REL_DYN_O=0x5958; REL_DYN_S=0x1f248
rel={}
for i in range(0,REL_DYN_S,24):
    off,info,add=struct.unpack_from('<QQq',f,REL_DYN_O+i)
    rel[off]=add
def val(addr):
    if DRO_A<=addr<DRO_A+DRO_S:
        return rel.get(addr, struct.unpack_from('<Q',f,DRO_O+(addr-DRO_A))[0])
    return None
def dump(start,end=None,label=''):
    print(f"=== {label} {start:#x} ===")
    a=start
    k=0
    while True:
        v=val(a)
        if v is None: print(f"  [{k:2d}] {a:#x}: <not in data.rel.ro>"); break
        tag=''
        if v==0: tag='(null/zero)'
        elif v<0x27400: tag='(typeinfo/offset ptr?)'
        print(f"  [{k:2d}] slot@{a:#x}  -> {v:#x} {tag}")
        a+=8;k+=1
        if end and a>=end: break
if __name__=='__main__':
    s=int(sys.argv[1],16)
    e=int(sys.argv[2],16) if len(sys.argv)>2 else s+8*80
    dump(s,e)
