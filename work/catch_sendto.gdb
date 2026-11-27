set pagination off
set confirm off
set height 0
set width 0
set breakpoint pending on

break sendto
commands
  silent
  if $rdx > 100 && $rdx < 200000
    printf "SENDTO fd=%d len=%d\n", $rdi, $rdx
    x/64bx $rsi
    printf "---\n"
  end
  continue
end
continue
