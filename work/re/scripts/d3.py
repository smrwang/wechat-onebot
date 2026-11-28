import re,sys
lines=open('/tmp/il2.asm',encoding='utf-8',errors='replace').read().split('\n')
idx={}
for i,l in enumerate(lines):
    m=re.match(r'^\s+([0-9a-f]+):',l)
    if m: idx[int(m.group(1),16)]=i
def dump(a,b):
    i=idx.get(a)
    if i is None:
        # nearest above
        import bisect
        ks=sorted(idx); j=bisect.bisect_right(ks,a)-1; i=idx[ks[j]]
    out=[]
    for l in lines[i:]:
        m=re.match(r'^\s+([0-9a-f]+):',l)
        if m and int(m.group(1),16)>b: break
        out.append(l)
    return '\n'.join(out)
if __name__=='__main__':
    print(dump(int(sys.argv[1],16), int(sys.argv[2],16)))
