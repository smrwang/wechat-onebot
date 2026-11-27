set pagination off
set confirm off
set breakpoint pending on
set $b = 0
# 找出 libmmmojo 的加载基址
python
import gdb
def find_base():
    out = gdb.execute("info sharedlibrary libmmmojo", to_string=True)
    for line in out.splitlines():
        if 'libmmmojo' in line and '0x' in line:
            parts = line.split()
            for p in parts:
                if p.startswith('0x'):
                    try:
                        return int(p, 16)
                    except: pass
    return 0
b = find_base()
gdb.execute("set $b = %d" % b)
print("libmmmojo base = 0x%x" % b)
end
break *($b + 0x3e300)
commands
silent
printf "=== SetMMMojoWriteInfoMessagePipe ===\n"
printf "rdi=%p rsi=%p rdx=%p rcx=%p\n", $rdi, $rsi, $rdx, $rcx
bt 5
continue
end
break *($b + 0x3e320)
commands
silent
printf "=== SetMMMojoWriteInfoResponseSync ===\n"
printf "rdi=%p rsi=%p\n", $rdi, $rsi
continue
end
break *($b + 0x3e4f0)
commands
silent
printf "=== GetMMMojoWriteInfoAttach ===\n"
printf "rdi=%p rsi=%p\n", $rdi, $rsi
continue
end
continue
