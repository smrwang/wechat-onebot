set pagination off
set confirm off
set height 0
set width 0

break sendmsg
commands
  silent
  printf "SM fd=%d iovlen=%lu\n", $rdi, *(unsigned long*)($rsi+24)
  continue
end
continue
