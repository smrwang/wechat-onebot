set pagination off
set confirm off
set height 0
set width 0

set $b = 0x7baed0c00000

break *($b+0x3e2c0)
commands
  silent
  printf "===CreateWriteInfo===\n"
  printf "rdi=%p rsi=%p rdx=%p\n", $rdi, $rsi, $rdx
  x/8gx $rdi
  continue
end

break *($b+0x3e340)
commands
  silent
  printf "===GetWriteInfoRequest===\n"
  printf "rdi=%p rsi=%p\n", $rdi, $rsi
  x/8gx $rdi
  continue
end

break *($b+0x3e940)
commands
  silent
  printf "===SendWriteInfo===\n"
  printf "rdi=%p rsi=%p rdx=%p\n", $rdi, $rsi, $rdx
  if $rdi != 0
    x/40gx $rdi
  end
  continue
end

continue
