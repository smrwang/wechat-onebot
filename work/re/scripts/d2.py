import re,sys,bisect
lines=open('/tmp/il2.asm',encoding='utf-8',errors='replace').read().split('\n')
starts=[];names={}
for i,l in enumerate(lines):
    m=re.match(r'^([0-9a-f]{16}) <(.+)>:',l)
    if m:
        a=int(m.group(1),16); starts.append(a); names[a]=m.group(2)
S=sorted(starts)
def containing(addr):
    j=bisect.bisect_right(S,addr)-1
    return S[j]
def rng(a,b):
    i=names[a] and None
    # find line index of func a
    idx=None
    for k,l in enumerate(lines):
        if l.startswith('%016x <%s>:'%(a,names[a])): idx=k;break
    out=[]
    for l in lines[idx:]:
        m=re.match(r'^\s+([0-9a-f]+):',l)
        if m and int(m.group(1),16)>=b+1: break
        out.append(l)
    return out
if __name__=='__main__':
    a=int(sys.argv[1],16); b=int(sys.argv[2],16)
    fa=containing(a)
    print(f"# region {a:#x}..{b:#x} inside func {fa:#x} <{names[fa]}>")
    for l in rng(fa,b): print(l)
